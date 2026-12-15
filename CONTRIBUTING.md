# Contributing to MEV-Forge

Thanks for your interest. This project values correct numbers over impressive ones; contributions are judged the
same way.

## Ground rules

1. **No invented numbers.** Every dollar or latency figure in code comments, docs or results carries an evidence
   label (`OBSERVED`, `EXACT`, `ESTIMATED`, `ASSUMED`, `UPPER`) and says GROSS or NET.
   See [docs/research/README.md](docs/research/README.md).
2. **No secrets.** Never commit keys, RPC URLs with keys, `.env` files or keystores. Keys come from the
   environment only. Review your diff for URLs before pushing.
3. **No front-running or sandwiching of users.** Liquidations, backruns of already-public state, and arbitrage
   only. Contributions that harm ordinary users will be declined.
4. **Dry run by default.** Nothing may send a transaction without the explicit live gates.
5. **Verify on-chain constants.** Every event topic and function selector is checked with keccak, and every
   address in `config/` states where it was verified.

## Setup

See the [developer guide](docs/development/GETTING_STARTED.md). Before opening a pull request:

```bash
make check                     # gofmt, go vet, go test -race, Python tests (same as CI)
cd contracts && forge test     # if you touched Solidity
python3 tools/check_links.py   # if you touched docs
```

## What to contribute

| Area | Good first contributions | Bigger contributions |
|---|---|---|
| Research reproductions | Re-run a study whose folder has only a README (list in [docs/research](docs/research/README.md#6-reproducibility-status-and-gaps)) with an explicit block range, and commit its `.txt` report | Pin block ranges in scanners that default to "last N days" |
| Tests | Packages without tests: `cmd/mevsim`, `internal/dbcompare`, `internal/validate`; raise `cmd/liqbot` coverage (27 %) around flag parsing and gates | Property / fuzz tests for new math (see `results/42-fuzz`) |
| Protocol adapters | Aave V3 liquidation module (positions are already tracked on Base) | A new lending protocol behind the same Detect → Simulate → Build interface |
| Networks | A `config/<chain>.json` with verified addresses + a `doctor` pass | Chain #2 for the liquidation bot (HyperEVM config exists) |
| Execution | Lower gas per liquidation (study 59: ours 1.0 M vs a winner's 392 k) | Batched liquidations per transaction |
| Documentation | Fix anything this repo states that the code does not do | Diagrams for packages not yet covered |

Please open an issue before large changes so the approach can be agreed first.

## Adapter and protocol changes

A new adapter or protocol integration must come with:

- an offline test using hand-computed numbers (no network in `go test`),
- the source of every constant (docs link, verified contract, or keccak of the signature),
- a note of how the behaviour differs per chain (oracle type, auction, ordering rules),
- compliance with [docs/DEFI_CONTRACT_GUIDELINES.md](docs/DEFI_CONTRACT_GUIDELINES.md) and
  [docs/ENGINEERING_GUIDELINES.md](docs/ENGINEERING_GUIDELINES.md).

## Research contributions

A new study goes in `results/<NN-name>/` with a README that states: question, data source, chains and block
range, method, assumptions, limitations, result with evidence labels, and the exact command to reproduce. Add its
make target to the `Makefile` and to `tools/research_all.sh`, and add an offline test (`tools/test_<name>.py`) for
its parsing and math. Large CSVs stay git-ignored; commit the README and the text report.

## Commits and pull requests

- One logical change per pull request; describe what changed, why, and how it was tested.
- Keep the existing style: Go with `gofmt`, Python standard library only, Solidity 0.8.28.
- Do not reformat or rewrite unrelated code.

By contributing you agree that your contribution is licensed under the [MIT License](LICENSE) and that you will
follow the [Code of Conduct](CODE_OF_CONDUCT.md).
