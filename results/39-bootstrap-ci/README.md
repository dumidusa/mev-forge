# 39 — X7 confidence intervals for "$ per month" (Discovery Report D11)

Monthly numbers so far are a sum over heavy-tailed days (top 2 days = 48 % of 99 days, OBSERVED) or "one day × 30".
This tool resamples whole 3-day blocks of real days and reports the 30-day total as a **median and 80 % / 95 %
intervals**, per chain and for the top markets.

```bash
make research-ci          # offline, no keys, Stage 1 liqs.csv on disk
```

How to use it: decide on the **lower end (p10)**, not the point estimate. A median far below the mean = a few crash
days made the number (the tool flags it). These are ALL-BOT GROSS totals: SVR (R2b) and our share (X2) still come off.

**TRUST:** daily $ EXACT (Stage 1) · intervals ESTIMATED: they assume next month is a random mix of past days; a new
regime (more SVR, a calmer market) is not in the data.

**RESULT:** ⏳ run `make research-ci`.
