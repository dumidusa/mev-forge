# 66 — Capyfi bug-bounty review (track #4)

**Date:** 2026-11-22 · **Target:** Capyfi (Immunefi, max $1M) · **Chain:** Ethereum mainnet
**Method:** read scope + rules → diff in-scope code vs Compound v2 → read live on-chain state (read-only `cast call`) → fork-test any suspicion. No mainnet tx, no real funds touched.

**Verdict (OBSERVED):** no in-scope, fork-provable Critical/High found. Capyfi is a close, audited copy of Compound v2; the classic empty-market / exchange-rate attack is mitigated (every market seeded by admin). The notable deviations are small and were themselves audited. → suggest moving to **Twyne** next.

---

## 1. Scope + rules (from immunefi.com/bug-bounty/capyfi, Last Updated 18 Sep 2026)

| Item | Value |
|---|---|
| Max bounty | **$1,000,000** (Critical = 10% of funds at risk, min $50k) · High $10k–50k · Med $5,001–10k · Low $1k–5k |
| Rewards paid in | USDC on ETH, by the Capyfi team · **KYC required** (full name, DOB, proof of address, gov ID) |
| PoC | **Required**, must follow Immunefi PoC rules |
| Prohibited | **No mainnet / public-testnet testing — local forks only** · no testing with real pricing oracles / third-party contracts · no DoS · no social engineering |
| Primacy of Impact | Yes for SC Critical/High/Medium (report even if the exact asset isn't listed; testnet/mock files excluded) |
| Known issues (NOT eligible) | Coinspect issue tracker (Google sheet `1_vAogDWyY3x1bp6NO7NccKWoNACbPybR0OX39fA0LIM`) + any unfixed item in the audits below |
| Past audits | Coinspect (11 Jul 2025) · OpenZeppelin (24 Jul 2025) |
| Out of scope (SC) | **incorrect data from third-party oracles** (but oracle *manipulation* / flash-loan is in) · basic economic/governance (51%) · lack of liquidity · sybil · **centralization / privileged-address** impacts · external stablecoin depeg not caused by a code bug |

**Repo:** `github.com/Capyfi/capyfi-smart-contracts` (solc 0.8.10). Deployed bytecode is verified on Etherscan/Blockscout and matches this repo (checked, below).

## 2. In-scope assets (live, block ~26,468,804)

Unitroller `0x0b9a…2afA` · Comptroller impl `0x00dc…867E` · oracle `0xfbA2…424A` (ChainlinkPriceOracle).
13 markets. 7 explicitly listed; the other 6 fall under Primacy of Impact.

| cToken | underlying | CF | price source | notes |
|---|---|---|---|---|
| caUSDC `0xc3aD…9C8f` | USDC | 0.85 | Chainlink USDC/USD | seeded, open mint |
| caUSDT `0x0f86…362B` | USDT | 0.85 | Chainlink USDT/USD | seeded, open mint |
| caWBTC `0xDa59…2CD6` | WBTC | 0.80 | **Compound WBTCPriceFeed** (WBTC/BTC × BTC/USD) | standard composite feed |
| caETH `0x37DE…45c9` | ETH | 0.80 | Chainlink ETH/USD | seeded |
| caLAC `0x0568…3B50` | LAC | 0.60 | **CapyfiAggregatorV3** (push) | **whitelist active** |
| caRPC `0xF611…4c32` | RPC | 0.50 | CapyfiAggregatorV3 (push) | **whitelist active** |
| caWARS `0xf80e…8d7B` | wARS | 0 | Chainlink ARS/USD | borrow-only collateral off |
| caWBRL / caWMXN / caWCOP / caUSDAR / caUXD | LatamStable / UXD | 0 | push / fixed | tiny, CF=0, seeded |

All underlyings are plain OZ ERC-20 (LatamStable, LaCoin, RipioCoinV2, Criptodolar, USDT/USDC/WBTC). **No ERC-777 / transfer callbacks / fee-on-transfer** → no reentrancy entry via `doTransferIn`. Verified by reading each token (and proxy impl) source.

## 3. Diff vs Compound v2 (git `compound-protocol`)

| File | Change | Risk |
|---|---|---|
| CToken / CTokenInterfaces / CErc20Delegator | **Whitelist**: `_checkWhitelist(msg.sender)` on `mintInternal` only; `_setWhitelist` admin setter | gates *entry* on caLAC/caRPC; not a fund invariant |
| Comptroller | `getCompAddress()` → `address(0)` (COMP disabled) | COMP reward math dormant |
| JumpRate / BaseJumpRateV2 | `blocksPerYear` 2,102,400 → 2,628,000 (12s blocks) | rate scaling only, correct for ETH |
| PriceOracle/* (new) | `ChainlinkPriceOracle` (feed-or-fixedPrice), `CapyfiAggregatorV3` (owner/authorized push aggregator) | see §4 |
| CLac (new) | native-ETH cToken variant (= CEther + whitelist) | mirror of CEther |

Core accounting (`borrowFresh`, `redeemFresh`, `seizeInternal`, `liquidateCalculateSeizeTokens`, `exchangeRateStoredInternal`) is **byte-for-byte Compound** (effects-before-interaction order intact, `nonReentrant` intact).

## 4. Bug classes checked (learning notes)

| Bug class | What it is (plain) | Present here? |
|---|---|---|
| **Empty-market / exchange-rate inflation** | First depositor into a 0-supply market donates underlying to blow up the exchange rate, so later/other depositors' shares round to 0 and get stolen. | **No.** Every market was **seeded by admin** (we saw the mint Transfer events; admin multisig holds the seed shares). `totalSupply` floor is held, so no market is ever empty. To re-empty a market only admin can redeem the seed = centralization (out of scope). |
| **Rounding / share math** | cToken↔underlying conversion rounds in favor of the attacker across mint/redeem/liquidate. | **No.** Conversion code identical to audited Compound; `exchangeRateStored` normal (~0.02) on all markets. |
| **Oracle** | Wrong/stale/manipulable price lets you borrow too much or liquidate unfairly. | WBTC uses Compound's **standard** composite feed; others are Chainlink or a Capyfi **push** aggregator. A wrong pushed/stale value = *third-party oracle data* / *privileged address* = **out of scope** by the rules. No code-level scaling bug found (`getUnderlyingPrice` format = `price·1e(36−feedDec−undDec)`, correct). |
| **Reentrancy** | Malicious underlying re-enters mid-mint/borrow to double-spend. | **No.** Plain ERC-20 underlyings + `nonReentrant` + effects-before-transfer. |
| **Liquidation** | Seize/close-factor/incentive mis-math. | closeFactor 0.5, incentive 1.08, standard math. Minor: whitelist is NOT on `liquidateBorrow`, so a non-whitelisted liquidator can *receive* caLAC/caRPC via seize — weakens the whitelist's intent but is not fund loss (design nit, likely known). |

## 5. Conclusion

No concrete suspicion rose to an exploitable, in-scope, fork-provable Critical/High. The one design nit (whitelist bypass via liquidation seize) is not a fund-loss impact and is almost certainly a known/accepted behaviour.

A Foundry fork harness (solc 0.8.28 + forge-std, publicnode RPC) is set up and ready should a future suspicion need a PoC.

**Next:** switch target to **Twyne** (Euler-v2 credit-delegation layer — newer, less-audited, novel collateral-vault math = a richer surface than an audited Compound clone).
