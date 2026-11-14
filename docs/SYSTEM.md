# SYSTEM — how the liquidation bot works (W5.8 part 1: architecture)

For Dumidu and for anyone who joins later. Part 2 = [`docs/QA_W5.md`](QA_W5.md): what is tested and how, the
gaps, the ASSUMED numbers (the real server numbers are added after the W5.7 one-week dry-run). Numbers are labelled OBSERVED / EXACT / ESTIMATED / ASSUMED like everywhere in this repo.
`docs/ARCHITECTURE.md` is the older arbitrage **simulator** (`cmd/mevsim`); this file is the **bot** (`cmd/liqbot`).

---

## 0. One page

```text
WHAT   a bot that liquidates unhealthy loans on Morpho Blue (and watches Aave V3) on Base, with a flash loan
       (no capital), sells the collateral on a DEX in the same tx and keeps the bonus.
HOW    keep an exact copy of every borrower + every oracle price in memory, update it from each block's logs,
       check every market in ~4 ms, simulate + size the liquidation, build the tx, and (live) send it:
         normal tx      -> Alchemy + the Base sequencer       (position is liquidatable now)
         validity tx    -> waits INSIDE the Base sequencer     (position becomes liquidatable at the next price)
SAFE   dry-run by default · 6 gates before live · caps per day · kill switch · profit goes to the OWNER in the
       same tx · the server key can only call our contract
STATE  Week 5 code done (dry-run); W5.7 server week next; W6 = live with ~$30
```

---

## 1. The big picture

```text
                ┌──────────────────── RESEARCH (Python, tools/*.py) ────────────────────┐
                │ history → "is there money, who wins, what do they pay" → results/NN-*  │
                │ e.g. R1 sale costs · R2b SVR share · R6 bids (W5.2 numbers came from it)│
                └───────────────────────────────┬──────────────────────────────────────┘
                                                │ decisions (docs/STRATEGY.md, ROADMAP)
                                                ▼
┌──────────────────────────────────── THE BOT (Go, cmd/liqbot) ─────────────────────────────────────┐
│  chain data ──► state (exact) ──► detect ──► M1 module ──► Runner (safety) ──► sender ──► chain    │
│                                                                   ▲                   │            │
│                                              receipts ◄───────────┴── watcher ◄───────┘            │
└──────────────────────────────────────────────────┬──────────────────────────────────────────────────┘
                                                   │ calls
                                    ┌──────────────▼──────────────┐
                                    │ Liquidator.sol (on Base)    │  flash loan → liquidate → sell → repay
                                    │ contracts/src/              │  → profit to OWNER, all in one tx
                                    └─────────────────────────────┘
```

---

## 2. Repository map

| folder | what |
|---|---|
| `cmd/liqbot/` | the bot binary: `doctor` `heads` `positions` `oracles` **`detect`** `validity-check` `flashwatch` `latency` `validity-e2e` |
| `cmd/mevsim/` | the older V2 arbitrage simulator (research, `docs/ARCHITECTURE.md`) |
| `internal/` | all Go packages (section 5) |
| `contracts/` | Foundry project: `Liquidator.sol`, tests, fork replays, the e2e `Flag.sol` |
| `config/` | per chain: `base.json` (addresses + where each was verified), `base_modules.json` (dry-run limits), `base_modules_w6.json` (live tiny caps), `base_svr_feeds.json` |
| `tools/` | Python research scanners + their offline tests; `research_all.sh` = one command, one log |
| `results/NN-*/` | every study's output + README (start: `results/README.md`) |
| `docs/` | plan (`ROADMAP.md`), decisions (`STRATEGY.md`), guidelines, this file |
| `data/` (not in git) | caches (discovery, **positions**), module kill state, SVR feed list |

### Restart: position cache (`data/*_positions.json`, 2026-11-11)

A full start reads every account from the chain: 27 min on the Oracle E5 at `-rps 2` (morpho 5m45s + aave 19m32s
for 62k borrowers, OBSERVED). A restart only re-reads what changed since the last run.

