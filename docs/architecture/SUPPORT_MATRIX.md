# Support matrix

What is implemented, where, and at which level. "Research" means a scanner can measure it on history; it does
**not** mean the bot can act on it.

Levels: **live** = has sent real transactions · **dry run** = follows the chain and decides, never sends ·
**track** = state kept exact, no action · **research** = historical measurement only · — = none.

## Bot (Go, `cmd/liqbot`)

| Network | Chain ID | Component | Level | Config |
|---|---|---|---|---|
| Base | 8453 | Morpho Blue liquidations (module M1) via `Liquidator.sol` | live (paused) | `config/base.json`, `config/base_modules_w6*.json` |
| Base | 8453 | Aave V3 positions | track | `config/base.json` |
| Base | 8453 | Validity transactions (sequencer-parked) | live (paused) | `-validity-live`, lanes |
| Base | 8453 | Collateral sale quotes: Uniswap V3 (4 fee tiers), Aerodrome Slipstream (3 quoter generations), Aerodrome V2 | live | `internal/dexquote`, local exact book in `internal/clmm` |
| Ethereum | 1 | MEV-Share two-pool backrun (`EthBackrun.sol`) | built + deployed, stopped | `config/ethereum_dex.json`, [MEVSHARE_LIVE.md](../MEVSHARE_LIVE.md) |
| HyperEVM | 999 | DEX two-pool arbitrage (`hyper-arb`) | dry run | `config/hyperevm.json`, `config/hyperevm_arb.json` |
| HyperEVM | 999 | Morpho Blue (`doctor` checks only) | — | `config/hyperevm.json` (`validity: false`) |

Flash-loan sources used by the contracts: Morpho Blue (free) on Base and Ethereum; fee models for Aave V3,
Balancer V2 and Uniswap V3 flash are in `internal/flashloan` (used by the simulator).

## Research scanners (Python, `tools/`)

| Area | Protocols / venues | Chains measured | Main studies |
|---|---|---|---|
| Lending liquidations | Aave V2/V3 + forks, Compound V2 forks, Compound III (Comet), Morpho Blue (+ pre-liquidations), Euler V2, Fluid, Liquity v2, Spark | 24 chains (survey); deep on Base, Ethereum, HyperEVM | 02, 03, 04, 07, 68, 70 |
| Oracle auctions (OEV) | Chainlink SVR (Atlas), API3 OEV, RedStone | Base, Ethereum, HyperEVM | 08, 51, 57, 60–63 |
| DEX arbitrage / backruns | Uniswap V2/V3/V4 + forks, Aerodrome/Velodrome, Slipstream, Algebra, PancakeSwap V3, Curve, Balancer V2/V3, DODO V2, Maverick V2 | Ethereum, Base, Arbitrum, Optimism, HyperEVM | 01, 05, 06, 12, 46, 47, 72 |
| Auctions | Maker/Sky Clipper, Ajna, Euler v2 | Ethereum | 67 |
| Intents | UniswapX, Across | Ethereum, Arbitrum | 29, 69 |
| Order flow | Flashbots MEV-Share hints | Ethereum | 75 |
| Flash-loan census | Aave, Balancer, Morpho, Uniswap V3/V4 flash | Base, Ethereum, Optimism, HyperEVM | 58 |

Study numbers refer to `results/<NN-*>/`; the catalog with evidence classes is [docs/research](../research/README.md).

## Adding a network or protocol

A new chain needs a `config/<chain>.json` with every address marked by where it was verified, a `doctor` pass,
and an adapter test with hand-computed numbers (see [CONTRIBUTING.md](../../CONTRIBUTING.md)). Chain ordering
rules (Flashblocks, Timeboost, validity txs, OEV auctions) differ per network and are re-verified from official
docs, never assumed.
