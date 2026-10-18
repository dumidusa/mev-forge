# Results — start here

Goal: **$100k / month** from EVM MEV. Every study below answers one question.
Numbers are per 30 days unless written otherwise.

| # | Study | Question | Result | Verdict |
|---|---|---|---|---|
| 01 | [ETH V2 arbitrage](01-eth-v2-arbitrage/) | Flash-loan arb on Uniswap V2 / Sushi (Ethereum, 7 days) | Headline $476k/day was with **0%** to builders. Real bots pay 58–82% on normal arbs. Realistic for you: **~$8–16k at 5%** | ⚠️ second strategy, hard |
| 02 | [Base Morpho deep](02-base-morpho-deep/) | 1 year of Morpho liquidations on Base (cbXRP + WETH) | ~$167k/month pie (all bots), comes in crash waves, winners react in 0–2 s | ✅ main target |
| 03 | [Pre-liquidations](03-preliquidations/) | Morpho pre-liquidations on Base | $712k lifetime, but **~$0 in the last 4 months** (dying) | ❌ add-on only |
| 04 | [Stage 1 lending](04-stage1-lending/) | 6 lending protocols × 24 chains, exact bonus | Realistic for you **~$28–34k**: **Base ~$17.5k**, HyperEVM ~$3k; Euler/Fluid and most new chains ~$0 | ✅ main strategy |
| 05 | [Backrun](05-backrun/) | Buy the collateral liquidators dump on DEX | $239k/year, but $200k came from 2 crash months; **~$0 now** | ❌ not a strategy |
| 06 | [L2 arbitrage](06-l2-arbitrage/) | Realized DEX arbitrage on Base, Arbitrum, Optimism (1 day each) | Pie (all bots) Base $123k · OP $26k · ARB $19k. Median arb **$0.00**, many bots lose money after spam. Realistic for you **~$3–8k** | ❌ not now |
| 07 | [Stage 2 net](07-stage2-net/) | Net profit after selling the collateral on a DEX (Base) | ⏳ not run yet | decides the real Base number |
| 00 | [Early surveys](00-early-surveys/) | First rough liquidation surveys (assumed 5% bonus) | Replaced by 04 | 📦 reference |

## Where we are

```text
TARGET   $100k / month  ████████████████████████████████████████
NOW      ~$39–57k (est.) ██████████████████                         ≈ 1/2

  Liquidations, all chains        ~$28–34k   (Base ~$17.5k, HyperEVM ~$3k)
  ETH V2 arbitrage at 5%          ~$8–16k
  L2 DEX arbitrage (3 chains)     ~$3–8k
  Pre-liq, backrun                ~$0 (add-ons inside the liquidation bot)
```

All of this is **ESTIMATED** ("what a good new bot could take"). Only a real bot gives the true number.

## Decision (2026-10-13)
Build the **Base liquidation bot first, in Go**, and learn DeFi while building it. Chain #2: **HyperEVM**.
L2 DEX arbitrage is not worth a bot of its own now.

## Next
1. Week 1: bot core — follow new Base blocks, keep borrower positions (Morpho + Aave)
2. Week 2: find liquidatable positions live (log only)
3. Week 3: dry-run liquidation + collateral sale on a fork
4. Week 4: flash-loan liquidation contract (Foundry) · Week 5+: live with tiny money

## How to read numbers
| Label | Means |
|---|---|
| OBSERVED | read from the chain |
| EXACT | computed with the protocol's own price at that block |
| ESTIMATED | depends on a model or today's prices |
| ASSUMED | a setting we chose (e.g. "you win 10%") |

New runs write here automatically (each script has `--out-dir`). Big CSVs are git-ignored; READMEs and reports are kept.
