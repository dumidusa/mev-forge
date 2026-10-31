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

## Next

| step | what | decides |
|---|---|---|
| 1 h weekday | `ANATOMY_BLOCKS=1800 make research-anatomy` Mon–Tue, NY hours (no keys, runs anywhere) | the real daily $ and the V4 / triangle share |
| if ≥ $2k/month at 5 % | M3.2: V4 pools in the book (PoolManager Swap / ModifyLiquidity logs, same CL maths + hook check) + 3-pool cycle search in `internal/modules/backrun` | then m3-detect again |
| else | M3 parked (RULE 3), effort back to M1 / W6 | |
