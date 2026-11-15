# 63 · W6.6: more lanes + step 4 lane priority × P(win) (2026-11-13)

Test window: blocks 56,493,000–56,493,300 (as results/61–62), live W6 settings (`config/base_modules_w6.json`,
`-gas-used 400000 -gas-base 175000`, delay 2 blocks). Every number = CLEAN `-offline` replay. Full output: `report.txt`.

## 1. More lanes (old ranking: NET × closeness), wins / NET (ESTIMATED, UPPER bound on the fee race)

| lanes | flag OFF | flag ON | OFF + wait-batch | ON + wait-batch |
|---|---|---|---|---|
| ∞ (results/61–62) | 3 / $51.60 | 4 / $127.34 | — | — |
| 1 (results/62) | 0 / $0 | 0 / $0 | 0 / $0 | 1 / $75.74 |
| 2 | 0 / $0 | 0 / $0 | 0 / $0 | 1 / $75.74 |
| 3 | 0 / $0 | 1 / $75.74 | 0 / $0 | 1 / $75.74 |

Why the baseline stays at 0 even with 3 lanes (OBSERVED in the replay): three ~$115 cbETH plans (priority 4,232–5,597)
are parked from block 009/014 for round r39269, which fires at block 241, and **all three lose their fee race there**.
They hold every lane while the $23 / $27 / $1.44 races happen. The SVR win needs 3 lanes or the wait-batch.

## 2. Step 4: lane priority = NET × closeness × P(win at our tip)

Model (`bid.WinModel`, `-m1-winp`): winners' priority fee per gas per GROSS bucket; P = share below our tip (ties half);
< 5 rows in a bucket = the old ranking. **Trained out of sample** on the wave night (blocks 54,921,500–54,924,000,
3.5 days before the test window, own replay): 1,386 liquidations, 149 usable SAME-BLOCK fee races
(OBSERVED; CSVs are not in git (`.gitignore`: results/**/*.csv). Regenerate: `liqbot backtest -from 54921500 -to 54924000
-modules-config config/base_modules_w6.json -gas-used 400000 -gas-base 175000 -m1-wait=false -out-dir results/63-lane-winp/train`
(first run needs an archive RPC), then `-m1-winp results/63-lane-winp/train/detect_<stamp>_races.csv`):

| GROSS bucket | races | winners' prio p10 / p50 / p90 gwei | P(win) at our 23 gwei |
|---|---|---|---|
| $0–5 | 51 | 0.20 / 0.86 / 15.0 | 0.94 |
| $5–25 | 45 | 0.59 / 6.0 / 35.0 | 0.82 |
| $25–100 | 20 | 0.84 / 8.1 / 43.9 | 0.85 |
| $100–500 | 18 | 0.82 / 48.1 / 196 | **0.39** |
| $500+ | 15 | 15.0 / 15.0 / 268 | 0.60 |

Result, test window, wins / NET:

| lanes | flag OFF | flag ON | OFF + wait-batch | ON + wait-batch |
|---|---|---|---|---|
| 1 | 0 / $0 | 0 / $0 | 0 / $0 | 1 / $75.74 |
| 2 | 0 / $0 | 1 / $75.74 | 0 / $0 | 1 / $75.74 |

- **P(win) changes WHO holds the lane, not the result here.** The $115 plans drop below a $63.64 cbETH plan
  ($25–100 bucket, P 0.85 → priority 3,512). That one still outranks the $23 plan (1,327) and is still parked for
  round r39269 (block 241), where its winner out-bids us. By expected value it is the right pick; in this window
  it loses.
- **The real gap is time:** a plan waiting 230 blocks for its round holds the lane against races that happen
  meanwhile. Closeness uses the price gap, not how soon the update comes.
- **With 2 lanes the flag gives +1 win ($75.74, SVR cbBTC) with or without wait-batch** (was 3 lanes needed).
- ⚠ Small samples: 15–51 races per bucket, one wave night; the test window has 4 winnable races in total.

## Limits

- Restricted discovery in both windows (public logs since block 51.0M; HyperSync not reachable from the cloud).
- The model has no market / feed dimension (cbETH and cbBTC share buckets) and no time-of-day / volatility term.
- `races.csv` now carries `gross_usd`; the live W6 run accumulates its own training data from today.
