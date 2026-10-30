# 36 — News days: do FOMC / CPI / jobs report days bring more liquidation $?

**WHAT:** joins the Stage 1 liquidation history on disk with the US macro calendar (`config/us_macro_events.json`)
and asks if the hours after a scheduled release carry more liquidation money than other hours.

**HOW**
```bash
make research-news            # offline, no keys: tools/news_days.py
```

| Output | Meaning |
|---|---|
| time share vs $ share | e.g. news windows = 9 % of the time but 19 % of the $ |
| lift | ($ per news hour) / ($ per normal hour); 1.0 = no difference |
| p (chance) | share of 2,000 random calendar shifts with a lift this high; < 0.05 = unlikely to be luck |
| ⚠ one event | one release window holds > 50 % of the news $ → one big day, not a pattern |
| top 10 days | the biggest liquidation days and whether a release touched them |

**TRUST**
- bonus $ = GROSS (Stage 1, EXACT oracle prices, verified rows only)
- event dates: secondary calendars (federalreserve.gov / bls.gov blocked in the cloud) → check on the official pages
- calendar covers 2026-07-01 .. 2026-12-31 only; PCE, Jackson Hole, speeches and unscheduled news are not in it
- few events (≈ 8–10 in a 90-day Stage 1) → read p and the ⚠ line, not only the lift

## RESULT — 2026-10-30, 19,499 verified liquidations, 2026-07-15 .. 2026-10-22 (99 days), GROSS $3.26M, 8 releases

| Window | All chains lift | p | Base lift | p |
|---|---|---|---|---|
| 6 h after release | 0.61 | 0.31 | 0.55 | 0.35 |
| 24 h after release | 0.70 | 0.34 | 1.10 (⚠ one event = 90 %) | 0.32 |

- **No proof** that scheduled US releases bring more liquidation $: lift ≤ 1 for all chains, no p < 0.05 anywhere (ESTIMATED)
- the 2 biggest days = **48 % of all $** and neither was a release day: Aug 25 (29 %), Oct 8 (19 %) → crashes are unscheduled
- per-day median test (all day-shifts of the calendar, $0 days kept; ESTIMATED):

  | Group | release days | other days | ratio | p |
  |---|---|---|---|---|
  | all chains | $10,189 (16 d) | $5,191 (84 d) | 1.96x | 0.17 |
  | Ethereum | $1,885 | $864 | 2.18x | 0.19 |
  | **Base** | **$103** | **$565** | **0.18x** | 0.93 |
  | HyperEVM | $11 | $78 | 0.14x | 0.88 |

  → the "busier release day" hint = luck (p > 0.15 everywhere); it came from Ethereum, and on Base (our chain) release
  days were even QUIETER than normal days
- the few lifts > 1 (Base CPI 24 h, HyperEVM FOMC / NFP) each sit on ONE event (⚠ ≥ 90 %) → one big day, not a pattern

**Decision:** no caps or strategy change for news days. Keep the cheap ops rule (bot up, wallets funded, no deploys
± 2 h around FOMC / CPI / NFP). Uptime matters more than the calendar: the money days were not on it.
