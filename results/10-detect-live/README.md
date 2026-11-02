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

## Result — `detect -modules m1`, Base, 2026-10-29 18:05 UTC, 8 h live (crash wave), Mac in Sri Lanka

| Check | Result | Label | Verdict |
|---|---|---|---|
| seen → decided | p50 395 ms · p95 880 ms | OBSERVED | ✅ |
| positions exact | Morpho 0 / 31,800 · Aave 0 / 15,900 | OBSERVED | ✅ |
| oracle prices | 2 / 166,690 mismatched (0xa9d3…91b2, 0x73d3…c30e, ~0.5 %): new SVR feeds, switched to polling + saved | OBSERVED | ✅ self-healing |
| real liquidations | 2,212 Morpho · MISSED 0 · UNEXPLAINED 0 · SAME-BLOCK 2,050 | OBSERVED | ✅ |
| Flashblocks lead | p50 399 ms, max 843 ms | OBSERVED | ✅ |

**Shadow races (W6.1, `make research-races`, winner's receipt per race):**

| race | PUBLIC | SVR | our NET est (dry-run plan, size cap $50k) |
|---|---|---|---|
| in-time-waiting | 188 | 5 | $57,841 + $646 |
| in-time | 38 | 0 | $1,742 |
| late | 21 | 0 | $6,211 |

- 231 in-time rows (193 different waiting positions): NET per row p10 $11 · median $149 · p90 $603 · max $804 (ESTIMATED);
  top 10 rows = 13 % → **not concentrated** on a few positions; **one crash wave** = the whole 8 h (⚠️ concentration by time)
- capped at $100 per row (rough proxy for the W6 $2k size cap): **$16.2k** in 8 h (ESTIMATED, before our win share)
- ⚠️ corrects R6: 177 PUBLIC wins landed in the SAME block as the public price update → rivals already park validity txs
  (or are Flashblocks-fast); in-time ≠ won: the highest fee per gas wins (bid = 3 % of NET → a capped plan bids less)

**Bid audit (added 2026-10-31, QA gap G4):** a validity race is won by the highest priority fee per gas. Two ways:
- old runs: `make research-races` now also reads each PUBLIC in-time winner's fee (effectiveGasPrice − base fee,
  OBSERVED) and compares it with our dry-run `our_tip_wei` → "our tip ≥ the winner's in N of M races"
- new runs: `detect` writes `detect_<stamp>_winners.csv` (tx, block, gas, liqs, gas/liq, prio_wei) and a
  `bid audit (W6.1, G4)` report line

**Bid audit result (2026-10-31, 8 h run 2026-10-29):** our dry-run tip ≥ the winner's in **18 of 226** PUBLIC in-time
races (**8 %**, OBSERVED winners). Winners' priority fee per gas p10 / p50 / p90 = 0.23 / **1.38** / 28.3 gwei; ours
0.02 / 0.08 / 1.39 gwei. The run's tips used 1.9M gas per tx (before PR #51) → ~3× too low, but even ×3 our p50
(~0.24 gwei) is far below the winners' 1.38 → **the 3 % rule loses most validity races**. Corrects R6 (PUBLIC winners
p50 0.24 gwei: that sample had no same-block validity wins). Fix = X1 (opt-ev-bid) → set bid_waiting_share_bps.

## HyperEVM first dry run (S1) — `detect -config config/hyperevm.json`, 2026-11-02 06:12 UTC, 36 min, Mac (Sri Lanka)

| | result (OBSERVED) |
|---|---|
| followed | 2,404 blocks (≈ 1 block/s), 114 Morpho markets with debt, 6,586 borrowers, 96 oracles · Aave fork: 0 borrowers checked (HyperLend added to the config after this run's start? → re-check) |
| caught up / missed / unexplained | ✅ / 0 / 0 · 0 real liquidations in the window (calm) |
| seen → decided | ❌ p50 420 ms, **p95 1,855 ms** (1 s blocks) · Alchemy free tier **429s: hot 620, bulk 188** · oracle poll 395 ms avg |
| oracle drift | ❌ 31 / 1,152 · position drift ❌ 36 / 2,400 · **0 proven IRMs** (1 demoted by the re-proof) |
| unhealthy at start, never liquidated | 342 Morpho positions (likely AVLT = no-exit market, or stale PULL prices) |

**Read / to do (not guessed):** (1) the 429s + 1 s blocks: polling 96 oracles every block is too much for a free RPC →
for RedStone / Pyth feeds react to the adapter's `ValueUpdate` / `PriceFeedUpdate` logs instead of polling (also the likely
cause of the oracle drift: pull prices change with no Chainlink event) · (2) why the AdaptiveCurveIrm proof fails on
HyperEVM (`ProveIRM` → position drift) · (3) which markets hold the 342 stuck positions (hits CSV) · (4) the summary
said "Base": fixed (prints the config's chain).

**Root cause found (2026-11-02, alerts.csv):** the 3 drift checks (positions, IRM proof, oracles) read the chain at
`tracker.Tip()` = the NEWEST head, while our state was still at the last APPLIED block. On HyperEVM (1 s blocks,
apply 0.4–1.9 s) that is 1–2 blocks apart → markets touched in between look "wrong": IRM 0xd4a4… "differs for 69 of 113
markets" → demoted for good · position drift 36 · oracle drift = vault-rate oracles (0x10e8…, 0x9bee…, 0xd767…) growing
every second, gaps ≈ 6e-10 relative. Base (2 s blocks, short catch-up) rarely showed it. **Fix:** all three use the
last applied header (`lastApplied`). ⏳ re-run HyperEVM 30–60 min: expect IRM proven, drift ≈ 0. The 342 stuck
positions: start-time unhealthy ones are counted, not written to hits.csv → still unknown.
