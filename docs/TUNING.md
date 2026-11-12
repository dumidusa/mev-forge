# TUNING — how to tune the bot in W6 (one knob a day)

The bot is live with tiny caps (`config/base_modules_w6.json`). Tuning = read what happened, change **one** knob,
write it in the log below, compare the next day. Never two knobs at once: you would not know which one helped.

```text
  every day (~10 min)
  ┌────────────────────┐   ┌────────────────────────────┐   ┌──────────────────┐   ┌─────────────┐
  │ 1 READ             │ → │ 2 FIND the weakest number  │ → │ 3 CHANGE 1 knob  │ → │ 4 LOG it    │
  │ pnl · report ·     │   │ (table below: "when")      │   │ (safe range)     │   │ (this file) │
  │ alerts · races     │   │                            │   │ restart detect   │   │             │
  └────────────────────┘   └────────────────────────────┘   └──────────────────┘   └─────────────┘
         ▲                                                                                │
         └──────────────────────────── next day: better? keep · worse? undo ◄─────────────┘
```

## 1. What to read

| Output | Command / file | The question it answers |
|---|---|---|
| money per day × market | `./bin/liqbot pnl --days 7` | did we make money? which market? clean-day streak (W6.4) |
| live results | detect report: `live results (W6, OBSERVED)` | sent / landed / reverted / not included, NET today, positions cooling |
| bid audit | detect report: `bid audit (W6.1, G4)` · `make research-races` | in the races we were in time for, was our tip ≥ the winner's? |
| shadow races | `results/10-detect-live/detect_*_races.csv` | in time / late / dropped / no-plan per real liquidation |
| alerts | webhook + `*_alerts.csv` | NO_BLOCK, RPC_ERRORS, M1_KILLED, LOW_GAS, DRIFT, RULE |
| lanes | `validity: … parked / not parked` log lines | are good plans waiting for a lane (queue full)? |

## 2. The knobs

| Knob | Where | W6 value | Turn it when | Step · safe range | Effect |
|---|---|---|---|---|---|
| **waiting-plan bid** | `bid_waiting_share_bps` | 0 (= 300) | bid audit < 50 % beat, NET still positive | +200 bps · ≤ 3,000 | more validity races won; each win keeps a bit less |
| **bid experiment (X2)** | `bid_waiting_levels_bps` | off | from W6 day 1, to MEASURE the win curve instead of guessing | e.g. `[100, 300, 600, 1000]`, keep fixed until each level has ≥ 30 races | each borrower gets one level (hash); `make research-bidx` = win rate + NET per level |
| normal-tx bid | `bid_share_bps` | 300 | normal txs land late / not included | +100 bps · ≤ 1,000 | same, for normal txs (a lost normal tx can still pay gas) |
| bid cap | `bid_cap_gwei` | 6 | the audit shows winners above 6 gwei | +2 · ≤ 20 | protects against one huge tip |
| slippage buffer | `slip_bps` | 50 | reverts with `LowProfit` (sale worse than the quote) | +25 · ≤ 200 | fewer reverts, a few marginal plans skipped |
| revert cooldown | `cooldown_after_revert_sec` | 600 | the same position reverts again after 10 min | ×2 · ≤ 3,600 | less gas wasted on a broken position |
| waiting window | `-m1-wait-near` | 0.02 | in-time-waiting is rare but real wins come from 2–4 % away | +0.01 · ≤ 0.05 | more waiting plans (more RPC) |
| re-price cycle | `-m1-wait-every` | 150 | `RPC_ERRORS` alerts / many 429 | +50 · ≤ 300 | fewer calls, older waiting quotes |
| CEX lead (O2) | `-cex binance` | off | always on once `make research-lanes` shows cex+ models ≥ the plain ones | on / off | Binance moves ~23 s before Chainlink in half the updates: plans are ranked by the effective gap (on-chain gap + Binance move) |
| local DEX quotes (X5) | `-local-dex` | off | the W5.7 report shows quote timeouts / 429s, and `liqbot clmm-check --follow 10m` says ✅ on your RPC | on / off | V3 + Slipstream sale quotes from a pool book kept exact from the block's logs (~10 µs, 0 RPC calls); the quoter contracts answer only the rest. Report line `local dex (X5)`: local vs RPC count |
| pending sale quotes (X9) | `-spec-dex` (+ `-local-dex`, Flashblocks on) | off | `-local-dex` runs clean and LowProfit reverts show up in crash waves | on / off | sales are quoted after the pending block's swaps (the tx lands after them); report line `spec dex (X9)` |
| hedged reads (X8) | `-hedge-ms` (+ `RPC2_URL`) | 0 (off) | seen → decided p95 > 1 s, or `NETWORK` / timeout lines, while RPC2 is set | 300 → 200 ms · ≥ 150 | a hot read slower than this also goes to RPC2, first answer wins. Costs extra RPC2 calls: see `hedged` / `hedge_wins` in the metrics |
| validity-only (W6-safe) | `validity_only` | **true** in W6 | W6.5: only after ≥ $200 profit | true / false | true = only parked validity txs go out (a lost race costs $0); false adds normal txs, which pay gas when they lose |
| lane ranking (X4) | `-m1-lane-model` | closeness | `make research-lanes` shows first-passage gives more NET of hits at k = your lanes | closeness / first-passage | which waiting plans get the lanes: NET × P(reach the trigger in 20 s) from each feed's volatility |
| waiting batches (X6) | `-m1-wait-batch` | off | the lane log shows several waiting plans of ONE market queued for the same round | on / off | one parked tx carries every position of a market that fires on the same answer: more positions per lane, less gas per liquidation; minProfit = the first borrower alone (never reverts on a partial fire). Members dropped by a fallback wait for the next re-price |
| lanes | `-lane-keys` (+ `setBot` by the owner) | 1 | lane log shows good plans queued while a lane is busy, and the audit is fine | +1 wallet · ≤ 16 | more plans waiting at once (each wallet needs ~$5 gas) |
| size cap | `max_size_usd` | 2,000 | **only W6.4:** 14 clean days in a row (`liqbot pnl` says so) | ×2.5 · ≤ 5,000 (code ceiling) | bigger wins, bigger possible loss |
| gas / loss per day | `max_gas_day_usd` / `max_loss_day_usd` | 2 / 5 | only with the size cap (W6.4) | ×2 · ≤ 20 / 50 | room for more txs |

