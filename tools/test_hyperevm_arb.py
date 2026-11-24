#!/usr/bin/env python3
"""Offline tests for hyperevm_arb_study.py (no network).  Run:  python3 tools/test_hyperevm_arb.py
Every topic / selector is re-derived with keccak here (CLAUDE.md §10)."""
import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import hyperevm_arb_study as s  # noqa: E402
import l2_arb_scan as la  # noqa: E402
from test_flash_census import keccak256  # noqa: E402  (pure-Python keccak, tested there with known answers)


def k(sig):
    return "0x" + keccak256(sig.encode()).hex()


def sel(sig):
    return k(sig)[:10]


def word(v):
    return f"{v % (1 << 256):064x}"


def data(*vals):
    return "0x" + "".join(word(v) for v in vals)


A = lambda n: "0x" + f"{n:040x}"  # noqa: E731


class TestTopics(unittest.TestCase):
    def test_event_topics(self):
        self.assertEqual(s.T_ALGI_SWAP, k("Swap(address,address,int256,int256,uint160,uint128,int24,uint24,uint24)"))
        self.assertEqual(s.T_V3_MINT, k("Mint(address,address,int24,int24,uint128,uint256,uint256)"))
        self.assertEqual(s.T_UNI3_FLASH, k("Flash(address,address,uint256,uint256,uint256,uint256)"))
        self.assertEqual(s.T_MORPHO_FLASH, k("FlashLoan(address,address,uint256)"))
        self.assertEqual(s.T_AAVE3_FLASH, k("FlashLoan(address,address,address,uint256,uint8,uint256,uint16)"))
        self.assertEqual(s.T_BAL2_FLASH, k("FlashLoan(address,address,uint256,uint256)"))
        # the swap topics borrowed from l2_arb_scan (V2, V3, PCS V3 seen on HyperEVM)
        self.assertEqual(la.T_V2_SWAP, k("Swap(address,uint256,uint256,uint256,uint256,address)"))
        self.assertEqual(la.T_V3_SWAP, k("Swap(address,address,int256,int256,uint160,uint128,int24)"))
        self.assertEqual(la.T_PCS_SWAP, k("Swap(address,address,int256,int256,uint160,uint128,int24,uint128,uint128)"))
        self.assertIn(s.T_ALGI_SWAP, s.ALL_TOPICS)
        self.assertEqual(len(s.ALL_TOPICS), len(set(s.ALL_TOPICS)))

    def test_selectors(self):
        for name, sig in (("SEL_FACTORY", "factory()"), ("SEL_FEE", "fee()"), ("SEL_TICKSPACING", "tickSpacing()"),
                          ("SEL_GETPAIR", "getPair(address,address)"), ("SEL_GETPOOL_FEE", "getPool(address,address,uint24)"),
                          ("SEL_GETPOOL_TS", "getPool(address,address,int24)"), ("SEL_POOLBYPAIR", "poolByPair(address,address)"),
                          ("SEL_NAME", "name()"), ("SEL_FLASH_PREMIUM", "FLASHLOAN_PREMIUM_TOTAL()")):
            self.assertEqual(getattr(s, name), sel(sig), name)


class TestDecode(unittest.TestCase):
    def test_algebra_integral_swap(self):
        # pool received 1,000 token0 and paid 990 token1 (pool perspective, like V3)
        lg = {"topic0": s.T_ALGI_SWAP, "data": data(1000, -990, 1, 1, 0, 500, 0)}
        self.assertEqual(s.swap_amounts(lg), ("algi", ((0, 1000), (1, -990))))
        self.assertIsNone(s.swap_amounts({"topic0": s.T_ALGI_SWAP, "data": "0x" + word(5)}))
        # other kinds fall through to l2_arb_scan
        self.assertEqual(s.swap_amounts({"topic0": la.T_V2_SWAP, "data": data(5, 0, 0, 7)}), ("v2", ((0, 5), (1, -7))))

    def test_to_log(self):
        raw = {"blockNumber": "0x10", "transactionIndex": "0x2", "transactionHash": "0xAB", "logIndex": "0x7",
               "address": "0xCD", "data": "0x", "topics": ["0xT0", "0xT1"]}
        lg = s.to_log(raw)
        self.assertEqual((lg["block"], lg["tx_index"], lg["log_index"], lg["tx"], lg["address"]), (16, 2, 7, "0xab", "0xcd"))
        self.assertEqual((lg["topic0"], lg["topic1"], lg["topic2"]), ("0xt0", "0xt1", None))

    def test_detect_arb_with_algebra_leg(self):
        # WHYPE -> X on a V3 pool, X -> WHYPE on an Algebra Integral pool: +3 WHYPE profit (hand-computed)
        X = A(0xA1)
        pools = {"p1": (s.WHYPE, X, None), "p2": (X, s.WHYPE, None)}
        l1 = s.swap_amounts({"topic0": la.T_V3_SWAP, "data": data(100, -50, 1, 1, 0)})        # pool got 100 WHYPE, paid 50 X
        l2 = s.swap_amounts({"topic0": s.T_ALGI_SWAP, "data": data(50, -103, 1, 1, 0, 0, 0)})  # pool got 50 X, paid 103 WHYPE
        r = la.detect_arb([(1, "p1", l1[0], l1[1]), (2, "p2", l2[0], l2[1])], pools, s.ZERO, s.WHYPE)
        self.assertEqual(r["profit"], {s.WHYPE: 3})


