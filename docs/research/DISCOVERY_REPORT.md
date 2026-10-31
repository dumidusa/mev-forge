# Discovery Report — where a real technical advantage could come from

Branch `optimization` · baseline commit `534f7f5` (main, 2026-10-31) · nothing in here changes code.
Labels: **OBSERVED** (measured on chain / in a run) · **EXACT** · **ESTIMATED** · **ASSUMED** · and for ideas:
**ESTABLISHED** (proven result / standard practice) · **HYPOTHESIS** (reasonable, untested here) · **SPECULATIVE**.

> One correction to the mission text first: the system that is closest to money is **not an Ethereum L1 bot**. It is
> a **Base (Ethereum L2) liquidation bot** with Base-only mechanics (Flashblocks, validity txs). Ethereum L1 appears
> as strategy M4 (rate arb) and as a parked M2. Many L1 ideas (builders, bundles, PBS) do not transfer to Base.

---

## 0. Summary in 10 lines

1. The live hot path is **network-bound, not CPU-bound**: "seen → state applied" is 364 ms of the 395 ms
   "seen → decided" (p50, OBSERVED), and applying is mostly RPC (logs avg 121 ms, oracle poll avg 292 ms per block,
   partly overlapping); our maths takes 2–4 ms.
2. But for **waiting (validity) plans latency barely matters**: the tx is already parked. There the race is decided
   by **priority fee per gas** (W6.1: 177 PUBLIC wins in the same block as the update, OBSERVED).
3. So the biggest levers are **economic and statistical**, not "faster Go":
   an **EV-optimal bid** (auction theory), a **probability model for which plans get the few lanes**
   (first-passage of a random walk), and **more coverage** (24,948 waiting candidates were dropped by a per-block
   cap that exists only because each plan costs RPC quotes).
4. One engineering change unlocks several of these at once: a **local mirror of DEX pool state with exact swap
   maths** (no quoter RPC). It removes the cap, makes sizing exact and fast, and is the foundation M3 needs anyway.
5. Two Base-specific opportunities look under-used: **interest-driven liquidations have a deterministic time**
   (park a tx on a block-number predicate), and **one validity tx can carry several positions of the same feed**
   (more positions per lane, less gas per liquidation).
6. Every monthly $ number so far is "one day or one month × N" with heavy tails (top 2 days = 48 % of 99 days,
   OBSERVED). Decisions need **confidence intervals** (bootstrap), not point estimates.
7. Our "share" (2–10 %) is ASSUMED everywhere. W6 can **measure the win curve directly** with a randomized,
   cheap bidding experiment (losing a validity race costs $0).
8. Ranked backlog: §11. First three experiments are small, offline, and use data you already have.

---

## 1. Baseline (measured here or in your runs)

| What | Value | Label | Where |
|---|---|---|---|
| Go tests | 41 packages pass, 5 without tests, `go vet` clean, 20 s wall | OBSERVED (this session) | `go test ./...` |
| Python research tests | 24 files pass | OBSERVED | `tools/test_*.py` |
| Solidity tests | 49 (incl. 2 fuzz + fork replays) | not run here (no solc) | `forge test` on the Mac |
| Go coverage, money path | strategy 92 %, sender 92 %, validity 90 %, M1 91 %, bid 100 %, cmd/liqbot 22 % | OBSERVED | docs/QA_W5.md |
| Morpho health scan, 60k positions (300 mkts × 200) | 239 µs/op, 2,400 allocs (exact IRM: 290 µs) | OBSERVED, synthetic | `BenchmarkScan` |
| Morpho exact interest accrual | 4.3 µs/op, 72 allocs | OBSERVED | `BenchmarkAccruedExact` |
| V2 getAmountOut (big.Int) | 596 ns/op, 5 allocs | OBSERVED | `BenchmarkGetAmountOut` |
| liquidation calldata | 146 ns/op, 0 allocs | OBSERVED | `BenchmarkAppendLiquidateMorpho` |
| live: seen → state applied | p50 364 ms · p95 857 ms · max 9.7 s | OBSERVED (Mac, 8 h, 2026-10-29) | detect report |
| live: morpho check / aave check | p50 4 ms / p95 95 ms | OBSERVED | detect report |
| live: logs fetch / oracle poll | avg 121 ms / 292 ms per block | OBSERVED | detect report |
| waiting candidates dropped by the per-block cap (10) | 24,948 in 8 h | OBSERVED | detect report `skipped` |
| Flashblocks lead | p50 399 ms, max 843 ms | OBSERVED | detect report |
| contract gas, single liquidation | 575–709k (fork, cold) vs winners 278–474k per liq (batched) | OBSERVED | results/31 |

