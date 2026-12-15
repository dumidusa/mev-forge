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
    forge install foundry-rs/forge-std@v1.10.0 --no-git   # pinned for reproducible builds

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

---

# HyperArb.sol: idea F step 2 (HyperEVM DEX arbitrage, Morpho flash, nothing deployed)

```text
bot ──arb(token, amountIn, minProfit, deadline, route)──► HyperArb
        Morpho.flashLoan(token, amountIn)  (fee 0)
          └► onMorphoFlashLoan: hop 1 (token → X) ─► hop 2 (X → token) [2..4 hops]
             approve Morpho exactly amountIn ─► Morpho pulls it back
        profit = balance after − before ≥ minProfit, else REVERT (only gas lost: ~$0.004 at 0.2 gwei)
        profit → OWNER in the same tx
```

| Rule (guidelines) | How |
|---|---|
| only the bot starts, only the owner sweeps (§2) | immutable `BOT`, `OWNER` (must differ; no extra bots) |
| callbacks: real caller AND our own call (§2) | `onMorphoFlashLoan`: `msg.sender == MORPHO` + transient `stage == ARB`; swap callbacks: `msg.sender == expectedPool`, once, at most what we offered |
| never lose money (§3) | balance before/after, `minProfit`, `deadline`, `CannotRepay` early revert |
| weird tokens (§4) | no-return tokens OK; exact approve to Morpho (pulled fully → allowance back to 0, USDT-style safe) |
| HyperEVM specifics (VERIFY) | Cancun opcodes (TSTORE/TLOAD, PUSH0, MCOPY) run on HyperEVM: eth_call of test init code (OBSERVED 2026-11-23) · callback names from each pool's bytecode: `uniswapV3SwapCallback` (PRJX, UltraSolid, Hybra clone impl `0xa421…`, CL 0x07e6, V3 0x2dc0), `hyperswapV3SwapCallback` 0xfa85398b (HyperSwap V3) · HyperSwap V2 fee 30 bps EXACT on 19/19 swaps |

Route = hops of 41 bytes `pool (20) | flags (1) | tokenOut (20)`; flags bit0 = Uniswap V2 fork pair (else a V3-style
CL pool); the last tokenOut must be the borrowed token.

| Suite | Runs | Proves |
|---|---|---|
| `HyperArb.t.sol` (26) | offline, mocks with the real call order (V2 pair with the real K check) | hand-computed profit 34,816,575 (CL → V2), both callback names, USDT-style token, saved tokens never count as profit, 9 attacks / re-entry that must fail, every error path, 256-run fuzz: profit == the V2 formula exactly |
| `HyperArbFork.t.sol` (4) | fork of HyperEVM (`HYPEREVM_FORK_RPC`), real Morpho + real pools | a whale swap opens a gap: CL→CL (HyperSwap V3 → PRJX) profit == the pools' own swap-and-revert quotes **to the wei** (24.25 USDC, 294k gas); CL→V2 (PRJX → HyperSwap V2) == quote + 30 bps hand formula to the wei (238k gas); no gap → revert; stranger → NotBot |

Coverage (offline suite): `HyperArb.sol` 98.9 % lines · 99.3 % statements · **100 % branches** · 100 % functions.

Slither 0.10.4 on HyperArb: 14 results, 0 real: divide-before-multiply = the route-length check · reentrancy-1/2/3 =
transient bookkeeping guarded by `stage` + `expectedPool` (re-entry test: Busy) · unused return = getReserves'
timestamp · timestamp = the deadline · low-level calls = the SafeERC20-style token calls · naming = immutables.

Run (cloud): `tools/forge_cloud.sh --match-contract HyperArb` · fork:
`HYPEREVM_FORK_RPC=https://rpc.hyperliquid.xyz/evm tools/forge_cloud.sh --match-contract HyperArbFork --rpc-url $HYPEREVM_FORK_RPC --fork-retries 12 --fork-retry-backoff 5000`.
The public node answers state reads at "latest" whatever block the fork pins (OBSERVED): fine for these equality
tests; an archive RPC pins one block properly.

Before deploy (guidelines §10): a fresh-eyes review of HyperArb.sol by a separate agent or person: NOT done yet.

# EthBackrun.sol: track #3 step 2 (Ethereum MEV-Share backrun, Morpho flash, NOT deployed yet)

```text
backrun(token, amountIn, minProfit, bid, maxBlock, route)       only BOT · only inside a bundle
  Morpho.flashLoan (fee 0) → hop 1 → hop 2 (Uniswap V3 / Uniswap V2 + Sushi) → repay
  profit ≥ bid + minProfit else REVERT (a reverting bundle tx = bundle dropped = $0)
  bid > 0 (WETH only): WETH.withdraw(bid) → block.coinbase (= our payment; MEV-Share refunds 90 % of it to the user)
  rest → OWNER
```

| Test | Result (2026-11-24, cloud session: forge 1.7.1 from npm + solcjs 0.8.28) |
|---|---|
| `EthBackrun.t.sol` offline, 22 tests (hand-computed profit 0.069011950850025248 WETH, bid split fuzz, every revert, re-entry, USDT-style, fee-on-transfer) | pass · lines 96.8 % · branches 92 % |
| `EthBackrunFork.t.sol` real Ethereum (Morpho, WETH9, Uniswap V3, Uniswap V2, Sushi): a whale swap, then the backrun | profit == the pools' own maths to the wei · bid reached coinbase in ETH · gas 308k (V3 0.3 % → Sushi) / 474k (V3 0.05 % → Uni V2, 100 WETH) |
| Slither | not run (its solc download is blocked in the cloud): run on the Mac before deploy |

    ETH_FORK_RPC=https://ethereum-rpc.publicnode.com tools/forge_cloud.sh --match-contract 'EthBackrun' -vv
