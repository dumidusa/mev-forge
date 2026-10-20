# contracts — W4 liquidation executor (Foundry)

Rules: `docs/DEFI_CONTRACT_GUIDELINES.md` (learn order §12, test list §10). **Nothing is deployed.**

## What `src/Liquidator.sol` does

```text
bot (liqbot) ──liquidateMorpho(market, borrower, seized, minProfit, deadline, route)──► Liquidator
                                                                                          │
   Morpho.liquidate ──► collateral arrives ──► onMorphoLiquidate ──► sell it along `route` │
   (no flash loan: Morpho pays first)          (CL pool callback / Aerodrome V2)            │
   Morpho pulls repaidAssets ◄──────────────────────────────────────────────────────────────┘
   profit = loan-token balance after − before  ≥ minProfit   else REVERT (we lose only gas)

liquidateAave: Morpho.flashLoan(debt, fee 0) ► Aave.liquidationCall ► sell collateral ► Morpho takes the loan back
```

| Rule (guidelines) | How |
|---|---|
| only the bot starts, only the owner sweeps (§2) | immutable `BOT`, `OWNER` (must differ) |
| callbacks only from the real caller AND only while our call runs (§2) | `msg.sender == MORPHO` / `== expectedPool` + transient `stage` |
| never lose money (§3) | balance before/after + `minProfit`, `deadline`; saved profit can never pay a bad liquidation (test) |
| weird tokens (§4) | no-return tokens OK (USDT style), approve via 0 first; fee-on-transfer collateral reverts (skip) |
| no stored config, no proxy, no delegatecall (§1) | addresses immutable; route = calldata from the bot |
| gas (§8, W4.7) | no approve per tx (one-time max to Morpho/Aave only), no profit transfer per tx (sweep later), transient storage, direct pool swaps (no router) |

Route = hops of 41 bytes: `pool (20) | flags (1) | tokenOut (20)`; flags bit0 = tokenIn is token0, bit1 = Aerodrome V2 pool
(else Uniswap V3 / Slipstream CL pool). The last tokenOut must be the loan (debt) token.

## Tests

| Suite | Runs | Proves |
|---|---|---|
| `Liquidator.t.sol` (28) | offline, mocks that follow each protocol's real call order | money path (1 and 2 hops, shares mode, USDT-style), never-lose rules, 9 attack tests that must fail, Aave path + close factor, 256-run fuzz: profit is exactly sale − repay |
| `ReadMorpho.t.sol` (4) | fork, block 52,859,966 | Morpho getters == raw storage slots (the validity-tx predicate slots) |
| `ReplayMorpho.t.sol` | fork, before each real winner's tx | our contract liquidates the same borrower for the same seizedAssets: Morpho takes **exactly** the winner's repaidAssets; our profit and gas vs the winner |

Coverage (offline suite): **100% lines, statements, branches, functions** of `Liquidator.sol`.

Slither 0.10.4 (17 results), triage:

| Finding | Verdict |
|---|---|
| sweep `to` lacks zero check | **fixed** (reverts) |
| reentrancy (state written after external calls: `stage`, `expectedPool`) | by design: entry needs `stage == IDLE` + `BOT`; callbacks need the exact caller + stage; tests `test_attack_*` |
| unused return of `Morpho.liquidate` | by design: profit is measured by balances (§3) |
| divide-before-multiply (`route.length / HOP * HOP`) | intended: checks the route is whole hops |
| block.timestamp, assembly, low-level calls, naming | informational (deadline; route decoding; SafeERC20-style calls; immutables in CAPS) |

## Run (Mac, once)

    curl -L https://foundry.paradigm.xyz | bash
    foundryup
    cd contracts
    forge install foundry-rs/forge-std --no-git

## Run the tests (ALCHEMY_KEY from your env, never in a file)

    cd contracts
    forge test -vv

Fork replay of real liquidations (writes `test/fixtures/replays.json`, not in git):

    cd ..
    python3 tools/w4_replay_cases.py --n 25
    cd contracts
    forge test --match-contract ReplayMorpho -vv

`make research` (full) runs all of this too.
