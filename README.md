# MEV-Forge

[![CI](https://github.com/dumidusa/mev-forge/actions/workflows/ci.yml/badge.svg)](https://github.com/dumidusa/mev-forge/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)
![Go](https://img.shields.io/badge/go-1.27-00ADD8)

**A research and execution framework for EVM MEV: measure an opportunity on real chain history first, then
build only what the data supports.**

MEV-Forge contains two things that feed each other:

1. **Research tooling**: scanners that replay on-chain history (liquidations, DEX arbitrage, backruns, oracle
   auctions, intents) across many EVM chains and report who captured the value, how fast, and what they paid.
2. **A working bot** (`liqbot`, Go): a Morpho Blue liquidation bot for Base that keeps an exact in-memory copy of
   every borrower and oracle price, simulates each liquidation, and can send it through a flash-loan contract,
   including Base *validity transactions* that wait inside the sequencer for a price trigger.

Every number in this repository carries an evidence label (`OBSERVED`, `EXACT`, `ESTIMATED`, `ASSUMED`) and every
study states its method and limits. See [research methodology](docs/research/README.md).

> **Not financial advice. No profit is implied.** The live bot ran on Base mainnet from 2026-11-11 until it was paused in
> December 2026, sent 61 transactions, won **0**, and lost **$29.67** in gas before its own stop rule paused it. That result,
> and why, is documented below. Treat this code as research software.

---

## Why this project exists

Most public MEV writing reports the *size of the pie* ("$X of liquidations last month"). That number says little
about what a new participant can capture. MEV-Forge asks the harder questions for each strategy:

- Who actually won each opportunity, at what latency, and how much did they pay (priority fee, builder bribe,
  oracle-auction bid)?
- What survives after selling the collateral on a real DEX at that block?
- Is the market a speed race, a fee auction, or an oracle auction (e.g. Chainlink SVR) that a bot cannot win by
  being fast?

The answers decide what gets built. Most ideas were measured and dropped; the reasons are in
[`docs/research/`](docs/research/README.md).

## Status

| Component | State | Evidence |
|---|---|---|
| Base liquidation bot (`liqbot detect`, module M1: Morpho Blue) | **Ran live, now paused** | 61 txs: 0 won · 58 not included ($0 by design) · 3 reverted (−$29.67). Ledger `data/pnl_base.csv` on the operator's server (not in the repo) |
| Aave V3 position tracking (Base) | Working, **log only** | Positions kept exact and raced in dry runs; no Aave liquidation module |
| Base validity-tx sender | Working | End-to-end test on Base mainnet 2026-11-11: 6/6 checks, parked tx landed right after its trigger ([`results/34`](results/34-validity-e2e/)); used live |
| Flash-loan contract `Liquidator.sol` | Deployed on Base | Foundry unit, invariant and mainnet-fork tests ([`contracts/`](contracts/)) |
| Ethereum MEV-Share backrun bot (`liqbot mevshare-dry`, `EthBackrun.sol`) | Built, deployed, stopped | Dry run [`results/75`](results/75-mevshare-dry/); stopped as not worth the cost |
| HyperEVM DEX-arb dry run (`liqbot hyper-arb`) | Dry run only | [`results/73`](results/73-hyperevm-arb-dry/) |
| Backtest harness (`liqbot backtest`) | Working | Replays past blocks through the real detector ([`results/55`](results/55-backtest/)) |
| V2 arbitrage simulator (`mevsim`) | Working (historical V2 only) | `mevsim status` lists what is implemented |
| Research scanners (`tools/*.py`) | Working | ~50 studies in [`results/`](results/README.md) |
| Rust simulation sidecar, Solana, NFT modules | **Not implemented** | Planned only ([`docs/ROADMAP.md`](docs/ROADMAP.md)) |

## Architecture

```text
            RESEARCH (Python, tools/)                                  EXECUTION (Go, cmd/liqbot)
  ┌───────────────────────────────────────┐        decisions   ┌──────────────────────────────────────────┐
  │ archive RPC · HyperSync · Blockscout  │ ─────────────────► │ RPC pool ──► block/log follower           │
  │   → replay events, price at block     │  (which markets,   │      │                                   │
  │   → who won, what they paid          │   bids, caps)      │      ▼                                   │
  │   → results/NN-study/ (README+report) │                    │ exact state: borrowers, oracles, rates    │
  └───────────────────────────────────────┘                    │      │                                   │
                                                               │      ▼                                   │
                                                               │ detect → M1 plan (size to DEX depth)      │
                                                               │      │                                   │
                                                               │      ▼                                   │
                                                               │ Runner: caps, kill switch, gates          │
                                                               │      │ (dry run stops here by default)    │
                                                               │      ▼                                   │
                                                               │ signer → sender / validity lanes          │
                                                               └──────┬───────────────────────────────────┘
                                                                      ▼
                                                     Liquidator.sol: flash loan → liquidate → swap → repay
                                                                     → profit to OWNER (one transaction)
```

Details: [architecture overview](docs/architecture/OVERVIEW.md) · [how one block is processed](docs/SYSTEM.md) ·
[RPC layer](docs/architecture/RPC.md).

## Networks and protocols

| Network | Bot (`liqbot`) | Research scanners |
|---|---|---|
| Base | Morpho Blue liquidations (live), Aave V3 tracking, validity txs | liquidations, DEX arb, backruns, SVR auctions, flash-loan census |
| Ethereum | MEV-Share backrun (built, stopped) | V2 arbitrage replay, builder payments, Comet, Liquity v2, Maker/Ajna auctions, UniswapX |
| HyperEVM | DEX-arb dry run; Morpho config for `doctor` | liquidations, pull oracles, arbitrage |
| Arbitrum, Optimism, Avalanche, Polygon, BSC, Linea, Sonic, Unichain, … (24 total) | — | lending liquidation survey, L2 DEX arbitrage |

Protocol coverage by component: [support matrix](docs/architecture/SUPPORT_MATRIX.md).

## Quick start

Requirements: Go 1.27+, Python 3.10+ (standard library only), optional Docker and Foundry.

```bash
git clone https://github.com/dumidusa/mev-forge && cd mev-forge
make build test                      # Go binaries + all Go tests (offline)
make pytest                          # Python research-tool tests (offline)

# An offline example, no keys needed: evaluate arbitrage routes on a synthetic snapshot.
./bin/mevsim evaluate --scenario examples/synthetic_two_pool.json
```

With RPC access (keys come from the environment or `.env`, never from files in the repo):

```bash
cp .env.example .env && chmod 600 .env   # fill in RPC URLs / tokens
go build -o bin/liqbot ./cmd/liqbot
./bin/liqbot doctor                      # read-only: checks RPC, indexer, contracts, event topics
./bin/liqbot detect -modules m1          # DRY RUN: follows Base, decides, never sends
docker compose up -d --build             # same dry run in a hardened container, dashboard on 127.0.0.1:9108/dash
```

A research run writes its report to `results/<study>/`:

```bash
make research-flash        # e.g. flash-loan census; every research target is listed in the Makefile
```

Full setup, configuration and troubleshooting: [developer guide](docs/development/GETTING_STARTED.md).

## Testing

```bash
make check          # gofmt + go vet + go test -race + Python tests (what CI runs)
cd contracts && forge test     # Solidity: unit, invariant; fork tests run when an archive RPC is set
```

The money path has the highest coverage (statement coverage, `go test -cover`, 2026-12-15: strategy 93 %,
validity 92 %, sender 91 %, liquidation module 93 %); `cmd/liqbot` wiring is lower (27 %). What is tested and
what is not: [`docs/QA_W5.md`](docs/QA_W5.md).

## Documentation

| | |
|---|---|
| [docs/README.md](docs/README.md) | Index of all documentation |
| [docs/research/README.md](docs/research/README.md) | Research methodology, evidence classes, study catalog, corrections |
| [docs/architecture/](docs/architecture/OVERVIEW.md) | Components, data flow, RPC layer, support matrix |
| [docs/development/](docs/development/GETTING_STARTED.md) | Setup, configuration, tests, troubleshooting |
| [SECURITY.md](SECURITY.md) | Key handling, threat model, how to report a vulnerability |
| [CHANGELOG.md](CHANGELOG.md) | Release history; binaries on the GitHub Releases page |

## Contributing

Contributions are welcome: protocol adapters, new chains, research reproductions, tests. Start with
[CONTRIBUTING.md](CONTRIBUTING.md). Please report security issues privately as described in
[SECURITY.md](SECURITY.md).

## License

[MIT](LICENSE). Built with AI assistance (Claude) under the author's direction; research questions, data runs and
conclusions are the author's. Research and tooling only: no warranty, not financial advice.
