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

**RESULT (2026-10-26 run, 40 markets, OBSERVED amounts / ESTIMATED $, GROSS all bots):**

| Group | Markets | $/30d | Verdict |
|---|---|---|---|
| The real GAPS (open for hours / days) | PT-reUSD (USDC + USDT), AVLT (HyperEVM + ETH), sNUSD, stakedao-FrxMsUSD, apyUSD, kHYPE, PT-cUSD / PT-stcUSD | ≈ $355k, of which PT-reUSD/USDC = **$285k (one event, leader 97 %)** | ❌ **no in-tx exit**: redeem reverts (AVLT `0x08c379a0`, sNUSD `0xf3a60511` = cooldown / queue), aggregator 50–100 % loss or no route → these gaps exist BECAUSE the exit needs capital + time |
| NICHE markets the top bots skip | ETH Aave WETH/WBTC/AAVE · Compound V2 BAT · Base Moonwell | kept ≈ $80k all bots | ✅ in-tx exit (liquid), but many bots (up to 36) and tiny medians ($0–$20) → ordinary small markets, not a hidden edge; ETH Aave is mostly SVR bundles (sprint 1) |
| HyperEVM (re-check 2026-10-26, Kyber fixed: 6 quotes) | AVLT/USD₮0 $22.8k | — | ❌ confirmed: redeem reverts, aggregator 100 % loss → C1 |
| HyperEVM niches | kHYPE $2.7k (1 liq) · WHYPE/USDC $1.5k · UBTC $0.9k · wstHYPE $0.8k · WHYPE/UETH · WHLP | kept ≈ $6.9k all bots | ✅ liquid via aggregator (wstHYPE/wstHYPE = same token, no sale needed; fixed in the tool) → covered by M1 HyperEVM adapters |

**Verdict:** the gaps are a **capital strategy** (seize → hold → redeem after the cooldown / PT maturity), not a
no-capital module. RULE 4: capital → only if ≥ $2k/month for us; the steady part (without the one PT-reUSD event)
≈ $70k/30d all bots with leaders 50–100 % → park as **C1 "hold-and-redeem"** until M1 earns capital.
