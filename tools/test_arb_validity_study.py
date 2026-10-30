#!/usr/bin/env python3
"""Offline tests for arb_validity_study.py (hand-built logs, no network).  Run:  python3 tools/test_arb_validity_study.py"""
import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import arb_validity_study as r9  # noqa: E402
import l2_arb_scan as l2  # noqa: E402

POOL_A, POOL_B = "0x" + "aa" * 20, "0x" + "bb" * 20
V4_ID = "0x" + "44" * 32


def log(addr, topic0, txi, tx, topic1=""):
    return r9.rpc_log_to_l2(dict(address=addr, topics=[topic0, topic1] if topic1 else [topic0],
                                  transactionIndex=hex(txi), transactionHash=tx))


class TestR9(unittest.TestCase):
    def test_trigger_and_class(self):
        logs = [log(POOL_A, l2.T_V3_SWAP, 3, "0xvictim"), log(POOL_B, l2.T_V2_SWAP, 1, "0xold"),
                log(POOL_A, l2.T_V3_SWAP, 4, "0xarb"), log(POOL_A, l2.T_V3_SWAP, 9, "0xafter"),
                log("0x" + "cc" * 20, l2.T_V3_SWAP, 3, "0xother")]
        pools = {POOL_A, POOL_B}
        # the last OTHER swap on our pools before the arb (txi 4) = txi 3; later swaps and other pools ignored
        self.assertEqual(r9.find_trigger("0xarb", 4, pools, logs), 3)
        self.assertEqual(r9.classify(4, 3), "BACKRUN-NEXT")
        self.assertEqual(r9.classify(7, 3), "BACKRUN-LATER")
        self.assertEqual(r9.find_trigger("0xarb", 1, pools, logs), None)   # nothing before txi 1 on our pools
        self.assertEqual(r9.classify(1, None), "NO-TRIGGER")

    def test_v4_pool_key(self):
        # V4 pools live in the PoolManager: matched by 'v4:<id>' (topic1), not by the emitter address
        logs = [log("0x" + "99" * 20, l2.T_V4_SWAP, 2, "0xvictim", topic1=V4_ID)]
        self.assertEqual(r9.find_trigger("0xarb", 3, {"v4:" + V4_ID}, logs), 2)
        self.assertEqual(r9.find_trigger("0xarb", 3, {POOL_A}, logs), None)

    def test_summarize(self):
        rows = [dict(cls="BACKRUN-NEXT", profit_usd=100, tip_usd=10, prio_gwei=1.0, bot="x"),
                dict(cls="BACKRUN-NEXT", profit_usd=300, tip_usd=3, prio_gwei=0.1, bot="y"),
                dict(cls="NO-TRIGGER", profit_usd=50, tip_usd=0, prio_gwei=0.0, bot="x")]
        s = r9.summarize(rows, days=1)
        self.assertEqual((s["BACKRUN-NEXT"]["n"], s["BACKRUN-NEXT"]["profit"], s["BACKRUN-NEXT"]["month"]), (2, 400, 12_000))
        self.assertAlmostEqual(s["BACKRUN-NEXT"]["top_share"], 0.75)          # y: 300 of 400
        self.assertEqual(sorted(s["BACKRUN-NEXT"]["tip_share"]), [0.01, 0.1])  # 3/300, 10/100
        self.assertEqual(s["BACKRUN-LATER"]["n"], 0)


class TestKeep(unittest.TestCase):
    def test_keep_pays_winners_tip(self):
        # NEXT: $1,000/30 d, winners tip 30 % · LATER: $500/30 d, tip 10 % -> 5 % share = 50 x 0.7 + 25 x 0.9 = 57.5
        s = {"BACKRUN-NEXT": dict(month=1000.0, tip_share=[0.2, 0.3, 0.4]),
             "BACKRUN-LATER": dict(month=500.0, tip_share=[0.1]),
             "NO-TRIGGER": dict(month=99.0, tip_share=[])}
        self.assertAlmostEqual(r9.keep(s, 0.05), 57.5)


if __name__ == "__main__":
    unittest.main()
