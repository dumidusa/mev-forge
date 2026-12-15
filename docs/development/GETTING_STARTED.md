# Developer guide

Everything here runs without contacting the maintainer. Commands are run from the repository root.

## 1. Requirements

| Tool | Version | Needed for |
|---|---|---|
| Go | 1.27.5 (from `go.mod`; `GOTOOLCHAIN=auto` fetches it) | bot, simulator, all Go tests |
| Python | 3.10+, standard library only | research scanners and their tests |
| Docker + Compose v2 | optional | containerised dry run |
| Foundry (`forge`) | optional | Solidity tests; contracts pin solc 0.8.28 |
| RPC access | optional | anything that reads a live chain |

## 2. Build and test (offline)

```bash
make build      # bin/mevsim and bin/liqbot
make test       # all Go tests, offline (fake RPC servers, recorded fixtures)
make pytest     # all Python tool tests, offline
make check      # gofmt + go vet + go test -race + Python tests  (= CI)
```

Offline example, no keys:

```bash
./bin/mevsim evaluate --scenario examples/synthetic_two_pool.json
```

It prints each route's optimal loan size, gross and net profit, and labels every number
(`RECONSTRUCTED`, `ASSUMED`, `ESTIMATED`) together with what the model does **not** cover.

## 3. Configuration

```bash
cp .env.example .env && chmod 600 .env
```

| Variable | Used by | Notes |
|---|---|---|
| `ALCHEMY_KEY` | default Base RPC when no URL is set | |
| `BASE_RPC_URL`, `BASE_WS_URL` | bot | any provider; the URL contains the key, so it is never printed |
| `RPC2_URL` | bot fallback | e.g. the public `https://mainnet.base.org` |
| `RANGE_RPC_URL` | ranged log following | optional separate key |
| `ENVIO_API_TOKEN` | HyperSync (market discovery, history) | required for `detect` and most research |
| `ALERT_WEBHOOK` | alerts (Discord/Slack) | optional |
| `BASE_RPC_POOL` (`<CHAIN>_RPC_POOL`) | extra endpoints | optional, comma-separated; overflow-only by default (`-rpc-pool-overflow`) |

Chain configs (`config/<chain>.json`) hold only public addresses, each with the source it was verified from.
Module limits live in `config/<chain>_modules*.json`. Never put keys in either.

## 4. Running the bot (dry run)

```bash
./bin/liqbot doctor                    # read-only readiness check: env, RPC, HyperSync, contracts, topics
./bin/liqbot detect -modules m1        # follow Base, keep state exact, decide; never sends
```

The first start discovers all markets and borrowers through HyperSync and can take several minutes; later
starts resume from `data/*_positions.json` after proving the cache against the chain.

Docker (same dry run, hardened container, dashboard on `http://127.0.0.1:9108/dash`):

```bash
docker compose up -d --build
docker compose ps          # (healthy) once /metrics answers
docker compose logs -f
docker compose down
```

Backtest past blocks through the real detector, without sending: `make backtest` then
`make backtest ARGS=-offline` (see [`results/55-backtest`](../../results/55-backtest/)).

Live sending is intentionally not part of this guide. It needs encrypted keys, a deployed contract and several
explicit flags; see [SECURITY.md](../../SECURITY.md) and [`docs/W6_DAY1.md`](../W6_DAY1.md).

## 5. Research runs

Each `make research-<name>` target runs one study and writes `results/<NN-study>/`. Studies need
`ENVIO_API_TOKEN` and/or an archive RPC; some only use free public endpoints. See the
[research catalog](../research/README.md) for what each study measures and how to reproduce it.

## 6. Contracts

```bash
cd contracts
forge install foundry-rs/forge-std@v1.10.0 --no-git   # once; lib/ is git-ignored
forge test                                           # unit + invariant; fork tests need an archive RPC
```

Fork tests read `BASE_FORK_RPC`, `ETH_FORK_RPC` or `HYPEREVM_FORK_RPC` (archive endpoints) from the environment
and are skipped without them. In
environments where the solc binary cannot be downloaded, `tools/forge_cloud.sh` uses the official solcjs build
of the same compiler version.

## 7. Repository layout

```text
cmd/liqbot/        bot, dry runs, backtest, drills, dashboards
cmd/mevsim/        V2 arbitrage simulator, historical scanner, pre-liquidation scanner
internal/          libraries (one concern per package; see docs/architecture/OVERVIEW.md)
contracts/         Solidity (Foundry): Liquidator, EthBackrun, HyperArb + tests
config/            chain configs and module limits (public data only)
tools/             Python research scanners and their tests
results/<NN-*>/    one folder per study: README (method, limits, result) + report
docs/              documentation (index: docs/README.md)
examples/          offline inputs
```

## 8. Troubleshooting

| Symptom | Cause | Fix |
|---|---|---|
| `env ENVIO_API_TOKEN is not set` | discovery needs HyperSync | set it in `.env` |
| `m1 live = true in the modules file, but detect was not started with -live` | a live modules file in a dry run | use `config/base_modules.json` or `config/base_modules_w6dry.json` |
| `refusing to go live, N gate(s) failed` | a live safety gate | read each listed gate; nothing was sent |
| many `429` lines, slow start | free RPC rate limit | lower `-rps`, add `BASE_RPC_POOL` endpoints, or use `-range-blocks` |
| dashboard "connection refused" through ssh | the process listens on 9108 inside the host | `ssh -L 9108:127.0.0.1:9108 <host>` |
| Docker build `x509: certificate signed by unknown authority` | a TLS-intercepting proxy on your network | add the proxy CA to the build (corporate networks only) |
| `go test` fails only with `-race` | a real data race | report it: the suite is race-clean as of 2026-12-15 |
