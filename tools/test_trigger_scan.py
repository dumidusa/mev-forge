#!/usr/bin/env python3
"""Offline tests for trigger_scan.py (R21 interest-driven liquidations + R13 hard-exit collateral)."""
import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import trigger_scan as ts  # noqa: E402


class TestSelectors(unittest.TestCase):
    def test_keccak(self):
        try:
            from Crypto.Hash import keccak
        except ImportError:
            self.skipTest("pycryptodome not installed")
        k = lambda s: "0x" + keccak.new(digest_bits=256, data=s.encode()).hexdigest()  # noqa: E731
        self.assertEqual(ts.SEL_ASSET, k("asset()")[:10])
        self.assertEqual(ts.SEL["price"], k("price()")[:10])
        self.assertEqual(ts.SEL["idToMarketParams"], k("idToMarketParams(bytes32)")[:10])
        self.assertEqual(ts.SEL["getAssetPrice"], k("getAssetPrice(address)")[:10])
        self.assertEqual(ts.T_MORPHO_LIQ, k("Liquidate(bytes32,address,address,uint256,uint256,uint256,uint256,uint256)"))


class TestCollateral(unittest.TestCase):
    def test_classes(self):
        self.assertEqual(ts.collateral_class("PT-sUSDE-27NOV2025", None), "PT")
        self.assertEqual(ts.collateral_class("pt-weETH", 123), "PT")          # PT wins over VAULT
        self.assertEqual(ts.collateral_class("sUSDS", 0xABC), "VAULT")
        self.assertEqual(ts.collateral_class("cbXRP", None), "PLAIN")
        self.assertEqual(ts.collateral_class("cbXRP", 0), "PLAIN")
        self.assertEqual(ts.coll_symbol({"pair": "PT-x/USDC"}), "PT-x")


class TestTrigger(unittest.TestCase):
    def test_auction_and_pull_first(self):
        for a in ("SVR", "SVR_BUNDLE", "ATLAS", "API3_OEV"):
            self.assertEqual(ts.trigger_class(a, 1, 1, 1), "AUCTION")
        self.assertEqual(ts.trigger_class("PULL_SELF", 1, 1, 1), "PULL")

    def test_price_paths(self):
        # hand numbers: 1.0000 -> 1.0001 is 0.01 % (flat at tol 0.02 %), 1.0000 -> 1.0015 is 0.15 % (a move)
        self.assertEqual(ts.trigger_class("PUBLIC", 100, 100, 100.15), "PRICE_NOW")
        self.assertEqual(ts.trigger_class("PUBLIC", 100.15, 100, 100), "PRICE_RECENT")
        self.assertEqual(ts.trigger_class("PUBLIC", 100, 100.01, 100.01), "INTEREST")
        self.assertEqual(ts.trigger_class("PUBLIC", None, 100, 100), "UNKNOWN")

    def test_changed(self):
        self.assertFalse(ts.changed(10000, 10001, 0.0002))   # 0.01 %
        self.assertTrue(ts.changed(10000, 10003, 0.0002))    # 0.03 %
        self.assertIsNone(ts.changed(None, 1, 0.0002))
        self.assertFalse(ts.changed(0, 0, 0.0002))


class TestStats(unittest.TestCase):
    def rows(self):
        # 3 liqs, bot A $30 + $10, bot B $60; Oct ts 1759300000 (2025-10-01), Nov ts 1762000000 (2025-11-01)
        return [dict(chain="base", bot="0xA", bonus_usd=30.0, ts=1759300000, block="100"),
                dict(chain="base", bot="0xa", bonus_usd=10.0, ts=1759300000, block="100"),
                dict(chain="base", bot="0xB", bonus_usd=60.0, ts=1762000000, block="1450")]

    def test_stats(self):
        s = ts.stats(self.rows())
        self.assertEqual((s["n"], s["bots"]), (3, 2))       # 0xA and 0xa = same bot
        self.assertAlmostEqual(s["gross"], 100.0)
        self.assertAlmostEqual(s["leader"], 0.60)
        self.assertAlmostEqual(s["median"], 30.0)
        self.assertAlmostEqual(s["best_month"], 0.60)        # Nov $60 of $100

    def test_block_time_and_days(self):
        # (1762000000 - 1759300000) s / (1450 - 100) blocks = 2700000 / 1350 = 2000 s/block
        self.assertAlmostEqual(ts.block_time(self.rows())["base"], 2000.0)
        self.assertAlmostEqual(ts.days_per_chain(self.rows())["base"], 2700000 / 86400)

    def test_empty(self):
        self.assertEqual(ts.stats([])["n"], 0)

    def test_verdict(self):
        self.assertTrue(ts.verdict(2500).startswith("✅"))
        self.assertTrue(ts.verdict(800).startswith("⚠️"))
        self.assertTrue(ts.verdict(100).startswith("❌"))


class TestMarketId(unittest.TestCase):
    def test_batch_tx_picks_this_borrower(self):
        venue = "0xbbbbbb2a00000000000000000000000000000000"
        b1, b2 = "0x" + "11" * 20, "0x" + "22" * 20
        log = lambda mid, b: {"address": venue, "topics": [ts.T_MORPHO_LIQ, mid, "0x" + "00" * 32,  # noqa: E731
                                                           "0x" + "00" * 12 + b[2:]]}
        rc = {"logs": [log("0x" + "aa" * 32, b1), log("0x" + "bb" * 32, b2)]}
        self.assertEqual(ts.morpho_market_id(rc, venue, b2), "0x" + "bb" * 32)
        self.assertIsNone(ts.morpho_market_id(rc, venue, "0x" + "33" * 20))


class TestReport(unittest.TestCase):
    def test_report_runs(self):
        import tempfile
        rows = [dict(chain="base", bot="0xA", bonus_usd=50.0, ts=1759300000, block="1", coll_class="PT", tx="0x1"),
                dict(chain="base", bot="0xB", bonus_usd=50.0, ts=1759300000, block="1", coll_class="PLAIN", tx="0x2")]
        picked = [dict(rows[0], trigger="INTEREST"), dict(rows[1], trigger="AUCTION")]
        with tempfile.TemporaryDirectory() as d:
            lines = ts.report(rows, picked, {"base": 30.0}, d, 600, 0.0002)
            self.assertTrue(os.path.exists(os.path.join(d, "report.txt")))
        txt = "\n".join(lines)
        self.assertIn("INTEREST: 1 liqs", txt)
        self.assertIn("50%", txt)


if __name__ == "__main__":
    unittest.main()