Not verifiable in this cloud session: anything needing your keys, Foundry, Binance, HyperEVM RPCs, or the server.

## 2. Architecture and data flow (today)

```text
 Base sequencer ──Flashblocks (200 ms)──► pendingLogs WS ──► EARLY flags only (not state)
        │
        └─sealed block──► newHeads ──► eth_getLogs (1 call/block, ~121 ms) ──► apply: Morpho / Aave / oracle state
                                        oracle price() multicall (~292 ms) ─┘        │
                                                                                     ▼
      sorted index by liquidation price ──► two-stage check (float → exact uint256, 2–4 ms) ──► hits
                                                                                     │
      waiting plans: positions within 2 % → exact trigger X (local) → top 10/block ──┤
                                                                                     ▼
      Runner (limits, kill switch, cooldown) ──► M1 Simulate: DEX QUOTER RPC at 5 sizes ──► Build calldata
                                                                                     │
                     normal tx ──► Alchemy + sequencer          waiting tx ──► validity lanes (priority refill)
                                                                                     │
                                         receipt watcher ──► Runner.Record ──► PnL ledger
```

Details: docs/SYSTEM.md. Research side: Python scanners over HyperSync / Alchemy (results/NN), and an older Go
arbitrage simulator (`cmd/mevsim`: V2 cycle enumeration with 2-core pruning + ternary-search sizing).

## 3. The three strategies and their assumptions

| | M1 Base liquidations | M3 Base arb with validity txs | M4 Ethereum rate arb |
|---|---|---|---|
| status | built, dry-run proven, W6 next | researched (R9 ✅), not built | researched lightly |
| money source | Morpho/Aave liquidation bonus, sold on DEX in the same tx (flash, no capital) | backrun of one trigger swap | vault/PSM/LST price gaps |
| pie (all bots) | PUBLIC ≈ $53k GROSS / 29 d (R6) · 87 % of $ is SVR auction (not ours) | calm day $258k/30 d NET, crash day $1.08M | not measured well |
| key assumptions | our win share 2–10 % (**ASSUMED**), bid 3 % of NET wins 84 % (**upper bound**), lane weights (**ASSUMED**) | share 2–10 % (**ASSUMED**), winners pay 56 % tip (OBSERVED) → fee war | thin margin; leader gas ≈ profit |
| biggest unknown | P(win) vs bid in the validity fee auction | same + whether low gas per arb gives an edge | builder payments |

## 4. Strengths, weaknesses, bottlenecks

| Strengths (keep) | Weaknesses / bottlenecks (evidence) |
|---|---|
| exact protocol maths, proven 0 drift (EXACT) | RPC round trips dominate latency (§1) |
| event-driven + sorted index (no full scans) | coverage cap of 10 waiting plans/block → 24,948 dropped (OBSERVED) |
| validity-tx path + lanes + priority (unique on Base) | bid rule is a fixed % with no model of rivals |
| safety: gates, kill switch, cooldown, tests | lane priority weights ASSUMED |
| honest research labels, many studies | estimates without confidence intervals; heavy tails |
| | contract gas per liq higher than batching winners |
| | no live P(win) data yet (G1, G4 in QA_W5.md) |

## 5. Missing concepts / knowledge areas (where the advantage may hide)

| Area | Why it matters here | Used today? |
|---|---|---|
| **auction theory** (first-price, bid shading, all-pay) | validity races = sealed first-price auction per gas; spam races = all-pay | no (fixed %) |
| **stochastic processes** (first passage, barrier hitting) | P(a waiting plan fires in the next 20 s) | no |
| **convex optimization on CFMMs** | optimal sale split, arb sizing, routing | partly (ternary search, single route) |
| **incremental / event-driven computation** | M3 must react to one pool change in µs | partly (M1 index) |
| **tail latency engineering** (hedging) | p95 857 ms, max 9.7 s | no |
| **speculative execution with rollback** | Flashblocks arrive ~0.4 s before sealed logs | no (flags only) |
| **statistical inference** (bootstrap, walk-forward, causal experiments) | every $/month number | no CIs |
| **AMM economics (LVR)** | predicts where arb flow appears | no |

---

## 6. Research directions (24) — each explained

Format: **What** · Field · Problem · Today · Difference · Maths · Cost · Benefit / trade-off · Evidence · Test.

### A. Algorithms and data structures

