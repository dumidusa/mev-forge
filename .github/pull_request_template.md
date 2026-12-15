## What and why

<!-- What does this change do, and what problem does it solve? Link the issue if there is one. -->

## How it was tested

<!-- Commands you ran and their result, e.g. `make check`, `forge test`, a dry run. -->

## Checklist

- [ ] `make check` passes (gofmt, go vet, go test -race, Python tests)
- [ ] `forge test` passes, if Solidity changed
- [ ] New numbers carry evidence labels and say GROSS or NET
- [ ] New on-chain constants are verified (keccak for topics/selectors, a source for addresses)
- [ ] No keys, RPC URLs with keys, or `.env` content in the diff, logs or screenshots
- [ ] Nothing new can send a transaction outside the existing live gates
- [ ] Docs updated if behaviour or commands changed
