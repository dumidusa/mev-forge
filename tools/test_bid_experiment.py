#!/usr/bin/env python3
"""Offline tests for bid_experiment.py.  Run:  python3 tools/test_bid_experiment.py"""
import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import bid_experiment as bx  # noqa: E402


class TestBidExperiment(unittest.TestCase):
    def test_fnv_matches_go(self):  # same constants as Go TestArmOfMatchesPython
        self.assertEqual(bx.fnv1a("0x00000000000000000000000000000000000000aa"), 4147608831)
        self.assertEqual(bx.arm_of("0x00000000000000000000000000000000000000AA", 4), 3)  # lower-cased
        self.assertEqual(bx.arm_of("0xf39fd6e51aad88f6f4ce6ab8827279cfffb92266", 4), 0)
        self.assertEqual(bx.arm_of("0xabc", 1), 0)

    def test_wilson(self):
        lo, hi = bx.wilson(8, 10)  # hand: centre 0.7167, half 0.2266
        self.assertAlmostEqual(lo, 0.4902, places=3)
        self.assertAlmostEqual(hi, 0.9433, places=3)
        self.assertEqual(bx.wilson(0, 0), (0.0, 0.0))

    def test_keys(self):
        self.assertEqual(bx.user_of_race("0x12345678:0xAbC"), "0xabc")
        self.assertEqual(bx.user_of_plan("v:0xmkt:0xUser:r8"), "0xuser")
        self.assertEqual(bx.user_of_plan("0xmkt:0xuser"), "")

    def test_tally(self):
        u3 = "0x00000000000000000000000000000000000000aa"   # arm 3 of 4
        u0 = "0xf39fd6e51aad88f6f4ce6ab8827279cfffb92266"   # arm 0 of 4
        rows = [dict(race="in-time-waiting", key="m:" + u3, tx="0xA", our_tip_wei="10"),
                dict(race="in-time-waiting", key="m:" + u3, tx="0xB", our_tip_wei="1"),
                dict(race="in-time-waiting", key="m:" + u0, tx="0xC", our_tip_wei="10"),
                dict(race="in-time", key="m:" + u0, tx="0xD", our_tip_wei="99"),            # normal plan: not in X2
                dict(race="in-time-waiting", key="m:" + u0, tx="0xS", our_tip_wei="99")]    # SVR: dropped
        fees = {"0xA": dict(cls="PUBLIC", prio_wei="5"), "0xB": dict(cls="PUBLIC", prio_wei="5"),
                "0xC": dict(cls="PUBLIC", prio_wei="50"), "0xS": dict(cls="SVR", prio_wei="1")}
        dry = bx.tally(rows, [100, 200, 300, 400], set(), fees)
        self.assertEqual(dry, {3: [2, 1], 0: [1, 0]})
        live = bx.tally(rows, [100, 200, 300, 400], {"0xb"}, fees)  # we landed tx 0xB
        self.assertEqual(live, {3: [2, 1], 0: [1, 0]})


if __name__ == "__main__":
    unittest.main()
