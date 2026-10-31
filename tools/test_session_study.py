#!/usr/bin/env python3
"""Hand-number tests for session_study.py (no data files needed)."""
import datetime as dt
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import session_study as s  # noqa: E402


def ts(y, mo, d, h, mi=0):
    return int(dt.datetime(y, mo, d, h, mi, tzinfo=dt.timezone.utc).timestamp())


def row(t, usd):
    return {"ts": t, "bonus_usd": usd, "chain": "base"}


def test_session_edges():
    assert s.session_of(ts(2026, 10, 28, 0, 0)) == "ASIA"
    assert s.session_of(ts(2026, 10, 28, 6, 59)) == "ASIA"
    assert s.session_of(ts(2026, 10, 28, 7, 0)) == "LONDON"
    assert s.session_of(ts(2026, 10, 28, 13, 29)) == "LONDON"
    assert s.session_of(ts(2026, 10, 28, 13, 30)) == "NEW YORK"  # US stocks open
    assert s.session_of(ts(2026, 10, 28, 20, 59)) == "NEW YORK"
    assert s.session_of(ts(2026, 10, 28, 21, 0)) == "LATE"
    assert s.is_weekend(ts(2026, 10, 31, 12)) and not s.is_weekend(ts(2026, 10, 30, 12))  # Sat / Fri


def test_lifts_by_hand():
    # Wed: NY $300, ASIA $100 -> NY share 75 % over 31.25 % of the day = lift 2.4; ASIA 25 % / 29.17 % = 0.857
    rows = [row(ts(2026, 10, 28, 15), 300.0), row(ts(2026, 10, 28, 3), 100.0)]
    usd, wk, t = s.shares(rows)
    l = s.lifts(usd, t)
    assert abs(l["NEW YORK"][0] - 0.75) < 1e-12 and abs(l["NEW YORK"][2] - 0.75 / (450 / 1440)) < 1e-12
    assert abs(l["ASIA"][2] - 0.25 / (420 / 1440)) < 1e-12
    assert abs(sum(t[n] for n, _, _ in s.SESSIONS) - 1.0) < 1e-12  # sessions cover the whole day
    assert wk["WEEKDAY"] == 400.0 and "WEEKEND" not in wk


def test_robust_views():
    # day 1: one crash, all in NY ($10,000); days 2 + 3: all in ASIA ($10 each)
    rows = [row(ts(2026, 10, 26, 14), 10_000.0), row(ts(2026, 10, 27, 2), 10.0), row(ts(2026, 10, 28, 2), 10.0)]
    med, n = s.per_day_median(rows)
    assert n == 3 and med["ASIA"] == 1.0 and med["NEW YORK"] == 0.0  # 2 of 3 days are all-ASIA
    rest, share, top = s.without_top_days(rows, k=1)
    assert top == ["2026-10-26"] and len(rest) == 2 and abs(share - 10_000 / 10_020) < 1e-12
    usd, cnt = s.hours(rows)
    assert usd[14] == 10_000.0 and cnt[2] == 2


if __name__ == "__main__":
    for name, f in list(globals().items()):
        if name.startswith("test_"):
            f()
            print("ok", name)
    print("all session_study tests passed")
