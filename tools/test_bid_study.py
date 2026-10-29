#!/usr/bin/env python3
"""Offline tests for bid_study.py (hand-computed numbers, no network).  Run:  python3 tools/test_bid_study.py"""
import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import bid_study as b  # noqa: E402

RULE = dict(share_bps=1000, floor_gwei=0.002, cap_gwei=1.0)
AFTER = b.COBALT_TS + 86400


class TestBid(unittest.TestCase):
    def test_eth_px_and_tip(self):
        # 500k gas x 0.01 gwei = 5e12 wei + L1 1e12 wei = 6e12 wei = 0.000006 ETH; the study said gas $0.024 -> ETH $4,000
        self.assertAlmostEqual(b.eth_px(0.024, 500_000, 10_000_000, 1_000_000_000_000), 4000, places=6)
        self.assertIsNone(b.eth_px(0, 500_000, 1, 0))
        # 0.1 gwei x 500k gas = 5e13 wei = 0.00005 ETH x $4,000 = $0.20
        self.assertAlmostEqual(b.tip_usd(0.1, 500_000, 4000), 0.20, places=9)

    def test_our_tip(self):
        # NET $86, ETH $4,000, 600k gas: 10% = $8.6 = 2.15e15 wei / 600k = 3.58 gwei -> cap 1 gwei
        self.assertEqual(b.our_tip_gwei(RULE, 86, 600_000, 4000), 1.0)
        # NET $5 -> $0.5 = 1.25e14 wei / 600k = 0.2083 gwei
        self.assertAlmostEqual(b.our_tip_gwei(RULE, 5, 600_000, 4000), 0.208333, places=5)
        # NET 1 cent: floor 0.002 gwei x 600k = 1.2e12 wei = $0.0048 < $0.01 -> floor
        self.assertEqual(b.our_tip_gwei(RULE, 0.01, 600_000, 4000), 0.002)
        # NET $0.004: the floor costs more -> skip
        self.assertIsNone(b.our_tip_gwei(RULE, 0.004, 600_000, 4000))
        self.assertIsNone(b.our_tip_gwei(RULE, -1, 600_000, 4000))

    def row(self, prio, bonus, svr="PUBLIC", ts=AFTER, bot="0xbot1"):
        # winner: 500k gas, ETH $4,000, gas $ = base part $0.5 + its tip
        return dict(cls="SAME-NEXT", svr=svr, prio_gwei=prio, gas_used=500_000, px=4000.0, bonus_usd=bonus,
                    gas_usd=0.5 + b.tip_usd(prio, 500_000, 4000), ts=ts, bot=bot, eoa="0xe")

    def test_analyse(self):
        rows = [self.row(0.002, 100), self.row(5.0, 1000), self.row(0.1, 50, svr="SVR"), self.row(0.01, 10, ts=b.COBALT_TS - 1)]
        res = b.analyse(rows, RULE, 600_000)
        a = res["after Cobalt"]
        self.assertEqual((a["n"], a["svr"], a["public"]), (3, 1, 2))
        # tip share: 0.002 gwei x 500k x $4k = $0.004 of $100 = 0.004 %; 5 gwei -> $10 of $1,000 = 1 %
        self.assertAlmostEqual(sorted(a["share"])[0], 0.00004, places=9)
        self.assertAlmostEqual(sorted(a["share"])[1], 0.01, places=9)
        # ours: NET(100) = 82 - 0.6 -> capped 1 gwei > 0.002 -> beat; NET(1000) -> cap 1 gwei < 5 gwei -> lose
        self.assertEqual((a["ours"]["beat"], a["ours"]["n"], a["ours"]["beat_usd"]), (1, 2, 100))
        self.assertEqual(res["before Cobalt"]["public"], 1)


if __name__ == "__main__":
    unittest.main()
