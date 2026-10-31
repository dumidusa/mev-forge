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

## How to re-run

```bash
go build -o bin/liqbot ./cmd/liqbot
./bin/liqbot clmm-check                     # public RPC, no key; exit 1 if any quote differs
./bin/liqbot clmm-check --span 12 --moves 0.0001,0.01,0.1
```

Output: a per-pool table and `results/43-local-dex/clmm_check_<block>.csv`, one row per case (gitignored).

## Next

| Step | What | Proof |
|---|---|---|
| 2 | keep snapshots fresh from `Swap` / `Mint` / `Burn` logs (no reload) | drift check: local state == `slot0` / `liquidity` / `ticks` on chain, every N blocks |
| 3 | M1 quotes the sale locally first, RPC only as a fallback (`ErrRange`, unknown pool) | detect run: quote timeouts → 0, same plans as the RPC path |
| later | Aerodrome V2 volatile / stable pools (x·y = k and x³y + y³x) | same differential vs `getAmountsOut` |
