# contracts — W4 (Foundry)

Rules: `docs/DEFI_CONTRACT_GUIDELINES.md` (learn order §12). Nothing here is deployed yet.

| Step | File | What it proves |
|---|---|---|
| W4.1 | `test/ReadMorpho.t.sol` | fork Base at block 52,859,966; Morpho getters == raw storage slots (market, params, position) |

## Run (Mac, once)

    curl -L https://foundry.paradigm.xyz | bash
    foundryup
    cd contracts
    forge install foundry-rs/forge-std --no-git

## Run the tests (ALCHEMY_KEY from your env, never in a file)

    cd contracts
    forge test -vv

`-vv` prints the `console.log` lines (collateral token, oracle, price, utilization).
