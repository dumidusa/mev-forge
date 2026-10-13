# 02 — Base Morpho deep study (1 year)

**WHAT:** For the 2 biggest Morpho markets on Base: does the money repeat, and how do winners win?

**HOW**
```bash
python3 tools/base_morpho_deep.py --start 2025-10-01 --end 2026-10-13 --no-attempts
```

**RESULT** (EXACT bonus: Morpho oracle price at each liquidation block)

| Market | Liquidations | Bonus (1 year, all bots) | Per 30 days | Incentive |
|---|---|---|---|---|
| USDC/cbXRP (LLTV 62.5%) | 2,757 | $1,030,169 | ~$82k | 12.68% |
| USDC/WETH (LLTV 86%) | 4,122 | $1,074,717 | ~$86k | 4.38% |

- Money comes in **crash waves** (e.g. June 2026 big, July ~0).
- Big liquidations (bonus ≥ $1k) are won **0–2 s after the oracle update**, often in the same block
  (cbXRP 61%, WETH 90%).
- Leader share per month 11–92%; many bots win something.

**TRUST**
- ✅ Liquidations, bonus, timing: OBSERVED / EXACT.
- ⚠️ Run with `--no-attempts`: the **fails** and **flash** columns show 0 / `-` = **NOT measured**, not "no rivals".
- ⚠️ Later finding (05): cbXRP sells 5–10% below oracle on DEX in crashes → real cbXRP profit is lower
  unless you redeem cbXRP elsewhere.

**FILES**
| File | What |
|---|---|
| `deep_report.txt` | The full report (months, waves, winners, speed) |
| `deep_liqs.csv` | Every liquidation: block, bot, bonus $, delay after oracle, tx position |
| `deep_waves.csv` | Liquidation waves: size, price move, top bot |
| `deep_bots.csv` | Per bot: wins, bonus, speed, wallets |
| `deep_months.csv` | Per month: liquidations, bonus, leader |
| `deep_oracle.csv` | Every Chainlink price update used (input for 05) |
