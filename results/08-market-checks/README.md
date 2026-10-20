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

**RESULT** (last 30 days to 2026-10-18, top 8 markets by liquidations)

| Market | Liqs | Oracle | Updates via | Same tx as update | Dev. step / heartbeat (EST.) | Verdict |
|---|---|---|---|---|---|---|
| cbXRP/USDC | 775 | XRP/USD | transmit (forwarder) | 0% | ~0.5% / ~2.5 h | ✅ PUSH |
| WETH/USDC | 459 | ETH/USD (+ USDC/USD) | transmit (forwarder) | 0% | ~0.15% / ~21 m | ✅ PUSH |
| cbETH/USDC | 409 | CBETH/USD | transmit (forwarder) | 0% | ~0.15% / ~21 m | ✅ PUSH |
| JitoSOL/USDC | 201 | **custom** (`price()` only) | — | 0% | — | 🔍 read by hand |
| SOL/USDC | 176 | SOL/USD | transmit (forwarder) | 0% | ~0.5% / ~3 h | ✅ PUSH |
| cbDOGE/USDC | 131 | DOGE/USD | transmit (forwarder) | 0% | ~0.5% / ~2.2 h | ✅ PUSH |
| cbLTC/USDC | 76 | LTC/USD | transmit (forwarder) | 0% | ~0.5% / ~2.1 h | ✅ PUSH |
| cbADA/USDC | 65 | ADA/USD | transmit (forwarder) | 0% | ~0.5% / ~79 m | ✅ PUSH |

- **No SVR / auction on any Morpho market**: 0 `transmitSecondary` updates in 15,392, and 0% of liquidations share
  a tx with the oracle update [OBSERVED]. Unlike Aave on Base, these are still **speed races** → our plan holds.
- Every update goes through Chainlink's forwarder (`forward(address,bytes)` → `transmit`).
- **W6.2 triggers:** alt feeds update at ~0.5% moves, ETH / cbETH at ~0.15%.
- JitoSOL oracle answers only `price()` (no feed / vault / Pyth / RedStone getters) → read 0x78f7…be1c on basescan.

**VERDICT:** ✅ build for these markets as a speed race. Re-run monthly (R8): if `transmitSecondary` or same-tx
liquidations appear, the market has moved to an auction (rule-change alert W2.7).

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
