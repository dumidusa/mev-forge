# Fable week: deep review + strategy hunt (2026-11-10 .. 11-16)

Fable 5.1 / 5.2 access until Nov 16. W6 goes live Nov 13. So: **review the money path first, freeze it, then hunt.**

```text
Nov 10-12  AUDIT the live path (bugs cost real money)  ──► Nov 12 evening: CODE FREEZE for W6
Nov 13     W6 day 1 (only fixes for real bugs after this)
Nov 13-16  HUNT: new strategies + optimisation from data (research code only, never the live path)
```

## Rules for every session

1. One session = one area below. Paste its prompt. Fable reads the code itself.
2. Every finding = a failing test FIRST, then the fix (CLAUDE.md §10). No test → it is an opinion, not a bug.
3. Findings go to `docs/AUDIT_2026-11.md`: severity (money-loss / missed-profit / cosmetic), file:line, test name.
4. Numbers labeled OBSERVED / EXACT / ESTIMATED / ASSUMED. Strategy ideas get a card in docs/IDEAS.md with a $ estimate
   and the data that would prove it (CLAUDE.md §6 priority rules decide what gets built).
5. Before Nov 13: nothing that changes the live path without its tests + a dry run on the E5.

## Part 1 · AUDIT (Nov 10-12), most money at risk first

| # | Area | What to look for | Files |
|---|---|---|---|
| A1 | **Contract security** (real funds) | reentrancy via callbacks, who can call what, transient-storage misuse, route abuse (fake pool), minProfit math, rounding, approvals, a leaked BOT key's worst case | contracts/src/Liquidator.sol, contracts/test/* |
| A2 | **Exact math** | Morpho liquidation math (seized/repaid/shares rounding), incentive factor, health check vs Morpho's own, uint256 overflow, float pre-filter vs exact | internal/liq, internal/morphosync, internal/liqtx, internal/modules/liquidation |
| A3 | **Safety gates** | runner caps (min net, size, gas, loss, worst case, reverts, cooldown), bid rule clamps, kill switch, what happens on restart (daily counters!) | internal/strategy, internal/bid, config/base_modules_w6*.json |
| A4 | **Sender / validity txs** | nonce handling across lanes, deadline, gas limit vs real gas, signing, predicate correctness vs Base docs, what if the price never moves | internal/sender, internal/validity, internal/signer, cmd/liqbot/live.go, cmd/liqbot/validity.go |
| A5 | **RPC failure modes** | 429/403/timeouts/reorgs/lagging nodes/partial ranges/huge responses → missed blocks or WRONG state (worse than missed) | cmd/liqbot/rangefill.go, internal/chain, internal/eth, internal/dexquote |
| A6 | **Concurrency** | data races (`go test -race ./...`), shared caches, atomic misuse, goroutine leaks over 7 days | cmd/liqbot, internal/oraclesync, internal/morphosync |
| A7 | **Accounting** | pnl ledger = what really happened (receipts), NetDayCents sign, UTC day roll, gas in ETH vs USD | internal/strategy, internal/pnl, cmd/liqbot/pnl.go |
| A8 | **Ops + keys** | keystore/password handling, logs never print secrets, Docker flags, `.env` perms, alert coverage | cmd/liqbot/live.go, Dockerfile, docs/W6_DAY1.md |

Prompt template (A-sessions):
> Audit area **A<n>** of docs/FABLE_WEEK.md in this repo. Read CLAUDE.md, docs/ENGINEERING_GUIDELINES.md and
> docs/DEFI_CONTRACT_GUIDELINES.md first. Find real bugs only: for each, trace a concrete input from a real caller to
> the failure, write a failing test, then the minimal fix, run all tests (go test -race ./... ; contracts:
> tools/forge_cloud.sh). Record each finding in docs/AUDIT_2026-11.md (severity, file:line, test). No refactors,
> no style changes. If you find nothing real, say so.

## Part 2 · HUNT (Nov 13-16), research code only

| # | Lead (data we already have) | Question | Why it may pay |
|---|---|---|---|
| H1 | **UNEXPLAINED 836 Morpho liquidations** (wave night: no plan from us, not SVR, not Aave) | what made them liquidatable that our detector did not see? (interest accrual, a different oracle, a market we do not index, pre-liquidation contracts, …) | 836 races we were blind to = the biggest known gap |
| H2 | **Batching gap**: top winner batches ~27 liqs/tx (107k gas/liq) vs our single ~600k | exact gain of -m1-wait-batch on the wave-night races; best batch rule (EV per lane) | tip per liq ~$4 vs ~$22 (ESTIMATED) |
| H3 | **Bidding** (statistics) | P(win) vs priority from race_winners + races.csv; EV-optimal bid per race size; is 15.5 gwei flat right? | the #1 profit lever (X1/X2 exist: re-fit on the new data) |
| H4 | **Competitor forensics** | the 37 winners: lanes, gas, contracts, which markets each ignores → niches with leader < 80 % | RULE "prefer niches big teams ignore" |
| H5 | **Chain #2 HyperEVM** | concentration of the $239k/60 d (top bot 69 %, p50 $0.15): what would OUR share be? | next rung of the ladder, same adapters |
| H6 | **M3 Base backruns** | 2nd day of the R9 token-family check; is the GULD/GROW family still there? | ~$13k/30 d est. if real (ESTIMATED) |
| H8 | **Flash-loan census, all EVM chains** (NEW, the way to find UNSEEN strategies) | every tx that takes a flash loan (Aave V3 / Balancer / Morpho / Uniswap V3 flash events) on ~10 chains for 7 days → who profits, how much (token flows of the sender + tx.to), what contracts it touches → cluster by pattern → table: strategy x chain, $/30d all bots, leader share, median, p90 | it shows strategies we never thought of, measured, not guessed. Flash loans need no capital, so any cluster with leader < 80 % is a candidate |
| H7 | **Unseen strategies** (open) | from the data in results/: anything that repeats, has no leader > 80 %, needs no capital | the edge pipeline (docs/LONG_TERM.md) |

