# 46 · F1 long tail: vault ↔ DEX gaps on Base

**Question.** M4 (`rate_arb_scan.py`) measured REALIZED arbs on 5 big venues. Do the *other* ERC-4626 vaults on
Base (small ones big bots may not index) trade on a DEX away from their exact rate, long enough for a free-RPC
bot with a $0 flash loan? Dumidu 2026-12-02: "even $50/month is worth it".

```text
BUY   DEX share cheap:  flash asset → buy shares on the DEX → vault.redeem  → repay   (rate = previewRedeem)
SELL  DEX share rich:   flash asset → vault.deposit → sell shares on the DEX → repay  (rate = previewDeposit)
```

## Method (`tools/vault_gap_scan.py`, free public RPC is enough)

| Step | How | Label |
|---|---|---|
| pools | Aerodrome V2 + 3 Slipstream factories: `allPools(i)` + `token0/1` (Multicall3) | EXACT |
| vaults | every pool token with `asset() ≠ 0` and `previewRedeem(1 unit) > 0` (+ `--vaults`, + ERC-4626 events via HyperSync if `ENVIO_API_TOKEN`) | EXACT |
| pairs | enumerated vault↔asset pools + `getPool/getPair` on UniV2, UniV3, PancakeV3, Aerodrome, Slipstream (all fee tiers / spacings) | EXACT |
| prices | address-filtered logs: V3 `Swap` (sqrtPrice + liquidity), V2 / Aerodrome `Sync` | OBSERVED |
| rates | `previewRedeem` / `previewDeposit` every 1,800 blocks (1 h), linear between; a move > 50 bps = UNSURE | EXACT at samples |
| size | best input per state: V3 constant liquidity, V2 x·y=k, Aerodrome stable x³y+y³x (golden section) | ESTIMATED |
| episodes | blocks a gap stays open; `first` = same-block prize, `slow` = still there 3 blocks later | OBSERVED timing |

Factories come from `config/base.json` quoters → `factory()` on-chain; each run checks code + a WETH/USDC lookup.
Tests: `python3 tools/test_vault_gap_scan.py` (19, hand-computed: V3/V2 closed-form optimum, stable curve, raw
decimals, episodes, keccak of every selector/topic).

## Result (2026-12-02, OBSERVED, Base block ~65.1M)

| | |
|---|---|
| pools enumerated | 41,952 (Aerodrome 30,060 · Slipstream 11,892) → 34,906 tokens |
| ERC-4626 vaults found | **41** (steakUSDC, gtwethb, fWETH, yoUSD, yoETH, mwUSDC, SATS, dynBaseUSDCv2, …) |
| vault ↔ own-asset pools | **34** for 23 vaults (Slipstream 13 · Aerodrome 9 · UniV3 8 · PancakeV3 2 · UniV2 2) |
| liquidity in those pools | biggest **$38** (SATS/tBTC) · all 34 together ≈ **$80** (balanceOf × DefiLlama) |
| trades in 3 days | **0** (and 0 logs of any kind in 40k blocks on the top 5) |

**Verdict: ❌ F1 direct (vault ↔ own asset) on Base = $0.** There is nothing to arbitrage: vault shares on Base
are held, not traded against their asset. The rates are redeemable on-chain, the DEX side is empty.

Why: the yield tokens that DO have Base DEX liquidity are not redeemable on Base (wstETH, cbETH, sUSDe = bridged
or off-chain redemption); the ones redeemable on Base (MetaMorpho, Fluid, Spark PSM3) trade through the vault, not
a pool. Spark PSM3 was M4 → dropped earlier.

**Not covered (could still hold money, each = its own study):**
- vault shares paired with OTHER tokens (e.g. steakUSDC/WETH) → multi-hop routes
- Uniswap V4 hook pools and Balancer V3 boosted pools (ERC-4626 buffers live there)
- vaults that trade only on Uniswap pools and are not in any Aerodrome/Slipstream pool → run with `ENVIO_API_TOKEN`
- other chains (Ethereum = M4: $1–5k/month all bots, thin)

## HOW

```bash
make research-vaults                                   # 30 days, one log in results/_runs/
python3 tools/vault_gap_scan.py --days 3               # quick look (free public RPC)
python3 tools/vault_gap_scan.py --vaults 0xabc...,0xdef...   # add vaults by hand
```