```text
data/aave_base_positions.json  (state @ block S + its hash)        written at start AND at exit
        │
        ▼
 S still on the chain? ── no ──┐
        │ yes                  │
 HyperSync logs (S, T]         │   T = the new snapshot block
        │                      │
 accounts with a log ──► re-read @ T (the others keep the cached value)
        │                      │
 PROOF @ T                     │
  1 sums over ALL accounts     │   Aave: Σ scaled debt == scaledTotalSupply, every reserve
  2 sample of untouched (200)  │   Morpho: Σ borrowShares == totalBorrowShares, every market
        │ all equal            │ any doubt
        ▼                      ▼
   EXACT @ T            full snapshot (as before) ──► EXACT @ T
```

| question | answer |
|---|---|
| why is an account with no log unchanged? | scaled balances, collateral flags, eMode (Aave) and shares / collateral (Morpho) only change in calls that emit a user event or a token `Transfer`. Same rule the live follower uses per block |
| what forces the full snapshot? | cache block reorged · discovery list rebuilt · Aave reserve list changed · HyperSync behind the restart block · more than half the accounts changed · a sum or a sampled account differs · broken file |
| when is the file written? | after the snapshot / resume (block T) and at exit (the last fully applied block, only if it has a real hash and no Aave account waits for a re-read) |
| switch it off | `-pos-cache=false`, or delete `data/*_positions.json` (next start = full snapshot) |
| code | `internal/snapcache`, `internal/aavesync/cache.go`, `internal/morphosync/cache.go`, `cmd/liqbot/poscache.go` |

---

## 3. One block, step by step (`detect`)

```text
 new head (websocket + 1 s poll)                                   OBSERVED home, 2026-10-29 (p50 / p95)
   │
 1 tracker: reorg? gap? ─────────────── chain.Tracker
 2 fetch the block's logs ───────────── eth.Client (+ RPC2 fallback)            ┐
 3 apply logs to state: positions (Morpho, Aave), oracle answers, markets       ├─ "apply" 480 ms / 2,360 ms
 4 poll the oracles that are not event-driven (hot ones every block)            ┘   (the RPC = >99 % of the time)
 5 scan: every Morpho market, two stages (float filter → exact uint256)         ── 4 ms / 4 ms
 6 Aave: touched accounts every block, full pass every 5 blocks (local math)    ── 2 ms / 101 ms
 7 NEW / GONE / LIQ lines, races, real liquidations classified (SEEN, MISSED …)
 8 hand NEW hits to M1 (other goroutine) ── waiting plans for NEAR positions ── never blocks the scan
 ⋯ Flashblocks (every ~200 ms): a pending AnswerUpdated → preview the new price → EARLY lines
```

Why it is fast where it matters: the positions sit in a **sorted index** per market (by how close each is to
liquidation), so a scan is a range lookup, not a loop over 93k borrowers (93,082 Morpho borrowers, 1,085 markets
with debt, OBSERVED). The expensive exact math only runs on the few survivors of the float filter.

---

## 4. Concurrency (goroutines)

| goroutine | owns / does | talks to |
|---|---|---|
| **scanner** (main loop) | **the only writer** of all state (positions, oracles, index) | everything else gets copies |
| head followers | websocket heads + 1 s poll | → scanner (channel) |
| Flashblocks stream | pending `AnswerUpdated` logs | → scanner (channel) |
| module runner | M1 Detect → Simulate → Build → Runner, per event | ← scanner (events with **snapshots**) |
| NET worker | DEX quotes for NEW hits (report only) | ← scanner |
| slot finder | proves each Chainlink aggregator's storage slot once | → scanner (channel) |
| watchdog | alert rules every 15 s | reads atomics only |
| metrics server | `/metrics` | reads atomics only |
| **live loop** (live only) | every 2 s: settle validity lanes, refill free lanes with the best plans (priority), poll receipts; a plan that finds every lane busy and is clearly better (aged priority ≥ 1.5×) replaces the weakest parked tx at once (preemption: same nonce, tip ≥ 1.1×, never above the bid cap) → `Runner.Record` + PnL ledger | sender, watcher, Runner (mutex) |

Rule: **one owner per piece of state**. Other goroutines receive copies (`envSnap`, copied hits) or read atomics.
`go test -race ./...` runs on every change.

