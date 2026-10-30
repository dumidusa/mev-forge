# 12 · R9 Base DEX arb with validity txs (decides M3)

`make research-arb`: refreshes study 06 for Base (1 day, `tools/l2_arb_scan.py`), then `tools/arb_validity_study.py`
classifies the most profitable arbs by what triggered them:

| class | meaning | who can take it |
|---|---|---|
| BACKRUN-NEXT | the tx right after the last other swap on its pools | a validity tx (waits, promoted after the trigger) or a very fast bot: a **fee** game |
| BACKRUN-LATER | same block, later | Flashblocks-speed bots |
| NO-TRIGGER | no swap on its pools earlier in the block (stale pool) | a block-level watcher + fee |

Why: study 06 (2026-10-12) said ❌ — gas = 29 % of gross, bots win by spamming; Base arb ≈ **$123k / 30 d NET all
bots** (1 day x 30, ESTIMATED). A lost validity tx costs $0, so the spam cost disappears for a waiting bot.
Limit: a validity predicate is ONE storage threshold → only arbs created by one pool move fit.

## Runs

| date | validity-able GROSS / 30 d | BACKRUN-NEXT share | winners' prio p50 | top bot | decision |
|---|---|---|---|---|---|
| 2026-10-29 (1 day, **crash-wave day**) | $965k (×30, ESTIMATED) | 59.5 % of the top-400 GROSS (269 arbs) | NEXT 6.2 gwei · tip = **29.9 %** of profit (p50) · LATER 2.0 gwei, 9.6 % | NEXT 41 % of 35 · LATER 58 % of 37 | ⚠ not yet: re-run on a calm day |

**2026-10-29 read:**
- 99.6 % of the big arbs are backruns of ONE trigger swap → the shape fits validity txs (NO-TRIGGER 0.4 %, OBSERVED)
- BACKRUN-NEXT winners pay **~30 % of profit as priority fee** (p50, OBSERVED) → a fee auction already; the first
  report's "keep" used a 3 % tip = too high. Fixed: keep now pays the winners' p50 tip → 5 % share ≈ $37.8k / 30 d
- ⚠ day concentration: this day = 147,532 arbs, $1.08M / 30 d NET all bots vs 37,169 arbs, $123k / 30 d on 2026-10-12
  (≈ 9x) → the Oct 29 crash; ×30 of one crash day is NOT a month
- ⚠ top long-tail tokens with no symbol (0xe904… $111k / 30 d from 70 arbs): DefiLlama price "now", unverified
- needs: the arb contract must size ON-CHAIN (the trigger swap size is unknown when the tx is signed)
- next: `ARB_END=2026-10-27 make research-arb` (Mon Oct 26, calm) → the month = between the two days
