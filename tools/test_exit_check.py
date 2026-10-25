#!/usr/bin/env python3
"""Offline tests for tools/exit_check.py (R23). Hand-computed numbers, no network."""
import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import exit_check as ex  # noqa: E402


class TestSelectors(unittest.TestCase):
    SIGS = {"redeem(uint256,address,address)": ex.SEL_REDEEM, "balanceOf(address)": ex.SEL_BALANCE,
            "decimals()": ex.SEL_DECIMALS, "asset()": ex.SEL_ASSET, "getReserveData(address)": ex.SEL_RESERVE,
            "quoteExactInputSingle((address,address,uint256,uint24,uint160))": ex.SEL_QUOTE,
            "quoteExactInput(bytes,uint256)": ex.SEL_QUOTE_PATH}

    def test_keccak(self):
        try:
            from Crypto.Hash import keccak
        except ImportError:
            self.skipTest("pycryptodome not installed (pinned 2026-10-25)")
        for sig, sel in self.SIGS.items():
            h = keccak.new(digest_bits=256)
            h.update(sig.encode())
            self.assertEqual("0x" + h.hexdigest()[:8], sel, sig)


class TestMath(unittest.TestCase):
    def test_discount_verdict(self):
        self.assertAlmostEqual(ex.discount(1000, 980), 0.02)
        self.assertIsNone(ex.discount(0, 5))
        self.assertIsNone(ex.discount(1000, None))
        self.assertTrue(ex.verdict(0.02).startswith("✅"))
        self.assertTrue(ex.verdict(0.03).startswith("✅"))
        self.assertTrue(ex.verdict(0.10).startswith("⚠"))
        self.assertTrue(ex.verdict(0.20).startswith("❌"))
        self.assertTrue(ex.verdict(None).startswith("❌"))

    def test_kept(self):
        # $1,000 bonus on $20,000 seized, sold 2 % below the price -> 1,000 - 400 = 600
        self.assertEqual(ex.kept(1000, 20000, 0.02), 600)
        self.assertEqual(ex.kept(1000, 20000, -0.01), 1000)     # a better-than-price route is not counted as profit
        self.assertIsNone(ex.kept(1000, 20000, None))

    def test_raw_int(self):
        self.assertEqual(ex.raw_int("1500000000000000000000"), 1500 * 10 ** 18)
        self.assertEqual(ex.raw_int("12.0"), 12)
        self.assertIsNone(ex.raw_int(""))
        self.assertIsNone(ex.raw_int("abc"))


def row(chain="ethereum", bot="0xa", tx="0x1", bonus=10.0, seized="100", seized_usd=200.0, pair="sX/USDC", tok_c="0xc", ts=0):
    return dict(chain=chain, protocol="morpho", venue="0xM", tok_c=tok_c, tok_d="0xd", pair=pair, bot=bot, tx=tx,
                bonus_usd=bonus, seized=seized, seized_usd=seized_usd, ts=ts)


class TestPath(unittest.TestCase):
    def test_path(self):
        a, b, c = "0x" + "aa" * 20, "0x" + "bb" * 20, "0x" + "cc" * 20
        p = ex.v3_path([a, b, c], [500, 3000])
        self.assertEqual(p, "aa" * 20 + "0001f4" + "bb" * 20 + "000bb8" + "cc" * 20)   # 500 = 0x1f4, 3000 = 0xbb8
        cd = ex.path_calldata(p, 7)
        self.assertEqual(cd[:10], ex.SEL_QUOTE_PATH)
        body = cd[10:]
        self.assertEqual(int(body[0:64], 16), 64)          # offset of the bytes
        self.assertEqual(int(body[64:128], 16), 7)         # amountIn
        self.assertEqual(int(body[128:192], 16), 66)       # 20 + 3 + 20 + 3 + 20 bytes
        self.assertEqual(len(body) % 64, 0)


class TestMarkets(unittest.TestCase):
    def test_stats(self):
        rs = [row(bot="0xa", bonus=30, seized="100", seized_usd=200), row(bot="0xb", bonus=10, seized="300", seized_usd=600),
              row(bot="0xa", bonus=20, seized="200", seized_usd=400)]
        st = ex.market_stats(rs, days=15)
        self.assertEqual(st["gross30"], 120)                       # $60 in 15 days -> $120 / 30 days
        self.assertEqual((st["bots"], st["seized_med"], st["seized_p90"]), (2, 200, 300))
        self.assertAlmostEqual(st["leader"], 50 / 60)
        self.assertEqual(st["seized30"], 2400)
        self.assertAlmostEqual(st["usd_per_raw"], 2.0)             # $1,200 / 600 raw
        self.assertEqual(st["med_bonus"], 20)
        self.assertEqual(st["seized_usd_med"], 400)

    def test_pick(self):
        rows = [row(tx="0x1", bot="0xtop", bonus=900, tok_c="0xc1"),          # top bot plays -> not NICHE
                row(tx="0x2", bot="0xsmall", bonus=600, tok_c="0xc2"),        # no top bot, >= $500 -> NICHE
                row(tx="0x3", bot="0xsmall", bonus=100, tok_c="0xc3"),        # too small for NICHE, but a GAP
                row(tx="0x4", bot="0xtop", bonus=700, tok_c="0xc4", pair="PT-reUSD/USDC")]   # PT -> HARD
        gaps = [dict(chain="ethereum", tx="0x3", open_blocks="40", bonus_usd="100", gas_usd="3"),
                dict(chain="ethereum", tx="0x2", open_blocks="1", bonus_usd="600", gas_usd="3")]   # fast: not a GAP
        picked, groups = ex.pick_markets(rows, gaps, {"ethereum": {"0xtop"}}, 500, {"ethereum": 30.0})
        by_c = {k[3]: v for k, v in picked.items()}
        self.assertEqual(by_c, {"0xc2": {"NICHE"}, "0xc3": {"GAP"}, "0xc4": {"HARD"}})
        self.assertEqual(len(groups), 4)


if __name__ == "__main__":
    unittest.main(verbosity=1)
