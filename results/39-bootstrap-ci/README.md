# 39 — X7 confidence intervals for "$ per month" (Discovery Report D11)

Monthly numbers so far are a sum over heavy-tailed days (top 2 days = 48 % of 99 days, OBSERVED) or "one day × 30".
This tool resamples whole 3-day blocks of real days and reports the 30-day total as a **median and 80 % / 95 %
intervals**, per chain and for the top markets.

```bash
make research-ci          # offline, no keys, Stage 1 liqs.csv on disk
```

How to use it: decide on the **lower end (p10)**, not the point estimate. A median far below the mean = a few crash
days made the number (the tool flags it). These are ALL-BOT GROSS totals: SVR (R2b) and our share (X2) still come off.

**TRUST:** daily $ EXACT (Stage 1) · intervals ESTIMATED: they assume next month is a random mix of past days; a new
regime (more SVR, a calmer market) is not in the data.

**RESULT (2026-10-31, 19,499 verified liqs, 100 days, all bots GROSS incl. SVR):**

| group | point (mean ×30) | **median** | 80 % interval | top day |
|---|---|---|---|---|
| Base | $317k | **$240k** | $80k .. $641k | 37 % |
| Ethereum | $572k | $358k | $112k .. $1.30M | 50 % |
| HyperEVM | $44k | $40k | $10k .. $84k | 20 % |
| Avalanche | $27k | $25k | $9k .. $47k | 17 % |
| Base cbXRP/USDC | $189k | $156k | $39k .. $373k | 31 % |
| Base WETH/USDC | $24k | **$668** | $4 .. $67k | 81 % ⚠ |
| Base SOL/USDC | $21k | $6.7k | $86 .. $56k | 52 % ⚠ |
| ETH PT-reUSD | $276k | **$0** | $0 .. $921k | 100 % ⚠ one event |

- a typical month is **25–35 % below** the "mean × 30" we used (Base median $240k vs $317k)
- the 80 % lower end is **~¼ of the point** on every big chain → plan on the p10, not the point
- one-event markets (PT-reUSD, WETH/USDC, weETH, LINK) have a median of ~$0: not dependable income
- steadiest relative to size: HyperEVM, Avalanche, Polygon (median ≈ point) → supports RULE 2a (more chains)
