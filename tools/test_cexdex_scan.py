#!/usr/bin/env python3
"""Offline tests for cexdex_scan.py (no network).  Run:  python3 tools/test_cexdex_scan.py"""
import os
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import cexdex_scan as cx  # noqa: E402

E18 = 10 ** 18
w = lambda v: f"{v % (1 << 256):064x}"   # noqa: E731


class TestCexDex(unittest.TestCase):
    def test_decode_negative_amounts(self):
        data = "0x" + w(-2 * E18) + w(5001 * 10 ** 6) + w(1) + w(2) + w(3)
        self.assertEqual(cx.decode_v3_swap(data), (-2 * E18, 5001 * 10 ** 6))
        self.assertIsNone(cx.decode_v3_swap("0x" + w(1)))

    def test_markout_hand_computed(self):
        # bot buys 2 WETH for 5001 USDC while Binance says 2510: got $5020 for $5001 -> +$19
        px = {cx.WETH: 2510.0, cx.USDC: 1.0}
        self.assertAlmostEqual(cx.markout(-2 * E18, 5001 * 10 ** 6, cx.WETH, cx.USDC, px), 19.0, places=6)
        # the reverse (sells 2 WETH, gets 5001 USDC) at the same CEX price: -$19 (a user, or a bad trade)
        self.assertAlmostEqual(cx.markout(2 * E18, -5001 * 10 ** 6, cx.WETH, cx.USDC, px), -19.0, places=6)
        # cbBTC pool: token0 = USDC, token1 = cbBTC (8 dec): buys 0.1 cbBTC for 9,990 USDC at 100,000 -> +$10
        px = {cx.CBBTC: 100_000.0, cx.USDC: 1.0}
        self.assertAlmostEqual(cx.markout(9990 * 10 ** 6, -10 ** 7, cx.USDC, cx.CBBTC, px), 10.0, places=6)

    def test_klines_pages_and_disk_cache(self):
        calls = []

        def fetch(symbol, start_ms):
            calls.append((symbol, start_ms))
            return [[(start_ms // 1000 + i) * 1000, "0", "0", "0", str(2500 + i)] for i in range(1000)]

        with tempfile.TemporaryDirectory() as d:
            k = cx.Klines(d, fetch)
            self.assertEqual(k.price("ETHUSDC", 1_780_000_123), 2623.0)     # page 1_780_000_000, +123 s
            self.assertEqual(k.price("ETHUSDC", 1_780_000_999), 3499.0)     # same page: no new call
            self.assertEqual(len(calls), 1)
            k2 = cx.Klines(d, fetch)                                         # new run: read from disk
            self.assertEqual(k2.price("ETHUSDC", 1_780_000_500), 3000.0)
            self.assertEqual(len(calls), 1)

    def test_classify_bots(self):
        swaps = [dict(to="0xbot", **{"from": f"0xe{i % 3}"}) for i in range(25)] + \
                [dict(to="0xrouter", **{"from": f"0xu{i}"}) for i in range(40)] + [dict(to="0xrare", **{"from": "0xe"})] * 3
        self.assertEqual(cx.classify(swaps, 20, 20), {"0xbot"})

    def test_pools_config(self):
        for name, p in cx.POOLS:
            self.assertEqual((p, len(p)), (p.lower(), 42), name)


if __name__ == "__main__":
    unittest.main(verbosity=1)