**D1. Local DEX state mirror + exact swap maths** (no quoter RPC)
- What: keep each relevant pool's state (V3/Slipstream ticks + liquidity, Aerodrome reserves, V4) in memory,
  updated from Swap/Mint/Burn logs, and compute swap outputs locally like the pool does.
- Field: incremental computation, numerical methods (exact integer pool maths).
- Problem: each plan needs DEX quotes over RPC → slow, rate-limited, and the reason for the 10-plans/block cap.
- Today: `dexquote` calls on-chain quoter contracts at 5 sizes per plan.
- Difference: quotes in µs, unlimited sizes, no 429s; enables D10, D9 and all of M3.
- Maths: V3 swap = walk ticks; inside a tick range output is closed form in √P and L (Uniswap v3 whitepaper).
- Cost: O(ticks crossed) per quote; memory O(pools × initialized ticks).
- Trade-off: big build; must match the pool **exactly** (fees, tick spacing, hooks on V4, Slipstream gauges).
- Evidence: ESTABLISHED technique (open-source `amms-rs` does pool sync; every top searcher simulates locally).
- Test: differential test vs the quoter at the same block for 10k random (pool, amount) → must be exact; then
  latency + "plans per block" before/after on a recorded run.

**D2. Incremental cycle index for M3** ("only cycles through the pool that just moved")
- What: precompute all 2–3-hop cycles per pool once; when pool P changes, evaluate only cycles containing P.
- Field: graph algorithms, incremental computation, indexing.
- Problem: R9 shows 98 % of big Base arbs are backruns of ONE swap → work per event should be "cycles through P".
- Today: `internal/graph` enumerates all anchored cycles (V2 only) for the simulator.
- Difference: per-event work = O(cycles through P) instead of a global search; plus pruning by liquidity.
- Maths: −log(price) edge weights → profitable cycle = negative cycle (Bellman–Ford view) before sizing.
- Trade-off: index size can explode with many pools → prune with the 2-core (exists) + liquidity floor.
- Evidence: ESTABLISHED (negative-cycle formulation of arbitrage; standard searcher practice).
- Test: on R9 arbs.csv, coverage = share of observed profitable arbs whose cycle is in the index; time per event.

**D3. Threshold inversion for M3 validity predicates**
- What: for a cycle, solve "at which pool price does this arb become profitable after gas + tip?" and park a
  pre-signed tx with that storage predicate — the arb twin of M1's exact trigger `FindTrigger`.
- Field: numerical root finding (bisection on a monotone function).
- Problem: validity txs need ONE storage threshold; arbs need sizing at fire time.
- Today: not built (R9 notes "the contract must size on-chain").
- Maths: profit(√P) is monotone in the trigger pool's price for a fixed cycle → bisection, O(log range) evals.
- Evidence: HYPOTHESIS (works for M1 already; untested for arbs).
- Test: on R9's BACKRUN-NEXT arbs, would a predicate at the computed threshold have fired before the winner?

**D4. Optimistic state from Flashblocks (speculative apply, roll back on mismatch)**
- What: apply Flashblock logs to a speculative copy of state immediately; confirm or roll back at the sealed block.
- Field: systems (speculative execution, optimistic concurrency).
- Problem: state is applied only from sealed logs (364 ms p50 after "seen"); Flashblocks arrive ~0.4 s earlier.
- Today: Flashblocks only flag EARLY positions (226 flagged, 26 confirmed, OBSERVED).
- Benefit: normal (non-waiting) plans decided ~0.4 s earlier. Trade-off: rollback logic, rare Flashblock reorgs.
- Evidence: HYPOTHESIS (lead measured; benefit on wins unmeasured).
- Test: replay a recorded Flashblock stream; measure decision time + mismatch rate vs sealed state.

**D5. Compute more oracle kinds locally** (fewer `price()` polls)
- What: implement the formulas of common non-Chainlink Morpho oracles (vault conversion rates, ratio feeds,
  pull-oracle adapters) so prices follow their inputs' events instead of a per-block multicall.
- Field: state representation / dependency indexing.
- Problem: oracle polling is the largest single latency item (292 ms avg per block, OBSERVED).
- Today: Chainlink event feeds are local and EXACT; others are polled (hot ones each block, cold every 15).
- Evidence: HYPOTHESIS (depends on how many polled oracles matter for money).
- Test: count $ of liquidations on polled-oracle markets (Stage 1 + oracle kinds) → only build if it matters.

