# Phase 0 — ready to build (before Week 1)

Goal: prove that everything Week 1 stands on is real and working, **on your Mac**, before writing bot logic.
Nothing here sends a transaction or costs money.

```text
config/base.json ──► liqbot doctor ──► PASS / WARN / FAIL per check
   addresses +            │
   where verified         ├─ machine     go version, foundry
                          ├─ keys        ALCHEMY_KEY, ENVIO_API_TOKEN set? (values never printed)
                          ├─ RPC         chain id = 8453, latency p50/p95, head not stale
                          ├─ contracts   code exists; Aave provider.getPool()/getPriceOracle() = config
                          ├─ HyperSync   height, lag vs RPC
                          ├─ topics      every Morpho + Aave event topic seen in real logs
                          └─ new blocks  time between heads, delay after block timestamp
```

## Run

```bash
go build -o bin/liqbot ./cmd/liqbot
./bin/liqbot doctor                      # ~1 min (1 day of logs + 20 s block watch)
./bin/liqbot doctor --window 500000      # if a rare event (Liquidate, CreateMarket) shows WARN 0 logs
```

## Exit criteria (Phase 0 is done when)

| # | Check | Pass rule |
|---|---|---|
| 1 | keys | both set |
| 2 | RPC | chain id 8453; head < 10 s behind wall clock |
| 3 | contracts | all have code; provider answers = config |
| 4 | topics | every tracked topic seen ≥ 1 time (use a bigger `--window` for rare ones) |
| 5 | untracked topic0 | each INFO line looked at: do we need that event for positions? |
| 6 | latency | p50/p95 numbers written into results (baseline for Week 1) |
| 7 | tests | `go test ./...` green |

## What was verified, and how

| Item | Source | Second check |
|---|---|---|
| Morpho Blue events | morpho-org/morpho-blue `EventsLib.sol` | keccak in Go = keccak in pycryptodome; Liquidate = topic from study 02 (OBSERVED) |
| Aave V3 Pool events | aave-dao/aave-v3-origin `IPool.sol` | same; LiquidationCall = topic from study 04 (OBSERVED) |
| Aave Base addresses | bgd-labs/aave-address-book `AaveV3Base.sol` | doctor: provider.getPool() / getPriceOracle() on chain |
| Morpho Base address | Morpho docs; used in study 02 | doctor: code exists + topics seen |
