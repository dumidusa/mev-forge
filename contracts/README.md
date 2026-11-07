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
liquidateMorphoBatch (W5.1e): Morpho.flashLoan(loanToken, fee 0) ► liquidate up to 32 borrowers of ONE market (a borrower a rival already took is skipped) ► sell ALL the new collateral once ► Morpho takes the loan back
```

| Rule (guidelines) | How |
|---|---|
| only the bot starts, only the owner sweeps (§2) | immutable `BOT`, `OWNER` (must differ) |
| callbacks only from the real caller AND only while our call runs (§2) | `msg.sender == MORPHO` / `== expectedPool` + transient `stage` |
| never lose money (§3) | balance before/after + `minProfit`, `deadline`; saved profit can never pay a bad liquidation (test) |
| weird tokens (§4) | no-return tokens OK (USDT style), approve via 0 first; fee-on-transfer collateral reverts (skip) |
| no stored config, no proxy, no delegatecall, holds nothing (§1) | addresses immutable; route = calldata from the bot; profit to OWNER in the same tx |
| gas (§8, W4.7) | no approve per tx (one-time max to Morpho/Aave only), transient storage, direct pool swaps (no router), route read from calldata; profit IS sent to OWNER each tx (~10k gas, the price of holding nothing — review finding 3) |

Route = hops of 41 bytes: `pool (20) | flags (1) | tokenOut (20)`; flags bit1 = Aerodrome V2 pool (else Uniswap V3 /
Slipstream CL pool). The swap direction is computed on-chain (pools sort their tokens). The last tokenOut must be the loan
(debt) token. Only the collateral this call received is sold; a CL pool must take exactly what we offer.

## Tests

| Suite | Runs | Proves |
|---|---|---|
| `Liquidator.t.sol` (31) | offline, mocks that follow each protocol's real call order | money path (1 and 2 hops, shares mode, USDT-style), never-lose rules, 9 attack tests that must fail, Aave path + close factor, 256-run fuzz: profit is exactly sale − repay |
| `ReadMorpho.t.sol` (4) | fork, block 52,859,966 | Morpho getters == raw storage slots (the validity-tx predicate slots) |
| `ReplayMorpho.t.sol` | fork, before each real winner's tx | our contract liquidates the same borrower for the same seizedAssets: Morpho takes **exactly** the winner's repaidAssets; our profit and gas vs the winner |

Coverage (offline suite): **100% lines, statements, branches, functions** of `Liquidator.sol`.

### Fresh-eyes review (separate agent, 2026-10-20) — all fixed

| # | Finding | Fix | Test |
|---|---|---|---|
| 1 | **CRITICAL** `MAX_SQRT_PRICE_LIMIT` was ABOVE TickMath `MAX_SQRT_RATIO` → every oneForZero CL hop reverts ("SPL"); I had written the constant from memory | value copied from Uniswap/Slipstream `TickMath.sol`; mock now enforces the bounds | `test_morpho_oneForZeroCL_forced` (fails with the old value: proven) |
| 2 | **HIGH** the whole collateral balance was sold (incl. saved tokens) → fake profit, minProfit bypass | sell only `balance − balanceBefore` (transient) | `test_morpho_sellsOnlyNewCollateral` |
| 3 | **HIGH** (bot key leak) a fake pool in the route could drain saved tokens | profit sent to OWNER in the same tx (contract holds nothing, §1) + a pool is paid at most what we offered | `test_attack_poolAsksMoreThanItGot`, `assertEmpty()` everywhere |
| 4 | LOW swap direction taken from route flags | computed on-chain: `tokenIn < tokenOut` | all CL tests |
| 5 | LOW partial fill left collateral here | revert `PartialFill` | `test_revert_partialFill` |
| 6 | INFO route copied to memory twice | route passed as callback calldata; tokens in transient storage | gas |
| — | the replay test hid failing routes in `try/catch` | each failing route is printed with its reason | `ReplayMorpho` |

Lesson (written down): every constant / address / interface comes from the source file, never from memory —
and every test double enforces the same checks as the real contract.

Slither 0.10.4 (18 results), triage:

| Finding | Verdict |
|---|---|
| sweep `to` lacks zero check | **fixed** (reverts) |
| Aave inputs lack zero checks | safe: a zero token address reverts in `_balance` (`TokenCall`); bot input |
| reentrancy (state written after external calls: `stage`, `expectedPool`) | by design: entry needs `stage == IDLE` + `BOT`; callbacks need the exact caller + stage; tests `test_attack_*` |
| unused return of `Morpho.liquidate` | by design: profit is measured by balances (§3) |
| divide-before-multiply (`route.length / HOP * HOP`) | intended: checks the route is whole hops |
| block.timestamp, low-level calls, naming | informational (deadline; SafeERC20-style calls; immutables in CAPS) |

Batch tests (`test/LiquidatorBatch.t.sol`, 10 tests, offline, hand numbers: 3 borrowers x (3,000 - 2,700) = 900 USDC; 41/41 pass 2026-10-28, batch of 10 = 350,523 gas vs 10 singles 1,647,182 on mocks):
3 borrowers · one already taken (skipped) · shares mode · flash too small (the last one skipped) · nothing
liquidatable · low profit · bounds 0 / 33 / zero flash · only BOT · deadline · bad route · flash-callback guard ·
gas of a batch of 10 vs 10 singles (logged).

## Run (Mac, once)

    curl -L https://foundry.paradigm.xyz | bash
    foundryup
    cd contracts
    forge install foundry-rs/forge-std --no-git

## Run the tests (keys from your env, never in a file)

    cd contracts
    forge test -vv

The 3 fork tests (ReadMorpho, ReplayMorpho, ValidityReplay) need an ARCHIVE Base RPC in `BASE_FORK_RPC`
(2026-11-07: no longer Alchemy-only):

    export BASE_FORK_RPC="https://base-mainnet.g.alchemy.com/v2/$ALCHEMY_KEY"   # Alchemy (archive on the free plan)
    export BASE_FORK_RPC="$BASE_RPC_URL"                                         # or dRPC / another archive provider
    forge test --match-contract 'ReadMorpho|ReplayMorpho|ValidityReplay' -vv

Without it only these 3 fail (offline tests need no RPC).

Fork replay of real liquidations (writes `test/fixtures/replays.json`, not in git):

    cd ..
    python3 tools/w4_replay_cases.py --n 25
    cd contracts
    forge test --match-contract ReplayMorpho -vv

`make research` (full) runs all of this too.
