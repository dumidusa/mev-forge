# Research: methodology, evidence and catalog

MEV-Forge is research first. This page says how studies are done, how strong each kind of evidence is, what every
study found, how to reproduce it, and which earlier conclusions later data overturned.

Per-study details (method, tables, caveats) live in each `results/<NN-study>/README.md`. The historical index
written during the project is [`results/README.md`](../../results/README.md); read it together with the
[corrections](#corrections) below.

## 1. Evidence ladder

Numbers in this repository belong to one of six classes. A higher class is never inferred from a lower one.

| Class | Meaning | Label(s) used | Example in this repo |
|---|---|---|---|
| 1. Theoretical | math on a snapshot or synthetic state; no market participant involved | `RECONSTRUCTED`, `ASSUMED` | `mevsim evaluate examples/synthetic_two_pool.json`; study 01 headline at 0 % builder share |
| 2. Historically observed | value that other participants actually captured on chain | `OBSERVED`, `EXACT` | study 02: Morpho liquidations on Base, priced at the protocol's oracle at that block |
| 3. Simulated | our own code replayed on past chain state (fork, backtest, drill) | `OBSERVED` (of the replay), `UPPER` | study 55 backtest, study 59 fork replay, study 65 drill |
| 4. Estimated capture | what a new bot *might* take: class 2–3 × an assumed share or win probability | `ESTIMATED` ("est. you") | study 25: "≈ $4.8k / 30 d on Base" |
| 5. Executed | transactions this project sent on mainnet | `OBSERVED` | study 34: validity tx landed right after its trigger; the live run below |
| 6. Realized profit | executed result after gas, from the bot's own ledger | `OBSERVED` | **−$29.67** total (live run below) |

Rules: every dollar figure says GROSS or NET; medians and p10/p90 are reported next to means (heavy tails);
concentration is flagged when one day, market or month is > 50 % of a number; any token whose on-chain oracle
price disagrees with DefiLlama is excluded (mock and broken tokens).

## 2. Live result (classes 5 and 6)

| Item | Value | Source |
|---|---|---|
| Period | 2026-11-11 (go-live) to the December 2026 pause | bot ledger |
| Transactions sent | 61 | ledger `data/pnl_base.csv` on the operator's server (**not in this repo**) |
| Won | 0 | same |
| Not included (lost race, validity tx, costs $0 by design) | 58 | same |
| Reverted (paid gas) | 3: 2026-12-04 −$18.97, 2026-12-05 two for −$10.70 | same |
| Realized NET | **−$29.67** (stop line was −$25) | same |
| Why no wins | most liquidation value on Base goes through Chainlink SVR oracle auctions (study 57: 83 % of GROSS in 30 d); the public remainder is a priority-fee auction where winners bid far above our cap (study 76: in-scope cbETH races won at 515–2,157 gwei vs our cap) and use about 2.6× less gas per liquidation (study 59: 1,009,500 vs 392,417) | studies 57, 59, 76 |

The ledger is not published because it sits next to operational data on the server. Publishing a redacted copy
under `results/` is listed under "needs approval" in the final audit report.

## 3. Standard method

```text
 question ─► data (HyperSync / archive RPC / Blockscout) ─► decode events (topic hashes verified with keccak)
          ─► price at that block (protocol's own oracle, eth_call)  ─► cross-check vs DefiLlama, drop mismatches
          ─► competition (who won, latency in blocks, gas, priority fee, builder payment, failed attempts)
          ─► NET (minus collateral sale on a real DEX at that block, gas, bid)
          ─► "est. you" (ASSUMED share or P(win) vs bid)  ─► verdict by fixed rules (docs/STRATEGY.md)
```

Verdict thresholds (decision rules, not results): estimated NET capture ≥ $2k/month = focus; $500–2k = cheap
add-on; < $500 = no extra work; leader share > 80 % = no extra work.

## 4. Study catalog

Columns: **Evidence** = the strongest class the study's main number reaches. **Report** = a report or data file
is committed next to the README (✅), or only the README summary is in git (README). **Reproduce** = the
command named in the study README; most need `ENVIO_API_TOKEN` and/or an archive RPC.

### Lending liquidations

| # | Question | Scope | Evidence | Result as recorded | Verdict | Report | Reproduce |
|---|---|---|---|---|---|---|---|
| [00](../../results/00-early-surveys/) | first rough liquidation surveys | many chains, assumed 5 % bonus | 1 | replaced by 04 | reference | README | `tools/liq_survey.py` |
| [02](../../results/02-base-morpho-deep/) | 1 year of Morpho liquidations on Base | Base, 2025-10 to 2026-10 | 2 | ~$167k/month pie (all bots), crash waves, winners in 0–2 s | target (later corrected, see C2) | ✅ | `python3 tools/base_morpho_deep.py` |
| [03](../../results/03-preliquidations/) | Morpho pre-liquidations | Base | 2 | $712k lifetime, ~$0 in the last 4 months | ❌ | ✅ | `bin/mevsim preliq --chain base` |
| [04](../../results/04-stage1-lending/) | 6 lending protocols × 24 chains, exact bonus | 24 chains, 90 d | 2 → 4 | est. you ~$28–34k/month; Euler/Fluid ~$0 | superseded (C2) | ✅ | `python3 tools/liq_stage1.py` |
| [07](../../results/07-stage2-net/) | NET after selling collateral on a DEX | Base, top 5 pairs | 2 | 82 % of GROSS kept (cbLTC 32 %, cbDOGE 49 %) | ✅ method holds | ✅ | `python3 tools/liq_net_stage2.py` |
| [08](../../results/08-market-checks/) | speed race, SVR auction or pull oracle per market? | Base | 2 | "all PUSH, 0 SVR" | ❌ **wrong, see C1** | README | `python3 tools/market_oracle_check.py` |
| [25](../../results/25-strategies/) | where can M1 earn (SVR share, bribes) | 4 chains, 90 d | 4 | Base ~$4.8k, HyperEVM ~$2.4k / 30 d est. | superseded by 57 | README | `make research-strategies` |
| [31](../../results/31-teardown/) | how top bots win, where they are absent | Base, HyperEVM, ETH | 2 | Base winners = SVR auction (batch 278–474k gas/liq) | gaps need capital | README | `make research-triggers` |
| [32](../../results/32-exit/) | can gap collateral be sold in the same tx? | Base, HyperEVM | 2 | no in-tx exit (cooldowns, no route) | ❌ (needs capital) | README | `make research-exit` |
| [36](../../results/36-news-days/) | more liquidation $ after FOMC/CPI/NFP? | 99 d, 19.5k liqs | 2 | lift ≤ 1, p > 0.3 | ❌ no effect | README | `make research-news` |
| [45](../../results/45-sessions/) | which UTC hours carry the $ | multi-chain | 2 | NY hours most $; crashes any hour | uptime 24/7 | README | `make research-sessions` |
| [49](../../results/49-new-markets/) | are new Morpho markets less contested? | Base, 54 d | 2 | new markets 0.9 % of GROSS | ❌ | ✅ | `tools/new_market_study.py` |
| [56](../../results/56-h1-unexplained/) | why 667 wave-night liqs had no plan | Base | 2 | 77 % of GROSS = SVR auction; 1 bug fixed | → 57 | README | (study README) |
| [57](../../results/57-svr-public/) | SVR prices that turn public (same block / fallback) | Base, 30 d, 7,527 liqs | 2 → 4 | AUCTION 83 % of $2.57M GROSS; est. you ≈ $1.4k/30 d each part | small add-on / ❌ | ✅ | `tools/svr_public.py` |
| [67](../../results/67-dutch-auctions/) | Maker Clipper, Ajna, Euler v2 auctions | Ethereum, 365 d | 2 → 4 | Maker $6.8k/30 d GROSS all bots | ⚠️ no adapter | ✅ | `tools/dutch_auction_study.py` |
| [68](../../results/68-comet/) | Compound III absorb + buyCollateral | Ethereum 365 d | 2 → 4 | NET all buyers $86.6k/30 d mean, median month $1.7k | crash-only | ✅ | `tools/comet_study.py` |
| [70](../../results/70-liquity/) | Liquity v2 liquidation rewards | Ethereum, 180 d | 2 → 4 | 16 liqs, NET $376/30 d all bots | ❌ | ✅ | `tools/liquity_study.py` |
| [71](../../results/71-eth-liq-bundle/) | ETH liquidations via bundles | Ethereum, 1-day smoke | 2 | 7 liqs, $5 GROSS (calm day, says little) | ⏳ 90-day run pending | ✅ | `make research-ethbundle` |
| [76](../../results/76-m1-miss-audit/) | why 0 wins in 5 live days | Base, live | 5 | 3 lane bugs fixed; Nov 21 crash 95 % SVR markets; in-scope races won at 515–2,157 gwei | coverage fixed, bid gap remains | README | `liqbot validity-race` |

### Oracle auctions, bidding and lanes

| # | Question | Scope | Evidence | Result as recorded | Verdict | Report | Reproduce |
|---|---|---|---|---|---|---|---|
| [11](../../results/11-same-block/) | why big liqs land in the price update's block | Base | 2 | validity txs park in the sequencer, become a fee auction | design | README | `python3 tools/sameblock_study.py` |
| [35](../../results/35-bids/) | winners' priority fee after Cobalt | Base, 400 liqs | 2 | prio p50 0.24 gwei; bid rule out-bids 84 % (UPPER) | superseded (C3, study 57) | README | `make research-bids` |
| [38](../../results/38-bid-ev/) | EV-optimal bid per gas | Base races | 4 | first-price auction model | tool | README | `make research-races` |
| [39](../../results/39-bootstrap-ci/) | confidence intervals for $/month | offline | 2 | block bootstrap, 80/95 % intervals | tool | README | `make research-ci` |
| [40](../../results/40-bid-experiment/) | randomized bid levels | live/dry | — | design only, no run recorded | ⏳ | README | `make research-bidx` |
| [41](../../results/41-lane-eval/) | lane priority: closeness vs first-passage | Base | 3 | model comparison | tool | README | `liqbot detect` |
| [51](../../results/51-oev-bids/) | OEV bids (API3, Atlas, SVR) vs GROSS | multi-chain | — | tool built, run pending | ⏳ | README | `tools/oev_bids.py` |
| [60](../../results/60-svr-slot/) | where SVR stores latestSecondaryRoundId | Base, ~33 h | 2 | slot 13 bits 80..111: 10 PASS, 0 FAIL, 2 unproven | ✅ | ✅ | `tools/svr_slot_check.py` |
| [61](../../results/61-svr-leftovers/)–[64](../../results/64-lane-models/) | SVR leftovers, lanes, P(win), lane models | Base backtests | 3 | UPPER bounds; no lane model wins on both windows | keep baseline | ✅ | `liqbot backtest` |

### Execution engineering

| # | Question | Scope | Evidence | Result as recorded | Verdict | Report | Reproduce |
|---|---|---|---|---|---|---|---|
| [10](../../results/10-detect-live/) | does the bot see each liquidation first? | Base, live dry runs | 2–3 | per-run reports | tool | README | `./bin/liqbot detect` |
| [33](../../results/33-latency/) | which server region is closest to Base RPC + sequencer | servers | 2 | per-server files | tool | README | `liqbot latency --label <region>` |
| [34](../../results/34-validity-e2e/) | do validity txs park, promote, expire on Base? | Base mainnet | 5 | 6/6 PASS at 1 gwei; promoted tx unpicked at 0.001 gwei | ✅ | README | `liqbot validity-e2e` |
| [42](../../results/42-fuzz/) | fuzzing of share math, health, trigger edge | offline | 3 | 1.29 M + 1.96 M inputs, 0 mismatches | ✅ | README | `make fuzz` |
| [43](../../results/43-local-dex/) | exact local DEX quotes without RPC | Base pools | 3 | 148/148 routes identical to QuoterV2 (run 2) | ✅ in bot | README | `liqbot clmm-check` |
| [44](../../results/44-split-sale/) | split a sale across pools | Base | 3 | gain vs best single pool: median 3 bps, p90 55 bps | small | README | `./bin/liqbot clmm-check` |
| [55](../../results/55-backtest/) | replay past blocks through the real detector | Base wave night | 3 | 701 blocks offline in 3 s, repeatable | ✅ tool | README | `./bin/liqbot backtest` |
| [59](../../results/59-race-gas/) | our gas in a real race (fork replay) | Base block 56,493,241 | 3 | our gas 1,009,500 vs winner 392,417 | ⚠️ gas gap | ✅ | `contracts/test/ValidityReplay.t.sol` |
| [65](../../results/65-drill/) | full live code path on an anvil fork with faults | Base fork | 3 | PASS all 8 stages, clean and faulty RPC | ✅ | ✅ | `liqbot drill` |

### Arbitrage, backruns, order flow, intents

| # | Question | Scope | Evidence | Result as recorded | Verdict | Report | Reproduce |
|---|---|---|---|---|---|---|---|
| [01](../../results/01-eth-v2-arbitrage/) | flash-loan arb on Uniswap V2 / Sushi | Ethereum, 7 d | 1 → 4 | headline $476k/day at 0 % builder share; real bots pay 58–82 %; est. ~$8–16k/month at 5 % | ⚠️ hard | ✅ | `mevsim ingest` + `mevsim scan` |
| [05](../../results/05-backrun/) | buy collateral liquidators dump | Base | 2 | $239k/year, $200k from 2 crash months | ❌ | ✅ | `python3 tools/backrun_study.py` |
| [06](../../results/06-l2-arbitrage/) | realized DEX arb on Base, ARB, OP | 1 day each | 2 → 4 | pie $123k / $19k / $26k; median arb $0.00 | ❌ | ✅ | `python3 tools/l2_arb_scan.py` |
| [12](../../results/12-arb-validity/) | could a validity-tx bot win Base backruns? | Base, 1 day | 2 → 4 | 98 % single-swap backruns; ⚠️ 2/3 of $ from one token family | ⚠️ re-check | README | `make research-arb` |
| [46](../../results/46-m3-backrun/) | best two-pool arb after each Base swap | Base, exact replay | 3 | ≈ $66/day GROSS all bots | ❌ 2-pool | README | `liqbot m3-detect` |
| [47](../../results/47-arb-anatomy/) | where Base's arb $ is (shape, DEX, trigger) | Base, 4 × 30 min | 2 | calm ≈ $10.7k/day GROSS all bots | needs V4 + more venues | ✅ | `tools/arb_anatomy.py` |
| [58](../../results/58-flash-census/) | every flash-loan tx: who profits doing what | Base 7 d, ETH 22 h, OP, HyperEVM | 2 → 4 | no new no-capital strategy ≥ $2k | ❌ | ✅ | `tools/flash_census.py` |
| [72](../../results/72-hyperevm-arb/) | HyperEVM DEX arb | 1 day, 19 venues | 2 → 4 | NET $28/day all bots | ❌ | ✅ | `tools/hyperevm_arb_study.py` |
| [73](../../results/73-hyperevm-arb-dry/) | HyperEVM arb dry run (exact) | 27 min | 3 | 0 DRIFT; no gap ≥ $0.01 NET | ❌ | README | `liqbot hyper-arb` |
| [75](../../results/75-mevshare-dry/) | MEV-Share backrun dry run | Ethereum, 24 h | 3 → 4 | WOULD SEND 238, NET $300/day upper; landed $51/day lower | built, then stopped | README | `liqbot mevshare-dry` |
| [29](../../results/29-uniswapx/) | room for a new UniswapX filler? | Arbitrum, 1 day | 2 | one filler 80.8 % | ❌ | README | `tools/intent_scan.py` |
| [69](../../results/69-uniswapx/) | no-inventory UniswapX callback filler | Ethereum, 90 d | 2 → 4 | open-phase pie ≈ $34k/30 d all fillers | ⚠️ | ✅ | `tools/uniswapx_study.py` |

### Other

| # | Question | Evidence | Result as recorded | Verdict | Report | Reproduce |
|---|---|---|---|---|---|---|
| [37](../../results/37-cex-lead/) | seconds Binance leads Chainlink on Base | 2 | see README | — | README | `make research-cex` |
| [46v](../../results/46-vault-gaps/) | ERC-4626 vault ↔ DEX gaps on Base | 2 | all pools ≈ $80 liquidity, 0 trades in 3 days | ❌ | ✅ | `tools/vault_gap_scan.py` |
| [48](../../results/48-doors/) | contracts that pay their caller | 2 | no open door ≥ $500/month | ❌ | ✅ | `tools/door_scan.py` |
| [50](../../results/50-pull-oracles/) | where liquidators push the price themselves | 2 | HyperLend 92 % RedStone push; needs an API key | 🟡 | README | `tools/redstone_check.py` |
| [52](../../results/52-redemptions/) | Liquity v2 redemption arb | — | tool built, run pending | ⏳ | README | `tools/redemption_scan.py` |
| [66](../../results/66-capyfi-bounty/) | bug-bounty review of a Compound v2 fork | 2 | no in-scope Critical/High found | closed | README | (manual review) |

Note: two folders share the number 46 (`46-m3-backrun`, `46-vault-gaps`); the second is listed as 46v.

## 5. Corrections

Later data overturned some earlier conclusions. The original study files are **not edited**; this list is the
correction record.

| # | Earlier claim | Correction | Found by |
|---|---|---|---|
| C1 | Study 08: all top Base Morpho markets use push oracles, 0 SVR, so liquidations are a speed race | The biggest cbXRP winners' txs start with `SecondaryRoundIdUpdated`: the Chainlink SVR auction winner writes the price inside its own liquidation tx. Study 08 only looked at `AnswerUpdated` | 2026-10-21, R2b (`tools/svr_check.py`; its output folder `results/23-svr` was never committed) |
| C2 | Studies 04/07: Base ≈ $17k NET/month for a new bot | SVR share of GROSS rose from 1.7 % (Aug) to 88 % (Oct) 2026; the non-auction remainder on Base was ≈ $7.9k / 30 d NET **for all bots** | R2b (2026-10), later study 57 (83 % over 30 d) |
| C3 | Wave-night winner `0x583dcf…` was a bot winning 48 % of races at a flat 15 gwei; our 15.5 gwei floor beats the winner in 92 % | `0x583dcf…` is the Atlas (FastLane) SVR auction contract; those 48 % were auction wins, not fee races | 2026-11-19 (tx inspection) |
| C4 | Live bid floor/cap 15.5/23 gwei (copied from the Atlas pattern) | Lowered to 6.5/8 gwei in `config/base_modules_w6*.json` | 2026-12 review |
| C5 | A lost race costs ~200k gas (`revert_gas`, ASSUMED) | Real revert on 2026-12-04 used 547,236 gas; config set to 550k | live ledger |
| C6 | `results/README.md` "Where we are: ~$39–57k / month" | That figure is class 4 (estimated capture) from before C1–C2; realized result is −$29.67 | this audit |

## 6. Reproducibility status and gaps

| Issue | Effect | What would fix it |
|---|---|---|
| 33 of 57 study folders have only a README in git; the report/CSV lived on the author's machine or server | the summary numbers cannot be re-checked from the repo | re-run and commit the `.txt` report (CSVs stay git-ignored for size); see CONTRIBUTING "research reproductions" |
| Studies cited in the project log with no folder at all: 09, 13–24, 26–28, 30, 53, 54 | their numbers exist only in `CLAUDE.md` / docs | re-run or mark as unverified |
| Many scanners default to "the last N days" | re-runs on another date measure another window | pass explicit block ranges and record them in the report |
| Providers differ (archive depth, `eth_getLogs` limits, 403 on old blocks) | a run can silently cover fewer blocks | reports print covered block ranges and error counts; check them |
| Prices: on-chain oracle at block, cross-checked against DefiLlama | DefiLlama history can change | the oracle value is the primary source; DefiLlama only filters |

Data sources: Envio HyperSync (logs, txs), archive JSON-RPC (`eth_call` at block), Blockscout APIs, public RPCs,
Google BigQuery (optional, Ethereum traces), DefiLlama (price cross-check), Flashbots MEV-Share stream.
