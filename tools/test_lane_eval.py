#!/usr/bin/env python3
"""Offline tests for lane_eval.py (same numbers as the Go tests).  Run:  python3 tools/test_lane_eval.py"""
import math
import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import lane_eval as le  # noqa: E402


class TestLaneEval(unittest.TestCase):
    def test_formulas_match_go(self):
        self.assertEqual(le.closeness(10_000, 0.005), 5_000)   # Go TestLanePriority
        self.assertEqual(le.closeness(10_000, 0.02), 2_000)
        sigma, t = 0.001, 20.0
        gap = 1 - math.exp(-1.96 * sigma * math.sqrt(t))      # 1.96 sigma away -> 5 %
        self.assertAlmostEqual(le.first_passage(10_000, gap, sigma, t), 5e8, delta=1e7)
        self.assertEqual(le.first_passage(10_000, 0.005, 0), 5_000 * 1_000_000)  # fallback on the same scale

    def test_pos_of_plan(self):
        self.assertEqual(le.pos_of_plan("v:0x1234567890abcdef:0xUser:r8"), "0x12345678:0xuser")
        self.assertEqual(le.pos_of_plan("0xm:0xu"), "")

    def test_evaluate(self):
        # A: $100, 0.4 % away, a feed that barely moves (sigma 2e-5) -> closeness 1e8 / 18,000 = 5,555, P ~ 0
        # B: $50, 0.6 % away, a fast feed (sigma 2e-3): z = 0.006018 / 0.008944 = 0.673 -> P = 0.50
        #    closeness 5e7 / 22,000 = 2,272 · first-passage 5,000 x 0.50 x 1e6 = 2.5e9.  Only B is liquidated.
        plans = {100: [("a", 10_000, 0.004, 0.00002, 0.004), ("b", 5_000, 0.006, 0.002, 0.006)],
                 200: [("c", 1, 0.0, 0.0, 0.0)]}  # a block with one plan is skipped
        liqs = {"b": [105], "a": [999]}
        self.assertAlmostEqual(le.first_passage(5_000, 0.006, 0.002, 20) / 1e6 / 5_000, 0.50, delta=0.01)
        r = le.evaluate(plans, liqs, [1, 2], 10, 20.0)
        self.assertEqual(r[("closeness", 1)], [0, 0, 1])          # closeness parks A: never fires
        self.assertEqual(r[("first-passage", 1)], [1, 5_000, 1])  # first-passage parks B: fires at block 105
        self.assertEqual(r[("closeness", 2)], [1, 5_000, 2])      # with 2 lanes both get one


class TestCexModels(unittest.TestCase):
    def test_cex_gap_changes_the_pick(self):
        # same sigma: A 0.3 % away on-chain, B 0.6 % away but Binance already fell 0.5 % (eff 0.1 %); only B fires
        plans = {100: [("a", 10_000, 0.003, 0.001, 0.003), ("b", 10_000, 0.006, 0.001, 0.001)]}
        r = le.evaluate(plans, {"b": [104]}, [1], 10, 20.0)
        self.assertEqual(r[("closeness", 1)], [0, 0, 1])           # on-chain view parks A
        self.assertEqual(r[("cex+closeness", 1)], [1, 10_000, 1])  # Binance view parks B
        self.assertEqual(r[("cex+first-passage", 1)], [1, 10_000, 1])


if __name__ == "__main__":
    unittest.main()
