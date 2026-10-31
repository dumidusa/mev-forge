# 43 · Local DEX quotes (X5 = D1): can the bot price a collateral sale with no RPC call?

**Question.** Each liquidation plan prices the collateral sale with the DEX's own quoter (`eth_call`, ~150 ms per
round trip). The 2026-10-31 O2 run lost 9 of 20 waiting plans to quote timeouts (429s in the start burst).
Can we compute the same quote locally, exactly, from the pool's state?

```text
  today                                          X5
  plan ──► eth_call QuoterV2 ──► ~150 ms ──►     plan ──► clmm.ExactIn(snapshot) ──► ~10 µs
           (rate limits, 429s, timeouts)                  (no network; RPC only to load / refresh state)
```

## Step 1: exact maths (✅ 2026-10-31)

`internal/clmm` is a port of the Uniswap v3-core swap maths: TickMath, SqrtPriceMath, SwapMath,
FullMath 512-bit mulDiv, TickBitmap word stepping, and the `swap` loop for exact input. `clmm.Load` reads one pool
at one block (slot0, liquidity, fee, tickSpacing, ±span bitmap words, `ticks()` of every set bit). If a swap would
leave the loaded words, it is **refused** (`ErrRange`), never guessed.

| Proof | How | Result |
|---|---|---|
| unit vectors | v3-core spec values (min/max tick ±1, 2^96, the 1 → 1.21 deltas) + a 600-bit `big.Float` check of every TickMath constant | ✅ |
| hand swaps | an **independent** Python big-int port (written separately) → 12 swaps: across ticks, across bitmap words (−256/−257, 255/256), the dry-pool partial fill | ✅ same to the wei |
| loader | fake RPC serving the hand pool: same snapshot, same quotes, every call on one block, span honoured | ✅ |
| **live differential** | `liqbot clmm-check`: 40 Base pools (UniV3 + Slipstream, 3 deployments; WETH, USDC, cbBTC, cbETH, cbXRP), both directions, swaps sized 0.01 % → 10 % price move; local vs QuoterV2 **at the same block** | **351 / 351 exact** (block 53,324,478, span 3) · **366 / 366 exact** (block 53,324,501, span 12) — amountOut AND sqrtPriceX96After, OBSERVED |

Refused (not wrong): span 3 → 49 of 400 cases (31 of them at the 10 % size); span 12 → 34. These are moves past
the loaded words in tick-spacing-1 pools, and dry pools where the real pool would only fill part of the swap.
Ticks crossed by an exact quote: mean 5.2, max 128.

Slipstream works with the same maths. Its fee comes from `fee()` at the block (dynamic: 60, 85, 150, 2,500 pips
seen), and every quote matched.

### Speed (OBSERVED, cloud machine, public RPC)

| | p50 | p99 |
|---|---|---|
| local quote (`ExactIn`) | **8–10 µs** | 127–254 µs (swaps crossing many ticks) |
| QuoterV2 via `eth_call` (≤ 30 quotes per call) | **143–150 ms** per call | — |

One local quote (~10 µs) vs one quoter round trip (~150 ms, even when it carries 30 quotes): **~15,000×** less waiting,
and **0 RPC calls** per quote after the pool is loaded.
Loading costs ~0.3–1.2 s per pool once (2–3 multicalls). Step 2 keeps pools fresh from events, not by reloading.

## Step 2: keep the pools exact from their logs (✅ 2026-10-31)

`clmm.Book` holds many pools and applies each block's `Swap` / `Mint` / `Burn` logs. A `Swap` log carries the
price, tick and liquidity after the swap, so it is copied as is. `Mint` / `Burn` update the ticks' gross / net
liquidity, and the active liquidity when `lower ≤ tick < upper`.

```text
 block h logs ──► Book ── Swap: copy state · Mint/Burn: ticks ± L ──► exact state at h
                    ├─ bad log / reorg / gap / pool added mid-block ─► dirty → reload at a later block (never served)
                    ├─ price moved ≥ span words ─────────────────────► reload, re-centred (still exact meanwhile)
                    └─ every 30 blocks: fee() of every pool (Slipstream fees change with no pool event)
```

