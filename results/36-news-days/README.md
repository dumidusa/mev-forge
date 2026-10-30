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

**RESULT:** not run yet.
