# ROADMAP — type the step name in chat ("week 2", "R1", "next") and Claude does that step

Status: ✅ done · 🟡 in progress · ⬜ not started · ⛔ blocked (waiting for a gate)
Every step = **write → run → look at the output together → next**. Rules: CLAUDE.md + docs/*_GUIDELINES.md.
All research scripts in one go: **`make research`** (or `make research-quick`) → attach the one log file from `results/_runs/`.

```text
Phase 0 ✅ ─► Week 1 ✅ ─► Week 2 ✅ ─► Week 3 ✅ ─► Week 4 ✅ ─► Week 5 ⬜ ─► Week 6+ ⬜ ─► HyperEVM ⬜ ─► ETH arb ⬜ ─► Scale ⬜ ─► Modules ⛔
   doctor     positions    detect live   fork dry-run  contract     exec + safety  live tiny $   chain #2     strategy #2  more chains  NFT, Solana
                                ▲
        Research R1–R10 run next to the weeks (they decide WHAT to build)
```

## ⚡ PRIORITY (decided 2026-10-20): the validity-tx fast path
Why: Base changed the same-block race on **2026-09-30** (validity txs, R5). Early bots take the share before it
becomes a crowded per-gas fee auction → **build speed is the edge now**. Order of work until Week 6:

```text
W1.4 + W2 live proof (your runs) ─► W3.1–3.3 + W3.5 fork (Morpho only) ─► W4.1–4.4 + W4.7 contract (Morpho only, gas-optimised)
   ─► W5.1b validity sender (Sepolia first) + W5.2 bid + W5.3/W5.4 safety ─► W6 live tiny $
later (not on the fast path): W4.5 Aave flash-loan path · Aave local exact math · W5.5/W5.6 beyond the minimum · Week 2 polish
```
Targets (ESTIMATED, honest): year 1 ≈ **$30–50k/month average**; $100k needs a top-3 share on Base **and** R9/R10 positive.

---

## Phase 0 — ready to build ✅
`liqbot doctor` passes: keys, RPC, contracts, topics, latency baseline. Details: `docs/PHASE0.md`.

## Week 1 — bot core ✅
**Goal:** follow Base blocks, keep every borrower position exact.
- [x] W1.1 follow heads (websocket + poll), reorg undo — `internal/chain`
- [x] W1.2 Morpho positions: discover → snapshot → follow → drift proof — `liqbot positions`
- [x] W1.3 **Aave V3 positions** on Base (same 4 steps; scaled balances × index) — PR #4
- [x] W1.4 stage timestamps in logs from now on: `seen`, `decided` (+ p50/p95 printed at exit) · ✅ proven 2026-10-21 (detect report: stages p50/p95)

**Done when:** `liqbot positions` follows Morpho + Aave for 1 hour with 0 drift mismatches.

## Research (run next to the weeks) — decides what is worth building
| ID | Question | Status | Output |
|---|---|---|---|
| R1 | **Net profit after selling collateral** (Stage 2) | ✅ 82% kept (top 5); Base net est. you ≈ $17k | `results/07-stage2-net/` |
| R2 | For top Base markets: **OEV auction (SVR)?** **oracle push or pull?** | ✅ all Chainlink PUSH, no SVR; JitoSOL custom | `results/08-market-checks/` |
| R3 | **Failed attempts** on big cbXRP / WETH waves → real rival count + spam cost | ⬜ | `base_morpho_deep.py` without `--no-attempts` |
| R4 | **Where do winners send seized cbXRP?** (study 05: not to DEX) → exit edge? | ⬜ | trace transfers after liquidation |
| R5 | **Base ordering today**: priority fee, Flashblocks, first-slot race → bid rule | 🟡 research done: **validity txs** (Base Cobalt, 2026-09-30) let a liquidation wait inside the sequencer and land right after the price update; tools built, your runs pending | `docs/BASE_ORDERING.md` · `results/11-same-block/` |
| R6 | **P(win) vs priority fee** from winners' txs (bid model) — ⚡ urgent: bids **after 2026-09-30** decide real profit | ✅ 2026-10-29 (results/35-bids): prio p50 0.24 gwei, tip share p50 0.29 %, PUBLIC wins 1+ blocks after the update; ⏳ sweep run → set W5.2 numbers | from deep_liqs.csv (`deep_recent/`) |
| R7 | ETH arb study with real builder payments | ⬜ later | `results/01-…` |
| R8 | **Monthly concentration report**: Stage 1 + 2 on Base, HyperEVM, Monad → share per chain / market / month | ⬜ monthly | `results/09-concentration/` |
| R9 | **Base DEX arb with validity txs** (backrun only): study 06 said ❌ because spam ate profit (gas = 29% of gross); a validity tx that loses costs $0 → does the arb pie become worth it? | 🟡 tool ✅ 2026-10-29 (`tools/arb_validity_study.py`, `make research-arb`); ⏳ you run it | `results/12-arb-validity/` |
| R10 | **CEX–DEX arbitrage on Base** (price gap Coinbase/Binance vs Base DEXes): how big is the pie, who takes it, capital needed? measure only, no money | ⬜ | `results/13-cex-dex/` |
| R2b | **SVR share**: winners' txs that write the price themselves (SecondaryRoundIdUpdated before Liquidate) → % of GROSS $ by month / market. If big: validity-tx edge only on non-SVR feeds + interest-driven liqs; study joining the SVR auction | ✅ 300 biggest: Oct 88% SVR (WETH 99.6%, cbXRP 65%) · ⏳ all markets (Stage 1) | `results/23-svr/` |
| R20 | **the Chainlink SVR auction on Base**: Atlas (FastLane) `0x583dcFef…` = winners' tx target (EXACT); **permissionless**, bond ~0.1 ETH, Go SDK (Chainlink docs). Bids are on-chain (Atlas SolverTxResult) → measure bid/bonus + solvers | ✅ bid ≈ 99% of bonus (median) → ❌ not worth it | `results/24-svr-auction/` |
| R11 | **crash-day study**: the 3–5 biggest crash days of 12 months, per EVM chain: GROSS pie, winners' delay + fees/bribes, number of bots → which chains are worth adding | ⬜ | `results/14-crash-days/` |
| R12 | **scheduled liquidations**: timelocked LLTV / liquidation-threshold cuts (Aave governance, Morpho curators) → positions liquidatable at a block known days ahead | 🟡 script ready (`make research-longtail`), run pending | `results/15-scheduled/` |
| R13 | **time-decay oracles** (Pendle PT markets on Morpho): exact liquidation second from the oracle formula + interest (`LiquidatableAt`) | ⬜ | `results/16-pt-decay/` |
| R14 | **Liquity-style redemption arbitrage** (Felix on HyperEVM, L2 forks): stable < $1 → flash loan, redeem | ⬜ | `results/17-redemptions/` |
| R15 | **long-tail forks**: Aave / Compound forks nobody integrates, ranked by liquidation volume | 🟡 script ready (`make research-longtail`), run pending | `results/18-long-tail/` |
| R16 | **Dutch-auction liquidations** (Euler V2, Ajna, Sky clipper): winners' timing vs the best second | ⬜ | `results/19-auctions/` |
| R17 | **cross-chain borrowers**: same wallet on several chains, one liquidated → the others near | ⬜ | `results/20-cross-chain/` |
| R18 | **bundled dust**: many unprofitable "stuck" positions in one tx, one gas cost | ⬜ | `results/21-dust/` |
| R19 | **AI rule-watcher**: weekly agent reads governance forums, timelock queues, new markets/oracles → alert + adapter draft (extends W2.7) | ⬜ | `results/22-rule-watch/` |
| R21 | **interest-driven liquidations**: share of liquidation $ with NO oracle move (window + block) → no SVR auction, block computable ahead; + R13 part A: PT / ERC-4626 collateral pie, bots, leader | ⬜ `make research-triggers` | `results/30-triggers/` |
| R22 | **bot teardown + gaps** for M1 / M3 / M4: top bots' contracts (flash callbacks, size, proxy), gas, block position, fee rank, route, auction share, competitors; G1 blocks a liquidatable position stayed open (exact state checks), G2 arb lag, niches where the top bots are absent | ✅ 2026-10-25 run (G2 fixed, rerun in `make research-exit`) | `results/31-teardown/` |
| R23 | **exit check** of the gap markets (R22 G1 slow + worth it, niches, PT / ERC-4626 collateral): ERC-4626 `redeem` simulated from the holder (Morpho / aToken), Uniswap V3 direct + 2-hop, KyberSwap → ✅ in-tx exit (no capital) or ❌ needs capital | ✅ 2026-10-26: gaps need capital (C1 parked); HyperEVM re-check after the Kyber fix | `results/32-exit/` |

New ideas go through **docs/IDEAS.md** (card → score → research → gate → module) before they get an R-number.

**After R1 (done 2026-10-19):** focus cbXRP, SOL, WETH (Morpho). cbLTC / cbDOGE are included too (same adapter, ~$0 extra
work) with a strict per-liquidation net check — selling everything blindly there loses money (cbLTC −$42k/30d). "hold" looked good only because of one crash + rebound → R4 decides, not R1.

## Week 2 — detect liquidatable positions live (log only, no tx) ✅ (W2.5/W2.6 live events → W5.7 dry-run)
**Goal:** know within milliseconds that a position became liquidatable, and what it is worth NET.
- [x] W2.1 **oracle tracker**: AnswerUpdated (+ pull-oracle feeds if R2 finds them) → price per market in memory — `liqbot oracles` (`internal/oracle`, `oraclesync`) · code ✅, live proof: 30 min with drift 0 · ✅ LIVE PROOF 2026-10-21: 0 / 57,491 prices wrong in 60 min (incl. SVR fixes)
- [x] W2.2 **sorted liquidation-price index** per market → on a price update, check only the nearby range (no full scan) — `internal/liq/index.go`: sorted by borrowShares/collateral (interest never re-sorts it) · code ✅ · ✅ live 2026-10-21
- [x] W2.3 **detector**: health < 1 → log {market, borrower, max seize, gross bonus, net (best size from R1 logic)} — `liqbot detect` · Morpho math EXACT (`protocols/morpho/liquidate.go`), NET = R1 quotes in Go (`internal/dexquote`) · code ✅, live run pending · ✅ live 2026-10-21 (Morpho 188 / Aave 337 flags, positions 0 / 16,900 drift)
- [x] W2.4 **two-stage check**: float pre-filter → exact uint256 on survivors — random test: two-stage == full scan; bench 0.23 ms/block for 60k borrowers (OBSERVED, offline) · code ✅ · ✅
- [ ] W2.5 **new-market watcher**: CreateMarket → log/alert volatile collateral + LLTV (be ready before the crowd) — MARKET alert + oracle tracked from that block · code ✅ · proof 2026-11-01 (results/49): new markets = 0.9 % of Base GROSS over 54 d, no fewer bots → ❌ no extra work, watcher stays
- [ ] W2.6 compare our log with real Liquidate events: did we see each one? how many ms before/after the winner? — every Morpho Liquidate / Aave LiquidationCall → SEEN / SAME-BLOCK / MISSED / UNEXPLAINED + lead in blocks and ms · code ✅, needs live liquidations
- [x] W2.7 **rule-change alerts**: a market's oracle address / LLTV / curator changes, new OEV-style oracle → alert (single-chain risk) — Chainlink aggregator change, oracle starts reverting, Aave price source / risk config / eMode, Morpho new LLTV / IRM · code ✅ (Morpho market params are immutable; MetaMorpho curators do not change liquidation rules → not watched) · ✅ fired live 2026-10-21 (SVR transmitSecondary alert)

Known limits (fix later, written down so we don't forget):
- Aave stage 2: local exact HF (`internal/liq/aave_exact.go`, 2 rounding variants) **only if** the startup self-test matches `getUserAccountData` for every sampled user, re-proven every drift tick; else the eth_call (B6 ✅ code, live proof pending).
- Morpho interest: exact AdaptiveCurveIrm (`protocols/morpho/irm.go`) for IRMs proven at start (our rate == `borrowRateView` for all their markets), `rateAtTarget` followed by `BorrowRateUpdate`, re-proven every drift tick; other IRMs: last borrow rate refreshed each minute (ESTIMATED) (3c ✅ code, live proof pending).
- Not done on purpose (measure first): C1 snapshot on disk (restart = minutes; a state bug there is silent) · C2 push logs over WS (needed before Denim 200 ms blocks; first measure the `apply` stage in `detect`) · C4 poll only oracles near a liquidation (one multicall per block today; small gain).
- **SAME-BLOCK risk** (study 02: 61% cbXRP / 90% WETH of big liqs, OBSERVED): block-by-block data is too late for those → answer = **validity txs** (R5, `docs/BASE_ORDERING.md`); W2.6 + `liqbot flashwatch` + `tools/sameblock_study.py` measure how much.

**Done when:** for 1 week, every real liquidation on our markets was in our log first (or we know why not), with timing.

## Week 3 — dry-run on a fork ✅
**Goal:** prove the full money path without sending real txs.
- [x] W3.1 fork Base at a real past liquidation block (anvil) — ✅ done with Foundry forks (ReplayMorpho.t.sol), no anvil needed
- [x] W3.2 simulate liquidate + collateral sale; pick the **best size vs DEX depth** — ✅ 2026-10-21: routes × 100/50/25 %; the 2 big cbXRP cases (148k/127k) win at 50 % (88 % / 81 % kept)
- [x] W3.3 replay past liquidations: our net vs the winner's — `contracts/test/ReplayMorpho.t.sol` (2026-10-21): 14/14 replayed (2026-10-21, with W3.2 sizes), repaid == winner's 12/12 full-size (EXACT), NET after DEX $35,833 of $40,272 GROSS = 88 % (before gas)
- [x] W3.4 measure: oracle update → decision → tx built (target p95 in ms) — ✅ calldata build < 1 ms (internal/liqtx, 0.16 µs) · seen→decided p50 442 ms, p95 3.9 s at HOME (Alchemy free tier 429s + RTT) → re-measure on the server (W6)
- [x] W3.5 **validity-tx replay**: on the fork, apply the real Chainlink update tx, then our pre-built liquidation right after it (= what the sequencer does when our predicate matches) → net vs the winner — ✅ 2026-10-21 (`ValidityReplay.t.sol`): 32/32 liquidatable right after the update, 0 before it, 32/32 replayed with profit, repaid == winner's 31/32; NET after DEX $61,786 of $76,925 GROSS = 80 % (before gas + validity fee; Sept cbXRP push updates). Winners often 1 tx after the update → timing ties, the per-gas fee decides (W5.2)

**Done when:** ≥ 20 replays match within rounding, latency p95 written in results.

## Week 4 — contract (Foundry) ✅ (W4.5 Aave fork, W4.7 batch → Week 5)   (learn order: DEFI_CONTRACT_GUIDELINES §12)
- [x] W4.1 Foundry project + fork test that reads a Morpho position — `contracts/` (`test/ReadMorpho.t.sol`: getters == raw storage slots of market, params, position) · code ✅, fork run pending (needs your key) · ✅ fork run 2026-10-21: 4/4 pass
- [x] W4.2 `liquidateMorpho` with callback (no flash loan needed) — `src/Liquidator.sol` · offline tests ✅ · fork replay of real liquidations (`test/ReplayMorpho.t.sol` + `tools/w4_replay_cases.py`) pending
- [x] W4.3 onlyBot / onlyOwner + callback lock + **attack tests that must fail** — transient `stage` lock, 9 attack tests ✅ · ✅
- [x] W4.4 swap + `minProfit` + `deadline` + fuzz tests — direct CL pool (Uniswap V3 / Slipstream) + Aerodrome V2 hops; profit fuzz ✅; "saved profit is never spent" test ✅ · ✅
- [ ] W4.7 (measured 575–709k cold single liq; winners amortize via batches → batch liquidation later) **gas-optimised** liquidation path (gas used = bid edge in the validity-tx fee auction, R5 §5) + cheap revert when healthy · target ≤ ~196k gas = the real winner seen by `detect` 2026-10-20 (OBSERVED, 1 tx) · 2026-10-21 replay: ours 580–810k per single liq vs winners 688k–7.0M single/double-liq txs, 235k only when 11 liqs share one tx (OBSERVED) → batch liquidation is the lever, not micro-tuning
- [ ] W4.5 Aave path with flash loan — Morpho flashLoan (fee 0) → liquidationCall → sell; offline tests ✅ (close factor case) · fork test later (Aave Base = SVR auction, not the fast path)
- [x] W4.6 Slither, coverage ≥ 90%, gas report, fresh-eyes review — coverage 100% ✅ · Slither triaged ✅ · fresh-eyes review ✅ (1 critical + 2 high found and fixed, contracts/README.md) · real gas: fork replay · ✅

**Done when:** all §10 checklist boxes in DEFI_CONTRACT_GUIDELINES pass.

## Week 5 — executor + safety ⬜
- [x] W5.1 calldata templates (hand-encoded), local nonce manager, send to 2 endpoints ✅ internal/sender (2026-10-28; off until live)
- [ ] W5.1b **validity-tx sender** (`internal/validity`): pre-signed liquidation per near position, 4 predicates, wallet pool (one waiting tx per nonce lane), re-send loop (≤ 60 s, every AnswerUpdated); end-to-end on **Base Sepolia** first — 🟡 2026-10-28 Go sender done (`internal/validity/sender.go`: lanes, park, 20 s expiry, settle = nonce moved). (a) ✅ Liquidator.sol `setBot`: up to 16 extra bot wallets (forge 33/33 on the Mac, 2026-10-28; +~100 gas for the main BOT). (b) ✅ code 2026-10-28 (`cmd/liqbot/wait.go` + `liquidation/anticipate.go`, `detect -m1-wait`, on with `-modules m1`): positions within 2 % on Chainlink EVENT feeds (SVR excluded) → exact trigger X → virtual hit → M1 tx with 3 predicates (dry-run line `DECIDE M1w`). (c) 🟡 code ✅ 2026-10-29 (`liqbot validity-e2e` + `contracts/src/e2e/Flag.sol`, docs/VALIDITY_E2E.md): park → trigger → promote → expire on the real Sepolia sequencer; ⏳ you run it
- [x] W5.2 bid rule ✅ 2026-10-29: priority fee **per gas** = 3 % of NET / gas used, floor 0.02, cap 6 gwei (`internal/bid`, `config/base_modules.json`), chosen from the R6 sweep (results/35-bids, OBSERVED): out-bids 84 % of PUBLIC winners after Cobalt (UPPER bound) at 3 % of NET; old 10 % / cap 1 gwei = 57 %. L1 data fee in the gas cost. Re-tune from W6.1 races
- [x] W5.3 limits ✅ 2026-10-28: `config/base_modules.json` per module (on/off, live/dry-run, min NET, max size, gas/day, loss/day, reverts in a row, slip, batch gas) validated at start (typos, negatives, no budget, above hard ceilings, live without enabled = refuse to start); explicitly set `-m1-*` flags override; **kill switch + today's P&L survive a restart** (`data/modules_state_base.json`, saved on every outcome / reset; only a manual reset clears a kill); `detect` refuses `live: true` (dry-run week first) · tests incl. kill → restart → still killed → next day budgets fresh, kill kept
- [ ] W5.4 3 keys 🟡 2026-10-28: `internal/signer` (go-ethereum **v1.17.5** pinned, the newest for Go 1.24): EIP-1559 signing, keystore JSON + password env or raw hex 0600, refuses a key inside the repo / world-readable / echoing content, prints the address only; tests with the public Anvil key #0 (signature recovers 0xf39F…2266, deterministic, chain id bound) · roles + how to make them: `docs/KEYS.md` · profit sweep = already in the contract (profit to OWNER in the same tx) · ⏳ you make the 3 keys at W6 (not now)
- [x] W5.5b receipt watcher ✅ 2026-10-29 (`internal/sender/watch.go`): receipt → Outcome (landed: NET = Transfer to OWNER − gas incl. tip + L1 fee · reverted: − gas · no receipt after 2 min: 0) → Runner.Record, so the kill switch + daily limits see real results; RPC errors keep the tx pending. Wired into the live path in W6
- [x] W5.5 Prometheus + alerts (no new block, RPC errors, low gas, reverts, missed liquidations), 2nd RPC ✅ 2026-10-28 (`internal/monitor`, no new library): `/metrics` on 127.0.0.1:9108, watchdog NO_BLOCK (30 s) · RPC_ERRORS (>20 %) · M1_KILLED · LOW_GAS (`-bot-address`) + MISSED liquidations + rule alerts → terminal + webhook (env `ALERT_WEBHOOK`); 2nd RPC from env `RPC2_URL` (429 / down → next URL at once; live: dead primary → mainnet.base.org OK). Thresholds ASSUMED, tune in W5.7
- [ ] W5.6 server region test: latency to Base sequencer / RPC from 2–3 regions → pick one; Docker deploy — 🟡 2026-10-28 code ✅: `liqbot latency --label` (tcp / tls / warm p50·p95 per endpoint, score, `results/33-latency`), `Dockerfile` (static, distroless, non-root, 20 MB) + `docker-compose.yml` + `.env.example`, SIGTERM writes the report, `docs/DEPLOY.md`. ⏳ you: rent 2–3 servers, run latency, pick one
- [x] W5.0 **strategy decision** ✅ 2026-10-28 (docs/STRATEGY.md "Final decision"): build **M1** liquidations → **M3** Base arb (validity txs) → **M4** ETH rate arb (maybe); parked C1 / I1 / M5 / M2 (capital / CEX)
- [x] W5.0b **strategy plug-in interface** ✅ 2026-10-28 (`internal/strategy`): Detect → Simulate → Build; the Runner enforces OFF + dry-run by default, min profit, size cap, gas/day, loss/day + revert-streak kill switch (manual reset only), per-module P&L, money in integer cents; 5 tests incl. -race
- [x] W5.0c **M1 as a module** ✅ code 2026-10-28 (`internal/modules/liquidation`, `liqbot detect -modules m1`): NEW verified Morpho hits → Runner (dry-run) → exact sizes 100–10 % → DEX quotes → NET after gas + L1 fee → minProfit guard (loan units, integer) → `liquidateMorpho` calldata; runs in its own goroutine on a per-block price snapshot (race-free); every plan stops at `build: route` until W5.1d · ⏳ your run: check the DECIDE lines
- [x] W5.1c **Flashblocks inside `detect`** ✅ code 2026-10-28 (`-flashblocks`, on by default): pendingLogs AnswerUpdated → `oracle.PreviewAnswer` (new price of every oracle reading the feed, state untouched; the sealed block still applies the real update) → exact Morpho scan (~3 ms) → positions that cross the line = **EARLY** + handed to M1 (dry-run) at once; lead vs the sealed block measured · offline tests with hand numbers (ETH 2,000 → 1,900 makes a 17,000 USDC debt on 10 WETH liquidatable; GROSS $745.30 = 17,000 × (LIF − 1)) · ⏳ your run: does Alchemy stream pendingLogs, and what lead (ms) do we get?
- [x] W5.1d **route search in Go** ✅ 2026-10-28 (`dexquote.PoolRouter`): the best quoted route → Liquidator hop bytes (pool | flags | tokenOut); pools via each quoter's on-chain `factory()` + `getPool` (no hard-coded factories), cached, zero pool = refused; live check on Base: Uni V3 + Slipstream WETH/USDC pools = the known addresses, cbXRP → WETH → USDC 2-hop resolved; wired into M1 (plans now reach "dry-run")
- [x] W5.1e **batch liquidation** ✅ 2026-10-28: `Liquidator.liquidateMorphoBatch` (Morpho flash loan of the repays, up to 32 borrowers of one market, a taken one is skipped, ONE sale, same profit guard) · `forge test` on the Mac: **41/41 pass** (10 new in `test/LiquidatorBatch.t.sol`); mock gas: batch of 10 = 350,523 vs 10 singles = 1,647,182 (4.7x less, OBSERVED on mocks) · Go: `liqtx.AppendLiquidateMorphoBatch` (= independent python encoder) · M1 groups a block's hits per market, one sale of the total, batch gas = single + `-m1-gas-per-extra-liq` (ASSUMED 150k) · next: fork replay of a REAL past batch (real Morpho + pools gas)
- [ ] W5.7 **dry-run on the server, 1 week** (decide + build, no send): closes W2.5 / W2.6 live events, speed p95 < 1 s (home: 3.9 s), checks the 25 unproven IRMs and the 10 % hot buffer (ASSUMED) on real data
- [ ] W5.8 **technical report + QA analysis** (🟡 part 1 architecture ✅ 2026-10-29: docs/SYSTEM.md · part 2 QA drafted 2026-10-31: docs/QA_W5.md = test ladder, inventory 273 Go / 238 Python / 49 forge tests, coverage per package, safety guard → test map, real-chain proofs, gaps G1–G9, ASSUMED list; §9 filled after W5.7) (Dumidu 2026-10-28, after W5.7): `docs/SYSTEM.md` = how the whole system works for a new engineer (architecture, data flow per block, every package, money + safety rules, how to run / deploy / debug) + `docs/QA_W5.md` = what is tested and how (unit / fork / live / dry-run), coverage map, every known gap and risk, open bugs, ASSUMED numbers still to measure. Published as a shareable page too

**Done when:** dry-run mode on the server for 1 week, alerts fire in tests, kill switch tested.

## Parallel plan (Dumidu 2026-10-29): build the next strategies while M1 runs, go live one at a time
```text
          Nov                Dec                   Jan                 Feb
M1  ─ W5.7 dry-run ─► W6 LIVE (tune) ──────────────────────────────────────────►
M3  ─ R9 proof (research) ─► design ─► build (validity backruns + Rust sidecar) ─► dry-run ─► LIVE tiny
M4  ──────────────────────────────── (maybe, $1–5k) R-study first ─► build later
```
- live money: ONE new strategy at a time, each after the previous one has 2+ clean weeks (RULE 2b, proofs first)
- dry-run is free: a new module can decide + build next to M1 on the same server long before it sends
- order from docs/STRATEGY.md "Final decision": M1 ($8–10k) → **M3 Base arb with validity txs ($5–20k)** →
  M4 ETH rate arb ($1–5k, maybe). M2 ETH Flashbots arb stays parked (bots pay 58–82 % to builders)
- M3 needs first: R9 (what a validity-tx backrun would win on Base, after Cobalt) · the W5.1b(c) validity proof
- [ ] M3.1 **dry-run detector** — 🟡 code ✅ 2026-10-31: `liqbot m3-detect` (separate process, public RPCs, sends
  nothing) replays each block tx by tx on exact local pools (X5 book) → every two-pool gap a swap opens, its best
  size + GROSS, who closed it (next tx / later / still open) → `results/46-m3-backrun/`. ⏳ next: 24 h run incl. NY hours,
  then long-tail pools (R9's top arbs are not blue chips) and 3-pool cycles
- [ ] M3.1d **arb anatomy** — 🟡 ✅ 2026-10-31 (results/47): 2-pool same-pair gaps = 1.3 % of the arb $; triangles 50 %,
  Uniswap V4 in 53 %. ⏳ `ANATOMY_BLOCKS=1800 make research-anatomy` on a weekday → if ≥ $2k/month at 5 %: M3.2 = V4 pools
  + 3-pool cycles in the book; else park M3 (RULE 3)

## Week 6+ — live with tiny money ⬜
- [x] W6.1 (LIVE since 2026-11-11 20:2x UTC, contract 0x186c6f0d…910B, validity e2e 6 PASS on mainnet) tiny caps, one market (🟡 2026-10-29 live wiring ✅: `detect -live` behind 6 gates, `config/base_modules_w6.json`, router normal / validity, receipt watcher → Runner; docs/DEPLOY.md §5); every lost race → compare with winner (block, tx index, fee) — 🟡 shadow part ✅ 2026-10-29 (dry-run): every real Morpho liquidation vs what M1 decided before it → in-time (waiting) / late / dropped / no-plan, `races.csv` + report line; fee vs winner = R6
- [x] W6.2 **oracle anticipation**: price near Chainlink threshold → pre-built, pre-signed tx = the validity tx of W5.1b (no spam, no exchange-price feed needed)
- [x] W6.3 PnL per market after gas, bid, swap cost (NET, daily) — 🟡 code ✅ 2026-10-31: receipt watcher splits each tx (profit to OWNER, gas, tip = gasUsed × (price − base fee), L1 fee) → append-only `data/pnl_<chain>.csv` → `liqbot pnl [--days N]` = NET per UTC day × market + W6.4 clean-day streak (`internal/pnl`, hand-number tests). ⏳ real rows come with W6
- [x] W6.1c **lanes go to the best waiting plans** — 🟡 code ✅ 2026-10-31: before, lanes were first-come and an expired plan was re-parked on the same lane, so with 1–2 W6 lanes the first plan (maybe $2, far from its trigger) could hold the lane for 6 min while a $300 plan next to its trigger waited. Now: `Cond.Priority` = NET × closeness (`LanePriority`: 0.5 % away counts half, 2 % a fifth, ASSUMED until O2), plans refused for lack of a lane are queued (≤ 64, lowest out), `Refill` gives each free lane to the best candidate (expired re-parks compete with the queue) after the same storage checks; a plan leaves the queue at its contract deadline
- [x] W6.1d **lane preemption** — 🟡 code ✅ 2026-11-14 (`internal/validity`, ON when the bid cap is set = live): every lane busy + a new plan whose AGED priority is ≥ 1.5× the weakest parked one (ASSUMED margin) → that tx is replaced at once on the same lane + nonce, tip and max fee ≥ 1.1× the old ones + 1 wei (pool replacement rule; tip rule OBSERVED with cast, max-fee rule ASSUMED = geth/reth), never above the bid cap or the lane's balance; the Runner's limits see the bumped tip; the replaced plan goes back to the queue. A refusal keeps the old tx; NO answer keeps both hashes (journal + watcher) until the nonce decides. ⚠ limit: a parked tx already above cap / 1.1 (20.9 gwei at cap 23) cannot be replaced → fixes low-bid squatters (the two ~$11 plans, 2026-11-14), NOT a $115 plan parked at the cap; at most 4 replacements per lane per park (15.5 → 22.7 gwei). Offline drill: `go test ./internal/validity -run RaceDrill -v`. Real-block `backtest -lanes 2` NOT re-run (flag lives on the W6.6 branch, no tape / discovery in the cloud session)
- [x] W6.1b **per-position revert cooldown** (O5, docs/OSS_SCAN.md) — 🟡 code ✅ 2026-10-31: a reverted position is skipped 10 min (doubles, max 6 h, `cooldown_after_revert_sec`), landed clears it, a lost validity tx does not cool; M1 leaves only that borrower out of a batch; checked before Simulate (no quotes spent)
- [ ] W6.6 **SVR same-block leftovers (H1b part a)** — decided 2026-11-12 (Dumidu): live since 2026-11-11 → watch a few days
  → if clean (no bugs, no surprise losses) **build ~2026-11-16**: +1 predicate on the SVR secondary-round slot (aggregator slot 13,
  bits 80..111; prove it on all 9 SVR feeds first) so a waiting plan also fires right after an SVR update by another tx in the same
  block. OFF by default, 1 week dry run, then on. ≈ $1.4–1.5k/month est. you (results/57-svr-public, ESTIMATED; 59 % one day,
  one rival 40 %). Part (b) fallback: ❌ not built
  🟡 2026-11-12 step 1 ✅ slot proof: 10 / 12 SVR aggregators PASS, 0 FAIL (results/60-svr-slot); design = park on
  `slot13[80..111] == r` (round r's price is in storage before the auction). Next: step 2 build (own session)
  🟡 2026-11-12 step 2 ✅ code, OFF by default: `-m1-svr-leftovers` on detect + backtest (allowlist
  config/base_svr_slot_proven.json = the 10 PASS). New primary round r → positions healthy now, liquidatable at r's
  answer → parked on slot13 bits 80..111 "=" r<<80 + position word + block bound; same bid rule / caps / lane clamp;
  deadline 60 s; sale capped at the oracle value at r. Re-park keeps it only while the round is not written yet.
  Backtest (results/61-svr-leftovers, blocks 56,493,000–300, ESTIMATED upper bound): OFF 3 wins $51.60 · ON (cap 10/round)
  0 SVR wins (all 42 taken by the auction tx: biggest-GROSS-first = what the auction takes) · ON cap 300 (`-m1-svr-max`)
  25 SVR wins $489 but 24 in ONE round; with our 1 lane ≈ $38. Next: step 3 = leftover-aware ranking (skip what the
  auction takes) + dry run with the flag (detect) 1 week, then on
  🟡 2026-11-13 step 3 ✅ code: skip top 30 by GROSS per market (`-m1-svr-skip-top`), one batch per market per round,
  backtest `-lanes N` (results/62). With 1 lane: OFF 0 wins · ON 0 · ON + wait-batch 1 win $75.74. The lane decides:
  a $115 cbETH plan holds it ~230 blocks and loses its fee race. Batching is useless under the $2k size cap.
  Next: lane priority = NET × P(win at our bid), re-run with -lanes 1; flag stays OFF
  🟡 2026-11-13 step 4 ✅ code (results/63): `-m1-winp` = lane priority × P(win at our tip) from winners' fees per GROSS
  bucket (trained out of sample on the wave night, 149 fee races). Test window: 1 lane 0 / 0 / 0 / 1 win (OFF / ON /
  OFF+wb / ON+wb), 2 lanes ON = 1 win $75.74. P changes the holder, not the result: a plan waiting 230 blocks for its
  round still holds the lane. Next: add time-to-fire to the lane priority (a plan far from its round's next update
  yields the lane); collect races.csv gross_usd from the live W6 run
  2026-11-13 lane models on 2 windows (results/64, no new code): baseline / first-passage / fp + winp × SVR on/off ×
  1–2 lanes. No config wins on BOTH windows → keep the baseline. first-passage = baseline (feeds need 5 live updates
  for a volatility: a short replay never gets there). Re-test X4 + winp on the live W6 data after ~1 week
- [ ] W6.7 **per-plan gas + NET-scaled bid** (results/59-race-gas, 2026-11-12): our real gas 320k (small) … 1M (giant
  sale), not a flat 750k; at real gas the $600–3k races are profitable at the winners' bids and affordable with LANE1.
  Build: gas from the sale size · bid = share of NET capped by lane balance ÷ gas limit · gas limit = plan gas × 1.5 →
  backtest on block 56,493,241 → dry run → live
  🟡 2026-11-12 step 1 ✅ config (40 % of NET, cap 23, -gas-used 400000) · step 2 ✅ code (-gas-base 175000: quoter
  gasEstimate per plan, limit x1.5, tests + fork calibration) · next: the lane-affordability cap + backtest on that block
- [ ] W6.4 raise caps only after 2+ clean weeks
- [ ] W6.5 **small-budget start + scale from profit** (Dumidu 2026-10-31: upfront money max ~$30–50; server = GitHub
      Student Pack credit). Start: 1 lane wallet with ~$5 ETH, `validity_only: true` (a lost race costs $0), gas
      $2/day, loss $5/day, size $2k. Scale ONLY from profit, never new money:
      ```text
       profit so far   ──►  what may go up (one step at a time, W6.4: after 14 clean days)
       ≥ $20           ──►  2nd lane wallet (+$5 gas from profit)
       ≥ $50           ──►  max_size_usd 2,000 → 5,000 (code ceiling) · gas/day $2 → $5
       ≥ $200          ──►  normal txs too (validity_only false) · loss/day $5 → $20 · lanes 3–4
       ≥ $500/month    ──►  HyperEVM (chain #2) on the same budget rules
      ```
      the Runner already lets bids grow with the day's profit (worst case = loss today + gas + tip ≤ loss/day)

## HyperEVM — chain #2, right after Week 6 ⬜   (diversify early: one chain is the biggest risk)
- [ ] S1 HyperEVM: same adapters, new config → dry-run 1 week → live tiny $ — 🟡 2026-11-01 code ✅: `config/hyperevm.json`
  (Morpho Blue from morpho-org/sdks, Multicall3 from mds1/multicall3, WHYPE + USDC; `features` validity / flashblocks OFF;
  Aave optional; DEX venues only from config keys). Sprint 1: Morpho $37k/30 d all bots but falling (Jul $67k → Oct $3k),
  Aave forks steady $5–14k/month (OBSERVED, verified prices). ⏳ your side, in order:
  1. `./bin/liqbot doctor -config config/hyperevm.json` (keys from env) → RPC, chain id 999, Multicall3 code, Morpho topics, block time
  2. read the HyperEVM docs (dual blocks, tx ordering, mempool) → fix the 2 "NOT verified" notes in the config
  3. `./bin/liqbot detect -config config/hyperevm.json -duration 1h` (dry run: positions, NEW flags, real liqs vs us)
  4. verify a DEX QuoterV2 (HyperSwap V3 / Project X, Uniswap V3 fork) + Aave forks (HyperLend, HypurrFi) on the explorer → add to the config
  5. after W6 is stable on Base (RULE: one live change at a time): deploy the Liquidator on HyperEVM, M1 dry-run 1 week
- [ ] S1.1 target: no single chain > 80% of NET income (RULE 2a in CLAUDE.md)

## 2nd strategy — Ethereum arbitrage ⬜   (RULE 2b: different business, different risks)
- [ ] A1 fix the ETH arb study with real builder payments (= R7) → is ~$8–16k/month still real?
- [ ] A2 reuse the core: graph search + exact pool math (internal/graph, route, optimize from mev-sim)
- [ ] A3 private bundles to builders, bid model from A1, dry-run → tiny money
- [ ] A4 (blueprint check 2026-10-29) details for A2/A3, not in the plan before:
  · **multi-builder sending**: the same bundle to Flashbots + Titan + beaverbuild in parallel (`bundle` = 3rd sender mode next to normal / validity)
  · **cyclic path search** (WETH → A → B → WETH) + **revm** local simulation in the Rust sidecar (CLAUDE.md §7), unix socket to the Go core
  · **bribe = share of profit via `block.coinbase.transfer`** inside the contract (ETH version of our Base bid rule; bots pay 58–82 % OBSERVED, results/01)
  · already have: 0-fee flash loan (Morpho), atomic profit check + profit to OWNER, owner/bot keys, sizing to depth, event-driven state
  · prefer niche pairs over WETH/USDC-style majors (CLAUDE.md §9 strategy)

## Scale ⬜
- [ ] S2 **collateral exit edge**: hold / unwind off-DEX, with inventory + loss limits (only if R4 says yes)
- [ ] S3 more chains / protocols from Stage 1 (re-run monthly)

## Modules ⛔ gate: core earns a few $k/month for 2–3 months in a row
- [ ] M1 NFT module (EVM: Sudoswap arb, listing→bid arb) — plan in the "NFT MEV Plan" doc
- [ ] M2 Solana memecoin module (cross-pool, multi-hop, backrun, curve vs pool) — needs a Solana chain adapter
- [ ] M3 Rust hot path — only if pprof proves Go is the bottleneck

## Always on (alpha pipeline)
- Weekly: Aave / Morpho / Base / Chainlink (SVR) governance + announcements → anything that changes our markets?
- Monthly: R8 (Stage 1 + 2 on every live / candidate chain) → markets growing or dying? any chain > 60%? + read the Parked table in docs/IDEAS.md (any re-check trigger hit?)
