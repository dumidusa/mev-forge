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
python3 tools/liq_net_stage2.py --check                              # 1 min: quoters, archive, input file OK?
python3 tools/liq_net_stage2.py --pairs cbXRP/USDC --max-liqs 100    # quick look
python3 tools/liq_net_stage2.py                                      # top 8 Base pairs (Ctrl-C + rerun = resume)
```
Input: Stage 1 `liqs.csv` (Base rows, Morpho + Aave). DEXes: Uniswap V3, Aerodrome Slipstream (3 deployments),
Aerodrome V2; direct and 2-hop routes via WETH / USDC.

**RESULT** (2026-07-20 .. 2026-10-18, 89 days, per 30 days, all bots together; liqs with bonus ≥ $25)

| Pair (Morpho) | Gross EXACT | **Net, best size** | Kept | DEX disc. median / p90 | Verdict |
|---|---|---|---|---|---|
| cbXRP/USDC | $209.8k | **$180.2k** | **86%** | 0.2% / 1.1% | ✅ main |
| WETH/USDC | $26.9k | $26.2k | 97% | 0.0% / 0.2% | ✅ |
| SOL/USDC | $23.0k | $20.3k | 88% | 0.2% / 0.6% | ✅ |
| cbLTC/USDC | $18.9k | $6.1k | **32%** | 0.9% / **57%** | ⚠️ include, strict per-liq check |
| cbDOGE/USDC | $10.1k | $4.9k | **49%** | 2.0% / 18% | ⚠️ include, strict per-liq check |
| **Total** | **$288.7k** | **$237.7k** | **82%** | | |

```text
NET est. you (Base) = Stage 1 est. you x kept          [ESTIMATED]
  cbXRP $13.4k x 0.86 = $11.5k · SOL $1.5k x 0.88 = $1.3k · WETH $0.8k x 0.97 = $0.8k
  cbLTC + cbDOGE ~$0.6k · other Base markets $3.9k x ~0.82 (ASSUMED) = $3.2k
  → Base ≈ $17k / month NET (gas included, priority-fee bidding NOT yet: R6)
```

- The earlier "cbXRP sells 5–10% below oracle" (study 02/05) was **oracle lag**, not DEX depth: median DEX loss is 0.2%.
- **Concentration:** cbXRP ≈ 2/3 of Base net; October ≈ half of it.
- **hold** (sell later) looked good (cbLTC +$25k/30d at 1 day) but that is one crash + **rebound**; WETH 1 h hold
  **lost** $5.8k/30d. Price risk, not an edge yet → R4.
- SOL Aug kept 172%: DEX above a lagging oracle (lag works both ways).
- Partial size helped only a few liqs (cbXRP 9 of 788): pools are deep enough for most.

**Re-run 2026-10-20, top 8 incl. Aave** (same 89 days; `stage2_report.txt`): total kept **82.1%** = same answer.
| Pair | Gross /30d | Net best /30d | Kept | Net per liq p10 / median / p90 |
|---|---|---|---|---|
| cbETH/USDC (Morpho) | $9.6k | $8.0k | 83% | $23 / $79 / $502 |
| cbADA/USDC (Morpho) | $9.0k | $5.9k | 65% | $30 / $131 / $975 |
| USDC/cbBTC (Aave) | $7.2k | $6.7k | 93% ⚠️ | $160 / $3,986 / $7,218 (6 liqs) |
| cbXRP/USDC (Morpho) | $209.8k | $180.2k | 86% | $33 / **$116** / $1,972 |

- **Heavy tail:** median cbXRP liq nets only $116 (OBSERVED); a few big liqs make the money → speed on big ones matters most.
- **October = 61% of all net** (ESTIMATED from the month tables; WETH 99%, cbETH 98%, cbLTC 98%, SOL 87% in one month).
  Without October: ≈ **$127k/30d net, all bots** vs $258k average (ESTIMATED) → a calm month ≈ half the average.
- Aave: OEV/SVR payments not subtracted → its 93% is too good.

**VERDICT:** ✅ Base liquidation bot stays the plan, now with a NET number. Focus: cbXRP, SOL, WETH. cbLTC / cbDOGE are
included (same code) but every liquidation must pass a net check: selling all of it blindly loses money (cbLTC −$42k/30d). Single-chain risk → HyperEVM right after Week 6 (ROADMAP).

**TRUST**
- ✅ Gross bonus: EXACT (Stage 1). DEX quotes: OBSERVED (quoter contracts at that block = real swap math).
- ⚠️ ASSUMED: sale at end of block − 1 (earlier dumps in the same block ignored → can be too good in a crash);
  one route per sale (real bots split → can be too bad).
- ⚠️ Not priced: Uniswap V4, PancakeSwap, Balancer, Curve, mixed-DEX routes, CEX exits → net is a **lower bound**
  for a seller that only uses these DEXes.
- ⚠️ A big "discount" can be oracle **lag** in a crash (study 05), not DEX depth. Net is real cash either way.
- ⚠️ "hold" columns include price risk: a + number is what happened, not a guarantee.
- ⚠️ Bid: only the winner's gas (priority fee + L1 fee) is subtracted. **OEV auction payments (Chainlink SVR on
  Aave Base) are not** → Aave net is too good until R2 answers it.
- ⚠️ "no route" liquidations are left out of net/gross (unknown, not $0); the report warns when > 20% of a pair.

**FILES**
| File | What |
|---|---|
| `stage2_check.txt` | Quoter health check (`--check`) |
| `stage2_report.txt` | Per pair: gross vs net $/30d, net/gross, discount, months, hold |
| `stage2_pairs.csv` | Same, one row per pair |
| `stage2_liqs.csv` | Every liquidation: sale $, discount, net, best size, route, hold |
| `_cache/quotes.tsv` | Quote cache (not in git): a stopped run resumes without paying the same calls |
