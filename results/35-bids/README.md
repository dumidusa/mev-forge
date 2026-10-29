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
| 2026-10-29 | 93 liqs, $52,867 GROSS (~29 d, top-400 sample) | 0.24 gwei (p10 0.017 · p90 5.9) | 0.29 % (p90 4.9 %) | 57 % (rule 10 % / 0.002 / 1 gwei) | over-pays vs median; sweep added → pick the rule from the sweep run |

### 2026-10-29 findings (OBSERVED, 60 days, 400 biggest)

| | before Cobalt | after Cobalt |
|---|---|---|
| liquidations / GROSS | 105 / $152,905 | 295 / $395,668 |
| SVR (auction) share of GROSS | 69 % | **87 %** |
| PUBLIC (our race) | 44 / $47,015 | **93 / $52,867** |
| prio fee p50 (gwei) | 5.25 | **0.24** (20x cheaper) |
| tip share of GROSS p50 / p90 | 7.5 % / 13 % | **0.29 % / 4.9 %** |
| PUBLIC wins by class | NEXT-BLOCK 7 · LATER 37 | **NEXT-BLOCK 53 · LATER 40 · no same-block** |
| top bot share of PUBLIC $ | 66 % | **53 %** (0xac5c…, 12 wallets, median 0.18 gwei) |

### Sweep 2026-10-29 (after Cobalt, PUBLIC 93, OBSERVED; out-bid = UPPER bound)

| rule share / floor / cap | out-bid | GROSS $ covered | our tip / NET |
|---|---|---|---|
| 10 % / 0.002 / 1 (old) | 57 % | $34,290 | 0.44 % |
| 3 % / 0.02 / 1 | 57 % | $34,290 | 0.44 % (the cap binds) |
| 1 % / 0.02 / 6 | 68 % | $40,526 | 1 % |
| 2 % / 0.02 / 20 | 72 % | $41,172 | 2 % |
| **3 % / 0.02 / 6 (chosen)** | **84 %** | **$43,508** | **3 %** |
| 5 % / 0.02 / 10 | 91 % | $45,128 | 5 % |

Chosen 3 % / 0.02 / 6: value kept (covered x (1 - tip)) $42.2k vs $42.9k for 5 % / 10 (inside the noise of 93
samples) at 60 % of the cost per win. Worst case per tx: 6 gwei x 600k gas ≈ $14 (ETH $4,000 ASSUMED), only on a
landed tx whose profit covers it. First-price auction: we may over-pay; re-tune from W6.1 races.

Read: after Cobalt the public race got much cheaper (validity txs replaced fee wars), and every PUBLIC win
landed 1+ blocks after the price update: a block-level bot that decides in < 2 s can compete (home p95 2.4 s:
needs the server, W5.6). Concentration: one bot 53 %.
