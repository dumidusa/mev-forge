# Architecture overview

This page is the map. The step-by-step walk through one block is in [`docs/SYSTEM.md`](../SYSTEM.md); the RPC
layer is in [RPC.md](RPC.md); what is implemented per chain and protocol is in
[SUPPORT_MATRIX.md](SUPPORT_MATRIX.md).

## 1. Two halves

| | Research | Execution |
|---|---|---|
| Language | Python 3 (standard library only) | Go 1.27, Solidity 0.8.28 |
| Entry points | `tools/*.py`, `make research-*` | `cmd/liqbot` (bot, dry runs, backtest), `cmd/mevsim` (V2 simulator) |
| Input | archive RPC, Envio HyperSync, Blockscout, BigQuery (optional), DefiLlama (price cross-check) | live RPC pool, HyperSync (discovery), Base sequencer |
| Output | `results/<NN-study>/README.md` + report | dry-run decisions, sent transactions, `results/10-detect-live/`, `data/pnl_<chain>.csv` |
| Side effects | none (read-only) | none unless `-live` and every safety gate passes |

Research decides *what* the bot does (which markets, which bid, which caps). The bot never reads research
output at runtime, except a few config files written from studies (e.g. `data/auction_markets_base.json`).

## 2. Execution pipeline (`liqbot detect`)

```text
   ┌────────────┐   heads + ranged logs    ┌──────────────────────────┐
   │ RPC pool   │ ───────────────────────► │ follower                 │  reorg + gap handling
   │ (eth pkg)  │ ◄─── reads (multicall) ─ │ (chain, ingest)          │
   └────────────┘                          └────────────┬─────────────┘
                                                        │ logs of tracked contracts
                                                        ▼
   ┌──────────────────────────────────────────────────────────────────────────────┐
   │ exact state, all in memory                                                     │
   │  morphosync   borrowers per market (shares, collateral)                         │
   │  aavesync     Aave V3 users (scaled debt, e-mode)                               │
   │  oraclesync   every market's oracle answer, SVR feeds                           │
   │  rates (IRM)  borrow rate so interest accrues between events                    │
   │  index        borrowers sorted by liquidation price  → range lookup, no scan    │
   └────────────────────────────────────┬──────────────────────────────────────────┘
                                        │ price moved / position changed
                                        ▼
   ┌───────────────────────────┐   ┌─────────────────────────────┐   ┌─────────────────────────┐
   │ detect: who is (or will   │──►│ M1 module (strategy core)    │──►│ Runner (safety)          │
   │ be) liquidatable          │   │ plan size to DEX depth,      │   │ daily loss / gas caps,   │
   │ (liq package, uint256)    │   │ quote the sale (dexquote,    │   │ kill switch, revert      │
   └───────────────────────────┘   │ clmm local book), bid        │   │ budget, dry-run default  │
                                   └─────────────────────────────┘   └────────────┬────────────┘
                                                                                   │ live only
                                                                                   ▼
                                     ┌────────────────────────────────────────────────────────┐
                                     │ signer (keystore) → sender (normal tx)                  │
                                     │                   → validity lanes (parked in sequencer)│
                                     │ receipts → pnl ledger, monitor (/metrics, /dash, alerts)│
                                     └────────────────────────────────────────────────────────┘
```

| Stage | Packages | Notes |
|---|---|---|
| RPC + data | `internal/eth`, `internal/multicall`, `internal/hypersync`, `internal/chain`, `internal/ingest` | see [RPC.md](RPC.md) |
| Protocol state | `internal/protocols/{morpho,aave}`, `internal/morphosync`, `internal/aavesync`, `internal/oraclesync`, `internal/oracle` | restart resumes from a proven cache (`internal/snapcache`) |
| Decision | `internal/liq`, `internal/strategy`, `internal/modules/liquidation`, `internal/bid`, `internal/dexquote`, `internal/clmm` | exact integer math on the hot path; floats only as a pre-filter |
| Safety | `internal/strategy` (Runner, caps), `config/<chain>_modules*.json` | every gate has a test ([QA_W5.md](../QA_W5.md)) |
| Sending | `internal/signer`, `internal/sender`, `internal/validity`, `internal/liqtx` | chain ID checked before any send |
| Observability | `internal/monitor`, `cmd/liqbot/dash*.go` | Prometheus `/metrics`, read-only dashboard, webhook alerts |
| Contracts | `contracts/src/Liquidator.sol`, `EthBackrun.sol`, `HyperArb.sol` | Foundry tests incl. mainnet-fork replays |

## 3. Strategy lifecycle

```text
 idea card ──► study (tools/, results/NN) ──► verdict ──► module (OFF by default) ──► dry run ≥ 1 week
 docs/IDEAS.md    evidence-labelled numbers     ✅ / ⚠️ / ❌       own cap + kill switch       │
                                                                                            ▼
                                       paused / dropped ◄── stop rule hit ◄── tiny live (capped)
```

A module only goes live when it is dry-run tested, capped, and the study says the money is reachable for a new
participant, not just present on chain. The decision rules are in [`docs/STRATEGY.md`](../STRATEGY.md).

## 4. Concurrency model

One goroutine follows the chain and owns the state; detection results go to worker goroutines over channels
(quoting, simulation, sending), so a slow RPC call never blocks block processing. Every long-running loop takes
a `context.Context` and stops on cancel; `SIGTERM` writes the run report before exit (Docker `stop_grace_period`
30 s). The full test suite runs under `go test -race` in CI. Details: [`docs/SYSTEM.md` §4](../SYSTEM.md).

## 5. Configuration

| File | Holds | Secrets? |
|---|---|---|
| `config/<chain>.json` | chain ID, block time, contract addresses with where each was verified | no |
| `config/<chain>_modules*.json` | module limits: caps, bid floor/cap, revert budget, `live` flag | no |
| `.env` (from `.env.example`) | RPC URLs (they contain API keys), HyperSync token, webhook | **yes, never committed** |
| key files outside the repo | encrypted keystores for the bot / lanes | **yes**, see [SECURITY.md](../../SECURITY.md) |

A modules file with `"live": true` is refused by a run without `-live`, and the other way round, so a dry-run
config can never send and a live config can never run silently in dry mode.
