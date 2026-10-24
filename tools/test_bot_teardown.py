#!/usr/bin/env python3
"""Offline tests for tools/bot_teardown.py (R22). Hand-computed numbers, no network."""
import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import bot_teardown as bt  # noqa: E402

WAD = 10 ** 18


class TestConstants(unittest.TestCase):
    """keccak of the signatures (pycryptodome 2026-10-24); recomputed when pycryptodome is installed."""
    PINNED = {
        "FlashLoan(address,address,uint256)": "0xc76f1b4fe4396ac07a9fa55a415d4ca430e72651d37d3401f3bed7cb13fc4f12",
        "FlashLoan(address,address,uint256,uint256)": "0x0d7d75e01ab95780d3cd1c8ec0dd6c2ce19e3a20427eec8bf53283b6fb8e95f0",
        "FlashLoan(address,address,address,uint256,uint8,uint256,uint16)": "0xefefaba5e921573100900a3ad9cf29f222d995fb3b6045797eaea7521bd8d6f0",
        "Flash(address,address,uint256,uint256,uint256,uint256)": "0xbdbdb71d7860376ba52b25a5028beea23581364a40522f6bcfb86bb1f2dca633",
    }
    SELECTORS = {
        "liquidate((address,address,address,address,uint256),address,uint256,uint256,bytes)": bt.SEL_MORPHO_LIQ,
        "liquidationCall(address,address,address,uint256,bool)": bt.SEL_AAVE_LIQ,
        "getUserAccountData(address)": bt.SEL_ACCOUNT,
        "market(bytes32)": bt.SEL_MARKET,
        "position(bytes32,address)": bt.SEL_POSITION,
        "borrowRateView((address,address,address,address,uint256),(uint128,uint128,uint128,uint128,uint128,uint128))": bt.SEL_RATE_VIEW,
        "getCurrentBlockTimestamp()": bt.SEL_TS,
        "onMorphoFlashLoan(uint256,bytes)": "0x31f57072",
        "onMorphoLiquidate(uint256,bytes)": "0xcf7ea196",
        "receiveFlashLoan(address[],uint256[],uint256[],bytes)": "0xf04f2707",
        "executeOperation(address,uint256,uint256,address,bytes)": "0x1b11d0ff",
        "uniswapV3SwapCallback(int256,int256,bytes)": "0xfa461e33",
        "uniswapV2Call(address,uint256,uint256,bytes)": "0x10d1e85c",
        "hook(address,uint256,uint256,bytes)": "0x9a7bff79",
        "unlockCallback(bytes)": "0x91dd7346",
        "onFlashLoan(address,address,uint256,uint256,bytes)": "0x23e30c8b",
    }

    def test_pinned_in_module(self):
        for sig, topic in self.PINNED.items():
            self.assertIn(topic, bt.T_FLASH, sig)
        for sel in list(self.SELECTORS.values())[7:]:
            self.assertIn(sel, bt.KNOWN_SEL)

    def test_keccak(self):
        try:
            from Crypto.Hash import keccak
        except ImportError:
            self.skipTest("pycryptodome not installed (values pinned above)")

        def k(s):
            h = keccak.new(digest_bits=256)
            h.update(s.encode())
            return "0x" + h.hexdigest()
        for sig, topic in self.PINNED.items():
            self.assertEqual(k(sig), topic, sig)
        for sig, sel in self.SELECTORS.items():
            self.assertEqual(k(sig)[:10], sel, sig)


class TestBytecode(unittest.TestCase):
    def test_dispatch(self):
        # DUP1 PUSH4 31f57072 EQ PUSH2 0010 JUMPI · PUSH4 fa461e33 DUP2 EQ · PUSH4 deadbeef GT (split, not a selector)
        code = "0x80" + "6331f57072" + "14" + "610010" + "57" + "63fa461e33" + "81" + "14" + "63deadbeef" + "11"
        self.assertEqual(bt.dispatch_selectors(code), {"0x31f57072", "0xfa461e33"})

    def test_push_data_is_not_an_op(self):
        # PUSH5 whose data contains 63 xx xx xx xx 14: must NOT be read as PUSH4 .. EQ
        code = "0x64" + "6311223344" + "14"
        self.assertEqual(bt.dispatch_selectors(code), set())

    def test_proxy(self):
        impl = "1111111111111111111111111111111111111111"
        self.assertEqual(bt.proxy_target("0xef0100" + impl), ("7702", "0x" + impl))
        self.assertEqual(bt.proxy_target("0x363d3d373d3d3d363d73" + impl + "5af43d82803e903d91602b57fd5bf3"),
                         ("1167", "0x" + impl))
        self.assertIsNone(bt.proxy_target("0x6080604052"))


