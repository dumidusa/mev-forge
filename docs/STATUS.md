# STATUS — where we stopped (2026-10-21, end of day)

## Weeks 1–4: proven ✅ (all OBSERVED on real Base data)
| ID | Proof | Result |
|---|---|---|
| W1 | positions exact | Morpho 0 / 11,400 · Aave 0 / 5,500 mismatches (60 min live) |
| W2.1 | oracle prices exact (incl. Chainlink SVR fixes) | 0 / 57,491 wrong (60 min live) |
| W2.7 | rule-change alert | fired live (SVR transmitSecondary) |
| C4 | oracle poll per block | 1.6 s → 0.49 s |
| W3.3 + W3.2 | replay of real liquidations (routes × 100/50/25 %) | 14 / 14, repaid == winner's 12 / 12, NET 88 % of GROSS |
| W3.4 | calldata build | < 1 ms (0.16 µs, 0 allocs) |
| W3.5 | validity-tx replay (update → our liq) | 32 / 32 ready + profitable, 0 already before, repaid exact 31 / 32, NET 80 % |
| W4 | Liquidator.sol | 31 offline tests, 100 % coverage, Slither, review; W4.1 fork read 4 / 4 |

## Open, with the place where each one closes
| Gap | Closes in |
|---|---|
| 🔴 Flashblocks inside `detect` | W5.1c |
| route search in Go (live tx has an empty route) | W5.1d |
| batch liquidation (winners: 235k gas/liq) | W5.1e |
| W2.5 / W2.6 live events · speed p95 (3.9 s at home) · 25 unproven IRMs · 10 % hot buffer | W5.7 server dry-run |
| Aave fork test | only if the chosen chain has non-SVR Aave |

## The business fact (do not forget)
Base Morpho: **88 % of liquidation $ goes through the Chainlink SVR auction (Oct)**, the winning bid ≈ 99 % of the bonus
→ the public part is small and shrinking. The proven bot is the core; WHERE it earns is decided by the strategy sprint.

## Next
1. `docs/STRATEGY.md`: top 5 candidate modules + niches, module design
2. research sprint `make research-strategies` (one command, one report) → pick modules → Week 5

## Commands that work
- `make proofs` (offline + replay + detect 60 min) · `make fork-proofs` (fork tests, ~5 min)
- `make research` / `make research-quick`
