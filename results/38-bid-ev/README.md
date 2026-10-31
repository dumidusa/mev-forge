# 38 — X1 EV-optimal bid (Discovery Report D7)

**Question:** in the races we were in time for, which priority fee per gas maximises our expected NET?

**Why it is a first-price auction:** parked validity txs waiting on the same price slot are promoted together and
ordered by fee per gas (docs/BASE_ORDERING.md §5); losers pay nothing. The highest bid wins and pays its own bid.

```text
bid b per gas  ── b ≥ winner's fee p ? ──► yes: keep v − b × gas        (v = our plan's NET before the bid)
                                      └──► no:  $0 (waiting plan) · −revert gas (normal tx)
```

**HOW**
```bash
make research-races        # race split + saves *_winner_fees.csv, then runs tools/bid_ev.py (offline)
python3 tools/bid_ev.py --gas 600000 --eth-usd 2300   # rerun with other assumptions, no RPC
```
Every policy (current rule, shares 0.25–50 % with cap 6 or 20 gwei, fixed bids at the winners' p50–p95, the
hindsight upper bound) is scored on the SAME races; the best share is fitted on one half (by block) and scored on
the other half.

**TRUST**
- winner fees OBSERVED (receipts: effectiveGasPrice − base fee) · v ESTIMATED (dry-run plan NET)
- gas per liquidation ASSUMED (`--gas`, fork 575–709k) · ETH price ASSUMED · tie = win ASSUMED
- static: rivals keep their bids (the real game reacts) → re-fit on every new run; X2 measures the win curve live
- the 2026-10-29 run computed its tips with 1.9M gas per TX (before PR #51): `our_tip_wei` there is ~3× too low,
  so this tool recomputes all bids from v and does not reuse it

**RESULT (2026-10-31, 8 h crash-wave run 2026-10-29, 226 PUBLIC in-time races, 188 waiting):**

| policy | wins | our NET | of upper bound |
|---|---|---|---|
| CURRENT 3 %, cap 6 gwei | 109 (48 %) | $35.4k | 62 % |
| 10 %, cap 6 gwei | 148 (66 %) | $36.8k | 65 % |
| **10 %, cap 20 gwei** | **167 (74 %)** | **$46.1k** | **81 %** |
| 20 %, cap 20 gwei | 182 (81 %) | $46.1k | 81 % |
| hindsight (bid = winner's fee) | 226 | $56.9k | 100 % |

- the **cap is the binding limit**: at cap 6 every share stops at ~$36.8k; cap 20 adds ~$9k
- plateau 7.5–20 % (cap 20) ≈ $45.6–46.1k → the exact share matters little; the cap does
- out of sample: fit on half 1 → 20 % scores $13.2k vs current $8.75k on half 2 (+51 %); fit on half 2 → 10 % scores
  $32.9k vs $26.7k on half 1 (+23 %) → **beats the current rule on unseen races both ways**
- cost in $: 20 gwei × 600k gas = 0.012 ETH ≈ $28 max tip per liquidation, paid only on a win (validity)
- ⚠ one 8 h crash regime · rivals may raise bids · values = dry-run NET (ESTIMATED) · gas + ETH price ASSUMED

**Decision on this branch:** `config/base_modules_w6.json` → `bid_waiting_share_bps: 1000`, `bid_cap_gwei: 20`.
⚠ the W6 profile's `max_gas_day_usd: 2` counts the planned tip: a $2–28 tip plan is dropped as "gas budget" →
raise it (ceiling $20) when going live, or most of these wins are refused by our own cap. Re-fit on the W5.7 week.
