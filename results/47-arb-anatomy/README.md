# 47 · M3.1d arb anatomy: where is Base's arbitrage money?

**Why.** `m3-detect` (results/46) searches two-pool gaps on Uniswap V3 / Slipstream / Aerodrome V2 and found
≈ $66/day for all bots, vs R9's ≈ $14.8k/day GROSS (calm Monday). Before building more search: take every REAL arb
and see which shape, which DEXes, what triggered it.

```text
eth_getBlockReceipts (public, 1 call / block) ─► swaps per tx (12 DEX event kinds) ─► pool tokens (multicall, V4 PositionManager)
   ─► detect_arb (R9's rule: >= 2 pools, no token negative, profit in the token paid first) ─► shape · DEX kinds · trigger · tip
```

`tools/arb_anatomy.py` reuses `l2_arb_scan.py`'s decoding (same arb definition as R9), no keys.
`make research-anatomy` (`ANATOMY_BLOCKS=1800` = 1 h). Tests: `tools/test_arb_anatomy.py` (hand logs).

## Run 1 (blocks 53,339,145–53,339,444 = 10 min, 2026-10-31 ~17:20 UTC, **Saturday**) — `report_53339145.txt`

| | value |
|---|---|
| successful multi-pool txs / arbs | 970 / **146** (OBSERVED) · 131 priced, 15 without a DefiLlama price left out · 67 txs with unresolved pools (V4 ids not in the PositionManager) left out → V4 is UNDER-counted |
| GROSS / cost (gas + L1 + tip) / NET | **$10.74** / $2.62 (tip $2.12) / **$8.12** (OBSERVED amounts, USD = DefiLlama now) |
| per day all bots | GROSS ≈ **$1.5k** · NET ≈ $1.2k (ESTIMATED, ×144, a Saturday) |
| per arb | p50 **$0.012** · p90 $0.24 · max $1.48 · top 10 = 65 % of GROSS |
| tip / GROSS (arbs > $0.05) | p50 **18 %** (R9 calm Monday: 56 % on BACKRUN-NEXT) |

**Where the $ is** (share of GROSS, OBSERVED):

| split | result |
|---|---|
| shape | **triangle 50 %** (3 pools, 3 tokens) · 2-pool 41 % · multi 9 % |
| what m3-detect sees today (2-pool, our venues by factory) | **1.3 %** ← the reason results/46 found ~$0 |
| DEX kinds | **Uniswap V4 in 53 %** (v4 only 26 % · v2+v3+v4 14 % · v3+v4 10 % …) · V3-topic only 29 % (incl. V3 forks we do not load) · Uniswap V2 forks in 23 % · Aerodrome 5 % · Maverick 3 % |
| trigger | LATER 69 % · NEXT 31 % · NONE 1 % → almost all are backruns of a swap earlier in the same block |
| bots | top 3 = 64 % of GROSS (0x31e9… 26 % with V4 triangles at ~$0 tip) |

**Read:**
- m3-detect's shape (two pools of one pair on Uni V3 / Slipstream / Aerodrome V2) is ~1 % of the money → building
  more on it alone = ❌. The money needs: **Uniswap V4** (singleton PoolManager, hooks), **triangles**, Uniswap V2 forks
- a new M3 that covers V4 + V2 forks + 3-pool cycles at a 5 % share of this Saturday's NET ≈ $60/day ≈ **$1.8k/month**
  (ESTIMATED; weekday / crash days higher: R9 calm Monday ≈ 10× this window) → between "cheap add-on" and "focus"
- ⚠ 10 min of one Saturday · V4 under-counted (67 txs) · prices "now" · one tx = up to 14 % of GROSS

## Runs 2–5: four 30-min windows, same tool (fixed 2026-10-31: V4 via Initialize, prices AT the window, $-weighted tip)

Folders: `mon-1026-1500/`, `thu-1029-1930/`, `thu-1029-2200/`, `sat-1031-1705/` (report_*.txt; CSVs + receipt cache gitignored).
Merge: `python3 tools/arb_anatomy.py --merge results/47-arb-anatomy/*/`