class TestRoute(unittest.TestCase):
    def test_route(self):
        logs = [
            {"logIndex": "0x2", "address": "0xPOOLB", "topics": [bt.l2.T_AERO_SWAP], "data": "0x"},
            {"logIndex": "0x0", "address": "0xm", "topics": ["0xc76f1b4fe4396ac07a9fa55a415d4ca430e72651d37d3401f3bed7cb13fc4f12"]},
            {"logIndex": "0x1", "address": "0xPOOLA", "topics": [bt.l2.T_V3_SWAP], "data": "0x"},
            {"logIndex": "0x3", "address": "0xm", "topics": [bt.sm.svr.TOPIC_LIQUIDATE]},
            {"logIndex": "0x4", "address": "0xm", "topics": [bt.sm.svr.TOPIC_LIQUIDATE]},
        ]
        r = bt.tx_route(logs)
        self.assertEqual((r["hops"], r["pools"], r["kinds"], r["flash"], r["liqs"]),
                         (2, ["0xpoola", "0xpoolb"], ["aero", "v3"], ["morpho"], 2))


class TestFees(unittest.TestCase):
    def test_prio(self):
        base = 10
        self.assertEqual(bt.prio_per_gas({"maxPriorityFeePerGas": "0x5", "maxFeePerGas": "0x64"}, base), 5)
        self.assertEqual(bt.prio_per_gas({"maxPriorityFeePerGas": "0x64", "maxFeePerGas": "0x14"}, base), 10)  # capped by fee cap
        self.assertEqual(bt.prio_per_gas({"gasPrice": "0xc"}, base), 2)
        self.assertEqual(bt.prio_per_gas({"gasPrice": "0x5"}, base), 0)

    def test_rank(self):
        self.assertEqual(bt.fee_rank(5, [1, 2, 5, 9]), 0.5)
        self.assertIsNone(bt.fee_rank(5, []))

    def test_rank_from_feehistory(self):
        pts = [1, 2, 3, 10, 50]                                      # p25 p50 p75 p90 p99
        self.assertEqual(bt.rank_from_pcts(0, pts), 0.0)
        self.assertEqual(bt.rank_from_pcts(4, pts), 0.75)            # beats p75 (3), not p90 (10)
        self.assertEqual(bt.rank_from_pcts(51, pts), 0.99)


class TestMorphoMath(unittest.TestCase):
    def test_taylor(self):
        # x = 1e15/s, n = 10: first 1e16, second 1e32/2e18 = 5e13, third 5e13*1e16/3e18 = 166,666,666,666
        self.assertEqual(bt.w_taylor(10 ** 15, 10), 10 ** 16 + 5 * 10 ** 13 + 166_666_666_666)

    def test_boundary_no_interest(self):
        # totals: assets 999,999 (+1 virtual = 1e6), shares 999,999,000,000 (+1e6 virtual = 1e12) -> borrowed = ceil(S / 1e6)
        # 1 WETH (1e18) at 2000 USDC: price = 2000e6 * 1e36 / 1e18 = 2e27 -> 2000e6; lltv 86 % -> maxBorrow 1,720e6
        args = dict(collateral=10 ** 18, price=2 * 10 ** 27, lltv=86 * 10 ** 16,
                    t_borrow_assets=999_999, t_borrow_shares=999_999_000_000)
        s = 1_720 * 10 ** 6 * 10 ** 6                       # borrowed = 1,720e6 exactly = maxBorrow -> healthy
        self.assertFalse(bt.morpho_liquidatable(borrow_shares=s, **args))
        self.assertTrue(bt.morpho_liquidatable(borrow_shares=s + 1, **args))   # ceil -> 1,720e6 + 1
        self.assertFalse(bt.morpho_liquidatable(borrow_shares=0, **args))

    def test_interest_crosses(self):
        # interest = 999,999 * 10,050,166,666,666,666 / 1e18 = 10,050 (floor) -> assets 1,010,049 (+1 = 1,010,050)
        # S = 1e12 shares -> borrowed = 1e12 * 1,010,050 / 1e12 = 1,010,050 > maxBorrow 1,010,049 (price 1e36, lltv 1e18)
        args = dict(collateral=1_010_049, borrow_shares=10 ** 12, price=10 ** 36, lltv=WAD,
                    t_borrow_assets=999_999, t_borrow_shares=999_999_000_000)
        self.assertFalse(bt.morpho_liquidatable(**args))                     # no interest: borrowed 1,000,000
        self.assertTrue(bt.morpho_liquidatable(rate=10 ** 15, elapsed=10, **args))


