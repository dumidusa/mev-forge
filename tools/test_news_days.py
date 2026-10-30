#!/usr/bin/env python3
"""Offline tests for news_days.py (hand-computed numbers).  Run:  python3 tools/test_news_days.py"""
import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import news_days as nd  # noqa: E402


class TestNewsDays(unittest.TestCase):
    def test_parse_and_hourly(self):
        t = nd.parse_utc("2026-07-02T12:30:00Z")
        self.assertEqual(t, 1782995400)
        rows = [dict(ts=7200, bonus_usd=10.0), dict(ts=7300, bonus_usd=5.0), dict(ts=3600 * 9, bonus_usd=1.0)]
        self.assertEqual(nd.hourly(rows, 1, 5), [0.0, 15.0, 0.0, 0.0])   # hour 2 -> offset 1; hour 9 outside

    def test_news_hours_clips(self):
        self.assertEqual(nd.news_hours([8], 6, 10), {8, 9})
        self.assertEqual(nd.news_hours([0, 1], 2, 10), {0, 1, 2})

    def test_lift(self):
        # 10 hours: $90 in hour 0, $1 in each other hour; news = hour 0 only
        usd = [90.0] + [1.0] * 9
        self.assertAlmostEqual(nd.lift(usd, {0}), 90.0)          # (90/1) / (9/9)
        self.assertIsNone(nd.lift(usd, set()))
        self.assertIsNone(nd.lift([5.0, 0.0], {0}))              # rest = $0

    def test_top_event_share(self):
        usd = [30.0, 0, 0, 10.0, 0, 0]
        self.assertAlmostEqual(nd.top_event_share(usd, [0, 3], 1), 0.75)   # 30 / (30 + 10)
        self.assertEqual(nd.top_event_share([0.0] * 6, [0], 1), 0.0)

    def test_day_series_and_idx(self):
        rows = [dict(ts=86400 * 10 + 5, bonus_usd=3.0), dict(ts=86400 * 12, bonus_usd=4.0)]
        usd, d0 = nd.day_series(rows, 86400 * 10, 86400 * 13)
        self.assertEqual((usd, d0), ([3.0, 0.0, 4.0], 10))                 # the $0 day 11 is kept
        fomc = 86400 * 10 + 18 * 3600                                     # 18:00 -> window ends on day 11
        cpi = 86400 * 12 + 12 * 3600 + 1800                               # 12:30 -> ends 11:30 next day (day 13)
        self.assertEqual(nd.news_day_idx([fomc, cpi], 10, 3), {0, 1, 2})

    def test_median_test(self):
        # release days 0 and 5 = $10, other 8 days = $1 -> ratio 10; of the 9 shifts only +5 gives {5, 0} again
        usd = [10.0, 1, 1, 1, 1, 10.0, 1, 1, 1, 1]
        ratio, p, a, b = nd.median_test(usd, {0, 5})
        self.assertEqual((ratio, a, b), (10.0, 10.0, 1.0))
        self.assertAlmostEqual(p, 1 / 9)
        self.assertEqual(nd.median_test([0.0] * 4, {0})[0], None)         # other days median $0 -> no ratio

    def test_perm_p(self):
        usd = [100.0] + [1.0] * 99
        lf = nd.lift(usd, nd.news_hours([0], 1, 100))
        p = nd.perm_p(usd, [0], 1, lf, iters=500)
        self.assertLess(p, 0.05)                                 # only a shift of 0 reaches the same lift
        flat = [1.0] * 100
        self.assertEqual(nd.perm_p(flat, [0], 1, nd.lift(flat, {0}), iters=200), 1.0)

    def test_daily_tags(self):
        ev = nd.parse_utc("2026-07-29T18:00:00Z")                # FOMC 18:00 -> window ends next day
        rows = [dict(ts=ev + 3600, bonus_usd=50.0), dict(ts=ev + 86400 * 3, bonus_usd=7.0)]
        usd, tags = nd.daily(rows, [("FOMC", ev)], 0, 2 ** 40)
        self.assertEqual(usd["2026-07-29"], 50.0)
        self.assertEqual(tags["2026-07-30"], {"FOMC"})
        self.assertNotIn("2026-08-01", tags)


if __name__ == "__main__":
    unittest.main()