class TestPure(unittest.TestCase):
    def test_pct_and_interp(self):
        self.assertEqual(s.pct([1, 2, 3, 4], 0.5), 2.5)
        self.assertIsNone(s.pct([], 0.5))
        marks = [(100, 1000), (200, 1100)]
        self.assertEqual(s.interp_ts(150, marks), 1050)
        self.assertEqual(s.interp_ts(50, marks), 1000)
        self.assertEqual(s.interp_ts(250, marks), 1100)

    def test_block_stats_dual_blocks(self):
        # 120 consecutive 1 s blocks, gas limit 3M; every 60th block is BIG (30M) -> 2 big, interval 60 blocks / 60 s
        hs = [(b, 1000 + b, 30_000_000 if b % 60 == 0 else 3_000_000, 0, 5 if b % 60 else 1, 100_000_000) for b in range(1, 121)]
        st = s.block_stats(hs)
        self.assertEqual(st["small_gas_limit"], 3_000_000)
        self.assertEqual(st["big_gas_limit"], 30_000_000)
        self.assertAlmostEqual(st["big_share"], 2 / 120)
        self.assertEqual(st["big_interval_blocks_p50"], 60)
        self.assertEqual(st["big_interval_p50"], 60)
        self.assertEqual(st["step_p50"], 1)
        self.assertAlmostEqual(st["blocks_per_s"], 1.0)
        self.assertEqual(st["txs_small_p50"], 5)
        self.assertEqual(st["base_fee_p50"], 100_000_000)

    def test_trigger_classes(self):
        swaps = {"P": [(10, 3), (12, 0)], "Q": [(5, 1)]}

        def last(pool, b, i):
            xs = [x for x in swaps.get(pool, []) if x < (b, i)]
            return max(xs) if xs else None
        self.assertEqual(s.trigger_of(dict(block=12, tx_index=1, pools=["P"]), last, 50), ("SAME-NEXT", 0))
        self.assertEqual(s.trigger_of(dict(block=12, tx_index=4, pools=["P"]), last, 50), ("SAME-LATER", 0))
        self.assertEqual(s.trigger_of(dict(block=11, tx_index=0, pools=["P"]), last, 50), ("+1", 1))
        self.assertEqual(s.trigger_of(dict(block=9, tx_index=0, pools=["Q", "P"]), last, 50), ("+4", 4))   # newest of both pools
        self.assertEqual(s.trigger_of(dict(block=90, tx_index=0, pools=["Q"]), last, 50), ("NONE", None))
        self.assertEqual(s.trigger_of(dict(block=5, tx_index=0, pools=["R"]), last, 50), ("NONE", None))
        self.assertEqual([s.trig_bucket(c) for c in ("+1", "+3", "+20", "+21", "NONE")], ["+1", "+2..5", "+6..20", "+21..", "NONE"])

    def test_gap_blocks(self):
        arbs = {"P": [(10, 5), (14, 0)]}
        got = s.gap_blocks([("P", 10, 2), ("P", 10, 6), ("P", 14, 1), ("Q", 1, 0), ("P", 9, 0)], arbs, 3)
        # same block later tx -> 0 · next arb 4 blocks later (> window 3) -> None · none after -> None · no arbs -> None
        self.assertEqual(got, [0, None, None, None, 1])

    def test_share_and_concentration(self):
        rows = [dict(bot="a", net_usd=6.0), dict(bot="a", net_usd=1.0), dict(bot="b", net_usd=3.0), dict(bot="c", net_usd=-1.0)]
        t = s.share_table(rows, lambda r: r["bot"])
        self.assertEqual([x[0] for x in t], ["a", "b", "c"])
        self.assertAlmostEqual(t[0][3], 0.7)          # 7 of the positive 10
        self.assertIn("70 %", s.flag_concentration(t, "bot"))
        self.assertIsNone(s.flag_concentration([("x", 1, 1.0, 0.5)], "bot"))

    def test_est_for_us_and_verdict(self):
        rows = [dict(net_usd=v) for v in (0.0, 0.0, 1.0, 2.0, 7.0)]   # $10 NET in 1 day -> $300 / 30 d
        e = s.est_for_us(rows, 1.0)
        self.assertAlmostEqual(e["net_30d_all"], 300.0)
        self.assertAlmostEqual(e["us"][0.10], 30.0)
        self.assertAlmostEqual(e["us"][0.20], 60.0)
        self.assertEqual(e["p50"], 1.0)
        self.assertIn("❌", s.verdict(30.0))
        self.assertIn("✅", s.verdict(150.0, loss_usd=0.003))
        self.assertIn("❌", s.verdict(150.0, loss_usd=0.50))     # a loss costs more than cents
        self.assertIn("❓", s.verdict(None))

    def test_spam_stats(self):
        rc = [("t1", "e1", "bot", 100, 10, 1), ("t2", "e1", "bot", 50, 10, 0), ("t3", "e2", "bot", 20, 10, 1),
              ("t4", "e3", "other", 999, 10, 0)]
        st = s.spam_stats(rc, {"bot"}, {"t1"}, 1e-3)
        x = st["bot"]
        self.assertEqual((x["arb"], x["failed"], x["other"]), (1, 1, 1))
        self.assertAlmostEqual(x["gas_failed"], 50 * 10 * 1e-3)
        self.assertEqual(x["eoas"], {"e1", "e2"})
        self.assertNotIn("other", st)

    def test_money(self):
        self.assertEqual(s.money(0.00251), "$0.0025")
        self.assertEqual(s.money(12.5), "$12.50")
        self.assertEqual(s.money(1234.4), "$1,234")
        self.assertEqual(s.money(None), "-")


if __name__ == "__main__":
    unittest.main(verbosity=1)
