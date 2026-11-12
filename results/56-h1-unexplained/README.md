# 56 — H1: why the wave night's liquidations were UNEXPLAINED / no-plan

Wave night core, Base blocks 54,921,500..54,924,000 (2026-11-09): **1,386 Morpho liquidations, GROSS ≈ $727k all bots**
(ESTIMATED: repaid × (LIF − 1)). Every one checked on-chain at block N−1 and N (position, market, `oracle.price()`,
receipts) with public RPCs. Backtest here: UNEXPLAINED 667, no-plan 977, dropped 218 (server run: 723 / 1,185 / 168;
⚠ my position list came from logs, with hindsight, so "market / position not indexed" cannot show up here).

```text
SVR feed (BTC ETH XRP SOL DOGE LTC ADA HYPE)        what Morpho's oracle sees
primary update, block P ──► NOT visible ───────────► visible at block P+6 (1.2 s), with NO event
            └─ auction winner's tx (secondary update) ─► visible at once, inside that tx
```

> **Corrected by [57-svr-public](../57-svr-public/) (2026-11-11, 30 days):** the fallback is not "P+6 (1.2 s)". The price
> turns visible when block time > primary update + `cutoffTime` = **30 s** (10 s before 2026-11-04): all 114 wave-night
> cases are 151–155 blocks after the primary update. So we know it ~30 s ahead, and so does everybody else.

## What made them liquidatable (all 1,386, OBSERVED on-chain)

| Cause | Count | GROSS $ | Fixable by us? | Cost |
|---|---|---|---|---|
| SVR auction: price written inside the winner's tx | 313 | 563k (77 %) | ❌ auction (R20: bid ≈ 86–99 % of GROSS) | — |
| SVR update by ANOTHER tx earlier in the same block, then other bots liquidate (0x99f1…, 0xaee9…, 0x00be…) | 174 | 71k (cbBTC 62k) | 🟡 a waiting tx on the SVR aggregator's secondary round slot | slot proof + predicate + fork test, ~3 days (ESTIMATED) |
| SVR fallback: the primary price becomes visible later, no event (81 of 116 exactly 6 blocks after the primary update, 10 at 8, 23 at ~152: not explained yet) | 117 | 39k (WETH 37.5k) | ✅ we see the answer 1.2 s BEFORE it counts | delayed-price model in the oracle state + a timed tx, ~3–4 days (ESTIMATED) |
| Already liquidatable before block N (winner 1+ blocks late) | 695 | 40k | ✅ partly: 410 we saw (SEEN), 145 we judged with a stale polled price | comes with the row above |
| Public Chainlink push in the same block (cbETH) | 86 | 13k | ✅ already our game (validity txs) | — |
| Interest accrual alone | 0 found | — | — | — |
| Oracle we do not track / market not indexed | 0 here (see ⚠) | — | — | — |
| Pre-liquidation contract | 0 (all are Morpho `Liquidate` events) | — | — | — |

## Why the detector said UNEXPLAINED (667)

SVR feeds are **polled**, and range following polls only at the LAST block of each 5-block step. A liquidation in
a mid-step block is judged with the step's old price → "healthy even after". At step-end blocks: 0 UNEXPLAINED.

| On-chain cause of the 667 | Count | GROSS $ |
|---|---|---|
| SVR auction in the winner's tx | 239 | 500k |
| SVR update by another tx, same block | 166 | 70k |
| already open before block N | 145 | 24k |
| SVR fallback (delayed primary price) | 117 | 39k |

## Why no plan (977) / dropped (218)

| Reason | Count | GROSS $ | Fixable? | Cost |
|---|---|---|---|---|
| on an SVR (polled) feed: no waiting plan by design, block-level detection too late | 609 | 563k | only the 🟡 / ✅ rows above | see above |
| dust (GROSS < $1) | 230 | 75 | ❌ | — |
| **BUG: > 32 new hits of one market in one scan (135 cbXRP at block 54,922,939): the rest never got a plan** | 116 | 12.9k | ✅ **fixed here** | done |
| Runner: "no size is profitable after gas and the slippage buffer" (750k gas × 15.5 gwei floor) | 203 | 13.5k | 🟡 batching (H2 / B4) | — |
| Runner: validity-only | 14 | 183 | config | — |
| Runner: NET below min | 1 | 23 | ❌ | — |

Fix (test first: `TestDetectKeepsEveryHitAboveTheBatchSize`): a full batch starts the next candidate of that market.
Replay after the fix: no-plan 977 → 860. Under the W6 limits those 117 are then refused (validity-only / gas), so
**$0 changes today**; it matters when normal txs or batching are on.

## Verdict (CLAUDE.md §6)

- **Measure more, then build:** SVR prices that turn public (delayed fallback + same-block leftovers) ≈ $110k GROSS
  all bots in 8 minutes of ONE night (⚠ concentration: one night, cbBTC + WETH ≈ 90 %). Not measured yet: our P(win),
  the winners' bids there, whether a validity predicate can watch the secondary slot, the 30-day size.
- **Don't build:** anything for the 77 % that is the auction.
