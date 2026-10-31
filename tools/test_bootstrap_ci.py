#!/usr/bin/env python3
"""Offline tests for bootstrap_ci.py (hand-computed numbers).  Run:  python3 tools/test_bootstrap_ci.py"""
import os
import random
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import bootstrap_ci as bc  # noqa: E402


class TestBootstrap(unittest.TestCase):
    def test_daily_keeps_zero_days(self):
        rows = [dict(ts=86400 * 10 + 5, bonus_usd=3.0, chain="base"), dict(ts=86400 * 12, bonus_usd=4.0, chain="base"),
                dict(ts=86400 * 12 + 9, bonus_usd=1.0, chain="eth")]
        d, n = bc.daily(rows, key=lambda r: r["chain"])
        self.assertEqual(n, 3)
        self.assertEqual(d["base"], [3.0, 0.0, 4.0])
        self.assertEqual(d["eth"], [0.0, 0.0, 1.0])

    def test_block_draw_wraps(self):
        class R:  # always starts at the last day: blocks of 3 wrap around -> days 4, 0, 1, then 4, 0, ...
            def randrange(self, n):
                return n - 1
        self.assertEqual(bc.block_draw([1, 2, 3, 4, 5], 5, 3, R()), 5 + 1 + 2 + 5 + 1)

    def test_constant_days_collapse(self):
        c = bc.interval([10.0] * 20, horizon=30, block=3, draws=200)
        for k in ("point", "median", "p10", "p90", "p2_5", "p97_5"):
            self.assertAlmostEqual(c[k], 300.0)
        self.assertAlmostEqual(c["top_day_share"], 0.05)

    def test_one_crash_day_is_visible(self):
        days = [1.0] * 99 + [1000.0]  # one crash = 91 % of the total
        c = bc.interval(days, horizon=30, block=3, draws=2000)
        self.assertAlmostEqual(c["point"], 1099 / 100 * 30)
        self.assertLess(c["median"], 0.2 * c["point"])  # most months have no crash: the median is ~30
        self.assertGreater(c["p97_5"], 900)             # some months have it
        self.assertGreater(c["top_day_share"], 0.9)

    def test_quantile(self):
        self.assertEqual(bc.quantile([4, 1, 3, 2], 0.5), 2.5)
        self.assertEqual(bc.quantile([], 0.5), 0.0)

    def test_reproducible(self):
        a = bc.interval([random.Random(1).random() for _ in range(50)], draws=300, seed=5)
        b = bc.interval([random.Random(1).random() for _ in range(50)], draws=300, seed=5)
        self.assertEqual(a, b)


if __name__ == "__main__":
    unittest.main()