| Proof | Result |
|---|---|
| property test: 3,000 random Mint / Burn / Swap logs (positions on the price's edge, ticks cleared and re-used) vs a pool rebuilt from the final positions | ✅ same state + same quotes; 3 deliberate bugs (`<` for `<=` on the range rule, the upper bound, the net sign) are all caught |
| Book: bad log, gap, reorg, edge, fee change, pool added while a block is applied, a background reload that lands after the book moved on | ✅ reloaded, never served from an older block (race detector on) |
| **live follow** run 1 (fee re-read every 30 blocks), 25 pools, 120 blocks, 80 logs | price / tick / liquidity / ticks exact in all 100 pool checks, BUT one Slipstream Gauges-V3 pool has a **dynamic fee**: 250 → 375 → 250 pips with no pool event → 2 fee drifts, 18 / 852 quotes off ❌ (OBSERVED) |
| fix | every Slipstream pool reads `fee()` **every block** (one multicall, started when the header arrives, in parallel with the logs); it quotes only with this block's fee, otherwise → RPC. Uniswap V3 fees are fixed: no read |
| **live follow** run 2 (fixed), 25 pools, 120 blocks, 86 logs (81 swap · 3 mint · 2 burn) | **100 / 100 pool states exact · 848 / 848 quotes exact · 7 fee changes tracked · 0 reloads · 0 gaps** (OBSERVED, blocks 53,325,382–53,325,502) ✅ |

## Step 3: M1 quotes the sale from the book (✅ code, OFF by default)

```text
 Quoter.BestOut (M1 sizes, NET worker) ── V3 / CL route, pools cached, book at the block? ── yes ─► local (µs)
                                                                                └─ no ──► QuoterV2 eth_call (as before)
 route discovery (once per pair, ~70 candidates) ── always QuoterV2 (it would load every candidate pool)
```

- `detect -local-dex`. The book's pools ride on the bot's one `eth_getLogs` per block (0 extra log calls). With
  Slipstream pools loaded: +1 `eth_call` per block for their fees. A pool is loaded on first use, in the background.
  Reloads and fee reads never block the block loop.
- A route the book cannot answer goes to the quoter contract, exactly as today: an unknown pool, a pool being
  reloaded, a block the book has not applied, a swap past the loaded ticks, or a partial fill.
- Report line `local dex (X5)`: quotes local vs to RPC, pools, logs, reloads.
- M1 path check (same follow run): `dexquote.Quoter` with the book vs without, same block, every pool's direct
  route + 12 two-hop routes: run 1: 146 same · 2 DIFF (the dynamic-fee pool, before the fix) · run 2: **148 same · 0 DIFF**,
  119 of them answered by the book (the rest: first use of a route, while its pools were looked up).

## Aerodrome V2 (✅ 2026-10-31)

The Mac run showed 755 of 1,413 RPC quotes were Aerodrome V2 routes. `clmm.V2Pool` is a 1:1 port of
`aerodrome-finance/contracts` Pool.sol (main): volatile `x·y = k`, stable `x³y + y³x = k` with the pool's own
Newton loop `_get_y`, every rounding and quirk kept. State = (reserve0, reserve1) from `Sync` logs; the fee comes
from `PoolFactory.getFee(pool, stable)`, read every block (governance can change it with no pool event).

| Proof | Result |
|---|---|
| hand + independent Python port vectors (volatile, stable 6/6 and 18/6 decimals) | ✅ |
| book: Sync logs, per-block fee gate, bad log → reload, drift vs a fresh load | ✅ (race detector on) |
| **live** `clmm-check --v2`: 31 Base pools (volatile + stable: WETH/USDC, USDC/USDbC, DAI/USDC, EURC/USDC …), both directions, sizes 0.01 % → 20 % of the reserve, local vs `pool.getAmountOut` at the same block | **284 / 284 wei-exact** twice (blocks 0x32dd65f, 0x32dd6de), OBSERVED |

`detect -local-dex` now quotes these routes from the book too.

## How to re-run

```bash
go build -o bin/liqbot ./cmd/liqbot
./bin/liqbot clmm-check                     # public RPC, no key; exit 1 if any quote differs
./bin/liqbot clmm-check --span 12 --moves 0.0001,0.01,0.1
./bin/liqbot clmm-check --v2                # + Aerodrome V2 (volatile + stable) vs pool.getAmountOut
# step 2 + 3: follow live blocks (mainnet.base.org refuses eth_getLogs: "request limit reached")
./bin/liqbot clmm-check --follow 10m --max-pools 25 --logs-rpc https://base-rpc.publicnode.com
```

Output: a per-pool table and `results/43-local-dex/clmm_check_<block>.csv`, one row per case (gitignored).

## Next

| Step | What | Proof |
|---|---|---|
| Mac / server | `liqbot clmm-check --follow 10m` on your RPC, then `detect -modules m1 -local-dex` next to a run without it | report: `local dex (X5)` local ≫ RPC; NET worker / M1 plans the same; fewer 429s and quote timeouts |
| ✅ 2026-10-31 | Aerodrome V2 volatile + stable pools in the book | see below |
| later | X10 split sale + exact size: now cheap (µs per quote, no RPC) | NET per liquidation vs the 5-size grid |
