# Security policy

MEV-Forge can sign and send transactions that move real funds. Security reports are taken seriously.

## Reporting a vulnerability

**Do not open a public issue for a vulnerability.** Use GitHub's private reporting instead:
repository **Security** tab → **Report a vulnerability** (GitHub private vulnerability advisories).

Please include the affected file or component, the commit, steps to reproduce, and the impact you expect. You
should get an acknowledgement within 7 days. This is a single-maintainer research project: there is no bug
bounty, and fixes are best effort.

In scope: the Go bot (`cmd/`, `internal/`), the contracts in `contracts/src/`, the Docker setup, and anything that
could leak keys or send an unintended transaction. Out of scope: third-party protocols the bot interacts with
(report those to the protocol), and losses from running the bot live (see the disclaimer in the README).

## Threat model (what the code defends against)

| Asset | Risk | Defence in the code |
|---|---|---|
| Bot / lane private keys | theft from disk, logs, or the repo | encrypted keystores (geth / `cast wallet` format), password only from an env variable; `signer.Load` refuses key files inside the repository; `Signer` prints its address, never the key |
| Owner funds | a stolen bot key drains the contract | profit goes to a separate OWNER address inside the same transaction; the bot key can only call the contract's liquidation entry points (`contracts/src/Liquidator.sol`, internal audit A1 in `docs/AUDIT_2026-11.md`) |
| RPC API keys | leaked through error messages, logs, dashboards | keys live only in env URLs; `internal/eth` strips URLs from transport errors at the source; dashboards show provider labels only; tested in `internal/eth/secret_test.go` |
| Wrong chain | a transaction signed for one chain replayed or sent on another | EIP-155 chain ID in every signature; the RPC's `eth_chainId` is checked against the config before any live send |
| Unintended sends | a dry run or test that sends | dry run is the default; live needs `-live`, `-confirm-live <chain>` typed on purpose, a modules file with `"live": true`, caps under hard ceilings, a deployed contract and a funded key; a live config in a dry run is refused |
| Runaway losses | repeated reverts or overpaying | per-day loss and gas caps, a revert budget and a persistent kill switch (`data/modules_state_<chain>.json`) that survives restarts |
| Contract misuse | re-entrancy, flash-loan callback abuse | callback caller checks and stage locks; Foundry unit, invariant and mainnet-fork tests; Slither findings reviewed in `deployments/` notes |

## Operating safely

- Keep keystores **outside** the repository (e.g. `~/mev-keys`, mode 700). `.gitignore` also blocks `.env*`,
  `*.key` and `keystore*/` as a second line of defence.
- Never paste a private key or RPC URL into an issue, log excerpt or screenshot.
- Use a dedicated, minimally funded hot wallet for the bot. Never reuse a wallet that holds other funds.
- Run new configurations as a dry run first; the live gates exist to be passed deliberately.

## Known limitations

- The contracts have had an internal review only (`docs/AUDIT_2026-11.md`), not an external audit.
- Dependencies (Go modules, Foundry's forge-std) are pinned by `go.sum` and a version tag but not otherwise vetted.
