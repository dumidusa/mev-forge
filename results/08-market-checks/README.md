# 08 — Market checks (R2): speed race, auction, or pull oracle?

**WHAT:** For the top Morpho markets on Base: can the fastest bot still win, or is the liquidation right auctioned?

```text
PUSH     Chainlink transmit() updates the price → bots race → speed wins          ✅ our plan
AUCTION  Chainlink SVR transmitSecondary() / update + liquidation in ONE tx        ⚠️ bidding game
PULL     Pyth / RedStone adapter: the liquidator pushes the price itself          💡 possible edge
CUSTOM   not a standard Morpho Chainlink oracle                                   🔍 read by hand
```

**HOW**
```bash
python3 tools/market_oracle_check.py                    # top 8 markets, last 30 days (~5 min)
python3 tools/market_oracle_check.py --days 90 --top 12
```
SVR fingerprint from the Chainlink SVR searcher docs (Atlas on Base): SVR price reports arrive through
`transmitSecondary(...)`, and the oracle update + the winning solver operation are bundled in one transaction.

**RESULT:** ⏳ not run yet.

**TRUST**
- ✅ Update tx type, same-tx share, feed contracts: OBSERVED.
- ⚠️ heartbeat (p95 gap) and deviation step (p10 of fast moves) are ESTIMATED from history; Chainlink's
  real settings are off-chain (data.chain.link).
- ⚠️ A feed updated through another contract (forwarder / cache) shows as `other:0x…` → check that selector.

**FILES**
| File | What |
|---|---|
| `oracle_report.txt` | Per market: feeds, update stats, same-tx share, VERDICT |
| `oracle_markets.csv` | One row per market |
| `oracle_feeds.csv` | One row per feed (heartbeat, deviation step → input for W6.2) |
