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

**M3 (L2 arb, validity view):** run failed in the spam step (bot txs > 1 MB per 200 blocks) → fixed
(min 5-block requests, report continues without spam, PASS 1 cached). Rerun: `make research-strategies`
(reuses PASS 1 if < 3 days old).
