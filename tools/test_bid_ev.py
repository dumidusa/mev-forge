#!/usr/bin/env python3
"""Offline tests for bid_ev.py (hand-computed numbers).  Run:  python3 tools/test_bid_ev.py"""
import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import bid_ev as be  # noqa: E402


class TestBidEV(unittest.TestCase):
    def test_cost(self):
        # 1 gwei x 600k gas = 6e14 wei = 0.0006 ETH x $2,000 = $1.20
        self.assertEqual(be.cost_cents(1_000_000_000, 600_000, 2_000), 120)

    def test_tip_for_share(self):
        # $100 x 3 % = $3 = 300 cents; at $2,000 one cent = 5e12 wei -> 1.5e15 wei / 600k gas = 2.5 gwei
        self.assertEqual(be.tip_for_share(10_000, 300, 600_000, 2_000, 20_000_000, 6_000_000_000), 2_500_000_000)
        self.assertEqual(be.tip_for_share(10_000, 300, 600_000, 2_000, 20_000_000, 1_000_000_000), 1_000_000_000)  # cap
        self.assertEqual(be.tip_for_share(1, 300, 600_000, 2_000, 20_000_000, 0), 20_000_000)                      # floor
        self.assertEqual(be.tip_for_share(0, 300, 600_000, 2_000, 1, 1), 0)

    def test_races_undoes_the_runs_bid(self):
        rows = [dict(race="in-time-waiting", tx="0xa", block="5", our_net_cents="9700", our_tip_wei="2500000000"),
                dict(race="in-time", tx="0xs", block="6", our_net_cents="1", our_tip_wei="1"),     # SVR: skipped
                dict(race="late", tx="0xl", block="7", our_net_cents="1", our_tip_wei="1"),        # late: skipped
                dict(race="in-time", tx="0xn", block="8", our_net_cents="1", our_tip_wei="1")]     # no fee: skipped
        fees = {"0xa": dict(cls="PUBLIC", prio_wei="2000000000", base_fee_wei="5000000"),
                "0xs": dict(cls="SVR", prio_wei="1", base_fee_wei="1"), "0xl": dict(cls="PUBLIC", prio_wei="1", base_fee_wei="1"),
                "0xn": dict(cls="PUBLIC", prio_wei="", base_fee_wei="")}
        rs = be.races(rows, fees, 600_000, 2_000)
        self.assertEqual(len(rs), 1)
        self.assertEqual((rs[0]["v"], rs[0]["p"], rs[0]["waiting"]), (10_000, 2_000_000_000, True))  # 9,700 + $3 back

    def test_score(self):
        rs = [dict(v=10_000, p=2_000_000_000, waiting=True, base=0),
              dict(v=5_000, p=3_000_000_000, waiting=False, base=5_000_000)]
        total, wins = be.score(rs, lambda r: 2_500_000_000, 600_000, 2_000, 150_000)
        # win 1: $100 - $3 tip = 9,700; lose 2 (normal): 150k x (0.005 + 2.5) gwei = 3.7575e14 wei = $0.7515 -> 76 cents
        self.assertEqual((total, wins), (9_700 - 76, 1))
        total, wins = be.score(rs, lambda r: 3_000_000_000, 600_000, 2_000, 150_000)  # tie on race 2 = win
        self.assertEqual(wins, 2)
        self.assertEqual(total, (10_000 - 360) + (5_000 - 360))

    def test_best_share(self):
        rs = [dict(v=10_000, p=4_000_000_000, waiting=True, base=0)]  # needs >= 4 gwei: 3 % gives 2.5, 5 % gives 4.17
        s, total, wins = be.best_share(rs, 600_000, 2_000, 20_000_000, 20_000_000_000, 150_000)
        self.assertEqual((s, wins), (500, 1))  # the smallest share that wins keeps the most


if __name__ == "__main__":
    unittest.main()
