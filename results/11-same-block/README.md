# 11 — The same-block race (R5, risk 1)

**Question:** most big Base liquidations are won in the SAME block as the Chainlink update (study 02: 61% cbXRP, 90% WETH).
How do winners do it, how much money can each method compete for, and what should we build?

Design + sources: [`docs/BASE_ORDERING.md`](../../docs/BASE_ORDERING.md) (official Base docs + builder code + contracts).
Short answer: Base **validity transactions** (live since 2026-09-30) let a signed liquidation wait inside the sequencer
for free and be promoted right after the price update → build that (W4–W5), measure first.

| File | Made by | What |
|---|---|---|
| `sameblock_report.txt` | `python3 tools/sameblock_study.py` | win classes, GROSS $/30d per method, month trend, before/after Cobalt (study 02 data) |
| `deep_recent/` | `make research` (full) | R3: last 60 days WITH failed attempts + same-block report |
| `validity_check_<UTC>.txt` | `./bin/liqbot validity-check` | proven Chainlink + Morpho slots, triggers of nearest positions |
| `flashwatch_<UTC>_report.txt` + CSVs | `./bin/liqbot flashwatch` | in which 200 ms piece updates and winners land, live |

Results: _none yet — waiting for the first runs._
