#!/usr/bin/env python3
"""Offline tests for sameblock_study.py (no network).  Run:  python3 tools/test_sameblock_study.py"""
import csv
import os
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import sameblock_study as s  # noqa: E402

COLS = ["market", "block", "ts", "tx", "txi", "bot", "eoa", "repaid", "seized", "bonus_usd", "gas_usd",
        "prio_gwei", "flash", "oracle_delay_blocks", "oracle_delay_s", "same_block", "gap_txs"]
DAY = 86400
T0 = 1_759_000_000  # 2025-09-27


def row(ts, bonus, delay, same, gap, gas=1.0, bot="0xaa", eoa="0x1"):
    return dict(market="m", block=1, ts=ts, tx="0x", txi=1, bot=bot, eoa=eoa, repaid=0, seized=0, bonus_usd=bonus,
                gas_usd=gas, prio_gwei=0, flash="", oracle_delay_blocks=delay, oracle_delay_s="", same_block=same,
                gap_txs=gap)


class TestClassify(unittest.TestCase):
    def test_classes(self):
        self.assertEqual(s.classify(row(0, 1, 0, "True", 2)), "SAME-NEXT")
        self.assertEqual(s.classify(row(0, 1, 0, "True", 3)), "SAME-NEXT")      # boundary: <= 3 txs
        self.assertEqual(s.classify(row(0, 1, 0, "True", 4)), "SAME-LATER")
        self.assertEqual(s.classify(row(0, 1, 1, "False", "")), "NEXT-BLOCK")
        self.assertEqual(s.classify(row(0, 1, 5, "False", "")), "LATER")
        self.assertEqual(s.classify(row(0, 1, "", "False", "")), "NO-UPDATE")


class TestSummary(unittest.TestCase):
    # 30 days, by hand: SAME-NEXT $600 (2 liqs), SAME-LATER $200, NEXT-BLOCK $100, LATER $60, NO-UPDATE $40 = $1000
    def rows(self):
        return [row(T0, 500, 0, "True", 1, gas=50), row(T0 + DAY, 100, 0, "True", 2, gas=1),
                row(T0 + 2 * DAY, 200, 0, "True", 30), row(T0 + 3 * DAY, 100, 1, "False", ""),
                row(T0 + 4 * DAY, 60, 4, "False", ""), row(T0 + 30 * DAY, 40, "", "False", "")]

    def test_summary_and_reachable(self):
        with tempfile.TemporaryDirectory() as d:
            p = os.path.join(d, "deep_liqs.csv")
            with open(p, "w", newline="") as fh:
                w = csv.DictWriter(fh, fieldnames=COLS)
                w.writeheader()
                w.writerows(self.rows())
            rows = s.load(p)
        sm = s.summarize(rows, 30)
        self.assertEqual(sm["SAME-NEXT"]["n"], 2)
        self.assertAlmostEqual(sm["SAME-NEXT"]["usd"], 600)
        self.assertAlmostEqual(sm["SAME-NEXT"]["share"], 0.6)
        self.assertIn(sm["SAME-NEXT"]["gas_med"], (0.01, 0.1))                   # median of 2 values -> one of them
        r = dict((name, val) for name, val, _ in s.reachable(sm))
        self.assertAlmostEqual(r["block-level (liqbot detect today)"], 100)      # LATER 60 + NO-UPDATE 40
        self.assertAlmostEqual(r["+ Flashblocks reaction"], 400)                 # + NEXT-BLOCK 100 + SAME-LATER 200
        self.assertAlmostEqual(r["+ validity tx (all of it)"], 1000)


if __name__ == "__main__":
    unittest.main()
