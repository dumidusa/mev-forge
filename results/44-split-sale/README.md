# 44 · Split sale (X10 = D9): does selling across several pools pay more than the best single pool?

**Question.** M1 sells the seized collateral on ONE route. With exact local quotes (X5, ~10 µs each), the bot could
split one sale across every pool of the pair. How much more would it get?

```text
  today:  collateral ──► best single pool ──► out
  split:  collateral ──► pool A (most) ┐
                     ──► pool B        ├──► out (more, if the size is big vs the pools' depth)
                     ──► pool C        ┘
```

`clmm.BestSplit` cuts the sale into 64 chunks and gives each chunk to the pool whose output grows most. Pools are
concave, so greedy on equal chunks lands within one chunk of the optimum. The final outputs are EXACT
(`ExactIn` of each pool's total). Tests: identical pools split exactly in half, uneven pools favour the deep one,
the split never loses to the best single pool, and refusing pools are skipped.

## Result (OBSERVED, live Base, run 1, block ~53.33M, 40 pools, `clmm-check --split`)

| Pair (our collateral) | Sale size | Gain vs the best single pool |
|---|---|---|
| cbXRP → WETH | 0.2 WETH (~$800) | **0 bps** (one pool takes it all) |
| cbXRP → WETH | 1 WETH (~$4k) | 1.2 bps ≈ **$0.5** |
| cbXRP → WETH | 2 WETH (~$8k) | 4 bps ≈ $3 |
| WETH → USDC | $757k (smallest size tested) | 5.6 bps |
| cbBTC → USDC | $154k – $909k | 9 – 45 bps |

Run 1, all cases: median 3 bps, p90 55 bps. Two outliers came from cases where the deepest pool alone refused the
size (outside its loaded ticks), which is not a fair baseline.

**Run 2** (`--span 8`, unfair baselines skipped): 52 cases · p10 **0** · median **2.4** · p90 **20** · max 64 bps
(8 cases skipped). cbXRP → WETH at 0.04 / 0.2 / 1 WETH: **0 / 0 / 1.2 bps**. Even WETH → USDC at $151k gains only
20 bps ($302). The run 2 numbers replace run 1.

## Verdict: ❌ not now (RULE: < $500/month NET → no extra work)

- The gain grows with size vs depth. **Our sizes are small**: the W6 cap is $2k, the code ceiling $5k, and the median
  NET per race is $149. At ≤ $5k the gain is **0 – 1 bps ≈ $0 – 0.5 per liquidation**.
- A split also needs a **contract change** (the Liquidator sells along one path today), plus about 100k gas per extra leg.
  At our validity bids, that extra gas costs about as much as the gain.
- **Revisit** when the size caps rise above ~$50k, or for crash-wave liquidations of $100k+. There the gain is
  10 – 50 bps ($100 – 500 per liquidation, ESTIMATED from the table above).

`clmm.BestSplit` and the measurement stay in the repo, so the re-check is one command:

```bash
./bin/liqbot clmm-check --split --span 8 --moves 0.0002,0.001,0.005,0.01,0.03
```

## X10b: exact size — found a real bug instead (✅ fixed 2026-10-31)

The size grid (100 / 75 / 50 / 25 / 10 %) is not the problem: with a ~5–15 % bonus and < 1 % price impact at
≤ $5k, profit rises with size, so the best size is "as big as allowed". The problem was **what is allowed**:

```text
 before:  M1 picks the best grid size without knowing the cap ─► $10k plan ─► Runner: "size above cap" ─► DROPPED
 after:   M1 knows the cap: sizes above it are skipped + the exact cap share is added
          ($10k position, $2k cap ─► 20 % = $2k ─► sent)
```

- Under the W6 cap (`max_size_usd: 2000`), **every position whose best size was above $2k was lost whole**, even though
  a $2k slice of it was profitable. The X10b fix turns those into $2k plans.
- `liquidation.Config.MaxSizeCents` comes from the module limits in detect; 0 = the old behaviour.
- Test `TestSizeToTheCap`: 18,000 USDC under a $10k cap → 5,555 bps = $9,999, which passes the Runner (it was refused).
- To measure (W5.7 / W6): the report's M1 `dropped` reasons. `size … above cap` should go to ~0, and the count of
  plans should grow by the same amount.
