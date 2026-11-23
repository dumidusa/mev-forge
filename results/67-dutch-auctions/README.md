# 67 · Dutch-auction liquidations (track #1)

**Question:** is a "take" bot for Dutch-auction liquidations (Sky/Maker Clipper, Ajna, Euler v2) worth building for us?
**Answer:** ⚠️ **no adapter now.** Best line = Maker Clipper take ≈ **$0.3–1.4k/30 d GROSS for us** (ESTIMATED, before gas),
mostly from crash months → a cheap add-on only once the Ethereum bot (track #3) exists. Ajna, Euler, Maker bark reward → ❌.

Data: Ethereum, 365 days (blocks 23,840,986–26,468,986, 2025-11-22 → 2026-11-22). Free only: Blockscout logs (no key),
publicnode `latest` state, DefiLlama prices at each take's 5-min bucket. Tool: `tools/dutch_auction_study.py`
(`make research-dutch`), tests: `tools/test_dutch_auction_study.py` (every topic/selector keccak-checked).
Base: **not measured** (Blockscout 403, publicnode ~1–2 days, mainnet.base.org 429) → needs HyperSync on the Mac.

## Ranking (est. for us, CLAUDE.md §6)

| # | Line | GROSS all takers /30 d | Leader | est. us /30 d (5–20 %) | Verdict |
|---|---|---|---|---|---|
| 1 | Sky/Maker Clipper `take` | **$6.8k** (ESTIMATED) | 21 % · 16 winners | **$340–1,360** before gas | ⚠️ cheap add-on, later |
| 2 | Ajna `take` | $11.1k, but **95 % = 1 take** (Aug 2026); without it ≈ $0.6k | 95 % | < $150 typical | ❌ (leader > 80 %) |
| 3 | Maker bark/redo reward (`coin`) | $1.5k (EXACT, $18.3k/yr) | 13 barkers | ~$150–300 | ❌ |
| 4 | Euler v2 (health-based, not time) | $748 (EXACT, results/04, 90 d) | 86 % | $13 | ❌ |
| 5 | Ajna `bucketTake` | ≈ $0 (pays with bucket deposit) | 92 % | $0 | ❌ |

## How the Maker auction is won (OBSERVED, 94 takes)

```text
bark (oracle update makes the vault unsafe)  → keeper gets $250 tip + 0.1 % of debt
  │
  ▼  price starts at 1.10 × oracle, drops 1 % every 90 s (halves in ~103 min; ETH-B/WBTC-B: 60 s)
  │
  ├─ 9–17 min later (p10–p50)  price ≈ 0.90 × start ≈ just under the 1 h-delayed OSM price
  │                            first bot whose DEX quote > price + gas takes it
  ▼
take: collateral sent → clipperCall(callee) → swap on DEX → pay DAI   (no capital)
```

| Item | Value |
|---|---|
| Auctions started / takes | 84 / 94 (7.7 per 30 d) · 39 takes are G-UNI DAI/USDC LP wind-downs (tip $0) |
| Size (collateral bought) | p50 $73k · p90 $3.5M · total $61.5M / yr |
| Taker GROSS per take | p10 −$139 · **p50 $136** · p90 $2,994 (ESTIMATED: DefiLlama 5-min price) |
| Discount vs market at the take | p50 0.4 % · p90 1.2 % → tight: bots take at the first profitable step |
| Time from start | p10 10 min · p50 17 min · p90 22 min · none in the first 60 s |
| Flash-style (swap / flash loan in the tx) | 73 / 94 takes = 80 % of GROSS · 24 with a flash loan |
| Winners' priority fee | p50 0.11 gwei · p90 5 gwei → **not a gas war** (builder payments not measured) |
| Price curve check | event price ÷ curve from today's `cut`/`step` = 1.0000 (EXACT match) |
| ⚠️ Concentration | 6 of 12 months had 0 takes; Jan + Jun 2026 = 66 % of GROSS |

## Ajna (OBSERVED, 282 pools, 99 kicks)

| Item | Value |
|---|---|
| Takes | 52 `take` + 113 `bucketTake` |
| Time from kick | p50 **9 h** (p90 24 h): price starts at 256 × reference and halves every 20 min → slow |
| Biggest take | rETH/WETH pool, 49.7 rETH for 6.28 WETH (**89 % discount**), 9 h after kick, GROSS ≈ $128k, one bot (flash loan) |
| Without that one | ≈ $7k / yr GROSS all bots, p50 per take $1 |
| Flash-style | 44 / 52 takes (Ajna `take` calls `atomicSwapCallback` before pulling quote: no capital, source-checked) |
| Kicker | needs a bond (capital): p50 $12, max $1,403 |

The rETH case shows that thin pools sometimes sit unwatched for hours. That is a real gap, but it happened once in 12 months → **watch-only, no build**.

## Limits

- **GROSS, not NET**: no DEX slippage, no gas, no builder payment. The Maker number dropped 4× when I switched from a daily
  price to the 5-min price ($28.6k → $6.8k) → sensitive to the price source.
- **Lower bound**: 8 Ajna pool log calls failed after retries (Blockscout free tier) and count as 0.
- `buf`/`cut`/`step` read today and ASSUMED unchanged for the year (curve check = 1.0000 supports it).
- Base not measured. Euler Base = $7/30 d (results/04), so Base matters only for Ajna (159 pools).
- Winners = `tx.from`; one firm may use several wallets (top-3 share is a lower bound).

## Files

`ethereum/report.txt` · `maker_takes.csv` · `maker_kicks.csv` · `ajna_takes.csv` · `ajna_kicks.csv` · `monthly.csv` ·
`params.json` (clipper parameters). Re-run: `python3 tools/dutch_auction_study.py --chains ethereum --days 365
--end-block 26468986` (reuses `_cache/`).

## Next

If track #3 (ETH bundle bot) gets built → add a Maker Clipper watcher as a log-only module (1 week dry run, RULE 4).
Base Ajna: `DUTCH_CHAINS=base make research-dutch` on the Mac (optional).
