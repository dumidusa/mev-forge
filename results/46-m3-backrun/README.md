# 46 · M3 backrun dry run: what gaps do swaps open on Base, and who takes them?

**Question.** R9 (results/12) says 94–98 % of Base arbs are same-block backruns of ONE swap. Before building M3
(validity-tx backruns), measure it ourselves, exactly: after each swap, how big is the best two-pool arb, and does a
rival's next tx take it?

```text
block ─► getLogs(our pools) ─► Replay: tx by tx on pre-block copies ─► after each swap: best gap vs the pair's other pools
                             └► Book (X5) = chain state ─► replay end state == book? (exactness)     └► closed by next tx / later / open
```

- `internal/modules/backrun`: `Best` = exact cycle search (buy X with Y on pool A, sell on pool B), integer ternary
  search over local pool maths (Uniswap V3 / Slipstream / Aerodrome V2, wei-exact from X5). `Replay` = one block, tx by tx.
- `liqbot m3-detect`: separate process, public RPCs, no keys, **sends nothing**. Every pair of the token list with 2+ pools.
- NET for us (ESTIMATED) = GROSS × (1 − 56 % tip, R9 winners' p50) − gas (250k gas × base fee, ASSUMED + $0.002 L1).
- Tests: hand numbers (no-fee closed form: best in 50,000 → profit ≈ 5,000), brute force over every input,
  CL vs V2 grid, fees, cap, replay closed / open / bad log.

## Run 1 (2026-10-31 16:35–16:50 UTC, **Saturday** = quiet, 15 min, cloud, public RPCs)

6 tokens (WETH, USDC, cbBTC, cbETH, cbXRP, AERO) · 88 pools on 12 pairs

| | value |
|---|---|
| blocks / txs touching our pools | 393 / 718 (OBSERVED) |
| replay end state = chain | **34,584 / 34,584 pools exact**, 0 bad logs (OBSERVED) |
| replay speed | 0.75 ms per tx incl. ~26 arb searches (OBSERVED) |
| gaps ≥ $0.01 GROSS | **3** · max $0.09 · sum $0.12 (OBSERVED) |
| who took them | next tx 2 of 3 · open at block end 1 of 3 (OBSERVED, tiny sample) |
| per day, all bots | GROSS ≈ $12 (ESTIMATED, ×96) · NET us at 5 % share ≈ $0.19 |

**Read:**
- the tool works and is exact; the money is NOT on blue-chip pairs between the same-pair pools: aggregators and
  bots keep WETH/USDC, cbBTC, AERO pools aligned to < $0.10
- R9's calm day = $14.8k GROSS on ALL Base pools; its top arbs were long-tail tokens → our token list sees ~0.1 % of it
- ⚠ one quiet Saturday window (weekend lift 0.35, results/45) · 2 pools per cycle only (no 3-pool / cross-pair cycles)
  · Uniswap V4 and other DEXes not watched · tiny sample → not yet a verdict on M3

## Run 2: long tail (`--discover 150 --discover-pools 100`, 2026-10-31 16:55–17:15 UTC, Saturday, 10 min)

Discovery: 388 pools swapped in 150 blocks (all of Base) → the 100 busiest on our venues → 73 pairs, 68 tokens
(62 discovered = `*`, prices from DEX pools only, NOT checked vs DefiLlama) → **232 pools on 50 pairs** with 2+ pools.
Following = ONE `eth_getBlockReceipts` per block (public RPCs refuse topic-only `eth_getLogs`), 0 rate limits.

| | value (OBSERVED unless marked) |
|---|---|
| blocks / txs touching our pools | 398 / 3,163 |
| replay end state = chain | **92,336 / 92,336 pools exact**, 0 bad logs |
| replay speed | 0.56 ms per tx (~16 arb searches each) |
| gaps ≥ $0.01 GROSS | **13** (all in the first 5 min; 0 in the second 5) · p50 $0.02 · max $0.17 · sum $0.46 |
| who took them | **next tx 85 %** · later tx 8 % · open at block end 8 % |
| where | WETH/USDC 63 % · WETH/MORPHO* 22 % · VIRTUAL*/WETH 16 % |
| per day, all bots | GROSS ≈ **$66** (ESTIMATED, ×144) · NET us at 5 % ≈ **$1** · 20 % ≈ $4 |

**Read:**
- the gaps are real and **contested**: 85 % are closed by the very next tx = a rival's backrun (R9's fee war, seen live)
- two-pool same-pair gaps on Uniswap V3 / Slipstream / Aerodrome V2 ≈ **$66/day for all bots** = ~0.4 % of R9's calm
  day ($14.8k GROSS) → that money is somewhere we do not look: multi-pool / cross-pair cycles, Uniswap V4 (singleton,
  no per-pool address), other DEXes (PancakeSwap V3, BaseSwap …), and big rare swaps (crash days ≈ 9× calm)
- ⚠ quiet Saturday, 10 min, ×144 extrapolation = weak; but even ×10 for a busy weekday stays < $500/month NET at 5 %

## Next

| step | what | decides |
|---|---|---|
| ✅ M3.1b | long-tail pools (`--discover`) | done: ≈ $66/day all bots on 2-pool gaps (Saturday) |
| M3.1d | **where R9's money is**: decode R9's top arb txs (which pools / DEXes / how many hops) before building more search | 3-pool? V4? other DEX? |
| 24 h | `m3-detect --discover 300 --duration 24h` on the server next to W5.7 (separate process) | weekday + NY hours number |
| M3.1c | 3-pool cycles (X → WETH → USDC → X) | triangle share of R9's arbs |
| stop rule | 24 h with long tail still < $500/month NET at 5 % → M3 ❌ (RULE 3), effort back to M1 | |

## How to re-run

```bash
go build -o bin/liqbot ./cmd/liqbot
./bin/liqbot m3-detect -duration 1h                       # public RPCs, no key
./bin/liqbot m3-detect -duration 24h -min-usd 0.01 -tokens weth,usdc,name=0x...   # your own token list
```

Output: running report every 10 min, final report, `results/46-m3-backrun/m3_detect_<block>.csv` (one row per gap).