## 3. Rules

1. **One knob per day**, written in the log. A change counts after ≥ 1 day with ≥ 5 real liquidation races.
2. **Undo** a change that made NET or the bid audit worse; do not stack a second change on top.
3. Caps (size, gas, loss) only go up through W6.4 (14 clean days) and never above the code ceilings
   (`liveMaxSizeUSD` $5k, `liveMaxGasDayUSD` $20, `liveMaxLossDayUSD` $50, `cmd/liqbot/live.go`).
4. A **killed** M1 stays off until you read why (`M1_KILLED` alert, report line) — fix the cause, then reset.
5. A calm week can mean $0 with a perfect bot: judge the bot on races it was in time for, not only on dollars.

## 4. Tuning log

| Date | Knob | From → to | Why (numbers) | Next day result | Keep? |
|---|---|---|---|---|---|
| | | | | | |

| 2026-11-12 | bid_waiting_share_bps 1000 → 4000 · bid_cap_gwei 17 → 23 · detect -gas-used 750000 → 400000 (limit 600k) | results/59-race-gas: our real gas 320–352k on ≤ $3k sales (fork, OBSERVED; plans are capped at $2k); winners of the $600–1.5k races bid 17–106 gwei. Cap 23 keeps a lost race (200k) at $9.78 < $10/day. Next step after +$25 NET: cap 50, loss/day $25, max_tx $45 (scale from profit) |
| 2026-11-12 | detect -gas-base 175000 (W6.7 step 2: plan gas = 175k + the quoter's swap gas estimate, limit x1.5; -gas-used 400000 stays the fallback) | results/59-race-gas calibration: ≥ real gas on all 4 fork cases, 0-16 % above on ≤ $3k sales |
| (ready, NOT active) | config/base_modules_w6_cap50.json: cap 50 gwei, loss/day $25, max_tx $45 (rest = w6) | switch ONLY after NET since start >= +$25 (daily report): a lost race 200k x 50 gwei = $21.25 <= $25; a landed tx at the cap ~$34 <= $45; the W6.7 step-3 clamp keeps every bid inside what LANE1 affords. ~4x more NET per race event (results/59 block: ~$29 -> ~$125, ESTIMATED) |
| 2026-11-12 backtest | block 56,493,000–300 (the cbETH race), W6.7 live settings vs the cap-50 profile (results/55-backtest, ESTIMATED upper bound) | w6 (cap 23, max_tx $30): 2 wins, $51.40 NET · cap50 profile: 4 wins, $109.20. Bids were 22–24 gwei in both (the 40 % NET share binds, not the cap); the gain = a batch of 3 (~650k gas x 22 gwei ≈ $31 > max_tx $30) worth $58.90 → the lever is max_tx_gas_usd, switch after +$25 NET as planned. Live old settings: 0 wins in that block |
