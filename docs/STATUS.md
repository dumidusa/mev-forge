# STATUS — where we stopped (2026-10-20, end of day)

## Done
| Week | What | Proof |
|---|---|---|
| W2 | detect: exact Morpho + Aave math, exact IRM, index, alerts, W2.6 classes, mock filter, outage-safe | live runs: positions 0 drift, IRM 1,084 markets exact, Aave local HF 0 mismatches |
| W2 | flashwatch on pendingLogs (0.1 MB/h, 8/8 coverage, stream lead p50 923 ms) | 3-min check ✅ |
| W4 | Liquidator.sol (Morpho + Aave via Morpho flash loan), 31 offline tests, 100% coverage, Slither, review (1 critical + 2 high fixed) | `forge test` on Mac: 36 pass ✅ |
| W4.1 | fork test: Morpho slots == getters | ✅ on Mac |
| Research | R1 R2 ✅, R5 🟡, R3 60-day ✅; R11–R19 + docs/IDEAS.md added | results/ |

## ⚠️ New finding 2026-10-21
Big cbXRP winners use **Chainlink SVR** (price written inside their own tx). R2 was wrong for those feeds.
Run R2b (`python3 tools/svr_check.py --top 300`) before building more of the validity-tx path.

## Proofs still open (finish these first, ONE at a time — no new building)
1. W3.3 / W4.2 / W4.7 replay with the SVR price: `cd contracts && forge test --match-contract ReplayMorpho -vv`
2. W2 2 h live run: detect + flashwatch (latency fix, W2.6, oracle drift lines)
3. W2.1 oracle: follow SVR secondary prices (code fix) + explain the 16 drift mismatches
4. W3.2 best size on the fork, W3.4 latency measurement

## Open — do these next, in order
| # | Step | Command | Status |
|---|---|---|---|
| B | W4.2 + W3.3 replay of real liquidations | `python3 tools/w4_replay_cases.py --n 3` then `cd contracts && forge test --match-contract ReplayMorpho -vv` | ⏳ last fix 3ba7741 (price-update txs first) not run yet |
| C | end of Week 2: 2 h live | `detect -duration 2h` + `flashwatch -duration 2h` together | ⬜ |
| W3 rest | W3.4 latency, W3.5 validity replay (mostly = B) | I build | ⬜ |
| W5 | sender + safety + strategy plug-in framework + validity sender on Sepolia | I build | ⬜ |

## Skipped / deferred on purpose
- W3 as a separate week: its main item (replay) is done inside W4's ReplayMorpho
- C1 snapshot on disk, C2 push logs, C4 near-only polling (measure first)
- Aave fork test (Aave Base = SVR auction, not the fast path)