class TestSearch(unittest.TestCase):
    def probe_from(self, first_liq, healthy_before=None):
        """liquidatable for b >= first_liq; None for b < healthy_before (archive gap)."""
        calls = []

        def p(b):
            calls.append(b)
            if healthy_before is not None and b < healthy_before:
                return None
            return b >= first_liq
        return p, calls

    def test_same_block(self):
        p, calls = self.probe_from(1000)
        self.assertEqual(bt.find_open(p, 1000, 500), (0, True, 1))          # healthy at 999 -> 0 blocks, 1 probe

    def test_one_block(self):
        p, _ = self.probe_from(999)
        self.assertEqual(bt.find_open(p, 1000, 500)[:2], (1, True))

    def test_exact_middle(self):
        p, _ = self.probe_from(1000 - 37)                                   # liquidatable since block 963
        self.assertEqual(bt.find_open(p, 1000, 500)[:2], (37, True))

    def test_cap(self):
        p, _ = self.probe_from(0)
        self.assertEqual(bt.find_open(p, 1000, 100)[:2], (100, False))      # still liquidatable at the cap

    def test_unknown(self):
        p, _ = self.probe_from(900, healthy_before=980)
        self.assertEqual(bt.find_open(p, 1000, 500)[:2], (None, False))


class TestLag(unittest.TestCase):
    def test_lag(self):
        mine = "0xarb"
        logs = [{"transactionHash": "0xa", "blockNumber": "0x5", "transactionIndex": "0x3"},
                {"transactionHash": "0xb", "blockNumber": "0x8", "transactionIndex": "0x9"},   # same block, AFTER the arb
                {"transactionHash": mine, "blockNumber": "0x8", "transactionIndex": "0x4"},    # the arb itself
                {"transactionHash": "0xc", "blockNumber": "0x6", "transactionIndex": "0x1"}]
        self.assertEqual(bt.lag_blocks(8, 4, mine, logs), 2)                 # last other swap: block 6
        logs.append({"transactionHash": "0xd", "blockNumber": "0x8", "transactionIndex": "0x2"})
        self.assertEqual(bt.lag_blocks(8, 4, mine, logs), 0)                 # backrun in the same block
        self.assertIsNone(bt.lag_blocks(8, 4, mine, []))

    def test_buckets(self):
        self.assertEqual(bt.bucket(0, bt.OPEN_BUCKETS), "0 (same block)")
        self.assertEqual(bt.bucket(3, bt.OPEN_BUCKETS), "2-5")
        self.assertEqual(bt.bucket(10 ** 6, bt.OPEN_BUCKETS), "> 50")
        self.assertEqual(bt.bucket(None, bt.LAG_BUCKETS), "unknown")


class TestSampling(unittest.TestCase):
    def test_pick(self):
        rows = [dict(usd=u, ts=t) for u, t in ((100, 1), (90, 2), (5, 9), (4, 8), (1, 7))]
        got = bt.pick_sample(rows, 4, "usd")
        self.assertEqual([(r["usd"], r["ts"]) for r in got], [(100, 1), (90, 2), (5, 9), (4, 8)])
        self.assertEqual(len(bt.pick_sample(rows, 10, "usd")), 5)

    def test_gap_sample(self):
        rows = [dict(bonus_usd=float(i)) for i in range(10)]
        got = bt.gap_sample(rows, 2, 3)
        self.assertEqual([r["bonus_usd"] for r in got[:2]], [9.0, 8.0])
        self.assertEqual(len(got), 5)
        self.assertTrue(all(r["bonus_usd"] < 8 for r in got[2:]))

    def test_top_and_niches(self):
        rows = [dict(bot="A", usd=60.0, m="x"), dict(bot="B", usd=40.0, m="x"), dict(bot="C", usd=700.0, m="y"),
                dict(bot="D", usd=-5.0, m="z")]
        top, tot = bt.top_bots(rows, 2, "bot", "usd")
        self.assertEqual([(b, v) for b, v, _ in top], [("c", 700.0), ("a", 60.0)])
        self.assertAlmostEqual(top[0][2], 700 / 800)
        ns = bt.niches(rows, lambda r: [r["m"]], "bot", "usd", {"c"}, 50)
        self.assertEqual(ns, [("x", 100.0, 2, 2)])                            # y = top bot, z = below min


if __name__ == "__main__":
    unittest.main(verbosity=1)
