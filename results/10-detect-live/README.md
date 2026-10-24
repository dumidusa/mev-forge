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

## Result 1 — `detect`, Base, 2026-10-20 15:52 UTC, 1 h 21 min live (stopped with Ctrl-C), Mac in Sri Lanka

| Check | Result | Label | Verdict |
|---|---|---|---|
| positions exact | Morpho 0 / 9,200 · Aave 0 / 4,600 mismatches | OBSERVED | ✅ |
| exact interest (3c) | 1 IRM proven, 1,051 of 1,078 markets exact, 0 demoted | EXACT | ✅ |
| Aave local HF (B6) | v3.4+ floor/ceil; 520,212 users decided locally, 0 eth_call; re-proof 4,700 / 0 mismatches | EXACT | ✅ |
| how feeds were updated | 227 × `transmit`, 0 × `transmitSecondary` (no SVR) | OBSERVED | ✅ |
| checks (the algorithm) | Morpho p95 4 ms · Aave p95 93 ms | OBSERVED | ✅ |
| **seen → decided** | **p50 19.3 s, p95 574 s**; 1,330 of 1,427 blocks over 1 s; all of it in "seen → state applied" | OBSERVED | ❌ fell behind |
| oracle drift | 16 / 48,162 prices differed (switched to polling) | OBSERVED | ❌ which feeds: not in the report (console only) |
| real liquidations | 0 live (2 before the first live block) | OBSERVED | ⚠️ calm market, W2.6 not exercised |
| winners' gas | 195,931 gas, 1 tx (vs ASSUMED 600k) | OBSERVED | note: rivals ~200k gas → our W4 contract must be ≤ that |

**Cause of the lag (first read):** the per-block loop did a full round (logs RPC + oracle `price()` poll + apply) for every
block one after another; from a Mac ~250 ms RTT from the RPC (ASSUMED) a slow block makes it fall behind and it never
catches up. **Fix (after this run):** blocks waiting in the queue are applied together — their logs fetched in parallel,
oracles polled at the newest block only — and the report shows where the apply time goes. Re-run to verify.

Results: next run below.
