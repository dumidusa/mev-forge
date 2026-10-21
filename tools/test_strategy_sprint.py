#!/usr/bin/env python3
"""Offline tests for svr_multi.py + strategy_report.py (no network).  Run:  python3 tools/test_strategy_sprint.py"""
import csv
import os
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liq_stage1 as s1  # noqa: E402
import strategy_report as sr  # noqa: E402
import svr_check as svr  # noqa: E402
import svr_multi as sm  # noqa: E402

DAY = 86400
COLS = ["chain", "protocol", "venue", "tx", "bot", "borrower", "block", "ts", "bonus_usd", "verified"]


def row(chain, tx, bot, bonus, ts=0, proto="morpho", borrower="0xb1", venue="0xv", verified="True", block="1"):
    return dict(chain=chain, protocol=proto, venue=venue, tx=tx, bot=bot, borrower=borrower, block=block,
                ts=ts, bonus_usd=bonus, verified=verified)


def write(dirpath, name, rows):
    os.makedirs(os.path.join(dirpath, name), exist_ok=True)
    p = os.path.join(dirpath, name, "liqs.csv")
    with open(p, "w", newline="") as fh:
        w = csv.DictWriter(fh, fieldnames=COLS)
        w.writeheader()
        w.writerows(rows)
    return p


def log(i, topic):
    return dict(logIndex=hex(i), topics=[topic])


class TestSprint(unittest.TestCase):
    def test_classify_any_protocol(self):
        self.assertEqual(sm.classify(dict(logs=[log(2, s1.T_AAVE), log(1, svr.TOPIC_SECONDARY)])), "SVR")
        self.assertEqual(sm.classify(dict(logs=[log(1, s1.T_AAVE), log(2, svr.TOPIC_SECONDARY)])), "PUBLIC")  # after: not the cause
        self.assertEqual(sm.classify(dict(logs=[log(1, s1.T_COMPV2)])), "PUBLIC")

    def test_load_dedupe_verified_and_superseded(self):
        with tempfile.TemporaryDirectory() as d:
            a = write(d, "core", [row("base", "0x1", "A", 10), row("base", "0x1", "A", 10),
                                  row("base", "0x2", "A", 99, verified="False")])
            b = write(d, "_superseded", [row("base", "0x9", "A", 50), row("optimism", "0x3", "B", 7)])
            got = sm.load_liqs([a, b])
        self.assertEqual(sorted((r["chain"], r["tx"]) for r in got), [("base", "0x1"), ("optimism", "0x3")])

    def test_sample_top_tx_per_chain(self):
        rows = [row("base", "0x1", "A", 5.0), row("base", "0x1", "A", 6.0, borrower="0xb2"), row("base", "0x2", "A", 10.0),
                row("arb", "0x3", "B", 1.0)]
        for r in rows:
            r["bonus_usd"] = float(r["bonus_usd"])
        got = sm.sample(rows, 1)
        self.assertEqual(sorted((g["chain"], g["tx"], g["bonus_usd"]) for g in got), [("arb", "0x3", 1.0), ("base", "0x1", 11.0)])

    def test_market_net_hand_computed(self):
        # base morpho, 30-day span: bot A 6000, B 3000, C 1000 -> total 10,000 / 30 d
        # capture = avg(#2..#10) / total = (3000 + 1000) / 2 / 10000 = 0.20
        # SVR share 0.5 -> PUBLIC 5000 -> NET us = 5000 x 0.20 x 0.80 = 800 -> add-on
        rows = [row("base", "0x1", "A", 6000.0, ts=0), row("base", "0x2", "B", 3000.0, ts=15 * DAY),
                row("base", "0x3", "C", 1000.0, ts=30 * DAY)]
        mk = sr.rows_by_market(rows, {("base", "morpho"): 0.5}, sr.chain_days(rows))
        r = mk[0]
        self.assertEqual((r["gross_30d"], r["public_30d"], r["capture"], r["net_us_30d"], r["verdict"]), (10000, 5000, 0.2, 800, "add-on"))
        self.assertEqual((r["bots"], r["leader"], r["median"]), (3, 0.6, 3000.0))

    def test_unknown_svr_flagged_not_zeroed(self):
        rows = [row("arb", "0x1", "A", 100.0, ts=0), row("arb", "0x2", "B", 100.0, ts=30 * DAY)]
        r = sr.rows_by_market(rows, {}, sr.chain_days(rows))[0]
        self.assertIsNone(r["svr_share"])
        self.assertEqual(r["public_30d"], 200)

    def test_niches(self):
        rows = [row("base", "0x1", "A", 3.0, ts=0, borrower="0xaa"), row("arb", "0x2", "B", 700.0, ts=7200, borrower="0xaa", venue="0xfork"),
                row("base", "0x3", "A", 2.0, ts=30 * DAY, borrower="0xbb"), row("arb", "0x4", "B", 1.0, ts=30 * DAY, borrower="0xcc", venue="0xfork")]
        days = sr.chain_days(rows)
        self.assertEqual(sr.cross_chain(rows), (1, 703, 2.0))    # 0xaa: base then arb 2 h later
        self.assertEqual(sr.dust(rows, days)["base"], (2, 5))   # 3 + 2 below $5, 30-day span
        lt = sr.long_tail(rows, days)
        # arb span = 30 d - 2 h = 29.917 d -> 701 x 30 / 29.917 = 702.95 -> 703
        self.assertEqual([(r["chain"], r["venue"], r["gross_30d"], r["bots"]) for r in lt], [("arb", "0xfork", 703, 1)])


if __name__ == "__main__":
    unittest.main(verbosity=1)
