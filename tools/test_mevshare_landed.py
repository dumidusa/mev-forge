#!/usr/bin/env python3
"""Offline tests for tools/mevshare_landed.py (hand-made rows, hand-computed sums)."""
import gzip
import json
import os
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import mevshare_landed as m  # noqa: E402


def row(h, net, send, landed, t, pair="USDC/WETH", rival="false", gross=None, real=-1):
    return dict(hint_hash=h, net_usd=str(net), would_send=send, landed=landed, recv_utc=t, pair=pair,
                backrun_next_tx=rival, gross_usd=str(gross if gross is not None else net + 1), real_gross_usd=str(real),
                unverified="false")


class T(unittest.TestCase):
    def test_split_and_per30(self):
        rows = [
            row("0x1", 0.27, "true", "true", "2026-11-25T00:00:00.123456789Z", rival="true", gross=2.0, real=2.0),
            row("0x2", 4.91, "true", "false", "2026-11-25T06:00:00Z"),
            row("0x3", 10.0, "true", "true", "2026-11-25T12:00:00Z", pair="SPX*/WETH", gross=12.0, real=6.0),
            row("0x4", 5.0, "false", "true", "2026-11-26T00:00:00Z"),  # not a would-send: ignored
        ]
        days = m.window_days(rows)
        self.assertAlmostEqual(days, 1.0)
        s = m.summarize(rows, days)
        self.assertEqual(s["all"]["n"], 3)
        self.assertAlmostEqual(s["all"]["sum"], 15.18)
        self.assertEqual(s["landed"]["n"], 2)
        self.assertAlmostEqual(s["landed"]["sum"], 10.27)
        self.assertAlmostEqual(s["not_landed"]["sum"], 4.91)
        self.assertAlmostEqual(s["landed"]["top_share"], 10.0 / 10.27)
        self.assertEqual(s["landed_rival"], 1)
        self.assertAlmostEqual(s["ratio_p50"], 1.0)  # ratios 1.0 and 0.5: p50 of 2 = the upper one (rounded index)
        self.assertAlmostEqual(s["per30"][1.0], 10.27 * 30)
        self.assertAlmostEqual(s["per30"][0.3], 10.27 * 30 * 0.3)
        self.assertEqual(s["landed_by_pair"][0][0], "SPX*/WETH")

    def test_raw_tx_hashes(self):
        with tempfile.TemporaryDirectory() as d:
            with gzip.open(os.path.join(d, "raw-20261125.jsonl.gz"), "wt") as fh:
                fh.write(json.dumps({"hash": "0xAA", "txs": [{"hash": "0xT"}]}) + "\n")
                fh.write(json.dumps({"hash": "0xbb", "txs": [{"to": "0x1"}]}) + "\n")
                fh.write("not json\n")
            got = m.raw_tx_hashes(d, {"0xaa", "0xbb", "0xcc"})
            self.assertEqual(got, {"0xaa": True, "0xbb": False})


    def test_amounts_match(self):
        w = lambda *v: "0x" + "".join(format(x % (1 << 256), "064x") for x in v)
        # V3: the user's exact input (amount0 = +1000) kept, output + price differ because the pool moved first
        self.assertTrue(m.amounts_match(m.V3_SWAP, w(1000, -55, 7, 8, 9), w(1000, -54, 6, 8, 9)))
        self.assertFalse(m.amounts_match(m.V3_SWAP, w(1000, -55, 7, 8, 9), w(999, -55 + 1, 6, 8, 9)))
        # V2: ins equal (exact input) -> match; only an out of 0 equal -> no match
        self.assertTrue(m.amounts_match(m.V2_SWAP, w(0, 500, 77, 0), w(0, 500, 76, 0)))
        self.assertFalse(m.amounts_match(m.V2_SWAP, w(0, 500, 77, 0), w(0, 501, 76, 0)))
        self.assertFalse(m.amounts_match(m.V2_SWAP, w(0, 0, 0, 0), w(0, 0, 0, 0)))


if __name__ == "__main__":
    unittest.main()
