# 32 — Exit check (R23)

**WHAT:** R22 found liquidations that stay open for hours or days (HyperEVM AVLT/USD₮0, ETH sNUSD, PT-reUSD, …).
Question: can a **no-capital** bot turn the seized collateral into the debt token **inside the same tx**?

```text
seized collateral ──► ERC-4626 redeem (simulated from Morpho / aToken)  ──► underlying ──► debt token?
                 └──► Uniswap V3 direct / 2 hops · KyberSwap aggregator ─────────────────► debt token?
best path loss ≤ 3 % ✅ in-tx exit (RULE 4 module) · 3–15 % ⚠️ thin · else ❌ needs capital (park)
```

**HOW:** `make research-exit` (≈ 15 min; also re-runs R22 G2 with 10-block log windows).
Smoke test 2026-10-25 (Ethereum, today's state): sUSDS redeem from Morpho ✅ (0 % loss after redeem + swap) ·
sUSDe redeem reverts `0xf50a3b52` (cooldown on) ✅ detected · WETH 5 → 11,745 USDC = DefiLlama price ✅.
Limit: on-chain quotes = Uniswap V3 only; Curve / Balancer / Pendle routes come from KyberSwap (needs network).

**RESULT:** ⏳ waiting for the run.
