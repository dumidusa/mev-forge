# 62 · W6.6 step 3: SVR leftovers ranked by what the auction leaves + a 1-lane backtest (2026-11-13)

Blocks 56,493,000–56,493,300, live W6 settings (`config/base_modules_w6.json`, `-gas-used 400000 -gas-base 175000`,
delay 2 blocks), same restricted discovery as results/61. All 8 runs = CLEAN `-offline` replays. Full output: `report.txt`.

## What changed (code)

| | |
|---|---|
| ranking | per market and round: drop the top **30** by GROSS (the auction tx took 1–30, always the biggest, OBSERVED in results/61; `-m1-svr-skip-top`), keep the rest biggest first (the batch's first must pay gas + tip alone and is the 31st largest = never taken in results/61) |
| batch | an SVR event always takes the X6 batch path: one tx per market per round; minProfit = the first alone; predicates = round write + the first's position word; gas = GasBase + swap + GasPerExtra × extra. Members a rival took are skipped by the contract (try/catch) |
| sender | self-review: a normal waiting plan with a changed position word is still dropped (new test, passed without a fix) |
| backtest `-lanes N` | a waiting win counts only for a plan holding a lane at its fire block: top priority among plans in the sequencer, inside their deadline, whose first position nobody took before; the report names the holder |

## Result (ESTIMATED, UPPER bound for the fee race)

| run | lanes | wins | NET | SVR part |
|---|---|---|---|---|
| flag OFF | ∞ (not modelled) | 3 | $51.60 | — |
| flag ON | ∞ | 4 | $127.34 | +1 win $75.74 |
| **flag OFF** | **1** | **0** | **$0** | — |
| **flag ON** (K 30, max 10) | **1** | **0** | **$0** | 1 race on an SVR plan → no lane |
| flag ON, K 0 (old: biggest first) | 1 | 0 | $0 | 5 `svr` (the auction took ours) |
| flag ON, max 32 | 1 | 0 | $0 | 0 races on an SVR plan |
| flag OFF + `-m1-wait-batch` | 1 | 0 | $0 | — |
| flag ON + `-m1-wait-batch` | 1 | **1** | **$75.74** | the SVR win (cbBTC, block 56,493,282) |

## What it means

- **The lane decides, not the SVR logic.** With 1 lane the baseline also drops 3 → 0 wins. The holder (OBSERVED in
  the replay): a $115 cbETH plan (priority 5,597–6,088) parked at block 56,493,009 keeps the lane until its round
  fires at 241, then **loses its fee race**; the 3 smaller cbETH wins ($23 / $27 / $61) never get the lane.
  At 282 the SVR win loses the lane to another cbETH plan (priority 10,569) unless `-m1-wait-batch` groups those.
- **K 30 fixes the auction problem:** 0 `svr` losses with K 30 vs 5 with the old ranking.
- **Batching does not help under the $2k size cap.** One round's 24 leftovers became 3 market batches; the one that
  priced fell back to its first borrower (the cap holds the whole batch to $2k, so extra borrowers only add gas).
  Batching pays only after W6.4/W6.5 raise `max_size_usd` (from profit, never loosened here).
- ⚠ One window, one SVR win ($75.74 = one position at the $2k cap). Not a monthly number.

## Next

Lane priority = NET × closeness gives the lane to big plans that then lose their fee race (winners bid more on big
ones: results/57, $-weighted p50 97 gwei). Rank lanes by **NET × P(win at our bid)** (our bid vs the winners' bid
for that size), then re-run this backtest with `-lanes 1`. SVR leftovers stay OFF until then.
