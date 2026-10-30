#!/usr/bin/env python3
"""Offline tests for race_svr_split.py.  Run:  python3 tools/test_race_svr_split.py"""
import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import race_svr_split as rs  # noqa: E402


class TestSplit(unittest.TestCase):
    def test_split(self):
        rows = [dict(race="in-time-waiting", tx="0xa", our_net_cents="1000"),
                dict(race="in-time-waiting", tx="0xb", our_net_cents="500"),
                dict(race="in-time", tx="0xc", our_net_cents="200"),
                dict(race="no-plan", tx="0xd", our_net_cents="0"),        # not kept
                dict(race="late", tx="0xe", our_net_cents="bad")]          # bad number = 0
        res = rs.split(rows, {"0xa": "SVR", "0xb": "PUBLIC", "0xc": "PUBLIC", "0xe": "SVR"})
        self.assertEqual(res[("in-time-waiting", "SVR")], [1, 1000])
        self.assertEqual(res[("in-time-waiting", "PUBLIC")], [1, 500])
        self.assertEqual(res[("in-time", "PUBLIC")], [1, 200])
        self.assertEqual(res[("late", "SVR")], [1, 0])
        self.assertNotIn(("no-plan", "?"), res)


if __name__ == "__main__":
    unittest.main()
