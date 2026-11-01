# 49 · Idea A (W2.5 new-market watcher) proof: do NEW Morpho markets pay more, with fewer bots?

`tools/new_market_study.py` · `make research-newmarkets` · public getLogs (Morpho Blue = one address), DefiLlama daily
prices, receipts for SVR / open race. Report: `report.txt` (CSVs gitignored).

## Run 1 — Base, 54.4 days (2026-09-08 → 2026-11-01; the public node refuses older = archive)

| | liqs | GROSS (ESTIMATED USD) | p50 | winners | top bot | SVR | open race |
|---|---|---|---|---|---|---|---|
| OLD markets | 5,487 | $1,875,825 | $7.82 | 199 | 19 % | 45 % | 55 % |
| **NEW markets** (created in the window) | 103 | **$17,694 (0.9 %)** | $6.53 | 35 | 50 % | 58 % | 42 % |
| · first day | 22 | $35 | $0.43 | 14 | 36 % | 0 % | 100 % |
| · 1–7 days | 2 | $1 | — | 2 | — | 0 % | 100 % |
| · 7–30 days | 38 | $10,610 | $10.81 | 14 | 84 % | 61 % | 39 % |
| · > 30 days | 41 | $7,047 | $14.93 | 9 | 37 % | 90 % | 10 % |

(events, winners, classes OBSERVED; 285 liqs without a DefiLlama price left out)

- 112 markets created, only **20** ever liquidated; 94 % of new-market $ = ONE market (**cbZEC/USDC 62.5 %**,
  $16.7k, 19 winners, mostly **SVR**) ⚠ concentration
- first-day liquidations exist (22) but total **$35**: tiny positions on fresh WETH/USDC 86 % markets (tests / dust)
- new-market $ ≈ **$9.8k / 30 days for ALL bots** (ESTIMATED) and it goes to SVR auctions + 14–35 bots like the rest

**Decision:** ❌ no extra work (decision rule: < $500/month for us, no fewer bots, same SVR share). The W2.5 watcher
stays as it is (alert + oracle tracked + positions checked): M1 already takes new markets like any other.
Re-check when a new market type appears (new collateral class or oracle kind), or in R8 monthly.
