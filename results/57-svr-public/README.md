# 57 — H1b: SVR prices that turn PUBLIC (30 days, Base Morpho)

Follow-up of [56-h1-unexplained](../56-h1-unexplained/) (one wave night) over **30 days**: blocks 52,523,947..56,194,322
(2026-10-12 → 2026-11-11), **7,527 Morpho liquidations, GROSS $2.57M all bots**. Public RPCs only, no keys.
Tool: `tools/svr_public.py` · `make research-svrpublic` (`SVRPUB_DAYS=1` = 3 min sample) · full numbers: `report.txt`.

```text
SVR feed (DualAggregator)                         what Morpho's oracle (SECONDARY proxy) sees
primary update, round r, time T ──► hidden
   ├─ auction winner's tx: writes round r + liquidates ───────────► AUCTION            83.2 % of GROSS
   ├─ (a) leftovers: ANOTHER tx liquidates later in the same block ► public after it     7.5 %
   └─ (b) nobody wrote it: visible when block time > T + cutoffTime ► FALLBACK, no event  3.6 %
                                    cutoffTime = 10 s until 2026-11-04 18:54 UTC, 30 s since (CutoffTimeSet, OBSERVED)
```

## The two groups (OBSERVED unless marked; $ = GROSS, ESTIMATED with DefiLlama day prices)

| | (a) update by another tx, same block | (b) fallback, at the block it turns visible |
|---|---|---|
| count | 1,709 | 311 (+128 late ones, $2.1k) |
| GROSS / 30 d, all bots | **$192k** | **$92k** |
| per liquidation p10 / p50 / p90 | $0.22 / $3.51 / $83 | $0.21 / $12.42 / $536 |
| top 10 liquidations | 54 % | 60 % |
| ⚠ biggest days | Nov 8 37 % · Oct 29 28 % · Oct 30 15 % (17 days with any) | **Nov 4 49 % · Nov 8 43 %** (11 days with any) |
| markets | cbBTC/USDC $122k · cbXRP/USDC $70k | cbBTC/USDC $53k · WETH/USDC $38k |
| top winners (share of GROSS) | 0x7372… 34 % · 0x3e9a… 24 % · rest ≤ 4 % each | 0xecd4… 31 % · 0x5d79… 21 % · 0x0f7f… 17 % · 0x7599… 17 % |
| winners' priority, per liquidation p10 / p50 / p90 | 0.09 / 1.76 / 40 gwei | 0.18 / 4.52 / 45 gwei |
| winners' priority, **weighted by GROSS** p50 | **97 gwei** | **1,303 gwei** |
| winners' tip, share of GROSS (ESTIMATED) | 8 % | 22 % |
| checked on archive state: HEALTHY before the block | 1,709 of 1,709 | 311 of 311 (price changed with no feed event: 311 of 311) |
| how the price got public | all 134 update txs are auction wins (tx.to 0x583dcf…) | 12 s after the primary update before Nov 4, 31 s since (151–155 blocks of 200 ms) |

Cross-check with H1 (same wave night): (a) 171 / $70.8k here vs 174 / $71k · (b) 114 / $39.2k vs 117 / $39k.

**Correction of H1:** the fallback is NOT 6 blocks / 1.2 s. All 114 wave-night cases are 151–155 blocks (≈ 30–31 s)
after the primary update. "6 blocks" exists only before Nov 4 (2 s blocks × 6 = 12 s, cutoff 10 s).

## Could a validity tx win these?

| | (a) | (b) |
|---|---|---|
| storage to watch | aggregator slot 13 (`s_hotVars`), bits 80..111 = `latestSecondaryRoundId` (OBSERVED on BTC/USD 0xe5ec87a3…, to prove on all 9 with `validity-check`) | none: nothing is written when the price turns visible |
| plan | today's waiting plan + 1 predicate: `latestSecondaryRoundId ≥ r+1` (masked) → promoted right after the auction tx | see the primary update (10–30 s of notice: our 2 s poll is enough), then a tx for block V; `block_number ≥ V` predicate not proven |
| what decides | fee per gas among parked txs. Right behind the update (gap 1) winners pay p50 172 gwei (200 ms era) | open top-of-block fee auction, everybody knows V in advance. Big ones go at 1,500–2,200 gwei |

## Our share at 15.5–17 gwei (single tx, 750,000 gas OBSERVED, keep 0.82 ASSUMED)

| bid | (a) out-bid: count / GROSS | (a) NET upper /30 d | (b) out-bid: count / GROSS | (b) NET upper /30 d |
|---|---|---|---|---|
| 15.5 gwei | 81 % / 13 % | $12.3k (128 liqs) | 88 % / 21 % | $12.7k (75 liqs) |
| 16 gwei | 81 % / 14 % | $13.6k | 88 % / 21 % | $12.6k |
| 17 gwei | 81 % / 14 % | $13.5k | 88 % / 21 % | $12.5k |
| **est. you /30 d** (× 0.11 in time, ASSUMED) | | **≈ $1.4–1.5k** | | **≈ $1.4k** |
| ⚠ where the NET upper sits | | 64 rival txs · one rival 40 % · one day 59 % | | 17 rival txs · **one rival 89 % · one day 98 %** |

- We out-bid most liquidations by COUNT but only 13–21 % of the $: the big ones are bid far above 17 gwei.
- (b) for us = the two batched txs of one bot (0x0f7f…, 4.52 gwei, 53 liquidations per tx, 70k gas each) on the wave
  night. It pays ≈ $0.7 per liquidation, we pay ≈ $24. If it adds 12 gwei we are out.
- A month without a wave ≈ $0 for both groups. Month 1–2: expect $0.

## Verdict (CLAUDE.md §6)

| Part | est. you /30 d | Rule | Verdict |
|---|---|---|---|
| (a) same-block leftovers | ≈ $1.4k (ESTIMATED, 59 % one day) | $500–2k = cheap add-on, RULE 4 | 🟡 **build small, after W6 is stable**: +1 predicate on the existing waiting plans, OFF by default, dry run first |
| (b) fallback | ≈ $1.4k on paper, really one rival's batch on one night | concentration + unproven predicate | ❌ **don't build now** |
| auction (83 %) | — | R20 | ❌ don't build |
| measure more | — | — | re-run monthly (`make research-svrpublic`); Chainlink already changed cutoffTime once in this window |

## Limits

- USD = DefiLlama price of the day (ESTIMATED); ezETH/USDC not counted (oracle > 20 % off DefiLlama).
- Health check ignores interest accrued since the market's last update (H1: 0 interest-only cases).
- out-bid = our bid > the winner's priority: UPPER bound (we must be parked in time, one lane = one tx per block,
  rivals can raise their bid). Our gas is a single liquidation; batching (X6) would lower it.
- `est. you` uses the wave night's in-time share (163 of 1,501, push feeds, OBSERVED) for SVR feeds: ASSUMED.
