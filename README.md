# mev-forge

**Research → build platform for an EVM MEV bot.**
Measures every major MEV strategy on real on-chain history across 24 EVM chains, decides what is worth
building, and (next) builds it: a liquidation bot in Go.

> Advanced successor of [mev-sim](https://github.com/dumidusa/mev-sim) (Ethereum V2 arbitrage simulator).

---

## What it does

```text
                      ┌──────────────────────────────────────────────┐
  On-chain history    │  1. MEASURE   scanners read real events      │
  (HyperSync, archive │     liquidations · DEX arbitrage · backruns  │
   RPC, BigQuery)  ──►│     pre-liquidations · builder payments      │
                      ├──────────────────────────────────────────────┤
                      │  2. PRICE     protocol's own oracle at the   │
                      │     exact block, cross-checked vs DefiLlama  │
                      ├──────────────────────────────────────────────┤
                      │  3. COMPETE   who won, how fast, what they   │
                      │     paid (gas, spam txs, builder bribes)     │
                      ├──────────────────────────────────────────────┤
                      │  4. DECIDE    realistic share for a new bot  │──► results/  (per study)
                      ├──────────────────────────────────────────────┤
                      │  5. BUILD     liquidation bot (Go)  ← next   │──► cmd/, internal/
                      └──────────────────────────────────────────────┘
```

## Coverage

| Area | Covered |
|---|---|
| **Lending protocols** | Aave V2/V3 + forks, Compound V2 forks, Compound III, Morpho Blue (+ pre-liquidations), Euler V2, Fluid |
| **DEXes** | Uniswap V2/V3/V4 + forks, Aerodrome/Velodrome, Slipstream, Algebra, PancakeSwap V3, Curve, Balancer V2/V3, DODO V2, Maverick V2 |
| **Chains** | Ethereum, Base, Arbitrum, Optimism, Polygon, BSC, Avalanche, Linea, Sonic, Unichain, HyperEVM, Plasma, Berachain, Katana, Monad, World Chain, Ink, Celo, … (24) |
| **Studies** | ETH V2 arbitrage (tx-by-tx replay) · builder payments · lending liquidations · pre-liquidations · backruns · L2 DEX arbitrage |

## Strategy verdicts

| Strategy | Verdict |
|---|---|
| Lending liquidations (Base first, HyperEVM second) | ✅ **building** |
| Ethereum DEX arbitrage | ⚠️ later — most profit goes to builders |
| L2 DEX arbitrage | ❌ crowded, cents per arb |
| Pre-liquidations, backruns, Euler, Fluid | ❌ add-ons only |

Numbers, methods and caveats for every study: **[`results/README.md`](results/README.md)**.

## Design principles
- **No guessed numbers** — every value is labelled `OBSERVED` / `EXACT` / `ESTIMATED` / `ASSUMED`
- **Exact pricing** — bonus = collateral − debt at the protocol's own oracle, at that block (archive `eth_call`)
- **Safety checks** — mock tokens, broken oracles and decimal errors are detected and excluded, not hidden
- **Competition-aware** — counts failed and spam transactions and builder payments, not only wins
- **Tested** — every event decoder and pricing adapter has offline tests with hand-computed numbers

## Project layout
```text
cmd/mevsim/, internal/   Go: V2 arbitrage simulator, pre-liquidation scanner, HyperSync client
                         (next: liquidation bot)
tools/                   Python scanners + offline tests          → tools/README.md
results/<NN-study>/      output + README of every study           → results/README.md
docs/                    design notes (simulator, scanner, validation)
CLAUDE.md                short project brief: goal, decisions, next steps
```

## Tech stack
**Go** (simulator, bot) · **Python** (research scanners) · **Envio HyperSync** (fast log/tx history) ·
**Alchemy** archive RPC · **Google BigQuery** (Ethereum traces) · **DefiLlama** (price cross-checks) · SQLite

## Quick start
```bash
export ALCHEMY_KEY=...  ENVIO_API_TOKEN=...      # from env only, never in files

make test && make build                          # Go → bin/mevsim
python3 tools/test_liq_stage1.py                 # offline tests
python3 tools/liq_stage1.py --chains base --days 90        # lending liquidations
python3 tools/l2_arb_scan.py --chains base --days 1        # L2 DEX arbitrage
./bin/mevsim preliq --chain base                           # Morpho pre-liquidations
```

## Roadmap
- [x] Measure strategies across 24 chains
- [ ] Bot core: follow blocks, track borrower positions (Base: Morpho + Aave)
- [ ] Detect liquidatable positions live (log only)
- [ ] Dry-run liquidation + collateral sale on a fork
- [ ] Flash-loan liquidation contract (Foundry)
- [ ] Live with small capital → add HyperEVM

---
MIT License (see [`LICENSE`](LICENSE)). Research and tooling only: no warranty, not financial advice. Built with AI assistance (Claude) under my direction; research questions, data pipeline,
all runs and conclusions are mine.
