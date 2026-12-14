# 70 — Idea D: Liquity v2 (BOLD) + forks, liquidation rewards

**Question:** Liquity v2 liquidators need **no capital**, because the Stability Pool or redistribution absorbs the debt.
They get a fixed gas compensation plus a share of the collateral. Is that worth a module for us?
FIRST-DOLLAR rule: build only if est. NET for us ≥ $100/month AND build ≤ ~1 week AND a lost try costs ~$0.

## How the reward works (liquity/bold `contracts/src`, read 2026-11-22, EXACT)

```text
anyone ──► TroveManager.batchLiquidateTroves([ids])      (ICR < MCR for each id, else skipped)
              │
              ├─ debt  → Stability Pool offset (or redistribution to other troves)   ← no capital from the caller
              └─ caller gets, PER TROVE:
                   0.0375 WETH                       (ETH_GAS_COMPENSATION, from the GasPool)
                 + min(collSPPortion / 200, 2 coll)  (COLL_GAS_COMPENSATION_DIVISOR / _CAP)
nothing liquidatable → revert NothingToLiquidate → the caller pays only the gas burned until the revert
```

| Fork | Chain | Constants checked how | Result |
|---|---|---|---|
| BOLD (3 branches: WETH, wstETH, rETH) | Ethereum | verified source on Blockscout + IMPLIED from 16 events | 0.0375 WETH · 200 · cap 2 ✅ (EXACT) |
| USDaf (6 branches) | Ethereum | verified source on Blockscout | same constants ✅ (EXACT) |
| Felix (4 branches: WHYPE, feUBTC, kHYPE, +1) | HyperEVM | on-chain registry; events = standard topics (OBSERVED) | ⏳ A1 run (IMPLIED constants) |
| Nerite / Quill / others | Arbitrum / Scroll / … | found by topic with HyperSync | ⏳ A1 run |
| Ebisu (ebUSD `0x09fd…0df4`) | Ethereum | totalSupply ≈ 11.3k (OBSERVED), no registry getter | ignore (tiny) |

## Tool

`tools/liquity_study.py` · tests: `tools/test_liquity_study.py` (keccak of every topic and selector, decoders, hand-computed reward) · `make research-liquity`

1. Liquidation logs by topic only, which catches every fork, plus seed registries (`collateralRegistryAddress()` → TroveManagers)
2. per tx: TroveOperation(op = 5) → troves, debt, coll (EXACT) · gas used × price (OBSERVED)
3. reward = gas-comp token (found by the Transfer of exactly `_boldGasCompensation`) + coll gas comp × branch oracle price
4. race: Chainlink feed of the branch (PriceFeed → `ethUsdOracle`) → blocks from the first update that put ICR < MCR until the liquidation
5. live: every open trove at `lastGoodPrice` → ICR / MCR buckets + reward if liquidated

Data sources (all free): Ethereum = Blockscout v2 address logs. v1 topic-only scans time out or hit 429 from shared cloud IPs, and v2 leaves `transaction_hash` empty on ~85 % of items, so the script fills each one with a 1-block v1 call (OBSERVED 2026-11-23). Other chains = HyperSync (`ENVIO_API_TOKEN`).

## RESULT — Ethereum, 180 days (2026-05-26 → 2026-11-22)

| Metric | Value | Label |
|---|---|---|
| Liquidations | **16 txs = 16 troves**, all BOLD (USDaf **0**) | OBSERVED |
| Debt / collateral liquidated | $228k / $254k | OBSERVED |
| Reward paid to liquidators | **$2,307 GROSS** | EXACT formula, OBSERVED prices |
| Gas paid | $51 total, median **$1.34**/tx | OBSERVED |
| NET (all liquidators) | **$2,256 → $376 / 30 d** | OBSERVED |
| NET per liq | p10 $72 · **median $100** · p90 $260 | OBSERVED |
| Branch split (NET) | WETH $1,797 (12) · wstETH $359 (3) · rETH $101 (1) | OBSERVED |
| Oracle vs DefiLlama | median 0.993, 0 off > 5 % | OBSERVED |
| ⚠️ Concentration | **2026-06-05 = 64 % of the reward** (one crash day); June = 10 of 16 liqs | OBSERVED |

**Who / race / batching**

| | Value | What it means |
|---|---|---|
| Liquidators | 11 EOAs, 11 contracts for 16 txs · top EOA 27 % of $ (2 txs) | no leader → open field |
| Blocks after the oracle crossing | p10 1 · **p50 1** (12 s) · p90 8 · same block 2 · ≤ 1 block 9 of 16 · ≤ 5 blocks 14 of 16 | it IS a race: most are taken in the next block |
| Batching | 1 trove per tx, always; nobody batches | troves are big + rare |
| Atomic DEX swap in the tx | 3 of 16 | most keep the WETH / LST reward |

**Live pipeline now (2026-11-23):** BOLD has 139 open troves with debt, $26.6M debt in total. **0** are within 10 % of MCR. Within 25 %: 10 troves, $703k debt, total reward if all liquidated ≈ **$5.2k** (ESTIMATED). USDaf has 11 troves, $177k debt.

**est. for us, Ethereum** (NET/30 d × share, gas like the winners'; ESTIMATED):

| Share | 10 % | 20 % | 50 % |
|---|---|---|---|
| $/month | $38 | $75 | $188 |

### Verdict (Ethereum)

- ❌ **Below the $100/month first-dollar bar** at a realistic 10–20 % share: we'd need ≥ 27 % of a race with 11 rivals, where most liqs go in the next block.
- The pie is **one crash day**: 64 % fell on 2026-06-05. A calm month ≈ $0–300 NET for all bots combined.
- A lost try costs ~$0 if sent privately (Flashbots / MEV-Blocker: a revert is never included). The build is small too: 1 call, no capital.
  → keep it as a **cheap add-on inside the ETH bot later** (CLAUDE.md §6: < $500 = no extra work now).
- Not answered from the cloud: Redemption logs on Ethereum (the topic-only scan timed out) → R14 runs on the A1.

## Next: other chains on the A1 / Mac (needs `ENVIO_API_TOKEN` in env)

```bash
LIQUITY_CHAINS=hyperevm,arbitrum,scroll,base,optimism,sonic,avalanche,berachain LIQUITY_DAYS=180 make research-liquity
```

Felix check (R14 said "HyperEVM 0 Redemption logs"): Felix's TroveManagers emit the **standard** Liquity v2 topics
(`TroveOperation 0x962110f2…`, `TroveUpdated 0x0fba2673…`; OBSERVED on HyperEVM RPC, 150k blocks), so the topic was not the
problem. The A1 run (`--redemptions`) counts Redemption logs per emitter on HyperEVM to settle it.
Felix's open troves are few (OBSERVED: 74 / 21 / 20 on 3 of its 4 branches), so expect a small pie.
