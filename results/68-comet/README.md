# 68 · Compound v3 (Comet): absorb + buyCollateral

**Question (idea A):** is Comet's "absorb, then buy the seized collateral at a discount" worth a module for us?
Our limits: ~$50 capital, flash loans only, free infra, and a lost try must cost ~$0. We build only if est. NET for us ≥ $500/month.

**Script:** `tools/comet_study.py` · tests: `tools/test_comet_study.py` (18, offline, keccak of every topic and selector) · `make research-comet`

## How it works (EXACT, from the comet source)

```text
account under water
   ↓ absorb(absorber, [accounts])     anyone can call; pays the caller NOTHING (only liquidatorPoints++)
protocol seizes the collateral + the debt → collateral sits in the protocol's reserves
   ↓ buyCollateral(asset, minAmt, baseAmt, to)   only while getReserves() < targetReserves()
buyer pays base token, gets collateral at  oracle × (1 − storeFront × (1 − liquidationFactor))
   ↓ sell on a DEX in the same tx (flash loan / flash swap) → profit = discount − gas − bribe − DEX exit
```

The money is only in `buyCollateral`. In 75 % of cases, absorb and buy happen in **one tx** (OBSERVED).

## Result: Ethereum, 365 d (blocks 23,856,909 → 26,473,110, Blockscout)

| What | Number | Label |
|---|---|---|
| markets verified (baseToken, numAssets) / open now | 6 / 6 | EXACT |
| collateral for sale right now | $1 | EXACT |
| absorbs | 585 collateral rows · 411 accounts · $48.8M ≈ $4.0M/30 d | OBSERVED (non-USD markets: ESTIMATED unit) |
| absorb → first buy | p50 **0 s** · p90 24 s · 4 rows never bought ($0) | OBSERVED |
| buys | 871 (~72/30 d) · lot p50 $721 · p90 $71.6k | OBSERVED |
| discount vs market | p10 4.2 % · **p50 6.0 %** · p90 14.7 % (= protocol discount) | ESTIMATED (DefiLlama 5 min) |
| GROSS all buyers | **$232k/30 d** · per buy p50 $51 | ESTIMATED |
| builder bribes | **54 % of GROSS** (150 biggest buys) · per-buy share p50 64 % · p90 94 % | OBSERVED |
| NET all buyers (− gas − bribe − 30 bps exit) | **$86.6k/30 d mean** · per buy p50 $12 · 352 of 869 negative | ESTIMATED (exit ASSUMED) |
| flash-style (swap / flash loan in the same tx) | 149 / 150 → **no capital needed** ✅ | OBSERVED |
| buyers | 66 · leader 21 % · top 3 36 % → open field | OBSERVED |
| absorbers | 73 · leader 32 % | OBSERVED |

### ⚠ Excluded: oracle ≠ market (CLAUDE.md rule)

On 2026-05-09, one tx (`0x9c17cb…`) bought **17,426 rsETH for ≈ $0.43** (0.000124 WETH + 0.00005 wstETH). That is a 100 % discount against a protocol max of 2.8 %, so the rsETH oracle read ~$0.
- Raw "GROSS": $40.7M, which was **97 % of the first result**.
- It is a broken-price event, not a repeatable discount, and we would not take it anyway.
- Rule now in the script: drop a buy when its discount > protocol discount + 10 pp (ASSUMED margin); the raw values stay in `buys.csv` (`flag = oracle_mismatch`).
- Before the fix, the report said $3.4M/30 d NET. That number was wrong.

### Per month: NET all buyers, per 30 d (ESTIMATED)

```text
2025-11 $0        ▏
2025-12 $4.0k     ▏
2026-01 $494k     ████████████████████████████  ← crash (Jan 31 = 48 % of all NET)
2026-02 $354k     ████████████████████
2026-03 $660      ▏
2026-04 $0        ▏
2026-05 $194      ▏
2026-06 $181k     ██████████
2026-07 $0        ▏
2026-08 $1.7k     ▏
2026-09 $201      ▏
2026-10 $2.2k     ▏
2026-11 $32k      ██   (to Nov 22)
                  median month $1,652 · p10 $0 · p90 $354k
```

