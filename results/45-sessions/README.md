# 45 · Sessions: which UTC hours carry the liquidation money?

Run 2026-10-31 on the Mac (`make research-sessions`): 19,499 verified liquidations, 2026-07-15 .. 2026-10-22,
GROSS $3.26M (Stage 1, OBSERVED). Sri Lanka = UTC + 5:30.

| Session (UTC) · Sri Lanka | all days: $ share (lift) | without top 2 days (lift) | per-day median share |
|---|---|---|---|
| ASIA 00–07 · 05:30–12:30 | 41.6 % (1.42) | 22.6 % (0.77) | 6.5 % |
| LONDON 07–13:30 · 12:30–19:00 | 11.6 % (0.43) | 22.0 % (0.81) | 10.2 % |
| **NEW YORK 13:30–21 · 19:00–02:30** | 34.6 % (1.11) | 32.2 % (**1.03**) | **18.1 %** (highest) |
| LATE 21–24 · 02:30–05:30 | 12.2 % (0.98) | 23.2 % (1.86) | 1.0 % |
| **WEEKEND** | 9.9 % (**0.35**) | 19.3 % (**0.68**) | — |

**Base (our chain): NEW YORK 56.9 % of $, lift 1.82** · Ethereum: ASIA 54 % · HyperEVM: spread (0.72–1.17).

## What it means

1. **Crashes come at any hour.** The single hour 04:00 UTC (09:30 Sri Lanka) = 30.9 % of all $: one crash
   (⚠ concentration, the top 2 days = 48 % of $). "Asia = most money" is that one crash, not a pattern
   (lift 1.42 → 0.77 without it). → **uptime 24/7 matters more than the clock.**
2. **On a normal day, New York hours get the most** (per-day median 18 % vs 6–10 %), and NY stays ≥ 1 in every
   view. On **Base**, NY hours hold 57 % of the money.
3. **Weekends are quiet in every view** (lift 0.35 / 0.68).
4. So: compare test runs from the **same session**; short Mac tests → start ~19:00–20:00 Sri Lanka;
   **updates / restarts → weekend mornings, Sri Lanka time** (weekend + Asia hours = the quietest).

Not measured: the robust views per chain (Base without its top days). From Nov 2026 (US winter time) the NY
open is 14:30 UTC = 20:00 Sri Lanka.
