# 51 — I11 other OEV auctions: what do winners bid?

**Question:** R20 showed Chainlink SVR on Base is not worth it (winning bid ≈ 99 % of GROSS, winners keep ~7 %).
Is any OTHER OEV auction (API3 OEV, Atlas = RedStone Atom, SVR off Base) softer?

**HOW:** `tools/oev_bids.py` reads `results/25-strategies/svr_multi.csv` (how each big liquidation was won), fetches the
receipt of every AUCTION-won tx and decodes the bid on chain:
- Atlas `SolverTxResult(…, bidToken, bidAmount, executed, success, …)` → every solver's bid, the winner = success
- API3 `PaidOevBid(dappId, updater, bidAmount, …)` → the paid bid in the native coin (ASSUMED payable)
- API3 v1 `UpdatedOevProxyBeacon*` → the bid was paid on the OEV network: not visible (counted, flagged)

**Read:** keep p50 = 1 − bid / GROSS, before the collateral sale and gas. Keep > 30 % with several solvers = a bidding
game worth a look · keep < 10 % = ❌ like R20 · one winner > 80 % = no extra work (CLAUDE.md §6).

**Run:** `make research-unmeasured` (or `python3 tools/oev_bids.py`), needs ALCHEMY_KEY. Prices are CURRENT (ESTIMATED).

**RESULT:** ⏳ not run yet.
