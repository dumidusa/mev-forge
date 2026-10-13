# 03 — Morpho pre-liquidations

**WHAT:** Morpho borrowers can opt in to earlier, partial liquidations. Is there money there?

**HOW**
```bash
go build -o bin/mevsim ./cmd/mevsim
./bin/mevsim preliq --chain base          # logs via HyperSync, prices via Alchemy
```

**RESULT** (Base, all history)
```text
116 pre-liq contracts · 537 borrowers opted in (124 with debt)
3,368 pre-liquidations · $712k gross bonus (lifetime) · 43 bots, top bot 15%
141 opted-in borrowers fell through to a normal liquidation (missed windows)
Activity: big in 2 crashes, almost ZERO in the last ~4 months (even during the Oct 8 crash)
```
- Same bonus as a normal liquidation in the big markets (4.38%), but only up to ~24.5% of the debt.
- Morpho's own SDK marks pre-liquidation as deprecated.

**VERDICT:** ❌ ~$0 now. Keep only as a free add-on inside the Morpho liquidation bot (no flash loan needed).

**FILES** (`base/`)
| File | What |
|---|---|
| `../preliq_report_base.txt` | The screen report of the run |
| `contracts.csv` | Every pre-liq contract + its settings |
| `events.csv` | Every past pre-liquidation (raw integers) |
| `missed_liquidations.csv` | Normal liquidations of opted-in borrowers |
| `positions.csv` | Every opted-in position at the snapshot block |

Note: this run was made before the month table was added; a new run also writes dates and a month-by-month table.
