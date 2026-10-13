# 05 — Backrun after liquidation dumps (Base Morpho)

**WHAT:** Liquidators sell seized collateral on a DEX → the price dips → can a bot buy it back cheap?

**HOW**
```bash
python3 tools/backrun_study.py --min-wave-usd 5000      # uses 02's deep_liqs.csv + deep_oracle.csv
```
Fair price = the pool price **just before** the dump (no oracle). Backrun = buys within 2 blocks while the pool
is below that price minus the fee.

**RESULT** (47 + 51 waves with bonus ≥ $5k, ~1 year)
```text
WETH/USDC   backrun of dumps $239k (all 226 bots) = 25% of the liquidation bonus
            2026-01 $91k · 2026-02 $109k · last 3 months ~$77 total
cbXRP/USDC  ~$625 — liquidators do NOT sell cbXRP on the DEX (0% dumped)
```
- Median dump impact −0.9%, recovered in the **same block**; top bot 26%.
- Even the Oct 8 crash: −0.08% impact, 0 backrun buys → liquidators now sell smartly (deep pools, split, V4).

**VERDICT:** ❌ Not a strategy now. Lesson: our liquidator must sell smartly so nobody backruns **us**.

**TRUST**
- ✅ Swaps, pool prices, dumps: OBSERVED.
- ⚠️ backrun $ is gross and can still be a bit high in fast crashes (fair price fixed at the first dump).
- ❌ Ignore the **vs oracle** column: Chainlink lags in crashes (the first run showed a fake $3.65M).
- Not counted: Uniswap V4 swaps, pools not paired with USDC, dumps in a separate tx.

**FILES**
| File | What |
|---|---|
| `backrun_report.txt` | The report |
| `backrun_waves.csv` | One row per wave: dump, impact, recovery, backrun $, bots |
| `backrun_bots.csv` | Backrunners ranked by profit |
| `backrun_swaps.csv` | Every swap in the windows (**105 MB**) |
