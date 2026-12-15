# Changelog

Format: [Keep a Changelog](https://keepachangelog.com/en/1.1.0/). Versions follow [Semantic Versioning](https://semver.org/);
before 1.0.0 any minor version may change behaviour.

## [0.1.0] - 2026-12-15

First release with binaries and curated notes. 413 commits since `V0.0.1` (2026-10-13, research platform only);
`V0.0.2` was a snapshot of the same work without binaries (see below).

### Added
- **`liqbot`**, a Morpho Blue liquidation bot for Base: exact in-memory state of borrowers, oracles and rates,
  detection by liquidation price, M1 sizing against DEX depth, exact local Uniswap V3 / Slipstream quotes,
  safety Runner (daily loss and gas caps, revert budget, persistent kill switch), dry run by default.
- Base **validity transactions** (parked in the sequencer on a storage predicate) with lanes and preemption;
  end-to-end test on Base mainnet (`results/34-validity-e2e`).
- Contracts (Foundry): `Liquidator.sol` (flash loan → liquidate → swap → repay, profit to OWNER in the same tx),
  `EthBackrun.sol` (MEV-Share backrun), `HyperArb.sol`; unit, invariant and mainnet-fork tests.
- Other commands: `backtest` (replay past blocks through the real detector), `drill` (live code path on an anvil
  fork with injected RPC faults), `mevshare-dry` (Ethereum MEV-Share backrun), `hyper-arb` (HyperEVM dry run),
  `doctor`, `latency`, `healthcheck`, `version`.
- RPC layer: per-client rate limiter with urgent/bulk queues, provider pool, fallback RPC, optional hedged reads,
  ranged log following, benching of throttled or exhausted endpoints, URL redaction.
- Read-only dashboard (`/dash`) and Prometheus metrics; webhook alerts.
- About 50 research studies in `results/` (lending liquidations, oracle auctions, arbitrage, backruns, intents,
  flash-loan census) and a research catalog with evidence classes and corrections (`docs/research/`).
- Documentation: architecture overview, RPC layer, support matrix, developer guide, security policy, contributing
  guide, code of conduct, issue forms and pull request template.
- CI: gofmt + go vet, `go test -race`, Python tool tests, Markdown link check, `forge test`, Docker build.
- Release workflow: builds `liqbot` for linux/darwin × amd64/arm64 and `mevsim` for linux/amd64 on every `v*` tag.

### Changed
- License: proprietary → **MIT** (code, docs and Solidity SPDX headers).
- Go 1.24.7 → **1.27.5**; go-ethereum 1.17.11, coder/websocket 1.8.16, go-sqlite3 1.14.54.
- Docker: distroless non-root image (~24 MB), BuildKit caches, OCI labels, `HEALTHCHECK`; Compose service
  hardened (read-only filesystem, all capabilities dropped, `no-new-privileges`, memory/CPU/PID limits).
- Live risk settings after the 2026-12-04 revert: `revert_gas` 550k, `slip_bps` 150, bid floor/cap 6.5/8 gwei.

### Fixed
- Position cache (`internal/snapcache`): fsync before rename and unique temp files, so a crash cannot leave an
  empty cache.
- `.gitignore` now blocks `.env.*` backups and keystores.
- forge-std pinned to v1.10.0 (the tests use `vm.cool`, added in v1.9.7).

### Known limitations
- Live result on Base (2026-11-11 to the December pause): 61 transactions, 0 won, 3 reverted, **−$29.67**.
  Most liquidation value on Base goes through Chainlink SVR oracle auctions; see `docs/research/README.md`.
- Contracts have had an internal review only, no external audit.
- Not production-ready software; not financial advice.

## [0.0.2] - 2026-12-15

Snapshot of `main` at `9dcaafd`, created from the GitHub web UI with auto-generated notes and no binaries.
It contains everything listed under 0.1.0 except the release workflow and the `liqbot version` command.

## [0.0.1] - 2026-10-13

Initial research platform: V2 arbitrage simulator (`mevsim`), pre-liquidation scanner, HyperSync client and the
first Python scanners.

[0.1.0]: https://github.com/dumidusa/mev-forge/compare/V0.0.2...v0.1.0
[0.0.2]: https://github.com/dumidusa/mev-forge/releases/tag/V0.0.2
[0.0.1]: https://github.com/dumidusa/mev-forge/releases/tag/V0.0.1
