# 06 — L2 DEX arbitrage

**Question:** how much cyclic DEX arbitrage really happens on L2s, who takes it, and is long-tail less crowded?
**Script:** `python3 tools/l2_arb_scan.py --chains base --days 1` (also `arbitrum`, `optimism`)
**DEXes seen:** Uniswap V2/V3/V4 + forks, Aerodrome/Velodrome, Slipstream, Algebra/Camelot, PancakeSwap V3,
Balancer V2/V3, DODO V2, Curve, Maverick V2. Only realized, single-tx, on-chain cycles (no CEX legs).

## Result (1 day each, 2026-10-12, USD = today's DefiLlama price → ESTIMATED)

| Chain | Arb txs | Net, all bots, /30d | Top 25 bots after spam /30d | Est. you /30d (major + long-tail) | Note |
|---|---|---|---|---|---|
| Base | 37,169 | **$123k** | +$73k | ~$5.6k | 192 bots; gas = 29% of gross |
| Optimism | 65,332 | $26k | +$24k | ~$0.9k | ~$22k of it = 2 tokens, one bot 99% |
| Arbitrum | 7,655 | $19k | **−$24k** | ~$1.1k | gas = 61% of gross; Timeboost cost not counted |

```text
median arb = $0.00 on all 3 chains → most arbs earn cents
bots win by spamming txs (one Base bot: 60,673 txs → $65 net)
long-tail is NOT less crowded than major tokens
```

## Verdict
❌ Not a strategy on its own now. Our share ~$3–8k/month total (ESTIMATED).
Maybe later as an add-on to the liquidation bot core.

## Files
`<chain>_<date>_1d/report.txt` (summary) · `arbs.csv` (every arb) · `bots.csv` · `tokens.csv`
`_cache/` = pool tokens (makes the next run faster; safe to delete)
