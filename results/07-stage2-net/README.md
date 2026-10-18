# 07 — Stage 2: net profit after selling the collateral (Base)

**WHAT:** Stage 1 bonus is GROSS. How much is left after selling the seized collateral on a DEX?

```text
gross bonus (Stage 1, EXACT)
  − DEX sale below oracle      ← this study (quoter at block − 1)
  − gas (winner's tx, proxy)
  = NET   → smart bot: skip losers, pick best size (100/75/50/25/10%)
```

**HOW**
```bash
python3 tools/liq_net_stage2.py --check                              # 1 min: quoters answer?
python3 tools/liq_net_stage2.py --pairs cbXRP/USDC --max-liqs 100    # quick look
python3 tools/liq_net_stage2.py                                      # top 5 Base pairs
```
Input: Stage 1 `liqs.csv` (Base rows, Morpho + Aave). DEXes: Uniswap V3, Aerodrome Slipstream (3 deployments),
Aerodrome V2; direct and 2-hop routes via WETH / USDC.

**RESULT:** ⏳ not run yet.

**TRUST**
- ✅ Gross bonus: EXACT (Stage 1). DEX quotes: OBSERVED (quoter contracts at that block = real swap math).
- ⚠️ ASSUMED: sale at end of block − 1 (earlier dumps in the same block ignored → can be too good in a crash);
  one route per sale (real bots split → can be too bad).
- ⚠️ Not priced: Uniswap V4, PancakeSwap, Balancer, Curve, mixed-DEX routes, CEX exits → net is a **lower bound**
  for a seller that only uses these DEXes.
- ⚠️ A big "discount" can be oracle **lag** in a crash (study 05), not DEX depth. Net is real cash either way.
- ⚠️ "hold" columns include price risk: a + number is what happened, not a guarantee.

**FILES**
| File | What |
|---|---|
| `stage2_check.txt` | Quoter health check (`--check`) |
| `stage2_report.txt` | Per pair: gross vs net $/30d, net/gross, discount, months, hold |
| `stage2_pairs.csv` | Same, one row per pair |
| `stage2_liqs.csv` | Every liquidation: sale $, discount, net, best size, route, hold |
