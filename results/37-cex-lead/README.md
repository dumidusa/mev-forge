# 37 — CEX lead: how many seconds before a Chainlink update on Base had Binance already moved? (O2 step 1)

**WHY:** idea O2 (docs/IDEAS.md): if Binance shows the move seconds before the feed updates, the bot knows early
WHICH waiting plans will trigger → those get the few validity lanes (≤ 16 wallets) and a fresh price first.
Our Flashblocks lead is ~0.4 s (OBSERVED, W5.1c). A CEX lead of several seconds would be a new edge.

**HOW**
```bash
make research-cex      # 1 h / 3-feed sample first, then the 8 h detect window of 2026-10-29 (needs ALCHEMY_KEY)
```
- updates: every `AnswerUpdated` on Base in the window, feed name from `description()`
- CEX: Binance spot 1 s klines (public, no account), `XUSDT` for an `X / USD` feed
- lead: start of the LAST unbroken run of seconds before the update in which Binance already showed ≥ 80 % of the
  update's move (measured from Binance at the previous update) → update time − that second; heartbeats (< 0.10 %) skipped

**TRUST**
- times: block timestamps (2 s blocks) + 1 s klines → lead resolution ~2 s (OBSERVED)
- USDT = USD (ASSUMED; the method uses moves, not levels, so the basis cancels)
- the cloud session cannot reach Binance (proxy 403): tested offline only (unit tests + fake end-to-end)

**RESULT (2026-10-31, 8 h window 2026-10-29 18:05–02:05 UTC, crash wave):** 5,438 AnswerUpdated, 45 `X / USD` feeds
- 2,357 price-moving updates (≥ 0.10 %): **Binance moved first in 52 %**, lead **p10 5 s · p50 23 s · p90 53 s** (OBSERVED)
- every big feed shows it: BTC (3 aggregators) p50 20–22 s, ETH (3) 22–23 s, AAVE 20–24 s, ZEC 30 s, OP 29 s
- vs our Flashblocks lead p50 0.4 s → **~50× more warning** on half of the updates → O2 is real
- caveats: 48 % of updates had no lead (Chainlink moved with or before Binance); BTC / ETH / XRP … are SVR feeds on
  Base (the auction winner writes them first) → the lead helps the NON-SVR feeds' plans most; one crash window only;
  lead = 1 s klines + 2 s blocks (±2 s)
- next: O2 step 2 = lane ranking / re-pricing from the CEX price (and σ for X4 from CEX)