H8 ✅ 2026-11-12 (results/58-flash-census): no new no-capital strategy ≥ $2k/month on Base (7 d), Ethereum (22 h),
Optimism (3 h), HyperEVM (2 h); Arbitrum not measured (publicnode 403). Steady Base part = arb via undecoded venues →
card H8-C1 inside M3. Full week on every chain: `make research-flash` on the Mac (HyperSync).

H8 notes: free data only (HyperSync for logs + public RPCs for receipts/prices; DefiLlama prices, unpriced = excluded).
Topics from keccak (verify each, CLAUDE.md §10). Profit = net token flow to the tx sender and its contract, priced at
the block (GROSS), minus gas (NET). Clusters by the set of protocols touched (liquidation, DEX arb, redemption, vault
share-price, something new). Start with 1 day x 3 chains (sample first, BEFORE HANDING DUMIDU A RUN rule 4).
NEVER: exploits of protocol bugs, sandwiching or front-running users (CLAUDE.md §9 STRATEGY) - those clusters are
reported as "not ours", never built.

Prompt template (H-sessions):
> Research lead **H<n>** of docs/FABLE_WEEK.md. Use the data already in results/ and the tools in tools/ (public RPCs or
> HyperSync only, no paid data). Answer with numbers (median + p10/p90, labeled OBSERVED/ESTIMATED), say what
> "our share" would be (P(win) vs bid, latency), flag concentration, and end with: build / don't build / measure more,
> per CLAUDE.md §6. Research scripts go to tools/ with a test and a line in tools/research_all.sh.

## Part 3 · BUILD in parallel (any day, never on the live path)

Rule change (Dumidu 2026-11-10): build next to W6 instead of waiting. Safe only because each item is OFF by default,
runs dry first, and lives in its own files. Each build = its own chat + branch; I review before merge.

| # | Build | Done when | Why now |
|---|---|---|---|
| B1 | **Backtest harness**: replay recorded blocks (wave night 2026-11-09, races.csv) through the REAL detector + M1 + runner offline → "would we have won, at what NET?" | one command prints per-race: our plan, our bid, winner's bid, would-win, NET; matches the dry-run DECIDE lines on the same blocks | lets every later change (bid, batch, gas) be measured in minutes instead of waiting for the next crash · 🟡 2026-11-10 built: `liqbot backtest` / `make backtest` (results/55-backtest); per-race lines ✅ on real wave-night blocks; `-compare` with the live DECIDE lines still to run on the server |
| B2 | **HyperEVM chain #2 (dry-run)**: config + adapters (Morpho + HyperLend Aave fork), same core | `liqbot detect` on HyperEVM runs dry for 24 h on free RPCs, DECIDE lines appear | ladder rung 4; 0 % SVR there (OBSERVED) |
| B3 | **H8 census tool** (research) | 1 day x 3 chains table; tests; in research_all.sh | finds strategies from data |
| B4 | **Batch tuning** (-m1-wait-batch) with B1 | bid/batch rule that beats the single-tx plan on the wave-night races | winners pay ~$4/liq vs our ~$22 (ESTIMATED) |
| B5 | **Cross-review**: a fresh chat reviews another chat's branch adversarially before I merge | written verdict per finding | two independent reads catch more than one |

## Missing from Part 1 (add to the audit list)

| # | Area | What |
|---|---|---|
| A9 | **Restart + state** | after a crash/restart: daily counters, nonces, parked validity txs still pending, cooldowns. Must never double-send or forget a loss |
| A10 | **Property / fuzz tests on Go math** | random positions: exact uint256 path == Morpho's own formulas (go test -fuzz), float pre-filter never drops a real liquidation |

## Skipped this week (and why)

| Area | Why not now |
|---|---|
| Solana runtime / tx building | a module only "after the gate" (CLAUDE.md §9 ARCHITECTURE): no profit yet |
| Rust rewrite | the M1 check is 4-5 ms of a 200 ms block and RPC-bound (OBSERVED): speed is not our bottleneck |
| New infra / paid data | budget rule: only from profit |
