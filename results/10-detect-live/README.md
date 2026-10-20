# 10 — Detect live (Week 2)

**Question:** does our bot see each real liquidation on Base **before** the winner, and what is it worth NET?

Made by `./bin/liqbot detect` (log only, never sends a tx). One run writes here:

| File | What |
|---|---|
| `detect_<UTC>_report.txt` | summary + verdict (paste this in chat) — kept in git |
| `detect_<UTC>_hits.csv` | every NEW liquidatable position: HF, debt, seize, repay, GROSS |
| `detect_<UTC>_net.csv` | DEX sale of the seized collateral: best size, NET, route |
| `detect_<UTC>_liquidations.csv` | every real liquidation + our class + lead time |
| `detect_<UTC>_alerts.csv` | new markets (W2.5) + rule changes (W2.7) |

CSVs are git-ignored (big); the report is kept.

## How to read a real liquidation (W2.6)

```text
price update lands ──► our state at the end of that block ──► our check ──► NEW flag
                                                     │
real Liquidate in block N ───────────────────────────┘ compare:

SEEN          we flagged it in a block BEFORE N        → we were in time ✅
SAME-BLOCK    healthy before block N, unhealthy with N's new price
              → the winner backran the price update inside block N:
                reading finished blocks is too late → needs Flashblocks / pre-confirmations (R5)
MISSED        liquidatable before block N, not flagged → our bug or latency ❌
UNEXPLAINED   our math says healthy even after N        → investigate (price / interest / rule) ❌
EARLY         before our first live block (not counted)
```

## Labels

| Number | Label |
|---|---|
| health factor, seize, repay, GROSS in loan tokens (Morpho) | EXACT (Morpho's own formulas, our exact state) |
| interest since the market's last update | EXACT for markets of a proven AdaptiveCurveIrm (start line `irm`, report `borrow rates`) · else ESTIMATED (last borrow rate, refreshed each minute) |
| GROSS in USD | ESTIMATED (AaveOracle price of the loan token) |
| Aave HF | EXACT (local copy if the self-test proved it, else `getUserAccountData` at the block) · Aave GROSS: ESTIMATED |
| DEX quotes | OBSERVED (quoter contracts at that block) |
| gas | base fee OBSERVED × gas used: ASSUMED 600k until 5 real liquidation txs are seen, then their median (OBSERVED) + L1 fee from GasPriceOracle; priority fee 0 (bid = R5/R6) |

Results: _none yet._
