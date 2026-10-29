# 35 · R6 bid study: what priority fee do winners pay after Cobalt?

`make research-bids` (or `python3 tools/bid_study.py`). Input: the 60-day `deep_liqs.csv`
(results/11-same-block/deep_recent, refreshed if older than 3 days). One receipt per liquidation (top 400 by GROSS).

| output line | used for |
|---|---|
| priority fee per gas p10 / p50 / p90, before vs after Cobalt | our `bid_floor_gwei` / `bid_cap_gwei` (config/base_modules.json) |
| tip as share of GROSS bonus | our `bid_share_bps` |
| by race class (SAME-NEXT … NO-UPDATE) | which part of the race is a fee auction |
| top bots: wins, median fee, wallets | who we bid against |
| OUR RULE would out-bid the winner in X % | UPPER bound on P(win); losing validity txs leave no trace |

SVR liquidations (price written inside the winner's tx) are counted but excluded from the fee numbers:
their winners pay the Chainlink auction (R20), not a priority fee.

## Runs

| date | PUBLIC after Cobalt | prio p50 | tip share p50 | ours out-bid | decision |
|---|---|---|---|---|---|
| (none yet) | | | | | |