| window (900 blocks = 30 min) | arbs | GROSS/day all bots (ESTIMATED ×48) | without the top arb | 2-pool / triangle | m3-detect sees | tip/GROSS p50 | uncontested ★ |
|---|---|---|---|---|---|---|---|
| **Mon Oct 26 15:00 (calm, NY)** | 2,780 | **$10.7k** | $9.9k | 81 / 11 % | 4.6 % | 46 % | $273/day, all one-offs |
| Thu Oct 29 19:30 (crash) | 830 | $7.1k | $4.8k | 86 / 12 % | 44 % (one $47.5 arb) | 53 % | $8/day |
| Thu Oct 29 22:00 (crash) | 5,257 | **$14.6k** | $11.0k | 38 / 57 % | 2.8 % | 35 % | $409/day |
| Sat Oct 31 17:05 | 357 | $1.2k | $1.1k | 45 / 49 % | 1.4 % | 28 % | $287/day (one V4 triangle) |

(arbs, amounts, tips OBSERVED · USD = DefiLlama historical price at the window · per day ESTIMATED)

**Read (corrects run 1):**
- run 1 (10 min Saturday) was a quiet window, not the market: a calm **Monday ≈ $10.7k/day GROSS** for all bots,
  near R9's $14.8k → R9 holds (R9 counted unverified-price tokens too)
- a real **fee war**: winners tip 28–53 % of GROSS (p50); the pairs in all 4 windows (AXIS/USDC, WETH/cbBTC,
  XDP/USDC, WETH/USDC …) pay 11–66 % ($-weighted) → contested, **0 uncontested in 2+ windows**
- "uncontested" pairs (tip < 5 %) are **one-offs held by one bot** (96–100 %) → no repeatable niche (idea 1 = ❌ so far)
- m3-detect's shape (2-pool, our venues) = 1.4–4.6 % of GROSS except one big arb → most 2-pool $ is on DEXes /
  V3 forks we do not load (PancakeSwap V3, Maverick, Uniswap V2 forks, V4)
- **LST cycles** (wstETH, cbETH, rETH, superOETHb …) = 0.1–1.5 % of GROSS ($4–221/day all bots), mostly one triangle
  cbETH→WETH→cbBTC → ❌ no extra work
- ⚠ 4 × 30 min · V4 ids older than the node's window stay unknown (56–116 per window, left out) · one arb = up to
  33 % of a window (Thu 19:30)

## Run 6: Ethereum (`--chain ethereum`, 150 blocks = 30 min, **Sunday** 2026-11-01 09:59–10:29 UTC) — `eth-1101/`

| | value |
|---|---|
| arbs | 89 priced (+37 txs with unknown pools; the public node refuses V4 Initialize scans = "archive") |
| GROSS | **$11.00** → ≈ **$528/day** (ESTIMATED ×48, Sunday morning) · p50 $0.043 · top 10 = 61 % |
| shape | multi 59 % · triangle 28 % · 2-pool 13 % · Uniswap V4 in ≥ 60 % |
| tip | ~0 % priority fee → builders are paid by direct ETH transfer (not in receipts): tip + NET NOT usable |

**Read:** ⚠ the top "arbs" are 12–23-hop txs over 6–8 tokens = most likely **solver / aggregator settlements**
(CoW, UniswapX, 1inch Fusion keeping surplus), not arb bots → Ethereum's multi share is overstated. Ethereum's
big MEV is CEX–DEX (one swap: invisible to this rule, needs a CEX) and builder bundles (58–82 % to builders,
study 01) → on-chain atomic arb visible here ≈ $0.5k/day all bots on a quiet Sunday → **no extra work** (decision
rule), Ethereum stays M2 parked. Other chains: run on the Mac (this cloud reaches only Base + Ethereum).

## Next

| step | what | decides |
|---|---|---|
| ✅ weekday | 4 windows done (calm Mon, 2 crash slices, Sat) from history — no waiting for Monday | ≈ $10.7k/day calm, fee war |
| decide M3.2 | for us at 5 % of NET after the winners' tip: calm ≈ $6.2k NET/day all bots × 5 % ≈ **$300/day ≈ $9k/month** (ESTIMATED, needs V4 + PancakeSwap + V2 forks + 3-pool cycles + a winning fee) | build vs park |
| if ≥ $2k/month at 5 % | M3.2: V4 pools in the book (PoolManager Swap / ModifyLiquidity logs, same CL maths + hook check) + 3-pool cycle search in `internal/modules/backrun` | then m3-detect again |
| else | M3 parked (RULE 3), effort back to M1 / W6 | |