---

## 5. Packages (bot side)

| package | role |
|---|---|
| `chain` | follow heads, reorg/gap tracker, header parsing, Flashblocks websocket |
| `eth` | JSON-RPC client: retries, 429 handling, **fallback URL** (RPC2), logs, receipts |
| `chainconf` | load `config/<chain>.json`, redact secrets from every log line |
| `hypersync` | fast history reads (discovery at start) |
| `multicall` | many reads in one `eth_call` |
| `protocols/morpho`, `protocols/aave` | protocol math + ABI: health check, liquidation sizes, IRM, Aave HF (EXACT) |
| `morphosync`, `aavesync` | keep every borrower exact and live; drift checks against the chain |
| `oracle`, `oraclesync` | every market's oracle price, from feed events or polls; SVR feeds polled; `PreviewAnswer` |
| `liq` | detection: sorted index, two-stage scan, trackers, real-liquidation matching |
| `pricecheck` | oracle price vs DefiLlama (mock / broken tokens never counted) |
| `dexquote` | DEX quotes (Uniswap V3, Slipstream, Aerodrome) + route → contract hop bytes |
| `strategy` | plug-in core: `Strategy` interface, **Runner** (limits, kill switch, state file), module config |
| `modules/liquidation` | **M1**: group hits, size (100/75/50/25/10 %), bid, build calldata; waiting plans (`VirtualHit`) |
| `liqtx` | hand-encoded calldata for `liquidateMorpho` / `liquidateMorphoBatch` |
| `bid` | priority fee per gas = 3 % of NET / gas, floor 0.02, cap 6 gwei (from R6) |
| `validity` | slots + predicates + `FindTrigger` (exact trigger price) + the **validity sender** (lanes, settle, queue + priority refill, re-park) |
| `signer` | the bot key (keystore or 0600 file, refused inside the repo), EIP-1559 signing |
| `sender` | normal sender (local nonce, 2+ endpoints) + **receipt watcher** (real NET → Runner) |
| `monitor` | metrics text format, alerts (terminal + webhook), watchdog |

(`amm`, `graph`, `route`, `optimize`, `scan`, `ingest`, `store`, `v2state`, `engine`, `econ`, `flashloan`, `histarb`,
`preliq`, `scenario`, `validate`, `dbcompare`, `bqsource` belong to the research simulator.)

---

## 6. The strategy core (W5.0b)

```text
event ─► Detect ─► opportunities ─► Simulate (exact NET, size) ─► Runner.check ─► Build (calldata) ─► send / dry-run
                                                                     │
       min NET · max size · gas/day · loss/day · killed? ────────────┘
receipt ─► Runner.Record ─► day P&L, reverts in a row ─► > max_reverts_in_row = KILLED (saved to data/; manual reset only)
```

Any future module (M3 Base arb, M4 ETH arb) is one more `Strategy`; it gets the same Runner, limits and kill switch.

---

## 7. M1 — what is liquidated, and how much

| step | detail |
|---|---|
| hit | position unhealthy at the oracle price (EXACT Morpho math), market verified vs DefiLlama |
| group | hits of one market → one batch tx (up to 32 borrowers) |
| size | try 100/75/50/25/10 % of the max; quote the collateral sale once per size; keep the best NET |
| NET | sale output − repaid − gas (L2 + L1 data fee) − bid |
| bid | `internal/bid`; paid only when the tx lands |
| `minProfit` | the contract reverts below profit − slippage buffer, never below gas + bid |
| waiting plan | position **near** liquidation (≤ 2 %) on a Chainlink event feed (not SVR): exact trigger answer X → simulate at the price for X → tx + predicates (next round ≤ X, position unchanged) |

---

## 8. Sending (live only)

```text
Runner ─► router ─┬─ normal tx  ─► sender.Sender: local nonce · maxFee = 2× base + tip · Alchemy + sequencer (+RPC2)
                  └─ waiting tx ─► validity.Sender: one parked tx per wallet lane · bound ≤ 60 s · free lane → best plan
                                   (priority = NET × closeness; expired plans compete with queued ones)
                                    (off unless -validity-live, after the e2e test)
both ─► receipt watcher ─► landed: NET = Transfer to OWNER − gas · reverted: − gas · not included: 0 ─► Runner.Record
```

