# 73 — Idea F step 1: HyperEVM arb DRY RUN (`liqbot hyper-arb`)

Follows HyperEVM, finds two-pool arbitrage gaps on the venues results/72 verified, sizes them with the EXACT local
pool maths and logs `would send: profit $X, gas $Y`. **Sends nothing, signs nothing, needs no key.**

```text
every --poll (4 s): header("latest") ─► eth_getLogs(our 138 pools, last+1..head) ─► clmm.Book.ApplyLogs block by block
   ─► every pair × every (cheap pool, dear pool): $1 probe → backrun.Best(Y → X → Y), input ≤ min(--max-usd, Morpho's Y)
   ─► NET = GROSS − gas × (base fee + --prio-gwei) × HYPE ─► gap tracker (opened / still open / closed) ─► CSV + report
```

| Part | What | Label |
|---|---|---|
| Pools | `config/hyperevm_arb.json` (from `tools/hyperevm_arb_pools.py`): 30 pairs, 138 pools: PRJX V3 34 · HyperSwap V3 29 · Hybra 23 · V3 0x2dc0 17 · CL 0x07e6 15 · UltraSolid 13 · HyperSwap V2 7 | from results/72 |
| Verify at start | each pool: `factory()` == venue AND the factory's own lookup (`getPool(fee)` / `getPool(tickSpacing)` / `getPair`) returns it | OBSERVED: 20/20 and 28/28 in the smoke runs |
| V3 maths | `internal/clmm` (Uniswap V3 port, wei-exact) | tested since M3 |
| V2 maths | NEW `clmm.V2Pool.Classic` = UniswapV2Library.getAmountOut, `Sync(uint112,uint112)` | 5 tests (hand + 2,000 random vs big.Int) |
| HyperSwap V2 fee | 30 bps: **19 of 19 full-amount swaps EXACT, 0 above** (15 "below" = callers asked less), last 20k blocks | OBSERVED / EXACT |
| Flash | Morpho Blue `flashLoan`, fee 0 (results/72): size cap = Morpho's balance of the start token | OBSERVED |

## Public node quirk (found by the exactness check, OBSERVED 2026-11-23)

`rpc.hyperliquid.xyz` **ignores the block parameter of `eth_call`**: `slot0()` at a past block number, or even by
block hash, returns TODAY's state (and `eth_getTransactionCount` ignores it too). The first smoke run's DRIFT
(3 pools) came from this: a load at "latest" was stamped as an older block, then Mints/Burns were applied twice.

Fix (`clmm.Book.Head`, latest-only mode, on by default for this host): every load is followed by one head read; until
the book passes that block, a Mint / Burn on the pool reloads it instead (Swap / Sync logs carry the whole new state:
applying one twice is exact). Test: `TestBookLatestOnlyNode`. Drift checks compare only when the pool had no log
after the book's head (else "skipped").

## Smoke runs (cloud session, public RPC, OBSERVED)

| Run | Pools | Time | Exactness | Biggest GROSS gap | Would send (NET ≥ $0.01) |
|---|---|---|---|---|---|
| 1 (before the fix) | 20 (WHYPE/USDC, WHYPE/USDT0) | 6 min | ❌ 3 DRIFT | $0.0011 | 0 |
| 2 (fix) | same 20 | 6 min | ✅ 7 = book, 0 DRIFT, 2 skipped | $0.0019 | 0 |
| 3 (V2 pairs, `--min-net-usd 0.001`) | 28 on 3 pairs | 15 min | ✅ 26 = book, 0 DRIFT, 4 skipped | $0.0000 | 0 |

Search cost: ~7 ms per (pool pair) search, 45–124 searches per run (the $1 probe skips the rest). Start-up: ~3 calls
per pool at ~0.6 req/s = ~10 min for all 138 pools on the public node.

**Read:** in 27 minutes no gap reached $0.01 NET: consistent with results/72 (median arb $0.0003). The 1-day run on
the server (all 138 pools) gives the real "would send" count and the catchable $ (gaps still open at the next poll).

## Not covered

Algebra pools (Nest, `0x5f95…`: 2nd-largest venue by swaps), PancakeSwap-V3-style `0x2566…`, V4-style / custom PMMs:
no exact maths in `internal/clmm` yet · 3-pool cycles · HyperCore legs · ordering inside a block (official docs not
reachable from the cloud session).

## Step 2: the contract (`contracts/src/HyperArb.sol`, nothing deployed)

Morpho flash (fee 0) → 2–4 hops (V3-style CL with either callback name, Uniswap V2 pairs) → repay → profit ≥ minProfit
to OWNER, else revert. Details + test table: `contracts/README.md` (HyperArb section).

| Proof | Result | Label |
|---|---|---|
| Fork, CL→CL (HyperSwap V3 → PRJX), real Morpho | profit = the pools' own quotes **to the wei** (24.25 USDC on a whale-opened gap) | EXACT |
| Fork, CL→V2 (PRJX → HyperSwap V2 WHYPE/USD₮0) | = PRJX quote + 30 bps hand formula, to the wei | EXACT |
| Gas of `arb()` | 294k (CL+CL) / 238k (CL+V2) + 21k base → dry run `--gas` default now **320k** | OBSERVED |
| Offline | 26 tests, 100 % branches, fuzz 256 runs | — |
| V2 liquidity | HyperSwap V2 WHYPE/USDC pair ≈ $1 · WHYPE/USD₮0 ≈ $950 (the deepest V2 pair in the list) | OBSERVED |

Gas in $ (ESTIMATED): 320k × (0.1 base + 0.1 tip) gwei × HYPE $62 ≈ **$0.004 per try** (a lost try = a revert costs less).
