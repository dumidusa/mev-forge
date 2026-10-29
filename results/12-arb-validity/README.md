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
| (none yet) | | | | | |
