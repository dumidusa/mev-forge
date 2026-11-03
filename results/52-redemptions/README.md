# 52 — R14 Liquity v2 redemptions (Felix, BOLD and forks)

**Question:** when a Liquity v2 stablecoin trades below $1, a bot can buy it on a DEX, redeem it for $1 of collateral
minus the redemption fee, and sell the collateral, all in one flash-loan tx (no capital). How much does this pay, and
who takes it?

**HOW:** `tools/redemption_scan.py`
1. HyperSync, topic only: every `Redemption(_attemptedBoldAmount, _actualBoldAmount, _ETHSent, _ETHFee, _price,
   _redemptionPrice)` log (liquity/bold `ITroveEvents.sol`, read 2026-11-03) on 8 chains, 90 days
2. one row per tx: redeemed $ (coin at its $1 peg), fee rate (ETHFee / (ETHSent + ETHFee), no decimals needed), redeemer
3. the 60 biggest txs: receipt → atomic? (a DEX swap in the same tx) + the redeemer's NET (token flows of {from, to}
   at DefiLlama prices of that day − gas)

**Read:** atomic + positive NET = a no-capital arb · non-atomic = the redeemer held the coin (capital / peg keeper) ·
CLAUDE.md §6: < $500/month for us = no extra work.

**Run:** `make research-unmeasured` (or `python3 tools/redemption_scan.py --chains hyperevm,ethereum --days 90`),
needs ALCHEMY_KEY + ENVIO_API_TOKEN.

**RESULT:** ⏳ not run yet.