---

## 9. The contract (`contracts/src/Liquidator.sol`)

| function | who | does |
|---|---|---|
| `liquidateMorpho` | BOT / extra bots | Morpho liquidation with callback → sell collateral on the route → profit check → profit to OWNER |
| `liquidateMorphoBatch` | BOT / extra bots | Morpho flash loan of all repays → liquidate up to 32 (a taken one is skipped) → one sale |
| `liquidateAave` | BOT / extra bots | Aave path (built + unit-tested; its fork test W4.5 is still open) |
| `setBot`, `approveSpender`, `sweep` | OWNER only | lanes (≤ 16), allowances to Morpho/Aave only, rescue |

Guards: only our bots may start; callbacks only from Morpho / the expected pool and only during our own call
(transient storage); only the collateral of THIS call is sold; deadline; `minProfit`; owner ≠ bot. Tests: 33 unit +
batch + fork replays of real liquidations (`forge test`).

---

## 10. Safety model

| layer | rule |
|---|---|
| keys | owner (receives profit) **never** on the server; bot key = gas money only, can only call our contract; keys from files outside the repo, passwords from env, never printed |
| default | dry-run: decide + build, never send |
| live gates (6) | `-live` + `-confirm-live base` · modules file `live: true` · caps ≤ W6 ceilings · contract deployed · contract knows our keys · wallets have gas |
| caps (W6 file) | size $2,000 · gas/day $40 · loss/day $10 · kill at the 2nd revert in a row · bid floor 15.5 gwei (2026-11-09, was $5 gas) |
| validity | off until the end-to-end test passes; a lost validity tx costs $0 |
| money flow | flash loan inside the tx; profit to OWNER in the same tx; nothing stays on the server |
| never | sandwich or front-run users (CLAUDE.md) |

---

## 11. Monitoring

`/metrics` (127.0.0.1:9108) · alerts to the terminal + optional Discord/Slack webhook:
NO_BLOCK (30 s) · RPC_ERRORS (> 20 %) · M1_KILLED · LOW_GAS · MISSED liquidation · RULE / DRIFT / NEW MARKET.
Each run writes `results/10-detect-live/detect_<utc>_report.txt` + CSVs (hits, net, liquidations, alerts,
decisions, races).

---

## 12. How to run

| goal | command |
|---|---|
| check the machine | `go build -o bin/liqbot ./cmd/liqbot && ./bin/liqbot doctor` |
| dry-run | `RPC2_URL=https://mainnet.base.org ./bin/liqbot detect -duration 2h -modules m1` |
| server | `docker compose up -d` (`docs/DEPLOY.md`) |
| region test | `liqbot latency --label <region>` |
| validity proof | `liqbot validity-e2e …` (`docs/VALIDITY_E2E.md`) |
| live (W6) | `docs/DEPLOY.md` §5 |
| all Go tests | `go test -race ./...` · contracts: `cd contracts && forge test` · Python: `tools/test_*.py` |

---

## 13. Glossary

| word | meaning |
|---|---|
| GROSS / NET | bonus before / after selling the collateral, gas and bid |
| SVR | Chainlink's auction: the winner writes the new price **inside** its own liquidation tx → not our race |
| PUBLIC liquidation | the price was public before → speed + fee race (our race) |
| validity tx | Base (Cobalt, 2026-09-30): a signed tx that waits in the sequencer until storage predicates are true |
| Flashblocks | Base builds each 2 s block in ~200 ms pieces; we see pending logs early |
| lane | one wallet = at most one parked validity tx |
| LIF | Morpho's liquidation incentive (the bonus) |
| dust | too small to ever pay ($1 GROSS minimum, ASSUMED) |
| hot oracle | a market with a position within 10 % of liquidation: polled every block |

---

## 14. Part 2 (after W5.7)

QA analysis: what each test proves (unit / fork / live / dry-run), coverage gaps, the server numbers (speed, 429s,
races), known risks and open items with owners.
