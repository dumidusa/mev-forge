# 00 — Early liquidation surveys (reference only)

The first quick screens, made before Stage 1 (04). **Replaced by 04** — keep for history.

| Files | Script | Chains | Main limits |
|---|---|---|---|
| `liq_markets.csv`, `liq_txs.csv` | `tools/liq_survey.py` (BigQuery) | Ethereum, 30 days | bonus ASSUMED 5%; but measures direct ETH bribes to builders (useful later) |
| `arb_liq_markets.csv`, `arb_liq_txs.csv` | `tools/liq_survey_arb.py` (BigQuery) | Arbitrum | bonus ASSUMED 5%, today's prices |
| `multi_liq_markets.csv`, `multi_liq_txs.csv` | `tools/liq_survey_multi.py` | many chains | bonus ASSUMED 5%, today's prices, 30 days |

Why replaced: real bonuses differ a lot (Morpho 4–13%, Aave per asset), and old liquidations must be valued
at the price of their block. Stage 1 does both.
