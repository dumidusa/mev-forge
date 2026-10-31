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

**RESULT:** ⏳ run `make research-races` on the Mac.
