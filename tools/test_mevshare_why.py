#!/usr/bin/env python3
"""Offline tests for tools/mevshare_why.py (hand-made rows)."""
import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import mevshare_why as m  # noqa: E402


def row(**k):
    r = dict(would_send="true", pair="USDC/WETH", in_raw="1000000000000000000", profit_raw="1000000000000000",
             size_usd="1700", net_usd="0.5", landed="false", real_gross_usd="-1", backrun_next_tx="false",
             unverified="false", sent="false", not_sent_why="book behind the chain", recv_utc="2026-11-28T00:00:00Z")
    r.update(k)
    return r


class T(unittest.TestCase):
    def test_flags(self):
        fl, gap = m.flags(row(), 1700)
        self.assertEqual(fl, [])
        self.assertAlmostEqual(gap, 0.001)
        # 10 % gap, price 10x off, unverified, landed $300 real gap nobody took
        fl, _ = m.flags(row(profit_raw="100000000000000000", size_usd="17000", unverified="true", landed="true",
                            real_gross_usd="300", net_usd="300"), 1700)
        self.assertEqual(len(fl), 4)
        self.assertIn("gap 10.0%", fl[0])

    def test_why(self):
        self.assertEqual(m.why_not_sent(row()), "book behind the chain")
        self.assertEqual(m.why_not_sent(row(sent="true", send_err="")), "SENT")
        self.assertTrue(m.why_not_sent(row(not_sent_why="")).startswith("(no reason"))

    def test_report(self):
        rows = [row(net_usd="344", landed="true", real_gross_usd="350", profit_raw="200000000000000000"), row(), row(would_send="false")]
        t = m.report(rows, 1700, 5)
        self.assertIn("would-sends 2", t)
        self.assertIn("B  the 1 would-sends whose user tx LANDED", t)
        self.assertIn("that NO rival took", t)
        self.assertIn("   2  book behind the chain", t)


if __name__ == "__main__":
    unittest.main()
