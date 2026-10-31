# 41 — X4 lane priority: closeness vs first-passage (Discovery Report D8)

**Why:** W6 has 1–2 validity lanes; which waiting plans get them decides most of the wins we can have.

```text
closeness       priority = NET × 10,000 / (10,000 + 200 × gap_bps)          ASSUMED weights (0.5 % = ½, 2 % = ⅕)
first-passage   priority = NET × P(the price reaches the trigger within 20 s)
                P = 2 Φ(−d / (σ √T)),  d = −ln(1 − gap),  σ = the feed's own volatility (EWMA of its updates)
```
The P formula is the reflection principle for a driftless random walk (ESTABLISHED); for oracle prices it is an
ESTIMATE (fat tails, deviation steps). σ is estimated per feed from live AnswerUpdated changes (quadratic
variation: squared changes over irregular updates still estimate σ² × time); < 5 updates = closeness fallback on
the same scale.

**HOW**
```bash
./bin/liqbot detect -modules m1 ...           # writes *_waits.csv (block, key, gap, sigma) for every waiting plan
make research-lanes                           # offline: hits@k and NET of hits per model
./bin/liqbot detect ... -m1-lane-model first-passage    # use it (default stays closeness)
```

**TRUST:** hits OBSERVED (real liquidations within 10 blocks) · NET ESTIMATED (dry-run plans) · a hit = our parked
tx would have been in that race; who wins it is the fee (X1/X2).

**O2 step 2 (opt-cex-lanes):** with `-cex binance` detect streams public Binance bookTicker prices and ranks the
waiting candidates (exact trigger search + lanes) by the **effective gap** = on-chain gap + Binance move since the
feed's last answer (`waits.csv` columns `cex_move`, `eff_gap`). `make research-lanes` then also scores
`cex+closeness` and `cex+first-passage`.

**RESULT:** ⏳ needs a detect run with this version (W5.7 dry-run week).
