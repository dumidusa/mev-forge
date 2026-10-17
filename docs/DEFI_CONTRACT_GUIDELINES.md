# mev-forge — DeFi + smart contract guidelines (always apply, even if not asked)

Claude: Dumidu is new to Solidity and DeFi and trusts these rules. Apply all of them to every contract,
every protocol integration and every review — and explain the "why" briefly when a rule shapes the code.
Anything marked **VERIFY** must be checked in the contract source or official docs before use, never from memory.

---

## 1. Contract design: small, dumb, safe
- The contract **only executes**; all decisions (who to liquidate, how much, route, profit) are made off-chain in Go.
- One job per function: `liquidateMorpho(...)`, `liquidateAave(...)`, `sweep(...)`. No generic "call anything" function.
- **No upgradeable proxy** in v1. A new version = a new deployment. Fewer moving parts, fewer bugs.
- Protocol, router and token addresses = `immutable` or constructor args, never changeable by a call.
- **Holds no funds between transactions.** Profit is sent to the owner in the same tx (or swept often).
- Pin the compiler (`pragma solidity 0.8.x;` exact) and set the **EVM version supported by each chain**
  (PUSH0, transient storage) — **VERIFY** per chain, HyperEVM and others may differ from Ethereum.

## 2. Access control (the #1 way bot contracts get drained)
- `onlyBot` on every execute function (the hot wallet), `onlyOwner` on withdraw / config. Owner ≠ bot wallet.
- **Callbacks are entry points for attackers.** In every callback check BOTH:
  - `msg.sender == <the real protocol / flash-loan contract>` (immutable address), and
  - we started it: Aave `initiator == address(this)`; for others a lock flag set only by our own entry
    function (transient storage `tstore` or a storage flag), cleared at the end.
- Never decode a target address or calldata from callback data and call it blindly.
- Never `delegatecall`. Never `selfdestruct`. No `tx.origin` checks for auth.

## 3. Money flow checks inside every transaction
- Measure profit as **balance after − balance before** of the profit token (not from return values).
- `require(profit >= minProfit)` at the end → revert = we lose only gas, never capital.
- `deadline` / target block: `require(block.timestamp <= deadline)`, so a late tx does nothing.
- Every swap has `minAmountOut` computed off-chain with a safety margin.
- Use **SafeERC20** (`safeTransfer`, `forceApprove`): some tokens return no bool, USDT needs approve-to-0 first.
- Approve **exact amounts** just before use (or a fixed allowance to trusted immutable routers only); reset after.
- Reentrancy guard (transient-storage lock) on all external entry points.
- Rescue function: owner can sweep any ERC-20 and ETH stuck in the contract.

## 4. Token quirks (assume every token is weird until checked)
| Quirk | Risk | Rule |
| --- | --- | --- |
| Fee-on-transfer | receive less than sent | measure balances, skip if unexpected |
| Rebasing (stETH-like) | balance changes by itself | prefer wrapped versions (wstETH) |
| Missing return value (USDT) | `transfer` reverts in naive code | SafeERC20 |
| Approve race (USDT) | approve fails if not 0 | `forceApprove` |
| Blacklists / freezes (USDC, USDT) | contract funds frozen | keep balance ~0 |
| ERC-4626 / LP / PT tokens as collateral | need redeem before selling, may be illiquid | price + route checked off-chain; skip if no exit |
| Decimals 6 / 8 / 18 | 10^12 errors | always read `decimals()` |

## 5. Protocol rules (liquidation specifics) — VERIFY each in source
- **Morpho Blue:** `liquidate(marketParams, borrower, seizedAssets, repaidShares, data)` — set exactly ONE of
  seizedAssets / repaidShares; collateral is sent before the callback, repayment pulled after → no flash loan needed.
  Rounding favours the protocol; bad debt can be realised in the same call. Bonus (LIF) depends on LLTV.
- **Aave V3:** `liquidationCall(collateral, debt, user, debtToCover, receiveAToken=false)`; close factor
  (50% or 100% depending on health factor), per-asset liquidation bonus, a **liquidation protocol fee** taken
  from the bonus, eMode changes the parameters. Forks (HyperLend etc.) may change any of these.
- **Flash-loan sources:** Morpho `flashLoan` (fee 0), Balancer vault, Aave `flashLoanSimple` (premium),
  Uniswap V3 flash — choose the cheapest that has liquidity for that token. **VERIFY** fees at build time.
- Read the protocol's own view functions to cross-check our math in tests (health factor, max liquidatable).

## 6. Oracles
- Know each market's oracle type: **push** (Chainlink: updated by others → we react) or **pull**
  (Pyth / Redstone: the price update is submitted inside a tx → a liquidator may need to push it first, and
  that can be an edge). **VERIFY** per market.
- Chainlink: check `updatedAt` staleness and decimals; never assume 8.
- Never use a DEX spot price as the decision price (manipulable). Decisions use the protocol's oracle.

## 7. Swaps (selling the collateral)
- Route off-chain (direct pool or aggregator quote); pass the route in calldata; on-chain only executes + checks `minAmountOut`.
- Include price impact: big liquidations on thin pools can eat the whole bonus → size down or skip.
- Prefer one swap hop when possible (gas + latency).

## 8. Gas (cost AND speed of inclusion)
- `immutable` / `constant` instead of storage, custom errors instead of revert strings, no storage writes in the hot path.
- **Compact calldata** — on Base the L1 data fee grows with calldata size.
- No loops over unbounded data in the contract.
- Measure with `forge test --gas-report`; keep a gas budget per function and alert on regressions.

## 9. MEV-specific safety
- A profitable tx can be copied by generalized front-runners: our contract only runs for `onlyBot`, so a
  copied call fails for them.
- Ethereum mainnet: never send liquidations to the public mempool — use private bundles / builders.
- Base / L2s: no public mempool in the usual sense, ordering by the sequencer — **VERIFY** current rules
  before designing the gas bid.
- Consider **not** verifying the contract source on explorers (makes copying harder); trade-off: harder to debug publicly.

## 10. Testing a contract (all must pass before mainnet)
- [ ] Foundry **fork tests at the real historical block** of ≥ 20 past liquidations: reproduce the winner's profit
- [ ] Revert tests: not-bot caller, fake callback caller, callback without our lock, expired deadline, profit < min
- [ ] Fuzz tests for math and sizes (`forge test` fuzz), invariant: contract token balance = 0 after every call
- [ ] Weird-token tests: USDT-style approve, fee-on-transfer token (expect skip/revert)
- [ ] Static analysis: Slither + `forge coverage` (aim ≥ 90% lines on the contract)
- [ ] Gas report reviewed
- [ ] A fresh-eyes review (separate AI agent or a person) of the final contract before deploy

## 11. Deployment and keys
- Deployer key, owner key and bot key are **three different keys**. Owner later → hardware wallet or a Safe.
- Deploy with a script (`forge script`), record address + commit hash + compiler settings in `deployments/<chain>.json`.
- Start with tiny caps; raise only after weeks of clean results.
- Keep the old contract's sweep working until all funds are out.

## 12. Learn-by-building order (Solidity for Dumidu)
1. Read + run a minimal Foundry project (`forge init`, a test, a fork test reading a Morpho position).
2. Write the Morpho liquidation path (no flash loan) → fork test on one real past liquidation.
3. Add access control + callback checks → write the attack tests that must fail.
4. Add the swap + `minProfit` → fuzz tests.
5. Add the Aave path with a flash loan.
6. Slither, coverage, gas report, review → only then deploy.
