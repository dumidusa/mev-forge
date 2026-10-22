# 25 — Strategy sprint 1 (2026-10-22): where can the liquidation module (M1) earn?

**HOW:** `make research-strategies` → `tools/svr_multi.py` (SVR share + builder bribe on the 150 biggest txs per
chain, receipts) + `tools/strategy_report.py` (Stage 1 files on disk, 90 days, verified prices only).

## RESULT — NET for us per 30 days (ESTIMATED: capture = avg of bots #2–#10, 80 % kept after the DEX sale)
| Chain | Report | Honest read | Why |
|---|---|---|---|
| Base | $4.8k | ~$4.8k | SVR 74 % removed (OBSERVED) · 63 % from one month ⚠ |
| HyperEVM | $2.4k | ~$2.4k | SVR 0 % · 60 % one month ⚠ |
| Avalanche | $1.2k | ~$1.2k | add-on |
| Ethereum Aave | $1.1k | < $1.1k | **SVR 92 %** (64 txs = the bundle kind: update tx right before the liq) |
| Ethereum Morpho | $4.5k | ~$0 dependable | 89 % one event (PT-reUSD) + leader 83 % → CLAUDE.md §6: no extra work if leader > 80 % |
| **M1 total** | $15.0k | **≈ $8–10k** | crash-wave income: median liquidation $0.06–9 |

**TRUST**
- ✅ SVR detection smoke-tested on 19 real liquidations (Base in-tx, Ethereum bundle path).
- ⚠️ Bribes = LOWER bound everywhere: Alchemy free tier gives no `debug_traceTransaction` → priority fee only,
  direct coinbase transfers missed (matters most on Ethereum).
- ⚠️ Period = first to last liquidation per chain (ASSUMED ≈ 90 days).

**Niches:** R15 4 venues ($0.6–2.6k GROSS, ≤ 3 bots) → small add-on · R17 59 borrowers, 77 h apart → no speed
edge ❌ · R18 dust: Base $931/30d for ALL bots ❌.

**M3 (L2 arb on Base, 1 day 2026-10-21/22, OBSERVED amounts, ESTIMATED USD):** 2.39M swaps, 59,266 arb txs
- all bots NET $53.6k/day ($1.6M/30d) — ⚠ one bot 0x470c… made $31.6k in 3 arbs (59 % of the day: one-off)
  and long-tail "?" tokens show $40k with leader 100 % (illiquid DefiLlama prices) → not steady
- steady part: major-token arbs without the outlier ≈ $18k/day ≈ **$540k/30d all bots**; v3+v4 leader 72 %
- est. you (major, avg of bots #2–#10) ≈ **$39k/30d GROSS**; median arb $0.00
- spam cost NOT measured (Envio HTTP 429; fixed: wait on 429 instead of shrinking the range)
- read: biggest pie we have seen; with validity txs (lost attempt = $0) a realistic share ≈ $5–20k/month
  (ESTIMATED, a per-gas fee race vs bots that win 72 %) → strongest strategy-#2 candidate, unproven
