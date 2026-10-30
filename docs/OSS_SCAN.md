# OSS SCAN — what open-source MEV / liquidation repos can teach us (2026-10-30)

**Rule:** read for ideas only. No code is copied or merged into mev-forge. If we ever port something, keep the
original licence notice (MIT / Apache).

## What was read

| Repo | Lang · licence | What it is | Read |
|---|---|---|---|
| [morpho-org/morpho-blue-liquidation-bot](https://github.com/morpho-org/morpho-blue-liquidation-bot) | TS · MIT | Morpho's official bot: RPC-only, pluggable data providers / **liquidity venues** / pricers; chains incl. HyperEVM, Monad | ✅ cloned, README + venues |
| [zach030/morpho-liquidator-bot](https://github.com/zach030/morpho-liquidator-bot) | Go · none stated | small Morpho bot: fixed market list, 1inch for the swap | ✅ cloned, layout |
| [paradigmxyz/artemis](https://github.com/paradigmxyz/artemis) | Rust · MIT/Apache | MEV framework: Collector → Strategy → Executor | ✅ cloned, layout |
| [lbkolev/aave-liquidation](https://github.com/lbkolev/aave-liquidation) | Rust · — | Aave V3 bot, actor model, prices from `AnswerUpdated`; README: "unlikely to be profitable nowadays" | ✅ README |
| [darkforestry/amms-rs](https://github.com/darkforestry/amms-rs) | Rust | AMM pool discovery + state sync (reorg handling, state-change cache, one trait per AMM) | search only |
| [flashbots/mev-inspect-py](https://github.com/flashbots/mev-inspect-py) · [Destiner/mev-inspect-js](https://github.com/Destiner/mev-inspect-js) | Py · TS | classify past txs: arb / liquidation / sandwich | search only |
| [christoftorres/Rolling-in-the-Shadows](https://github.com/christoftorres/Rolling-in-the-Shadows) | research | measures arb + liquidation chances on rollups | search only |
| Base Flashblocks ([docs](https://docs.base.org/base-chain/flashblocks/architecture), [base/node-reth](https://github.com/base/node-reth), [flashbots/rollup-boost](https://github.com/flashbots/rollup-boost)) | Rust | sequencer streams 200 ms Flashblocks; apps should use the provider's `eth_subscribe`, not the raw stream | docs |

## Honest summary

```text
open-source bots        our bot (W2–W5)
────────────────        ───────────────
RPC polling per block   event-driven + sorted index + two-stage exact math (EXACT, 0 drift)
eth_call to check       local Morpho / Aave math (p95 4 ms / 95 ms)
send after the update   validity txs parked BEFORE the update (Cobalt) + Flashblocks lead ~400 ms
no waiting plans        waiting plans at the exact trigger answer X
```
The **core engine** has nothing to copy: ours is already ahead on speed and exactness (OBSERVED in the 8 h run).
The value is at the **edges**: collateral exits, safety rules, and public market data as an early signal.

## Ideas found (→ cards O1–O6 in docs/IDEAS.md)

| ID | Idea | From | Fits |
|---|---|---|---|
| **O1** | **More collateral exits in-tx**: ERC-4626 `withdraw`, wrapper `unwrap`, **Pendle PT** (expired → `redeem` 1:1; live → Pendle-router swap), **Midas** `redeemInstant`; venues chained (unwrap → swap) | Morpho bot `liquidity-venues/` | R13 / R23 hard-exit gaps (PT-reUSD …) |
| **O2** | **CEX price → which positions get a validity lane**: the next Chainlink answer follows CEX price; rank waiting plans by distance of their trigger X to the CEX price; re-price when CEX moves ≥ ½ of the feed's deviation (not every 150 blocks) | our oracle-anticipation lever + public Binance / Coinbase trade streams (no account) | W6 tuning (≤ 16 lanes) |
| **O3** | **Volatility regime flag**: Binance `!forceOrder@arr` (all CEX liquidations, public, 1 s snapshots) + Deribit DVOL (public) → "cascade starting" alert, lanes / caps up | Binance docs, Deribit | ops + W6 caps; test it like `news_days.py` |
| **O4** | **Market whitelist from curated vaults**: only markets a MetaMorpho vault lists (protects against mock / malicious markets) | Morpho bot `vaultWhitelist` | safety, next to our DefiLlama price check |
| **O5** | **Per-position cooldown after a failed attempt** + **liquidation buffer** (Morpho bot: seize 50 bps less collateral in its chain configs, README default 10 bps, to survive price moves) | Morpho bot config | W5 safety (our kill switch is per module, not per position) |
| **O6** | **Reorg-safe AMM state cache** (one trait per AMM, state-change cache) | amms-rs | M3 Rust sidecar route search |
| — | own Base node with the Flashblocks module (removes RPC round trips: seen → applied p50 364 ms, RPC-bound) | base/node-reth | later: big disk = paid infra (RULE 4: only if ≥ $2k/month) |

## Not useful for us

- sandwich bots (e.g. rusty-sando): front-run users → never (CLAUDE.md §9)
- Artemis: same shape as our Detect → Simulate → Build → Runner; nothing new
- mev-inspect: we already classify (svr_check, sameblock_study, detect compare)

Next step: O2 first (cheapest test, helps W6 directly), then O1 (reopens markets parked in R23).
