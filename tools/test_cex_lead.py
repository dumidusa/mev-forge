#!/usr/bin/env python3
"""Offline tests for cex_lead.py (hand-computed numbers).  Run:  python3 tools/test_cex_lead.py"""
import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import cex_lead as cl  # noqa: E402


class TestCexLead(unittest.TestCase):
    def test_decode_and_symbol(self):
        # ABI string "XRP / USD": offset 0x20, length 9, bytes
        h = "0x" + f"{32:064x}" + f"{9:064x}" + "XRP / USD".encode().hex().ljust(64, "0")
        self.assertEqual(cl.decode_string(h), "XRP / USD")
        self.assertEqual(cl.binance_symbol("XRP / USD"), "XRPUSDT")
        self.assertEqual(cl.binance_symbol("cbBTC / USD"), "BTCUSDT")
        self.assertIsNone(cl.binance_symbol("cbETH / ETH"))       # ratio feed
        self.assertIsNone(cl.binance_symbol("EUR/USD Exchange"))  # not 2 clean parts
        self.assertEqual(cl.decode_string("0xzz"), "")

    def test_int256(self):
        self.assertEqual(cl.int256("0x" + "f" * 64), -1)
        self.assertEqual(cl.int256(hex(5)), 5)

    def test_ffill(self):
        self.assertEqual(cl.ffill([(10, 1.0), (12, 2.0)], 9, 13), {10: 1.0, 11: 1.0, 12: 2.0, 13: 2.0})

    def test_lead_last_unbroken_run(self):
        # previous update at t=100 (CEX 100.0); feed moves +1 % at t=110; need 0.8 % -> CEX >= 100.8
        cex = {t: 100.0 for t in range(100, 111)}
        cex.update({103: 101.0, 104: 100.2,                      # early touch that fell back: must not count
                    106: 100.9, 107: 101.0, 108: 100.85, 109: 101.1, 110: 101.0})
        self.assertEqual(cl.lead_seconds(cex, 100, 110, 0.01, 0.8), 4)   # run 106..110 -> 110 - 106
        down = {100: 100.0, 101: 99.0, 102: 99.1}                        # -1 % move, CEX first by 1 s
        self.assertEqual(cl.lead_seconds(down, 100, 102, -0.01, 0.8), 1)
        late = {100: 100.0, 101: 100.0, 102: 100.1}                      # CEX not there at the update
        self.assertIsNone(cl.lead_seconds(late, 100, 102, 0.01, 0.8))
        self.assertIsNone(cl.lead_seconds({}, 100, 102, 0.01, 0.8))

    def test_pctl(self):
        self.assertEqual(cl.pctl([5, 1, 3], 50), 3)
        self.assertIsNone(cl.pctl([], 50))


if __name__ == "__main__":
    unittest.main()
