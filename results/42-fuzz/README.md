# 42 — X13 fuzzing + invariants (Discovery Report D22)

Correctness is an edge: every revert we avoid is gas we keep, and every exact answer is a bid we can afford.

## Go native fuzzing (random inputs vs an independent reference or a hard rule)

| Target | Checks | Run here (2026-10-31) |
|---|---|---|
| `FuzzSharesMath` (morpho) | ToAssets/ToShares Up/Down == a separate big.Int reference; overflow = error; shares→assets→shares never makes money | **1.29 M inputs, 40 s: 0 mismatches** |
| `FuzzHealthAndLiq` (morpho) | CheckHealth == reference (coll × price, LLTV, debt rounded up); MaxLiq / LiqPart never seize > collateral, never repay > debt, part ≤ whole, bonus ≤ value | **1.96 M inputs, 60 s: 0** |
| `FuzzTriggerEdge` (validity) | at the trigger X the position IS liquidatable, at X + 1 it is NOT (every waiting tx relies on this) | **60 s: 0** |
| `FuzzTip` (bid) | tip always in [floor, cap]; cost < NET; more NET never lowers the tip | **1.54 M inputs, 30 s: 0** |
| `FuzzRead` (pnl) | the ledger parser never panics on any file content | **1.02 M inputs, 20 s: 0** |

Two failures during writing were in the TEST references (an `int64` overflow of 1e19, an untyped constant), not
in the bot code; both fixed. Seeds run in every `go test`; longer: `make fuzz FUZZTIME=5m`.

## Foundry invariant test (`contracts/test/LiquidatorInvariant.t.sol`, Mac only)

Foundry calls a Handler in random sequences — bot liquidations with random size / minProfit / repay ratio /
hostile pool (asks more, calls back twice, never asks) and attacker calls (not-bot liquidate, fake Morpho and
swap callbacks, sweep, setBot) — and after EVERY call checks:

| Invariant | Meaning |
|---|---|
| `invariant_holdsNothing` | the Liquidator keeps no USDC / COLL between txs (§1) |
| `invariant_ownerGetsExactlyTheProfit` | the owner's balance == the sum of profits the contract reported, nothing else |
| `invariant_attackerGetsNothing` | the attacker never gets a token and never becomes a bot |

```bash
cd contracts && forge test --mt invariant -vv     # default 256 runs x 500 calls
```
**RESULT (Mac, 2026-10-31):** compiled first time; **3 invariants PASS over 256 runs × 500 calls = 128,000 random
calls** (attack 64,146 · botLiquidate 63,854), 23.5 s. Go fuzzers on the Mac, 30 s each, all PASS: SharesMath
4.13 M · HealthAndLiq 4.19 M · TriggerEdge 2.91 M · Tip 11.85 M · Read 3.47 M inputs (OBSERVED).
Gap found in the test itself: it could not show HOW MANY liquidations succeeded (a run where all revert would pass
the owner invariant trivially) → `afterInvariant` now requires ≥ 1 win and ≥ 1 revert per run; rerun once.