**D6. Priority RPC scheduler** (hot path before bulk; token bucket per provider)
- What: one client-side queue: decision-critical calls first, background calls (drift checks, refreshes) yield.
- Field: queueing theory / scheduling.
- Problem: 125 hot-path 429s in 8 h (OBSERVED); background work competes with money calls.
- Evidence: ESTABLISHED (priority scheduling); benefit here HYPOTHESIS.
- Test: count hot-path 429s and p95 apply time before/after on the server (same 24 h window type).

### B. Mathematics and decision-making

**D7. EV-optimal bid** (first-price auction theory)
- What: choose the tip that maximises expected profit = P(win | tip) × (NET − tip cost), using the observed
  distribution of winners' fees, instead of a fixed 3 % of NET.
- Field: auction theory (first-price sealed-bid; bid shading), expected value.
- Problem: a validity race is won by the highest fee per gas; losers pay $0 → it is a first-price auction.
- Today: `bid.Rule` = 3 % of NET / gas, floor 0.02, cap 6 gwei (from the R6 sweep, upper bound).
- Maths: maximise f(b) = F(b) · (v − b·g), F = empirical CDF of the winning fee per gas, v = NET, g = gas.
  One variable, F step function → evaluate at each observed winner fee: O(n log n).
- Trade-off: F is estimated from few races; rivals adapt (game) → re-estimate weekly; keep the cap.
- Evidence: ESTABLISHED theory (Vickrey 1961; standard first-price analysis); data fit = HYPOTHESIS.
- Test: offline on the 8 h run with the new bid audit (winners' fees): EV of fixed 3 % vs EV-optimal, with
  leave-one-day-out validation once more runs exist.

**D8. First-passage probability for lane priority**
- What: P(the price reaches a plan's trigger within the tx's 20 s window) from the feed's volatility, using the
  Brownian "barrier hit" formula; priority = NET × that probability.
- Field: stochastic processes (reflection principle).
- Problem: lanes are scarce (1–2 in W6); today's weights (0.5 % = ½) are ASSUMED.
- Maths: driftless log-price with volatility σ, gap d: P(hit within T) = 2·Φ(−d / (σ√T)). Plus Chainlink's
  deviation rule: the feed only moves in steps ≥ its threshold → the effective gap is in steps, not %.
- Trade-off: needs σ per feed (from oracle update history or CEX, O2); fat tails make it optimistic → calibrate.
- Evidence: ESTABLISHED formula; fit to oracle feeds HYPOTHESIS.
- Test: on recorded waiting plans, rank by P vs current LanePriority → which ranking puts more of the positions
  that really got liquidated (races.csv) into the top 1–2? (precision@k).

**D9. Optimal split of the collateral sale across venues** (convex routing)
- What: sell a big seizure across 2–3 pools in the proportions that maximise total output.
- Field: convex optimization on CFMMs.
- Problem: "size to depth" is lever #1 in CLAUDE.md; today one best route is used.
- Maths: maximise Σ outᵢ(xᵢ) s.t. Σ xᵢ = X; each outᵢ concave → equalise marginal prices (water-filling).
- Evidence: ESTABLISHED (Angeris, Evans, Chitra, Boyd, "Optimal Routing for CFMMs", ACM EC 2022, arXiv:2204.05238;
  Diamandis, Resnick, Chitra, Angeris, FC 2023, arXiv:2302.04938, open-source CFMMRouter.jl).
- Trade-off: more gas per extra pool; needs D1 for cheap evaluation; contract route format change.
- Test: for historical liquidations (Stage 2 data), compare best single route vs optimal 2-pool split NET after
  extra gas. Build only if the median gain on liquidations > $X (decide X first).

**D10. Exact optimal size instead of 5 fixed sizes**
- What: NET(size) is concave-ish → golden-section search (or closed form with D1) finds the best size, not the best
  of {100, 75, 50, 25, 10 %}.
- Field: 1-D optimization.
- Today: 5 quoter evaluations, best of 5. Cost of discretization unknown.
- Evidence: ESTABLISHED (the repo's `optimize.Maximize` already does this for arbs).
- Test: on recorded plans, NET(best of 5) vs NET(optimum) with more quote points.

**D11. Confidence intervals for every $/month estimate**
- What: block-bootstrap over days (resample whole days) to report "$X/month, 80 % interval [a, b]".
- Field: statistics (bootstrap for time series).
- Problem: one crash day can be 2–9× a calm day (R9), top 2 days = 48 % of 99 days (news-days study).
- Evidence: ESTABLISHED method.
- Test: apply to Stage 1 (99 days) and R9 (as more days are scanned); decisions use the lower bound.

**D12. Randomized bidding experiment in W6** (measure the win curve directly)
- What: for each waiting plan, draw the bid share at random from a few safe levels (e.g. 1 / 3 / 6 / 10 %) and log
  win/lose → P(win | bid) without guessing.
- Field: causal inference / experiment design (randomized controlled trial; later a bandit).
- Problem: our share is ASSUMED everywhere; observational data mixes bid with plan quality.
- Trade-off: some wins paid with a higher tip than needed — cheap, because losing costs $0.
- Evidence: ESTABLISHED method; HYPOTHESIS that W6 gives enough races (W6.1: ~226 in-time PUBLIC races in 8 h of
  a crash wave, far fewer on calm days).
- Test: after N races, fit F; compare with D7's estimate.

**D13. LVR to predict where arbitrage appears** (M3 targeting)
- What: theory says the arbitrage a pool leaks per unit time grows with σ² × its liquidity; use it to rank pools
  before scanning.
- Field: AMM economics.
- Evidence: ESTABLISHED theory (Milionis, Moallemi, Roughgarden, Zhang, "Automated Market Making and
  Loss-Versus-Rebalancing", arXiv:2208.06046). Applicability to Base long-tail pools: HYPOTHESIS.
- Test: correlate R9 observed arb $ per pool with σ² × liquidity (two days available) → if strong, prune D2's index.

**D14. Cascade / regime detection** (self-exciting events)
- What: liquidations come in clusters; a model where each event raises the short-term rate of more events
  (Hawkes process) can flag "cascade starting" for readiness (lanes, caps, ops).
- Field: point processes (finance / seismology).
- Evidence: SPECULATIVE for money here; the uptime lesson (top days unscheduled) is OBSERVED.
- Test: fit on Stage 1 timestamps; does it predict the next hour's $ better than "last hour's $"?

### C. Ethereum / Base mechanics

**D15. Interest-driven liquidations have a known time** (time-based validity predicate)
- What: when no price moves, a position still crosses the threshold as interest accrues — at a computable second.
  Park a tx with predicate `block_number ≥ B` (+ position word unchanged) for that moment.
- Field: protocol mechanics (deterministic accrual).
- Today: waiting plans only wait on a Chainlink round; R21 found 53 % of HyperEVM and 5 % of Ethereum liquidations
  interest-driven (OBSERVED). Base share not split out yet.
- Evidence: HYPOTHESIS (mechanism certain; $ on Base unknown).
- Test: run the existing `trigger_scan.py` split on Base PUBLIC liquidations → $ interest-driven per month.

**D16. One validity tx for several positions on the same feed** (lane multiplier)
- What: positions of one market whose triggers are on the same feed round can share ONE parked batch tx:
  predicate "answer ≤ max X", the contract already skips borrowers that are not liquidatable (try/catch).
- Field: protocol mechanics + bin packing.
- Problem: one lane = one waiting tx (sequencer rule); W6 has 1–2 lanes; batching also cuts gas per liquidation
  (the main gap to winners, results/31).
- Trade-off: a fire where none is liquidatable reverts (gas paid) → group only positions with X close together;
  position-word predicates (≤ 64 total) limit the batch.
- Evidence: HYPOTHESIS (batch path and predicates exist separately).
- Test: fork replay: batch validity tx vs singles for the same rounds → gas per liq and positions per lane.

**D17. Gas trims for tip-per-gas**: EIP-2930 access lists, calldata packing, owner dust
- What: pre-declare touched storage (access list), shorter calldata, owner keeps 1 unit per token (done in docs).
- Maths: per EIP-2929/2930 a cold slot costs 2,100, a listed slot 1,900 + 100 warm → ~100 gas saved per slot;
  owner dust ~17k per payout.
- Evidence: ESTABLISHED, small (low thousands of gas out of ~600k).
- Test: forge gas snapshot with/without (Mac).

**D18. Verify how Base orders promoted validity txs**
- What: confirm from docs / the e2e test the exact tie-breaking among parked txs promoted together.
- Why: D7 assumes "highest fee per gas first"; if ties or arrival order matter, the optimal bid changes.
- Evidence: our docs/BASE_ORDERING.md §5 says fee per gas; re-verify (CLAUDE.md lesson: never assume ordering).
- Test: part of the W5.1b(c) e2e (option C) — two parked txs, different fees.

### D. Systems engineering

**D19. Hedged requests** (send the slow call again to a second provider)
- What: if a hot RPC call has not answered by its p90 time, send it to RPC2 too and take the first answer.
- Field: distributed systems (tail latency).
- Evidence: ESTABLISHED (Dean & Barroso, "The Tail at Scale", CACM 2013). Here: HYPOTHESIS; costs extra calls.
- Test: server, 24 h A/B by hour: p95 / max of apply time and 429 counts.

**D20. Push-based sealed logs** (WebSocket `logs` subscription instead of one `eth_getLogs` per block)
- What: the node pushes the block's logs; we save one round trip per block.
- Evidence: HYPOTHESIS (provider-dependent: push can lag or drop; needs the getLogs fallback we have).
- Test: record both side by side for 6 h: arrival time difference and missed logs.

**D21. Profile before optimizing CPU** (pprof under live load)
- What: CPU + allocation profiles of `detect` on the server; only then remove allocations (e.g. 72 allocs in
  exact accrual, big.Int in V2 maths).
- Evidence: the measured maths cost is 2–4 ms of a ~400 ms decision → CPU work is NOT the bottleneck today
  (OBSERVED). Becomes relevant with D1/M3 (µs budgets).
- Test: `go test -bench` + live pprof; accept only changes with ≥ 2× on a measured hot function.

**D22. Fuzzing and invariants** (correctness as an edge: no reverts = more tip budget)
- What: Go native fuzzing of exact maths against a slow big-rational reference; Foundry invariant tests
  ("after any call the contract holds what it held before; profit only to OWNER").
- Evidence: ESTABLISHED practice.
- Test: run N hours of fuzzing; any counterexample = a bug found before W6.

**D23. Active-passive redundancy with a lease** (uptime on crash days)
- What: a second server in another region takes over only when the first stops renewing a lease; separate
  wallets so two bots never fight over nonces.
- Field: distributed systems (leases, failover).
- Evidence: OBSERVED need (money days are unscheduled crashes); method ESTABLISHED.
- Cost: a second server (Student Pack credit). Test: kill the primary during a dry-run; measure takeover time.

### E. Outside conventional MEV

**D24. Optimization competitions that pay for good solvers** (intents: CoW batch auctions, UniswapX, Across)
- What: the same convex routing skills (D9) are what intent solvers compete on; payment is for solution quality,
  not latency. UniswapX was measured as crowded (results/29: leader 80.8 %); CoW / Across not measured.
- Evidence: HYPOTHESIS; often needs inventory/capital (RULE 4 gate).
- Test: only a desk study first (rules, bonding, competition counts).

---

## 7–10. Grouped view (which directions belong where)

| Group | Directions |
|---|---|
| Advanced algorithms / data structures | D1 local AMM state · D2 incremental cycle index · D3 threshold inversion · D4 speculative state · D5 local oracles · D6 RPC scheduler |
| Mathematics | D7 EV-optimal bid · D8 first passage · D9 convex split · D10 exact sizing · D11 bootstrap CIs · D12 randomized experiment · D13 LVR · D14 cascades |
| Ethereum / Base mechanisms you may be overlooking | D15 deterministic interest triggers · D16 batched validity tx · D17 gas trims · D18 ordering re-check |
| Systems engineering | D19 hedging · D20 push logs · D21 profiling · D22 fuzz / invariants · D23 failover |
| Outside conventional MEV | D24 solver competitions (+ D14 as risk tooling) |

Not recommended (looked at, little relevance now): rewriting the core in Rust (maths is 1 % of latency),
GPU/SIMD path search (no measured CPU problem), sandwiching / front-running (never), Kelly sizing (flash loans:
no capital at risk per trade), encrypted-mempool research (watch as a rule-change risk only).

---

## 11. Ranked experiments

Scores 1–5 (5 = best): **I** impact on NET · **E** effort (5 = small) · **C** confidence · **R** low bug risk ·
**V** easy to validate · **B** hits a measured bottleneck / unknown.

| Rank | Exp. | I | E | C | R | V | B | Why this rank (and its uncertainty) |
|---|---|---|---|---|---|---|---|---|
| 1 | **X1 = D7** EV-optimal bid from winners' fees | 5 | 5 | 3 | 5 | 4 | 5 | the race decider; offline, data exists (bid audit). Uncertain: few races, rivals adapt |
| 2 | **X2 = D12** randomized bid levels in W6 | 5 | 5 | 4 | 4 | 3 | 5 | turns the biggest ASSUMED number into a measurement; needs W6 time |
| 3 | **X3 = D15** interest-driven $ on Base (study first) | 4 | 5 | 3 | 5 | 5 | 4 | one script run decides if a whole trigger class is worth building |
| 4 | **X4 = D8** first-passage lane priority | 4 | 4 | 3 | 4 | 3 | 4 | replaces ASSUMED weights; matters most with 1–2 lanes |
| 5 | **X5 = D1** local AMM state + exact swaps | 5 | 1 | 4 | 2 | 4 | 5 | removes the coverage cap + RPC quotes; foundation of M3; big, so after X1–X4 |
| 6 | **X6 = D16** batched validity tx per feed | 4 | 3 | 3 | 3 | 3 | 4 | lane capacity + gas per liq; fork-testable |
| 7 | **X7 = D11** bootstrap CIs on all estimates | 3 | 5 | 5 | 5 | 5 | 3 | better decisions, cheap; not $ directly |
| 8 | **X8 = D19 + D20** hedging + push logs | 3 | 4 | 3 | 4 | 3 | 5 | measured latency bottleneck, but waiting plans don't need it |
| 9 | **X9 = D4** speculative Flashblock state | 3 | 2 | 3 | 2 | 3 | 4 | ~0.4 s for normal plans; risky code |
| 10 | **X10 = D9 + D10** split sale + exact size | 3 | 2 | 4 | 3 | 4 | 3 | needs X5 first to be cheap |
| 11 | **X11 = D13** LVR pool ranking (M3 prep) | 3 | 4 | 2 | 5 | 4 | 2 | only if M3 starts |
| 12 | **X12 = D2 + D3** M3 cycle index + thresholds | 4 | 1 | 3 | 3 | 3 | 3 | the M3 build itself (after M1 is live) |
| 13 | **X13 = D22** fuzz + invariants | 2 | 4 | 4 | 5 | 4 | 2 | safety before W6 money grows |
| 14 | **X14 = D23** failover | 2 | 3 | 4 | 4 | 3 | 3 | after W6 proves income |
| 15 | **X15 = D17** gas trims | 1 | 4 | 5 | 4 | 5 | 2 | small, sure |

The ranking assumes the W6 plan stands (M1 first). If the bid audit shows we already win most races, X1/X2 drop
and X3/X5 move up.

## 12. Testing and benchmarking plan

| Rule | How |
|---|---|
| same data for before/after | frozen inputs on disk: the 8 h detect run (`races.csv`, `decisions.csv`, new `winners.csv`), R9 `arbs.csv` (Oct 26 + Oct 29), Stage 1 `liqs.csv` (99 days) |
| separate periods (no overfitting) | fit on one period, score on another: crash (Oct 29) vs calm (Oct 26); Stage 1 split by month; later W5.7 week vs W6 weeks |
| report regressions too | every experiment report has a "worse on" line |
| profit claims are labelled | simulated (offline replay) ≠ paper (dry-run decisions) ≠ realized (`liqbot pnl`, on-chain) |
| performance | `go test -bench -benchmem -count 10` + `benchstat` before/after; live: the detect stage table (p50/p95/max) on the same server, same hours |
| correctness | differential tests vs on-chain answers (quoter, `price()`, health) at the same block hash; fuzz vs a big-rational reference |
| costs included | gas (winners' median per liq), tip, L1 fee, failed attempts (validity: $0; normal: gas), slippage at the block's quotes |
| reproducible | every experiment = one `make research-…` target or one `go test` command, written in its report with commit + data file names |

## 13. Git-safe roadmap

```text
main (untouched by this work)
 └── optimization                 ← this report only (pushed, not merged)
      ├── opt-ev-bid              ← X1 after your OK   (Git cannot have both "optimization" and
      ├── opt-interest-triggers   ← X3 after your OK    "optimization/…" branches: names collide,
      └── opt-lane-first-passage  ← X4 after your OK    so experiments use "opt-<name>")
```

Per experiment: branch from `optimization` → baseline numbers → isolated change (new package or behind a flag,
OFF by default) → tests → benchmark / offline replay on the frozen data → `results/opt-<name>/README.md` with
commands, data, before/after, regressions → push the branch (never force, never `main`) → you review and decide.

Approve one or more experiments by ID (X1, X3, …). My suggestion: **X1 + X3 first** — both are small, offline,
use data you already have, and each can change what is worth building next.

---

Sources (verified while writing): [Angeris et al., Optimal Routing for CFMMs (arXiv:2204.05238)](https://arxiv.org/abs/2204.05238) ·
[Diamandis et al., Efficient optimal routing (arXiv:2302.04938)](https://arxiv.org/abs/2302.04938) ·
[CFMMRouter.jl](https://github.com/bcc-research/CFMMRouter.jl) ·
[Milionis et al., LVR (arXiv:2208.06046)](https://arxiv.org/abs/2208.06046) ·
[Qin, Zhou, Gamito, Jovanovic, Gervais, An Empirical Study of DeFi Liquidations, IMC'21 (arXiv:2106.06389)](https://arxiv.org/abs/2106.06389).
Standard references (not re-fetched): Vickrey (1961) on auctions; Dean & Barroso, "The Tail at Scale", CACM 2013;
EIP-2929 / EIP-2930 gas costs; Uniswap v3 whitepaper (tick maths).

---

## Results so far (2026-10-31)

| Exp | Result | Decision |
|---|---|---|
| **X1** bid (opt-ev-bid) | 226 races: current 3 %/cap 6 = $35.4k (48 % wins) · **10 %/cap 20 = $46.1k (74 %)**, +23 % / +51 % out of sample | W6 profile: `bid_waiting_share_bps 1000`, `bid_cap_gwei 20`; raise `max_gas_day_usd` (it counts planned tips) |
| **X7** CIs (opt-bootstrap-ci) | Base median month $240k vs point $317k; 80 % low end ~¼ of the point; one-event markets median ~$0 | decide on p10; prefer steady chains (HyperEVM, Avalanche) |
| **O2** CEX lead | Binance first in 52 % of 2,357 updates, lead p50 23 s (vs Flashblocks 0.4 s) | O2 step 2 (lane ranking / re-pricing from CEX) moves up |
| **X3** interest triggers | **Base 0 %** of sampled $ · HyperEVM 53 % ($77k sampled, 7 bots, leader 63 %, ⚠ 82 % one month) · ETH 5 % | ❌ on Base; build it with HyperEVM (S1): there the block is known ahead, send a pre-signed tx at that block |
| bid audit | raw run tips (1.9M-gas bug) won 8 %; winners' p50 1.38 gwei (R6 said 0.24) | corrects R6; fixed by X1 |
| **X5** local DEX (opt-local-dex) | step 1: exact UniV3 + Slipstream maths, **366 / 366 quotes wei-exact** vs QuoterV2 on 40 live Base pools; ~10 µs vs ~150 ms per eth_call · step 2: book kept exact from logs, live 100 / 100 states + 848 / 848 quotes + 148 / 148 M1-path quotes exact over 120 blocks (after fixing Slipstream **dynamic fees**: fee read every block) · step 3: `detect -local-dex` (OFF by default) | Mac / server: `clmm-check --follow 10m`, then a detect run with `-local-dex` (report line `local dex (X5)`) — results/43-local-dex |
| **X10** split sale (opt-split-sale) | live Base: gain vs best single pool median 3 bps; at our sizes (≤ $5k) **0–1 bps ≈ $0–0.5 / liquidation**; 10–50 bps only at $100k+ | ❌ not now (needs a contract change, extra gas ≈ gain); re-check when caps > $50k — results/44-split-sale |
| **X10b** size to the cap (opt-split-sale) | bug: M1 picked sizes above the Runner's cap → the whole plan was refused (W6 cap $2k: every bigger position lost) | ✅ fixed: M1 skips sizes above the cap + adds the exact cap share; check `size … above cap` drops → 0 in W5.7 |
| **X9** speculative pool state (opt-spec-state, on X5) | price half existed (W5.1c EARLY flags); new: `Book.Speculate(pending logs)` = pending-block sale quotes, exact vs the sealed result (test) | step 2 ✅ `detect -local-dex -spec-dex` (OFF by default): 2nd pendingLogs stream (book pools only, resubscribes as pools are added) → sale quotes at the pending block; report line `spec dex (X9)`. Measure on the Mac: plans / reverts with vs without |
| **X15** gas trims (2026-10-31) | contract already lean (transient flags, BOT check before storage, no per-tx approve, low-level calls); our overhead ≈ a few % of 575–709k; the gap to winners (278–474k/liq) = batching + 1-hop routes | ❌ no contract change before the first mainnet deploy (risk > gain); batching (X6) is the lever · `tools/forge_cloud.sh` runs the 49 Foundry tests in the cloud |
| **X14** failover (opt-failover) | heads (ws + polling via RPC2) and the sender (2 endpoints) already fail over; gap: a node error ("header not found", "missing trie node", -32603) was returned at once | ✅ such node-lag errors move to RPC2 at once; reverts / bad params / nonce errors stay answers. Needs `RPC2_URL` set |
| **X8** hedged reads (opt-hedged-rpc, on X14) | a hot read without an answer after `-hedge-ms` also goes to RPC2, first answer wins; sends never hedged | ✅ built, OFF by default; measure `hedged` / `hedge_wins` + seen→decided p95 on the server (W5.7). Push-logs half: not needed (pendingLogs stream exists, W5.1c) |
