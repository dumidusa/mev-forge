# 64 · Lane models on two windows, 1 and 2 lanes (2026-11-13)

No new code. `liqbot backtest -offline`, live W6 settings (`config/base_modules_w6.json`, `-gas-used 400000
-gas-base 175000`, delay 2 blocks), restricted discovery (public logs since block 51.0M) in both windows.

| config | flags |
|---|---|
| baseline | lane priority = NET × closeness (default) |
| first-passage | `-m1-lane-model first-passage` (X4) |
| fp + winp | `-m1-lane-model first-passage -m1-winp <the OTHER window's races.csv>` (out of sample: A trained on B, B on A) |

## Wins / NET (ESTIMATED, UPPER bound on the fee race)

| config | SVR flag | A · 1 lane | A · 2 lanes | B · 1 lane | B · 2 lanes |
|---|---|---|---|---|---|
| baseline | off | 0 / $0 | 0 / $0 | 2 / $71.98 | 4 / $107.28 |
| baseline | on | 0 / $0 | 0 / $0 | 2 / $71.98 | 4 / $107.28 |
| first-passage | off | 0 / $0 | 0 / $0 | 2 / $71.98 | 4 / $107.28 |
| first-passage | on | 0 / $0 | 0 / $0 | 2 / $71.98 | 4 / $107.28 |
| fp + winp | off | 0 / $0 | 0 / $0 | **3 / $85.80** | 4 / $102.47 |
| fp + winp | on | 0 / $0 | **1 / $75.74** | **3 / $85.80** | 4 / $102.47 |

A = blocks 56,493,000–56,493,300 (cbETH + SVR cbBTC races, 407 liquidations). B = wave night 54,921,500–54,924,000
(1,386 liquidations). Training rows for winp: B 149 SAME-BLOCK fee races, A 83.

## Verdict: no config wins on BOTH windows → keep the baseline

| vs baseline | A | B | both? |
|---|---|---|---|
| fp + winp, 1 lane | = (0 / 0) | +1 win, +$13.82 | ❌ A only ties |
| fp + winp + SVR, 2 lanes | +1 win, +$75.74 | same wins, −$4.81 | ❌ B loses NET |
| first-passage alone | = | = | ❌ identical everywhere |

- **first-passage = baseline here:** X4 needs ≥ 5 live updates of a feed before it has a volatility; in 300 / 2,500
  replayed blocks almost no feed gets there, so it falls back to closeness (by design). Not a real test of X4:
  needs a long window or the live run.
- **SVR flag on B:** 72 plans, 1 race on one, 0 won (the auction took the biggest; leftovers lost the lane).
- **winp helps with 1 lane on B (+1 win) but costs $4.81 with 2 lanes:** small, one window each, not proof.

## Limits

- Window A replays: CLEAN. Window B replays: **1–6 `eth_call` missing per replay** although an online pass needed
  0 new reads: the read set depends on goroutine timing. Wins / NET were identical across 3 replays with different
  missing counts (2, 1, 6), so they do not depend on those reads — still not a CLEAN run.
- Training CSVs live in `data/winp/` (gitignored, regenerate: results/63 README).
