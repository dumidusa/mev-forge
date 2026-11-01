# 04 — Stage 1: all lending protocols, all chains

**WHAT:** How much liquidation money is there per chain and protocol, and how much could a new bot take?

**HOW**
```bash
python3 tools/liq_stage1.py --chains base,arbitrum --days 90
python3 tools/liq_stage1.py --chains hyperevm --days 90 --protocols aave,morpho
```
Protocols: Aave V2/V3 + forks, Compound V2 forks, Compound V3, Morpho, **Euler V2**, **Fluid (T1 vaults)**.
Bonus is EXACT: both tokens priced with the protocol's own oracle at that block, cross-checked with DefiLlama.

## RESULT (90 days, per 30 days)

| Chain | Bonus (all bots) | **Est. you** | Note |
|---|---|---|---|
| **Base** | ~$299k | **~$17.5k** | Morpho cbXRP/USDC alone $178k (106 bots, leader 26%) |
| Ethereum | ~$636k | **~$3–8k real** | half is one event (PT-reUSD); before builder payments |
| **HyperEVM** | ~$49k | **~$3.1k** | Morpho $37k (one crash month: Jul $67k → Oct $3k) + Aave forks $12k (steady) |
| Arbitrum | ~$32k | ~$1.8k | |
| Avalanche | ~$29.5k | ~$1.5k | |
| Monad | ~$5k | ~$0.3k | Aave fork, steady $2.5–4k/month |
| BSC | ~$103k | ~$0.4k | one bot takes 99% |
| Polygon | ~$8k | ~$0.4k | |
| World Chain | ~$1.9k | ~$0.1k | 5,000+ tiny Morpho liqs (median $0) |
| Euler + Fluid (Base, Arbitrum, Ethereum) | ~$3k | ~$0.1k | ❌ |
| Optimism, Sonic, Unichain, Plasma, Berachain, Katana, Ink, Celo | < $1k each | ~$0 | ❌ |
| Linea, Sei | — | — | skipped: RPC has no old history |

```text
Build order:  1. Base (Morpho + Aave)   2. HyperEVM (same protocols → same bot code)
```

**TRUST**
- ✅ Mock tokens / broken oracles are EXCLUDED and listed in each report.
- ⚠️ "est. you" = average of bots #2–#10 (ESTIMATED). Bonus is GROSS (before gas, swap cost, builder fees).
- Not covered: Fluid smart vaults (T2–T4). Silo v2 + Dolomite + **Liquity v2 forks** (gas-comp bounty: 0.0375 WETH + 0.5 % coll per trove, EXACT from liquity/bold source) are decoded since 2026-10-22 / 2026-11-01 → `make research-lending` (idea C) writes `idea_c/`.

## FOLDERS
| Folder | Chains · protocols |
|---|---|
| `core_base_arbitrum/` | Base, Arbitrum · Aave, Compound V2/V3, Morpho (report only) |
| `core_ethereum_polygon_avalanche/` | Ethereum, Polygon, Avalanche · same, with Aave V2 fix + CSVs |
| `core_bsc_avalanche_sonic/` | BSC, Sonic (Avalanche here is old → use the folder above) |
| `new_chains_10/` | Unichain, HyperEVM, Plasma, Berachain, Katana, Monad, World Chain, Ink (+ Sei, Celo failed) · all protocols |
| `euler_fluid_base_arbitrum_ethereum/` | Base, Arbitrum, Ethereum · Euler + Fluid only |
| `celo/` | Celo · all protocols |
| `_superseded/` | Ethereum, Optimism, Polygon before the Aave V2 fix (**Optimism numbers only here**) |
