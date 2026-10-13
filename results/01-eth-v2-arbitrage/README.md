# 01 — Ethereum V2 arbitrage

**WHAT:** Can a solo bot make money with flash-loan arbitrage on Uniswap V2 + SushiSwap (Ethereum)?

**HOW**
```bash
./bin/mevsim scan --db <mainnet-7d.db>                       # 7 days: blocks 20,000,000 – 20,050,399 (June 2024)
python3 tools/arb_bribes.py --db <mainnet-7d.db> --project <gcp>      # real builder payments (BigQuery)
python3 tools/arb_bribes.py --db <mainnet-7d.db> --from-csv results/01-eth-v2-arbitrage/arb_bribes.csv
```
The database (12 GB) lives in `Downloads/mev-sim 6/data/mainnet-7d.db`.

**RESULT**
```text
Scanner headline     889 ETH / 7 days  = $476k/day   ← assumed 0% to the block builder
Real bots took       172 ETH / 7 days  (before builder)  ← 5x less than the scanner sees
```
What real winning bots paid the builder (priority fee + direct ETH):

| Arb size (before builder) | Txs | Paid to builder |
|---|---|---|
| < 0.01 ETH | 1,023 | **82%** |
| 0.01 – 0.1 ETH | 112 | **58%** |
| 0.1 – 1 ETH | 37 | 29% |
| ≥ 1 ETH | 9 | ~0% (3 special bots, likely builder-integrated → not open to you) |

Realistic for you: **~$16–32k/month at 10%, ~$8–16k at 5%** (ESTIMATED from what real bots earned).

**TRUST**
- ✅ Scanner math is exact (V2), real arbs and builder payments are OBSERVED.
- ⚠️ The scanner sees 5x more than bots took → many big "opportunities" are not executable. To investigate later.
- ⚠️ V2 only (no V3/Curve), 7 days only.
- ❌ Do not use the `--builder-share-bps 401` line in the report: that average is dominated by 9 special txs.

**FILES**
| File | What |
|---|---|
| `scan-7d-report.txt` | Full scanner report (0% builder) |
| `top5-opportunities.txt` | The 5 biggest opportunities in detail |
| `scan-progress-log.txt` | Log of the scan run |
| `arb_bribes_report.txt` | Builder payments + REALISTIC re-pricing (OBSERVED vs COMPETITIVE) |
| `arb_bribes.csv` | One row per real arb tx: profit, priority fee, coinbase payment, share |
| `arb_realistic.csv` | Every scanner opportunity re-priced with real builder shares |