### Est. NET for us (ESTIMATED)

| Share | Mean month | Median month |
|---|---|---|
| 5 % (new bot) | $4,332 | **$83** |
| 10 % | $8,664 | $165 |
| 20 % | $17,327 | $330 |

Concentration:
- **usdc market 66 % of NET** ⚠
- one day (2026-01-31) 48 %
- 4 of 13 months carry ~99 % of the money

**Verdict for Ethereum: 🟡 crash-only.** The mean passes $500, but a normal month (median) is ~$80 at 5 %. Even a 20 % share gives a median month of $330.
- It is a crash lottery, not a monthly income → not a focus.
- It can only be a cheap add-on, and only if the L2s show a steady flow.
- Ethereum also needs bribing a builder (54 % of GROSS) through private bundles. A lost try costs $0 there, but every win is a bid war.

## Base · Arbitrum · Optimism: state now (2026-11-22, eth_call, EXACT)

All 12 markets are verified and open (reserves ≪ target). **$0 collateral is for sale now.**

| chain | market | reserves $ | target $ | discount min–max |
|---|---|---|---|---|
| base | aero | 230k | 21.1M | 12–15 % |
| base | usdbc | 30k | 5.0M | 9–12 % |
| base | usdc | 724k | 5.0M | 3–6 % |
| base | usds | 95k | 20.0M | 2.4–3 % |
| base | weth | 28k | 8.6M | 1.75–3.5 % |
| arbitrum | usdc.e | 41k | 5.0M | 4.2–9 % |
| arbitrum | usdc | 1.21M | 5.0M | 0–9 % |
| arbitrum | usdt | 339k | 20.0M | 4.2–12 % |
| arbitrum | weth | 79k | 8.6M | 2.1–7 % |
| optimism | usdc | 131k | 20.0M | 0–12 % |
| optimism | usdt | 95k | 20.0M | 0–12 % |
| optimism | weth | 37k | 8.6M | 2.1–7 % |

History for these and the other chains (Polygon, Scroll, Mantle, Linea, Unichain, Ronin) needs HyperSync → run on the A1 (below).

## Run it on the A1 / Mac (needs `ENVIO_API_TOKEN` in env; read-only, never sends)

```bash
cd ~/mev-forge && git fetch origin claude/comet-study && git checkout claude/comet-study && git pull
```

```bash
COMET_DAYS=7 COMET_CHAINS=base,arbitrum,optimism,polygon,scroll,mantle,linea,unichain,ronin make research-comet
```

```bash
COMET_CHAINS=base,arbitrum,optimism,polygon,scroll,mantle,linea,unichain,ronin make research-comet
```

Output:
- `results/68-comet/<chain>/report.txt`
- `results/68-comet/report_all.txt`
- one log in `results/_runs/`

Ethereum is already in the repo; the command re-runs it only if `ethereum` is in `COMET_CHAINS`.

## Files

| File | What |
|---|---|
| `<chain>/report.txt` | sections 1–5: markets now · absorbs · buys · per market × month · est. for us |
| `<chain>/summary.json` | numbers for `report_all.txt` |
| `<chain>/*.csv` | absorbs, buys (with `flag`), markets, monthly (git-ignored) |
| `<chain>/markets_now.txt` | `--state-only` (no HyperSync needed) |
| `report_all.txt` | all chains merged; verdict = 5 % share, mean AND median month ≥ $500 |
| `_cache/` | logs, prices, tx details (git-ignored; re-runs reuse it) |

## Limits

- **Prices:** DefiLlama 5-min buckets, so a fast crash can blur the discount (p90 14.7 % ≈ protocol max 15 %, so the blur is OK). For WETH/wstETH/WBTC markets, the unit → USD factor is measured now.
- **Bribes:** only the 150 biggest buys were looked up. The other 719 use the same 54 % share (ESTIMATED). Bribes outside ETH/WETH to the fee recipient are missed, so NET is an upper bound.
- **Exit:** a 30 bps DEX exit is ASSUMED, with no per-pair depth. The biggest lots ($4.8M) would cost more.
- **Share:** "5 % share" is ASSUMED. The real share depends on bundle bids against 66 rivals.
