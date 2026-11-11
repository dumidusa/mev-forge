# 55 — Backtest harness (B1, docs/FABLE_WEEK.md Part 3)

**Question:** on blocks that already happened (the wave night 2026-11-09), **would our bot have won, and at what NET?**
Made by `./bin/liqbot backtest`. It can never send: all RPC goes through a read-only tape, the Runner has no sender.

```text
past blocks ──► REAL detector ──► REAL M1 (DEX quotes at that block) ──► REAL Runner limits ──► DECIDE lines
                                                                                   │
real Liquidate in block B ─────────────────────────────────────────────────────────┤
winner's receipt (fee per gas, gas, batch, SVR) ───────────────────────────────────┴─► RACE line: would we win? NET?

run 1: answers come from an archive RPC and are saved (tape)      ~ minutes to 1 h
run 2+: -offline, everything from the tape, same result every time   seconds
```

## Run it

```bash
make backtest                      # wave night core, W6 limits; first run needs an ARCHIVE RPC (ALCHEMY_KEY or BASE_RPC_URL)
```

```bash
make backtest ARGS=-offline        # again, no network: this is the repeatable number
```

```bash
make backtest ARGS="-offline -compare results/10-detect-live/detect_<stamp>_decisions.csv"   # match with the live dry run
```

Change one knob, read the new answer:

| Knob | Flag | New RPC reads? |
|---|---|---|
| bid floor / cap / waiting share | `-bid-floor-gwei` `-bid-cap-gwei` `-bid-waiting-bps` | no → `-offline` works at once |
| our latency | `-delay-blocks` | no |
| limits file | `-modules-config config/base_modules_w6.json` | yes if the size cap changes (other quote sizes) |
| batching (B4) | `-m1-wait-batch` | yes |
| bid rules, single tx (H3) | `-bid-sweep` | no |
| bid rules, batch tx (B4) | `-bid-sweep-batch` (gas per extra: `-m1-gas-per-extra-liq`) | no, but UPPER bound: the summed sale is not on the tape → exact = `-m1-wait-batch` |
| gas model | `-gas-used` `-m1-gas-per-extra-liq` | sometimes (best size can change) |
| how many waiting plans | `-m1-wait-max` `-m1-wait-near` `-m1-wait-every` | yes |

"yes" = run once **without** `-offline` (only the missing reads are fetched), then with it.
A run with missing reads says so (`⚠ run`, exit 1): never trust that number.

## How one race is judged

```text
our newest would-send plan with  plan block + delay < race block ?
   no  ─► late / dropped / no-plan                      lost
   yes ─► normal plan                                   WIN first  (lands before the winner's block)
          waiting plan, SVR update of THIS market's feed in the winner's tx   svr (lost: price written inside its tx)
          waiting plan, winner came blocks after the update (class SEEN)      WIN first
          waiting plan, same block as the update        fee per gas decides: higher = WIN bid, equal = tie, lower = outbid
```

## Labels

| Number | Label |
|---|---|
| real liquidations, winner's fee per gas, gas, batch size, SVR | OBSERVED (logs + the winner's receipt) |
| our plan, size, bid, NET | EXACT at the plan's block (same code as live; DEX quoters at that block) |
| NET in USD, gas in USD | ESTIMATED (DefiLlama price at the START of the range, fixed for the run) |
| `-delay-blocks 2` (decision → in the sequencer) | ASSUMED (seen→decided p50 395 ms, OBSERVED 2026-10-29) |
| `-step 5` (blocks per poll) | ASSUMED (the 1 s poll at 200 ms blocks; the real phase is unknown) |
| WOULD WIN, NET total | ESTIMATED, **UPPER bound** |

Why upper bound: a winner we out-bid could have bid more · our lanes / nonces are not limited · day limits never fill
(dry-run spends nothing) · the sale price can move between plan and landing (only the slip guard) · no Flashblocks
previews (sealed blocks only: this one makes us look SLOWER than live).

## Files

| File | What |
|---|---|
| `backtest_<UTC>_report.txt` | every RACE line + summary (paste this in chat) — kept in git |
| `backtest_<UTC>_races.csv` | one row per race: verdict, our plan, our tip, winner's tip, NET |
| `detect_<UTC>_{decisions,races,liquidations,winners,waits,hits,alerts}.csv` | the SAME files `detect` writes → every tool in `tools/` reads them (`race_winners.py`, `bid_ev.py`, `lane_eval.py`) |
| `data/backtest/<chain>_<from>_<to>/` | the tape (`tape.jsonl`), the frozen discovery, the prices. Git-ignored. Delete = record again |

## Smoke test (2026-11-10, cloud session) — a check of the HARNESS, not a result

Wave night found on-chain with public `eth_getLogs`: **1,501 Morpho liquidations in blocks 54,911,234..54,934,799**
(OBSERVED, = the number in CLAUDE.md), 1,377 of them in 54,922,000..54,924,000.
Replayed 54,922,500..54,923,200 (701 blocks, 1,270 liquidations) on publicnode, no keys.

| Check | Result | Label |
|---|---|---|
| replay runs on real past blocks | 701 blocks, 427 M1 simulations, 1,270 RACE lines | OBSERVED ✅ |
| offline replay | 2–3 s, 0 missing reads | OBSERVED ✅ |
| repeatable | 2 offline runs + the recording run: same summary, same races.csv, same decisions.csv | OBSERVED ✅ |
| race detector (`go build -race`) | 0 data races | OBSERVED ✅ |
| a changed knob that needs new reads | flagged `⚠ run`, exit 1 | OBSERVED ✅ |
| same lesson as the live night | W6 limits: 190 of 427 plans dropped "no size is profitable after gas" (600k gas × 15.5 gwei) | OBSERVED ✅ |
| **matches the live DECIDE lines** | `-compare` is built + unit-tested, **NOT run**: the live `decisions.csv` is on the server | ❌ open |

⚠ The $ of this smoke run are **not** a result: no HyperSync token here, so the position list was a partial one
(1,871 pairs taken from Morpho logs, with hindsight), and `data/svr_feeds_base.json` was missing (73 races lost as
`svr` on a feed the server already polls). Smoke numbers, default limits vs W6 limits (ESTIMATED, upper bound,
7 minutes of one night, cbXRP ≈ 70 % of the NET):

| Limits | would send | WOULD WIN | NET of those plans | fee races: our bid above the winner's |
|---|---|---|---|---|
| `base_modules.json` (floor 0.02, cap 6 gwei, size $50k) | 411 | 87 of 1,270 (6.9 %) | $4,857 · median $31 / plan | 14 of 168 (8 %) |
| `base_modules_w6.json` (floor 15.5, cap 20, size $2k, validity-only) | 232 | 67 of 1,270 (5.3 %) | $3,166 · median $22 / plan | 37 of 91 (41 %) |

907 of 1,270 races had **no plan** from us (604 UNEXPLAINED by the detector) = the H1 gap, seen again here.

## What to do next (Dumidu, on the server)

1. `make backtest` then `make backtest ARGS=-offline` (full position list + the server's SVR list).
2. `-compare` with the wave night's `decisions.csv` → fills the ❌ row. Expected differences: Flashblocks, busy
   drops, 20 s timeouts, current vs past DefiLlama prices.
3. B4: `-m1-wait-batch` on the same tape → the batch rule.
