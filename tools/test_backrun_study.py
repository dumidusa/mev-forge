#!/usr/bin/env python3
"""Offline tests for backrun_study.py (no network).  Run:  python3 tools/test_backrun_study.py"""
import math
import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import backrun_study as b  # noqa: E402

E18, E6 = 10 ** 18, 10 ** 6


def word(v, bits=256):
    return f"{v % (1 << bits):064x}"


def data(*vals):
    return "0x" + "".join(word(v) for v in vals)


def sqrt_x96(raw_price):
    return int(math.sqrt(raw_price) * b.Q96)


class TestPrices(unittest.TestCase):
    def test_v3_price_both_orientations(self):
        # WETH(18) token0, USDC(6) token1, 3000 USDC/WETH -> raw token1/token0 = 3000e6/1e18
        self.assertAlmostEqual(b.v3_price(sqrt_x96(3000e6 / 1e18), True, 18, 6), 3000, delta=1e-6)
        # USDC token0, WETH token1 -> raw = 1e18/(3000e6)
        self.assertAlmostEqual(b.v3_price(sqrt_x96(1e18 / 3000e6), False, 18, 6), 3000, delta=1e-6)

    def test_reserves_price(self):
        self.assertEqual(b.reserves_price(10 * E18, 30000 * E6, 18, 6), 3000)

    def test_v3_virtual_reserves(self):
        s = sqrt_x96(4.0)  # raw price 4
        x, y = b.v3_virtual_reserves(s, 1000, True)
        self.assertAlmostEqual(x, 500, delta=1e-6)   # L / sqrtP
        self.assertAlmostEqual(y, 2000, delta=1e-6)  # L * sqrtP
        self.assertAlmostEqual(y / x, 4.0, delta=1e-9)

    def test_best_backrun_closed_form_and_brute_force(self):
        prof, dy = b.best_backrun(1000, 1000, 1.21, 0.0)  # sqrt(1.21e6)=1100 -> dy=100, profit=10
        self.assertAlmostEqual(dy, 100, delta=1e-9)
        self.assertAlmostEqual(prof, 10, delta=1e-9)
        x, y, p, fee = 5_000.0, 13_000_000.0, 2900.0, 0.003
        prof, dy = b.best_backrun(x, y, p, fee)
        brute = max(p * x * (1 - fee) * d / (y + (1 - fee) * d) - d for d in range(0, 2_000_000, 50))  # optimum ~711k
        self.assertGreaterEqual(prof, brute - 1e-6)
        self.assertLess(prof - brute, 1.0)
        self.assertEqual(b.best_backrun(1000, 1000, 1.0, 0.003), (0.0, 0.0))  # not cheap: no trade


class TestDecode(unittest.TestCase):
    def test_v3_signed_amounts(self):
        lg = {"topic0": b.T_V3_SWAP, "data": data(10 * E18, -27000 * E6, 123, 456, 0)}
        d = b.decode_event(lg, {"coll_is_0": True})
        self.assertEqual((d["coll"], d["loan"], d["sqrt"], d["liq"]), (10 * E18, -27000 * E6, 123, 456))
        d = b.decode_event(lg, {"coll_is_0": False})
        self.assertEqual((d["coll"], d["loan"]), (-27000 * E6, 10 * E18))
        pcs = {"topic0": b.T_PCS_SWAP, "data": data(1, -2, 3, 4, 5, 6, 7)}
        self.assertEqual(b.decode_event(pcs, {"coll_is_0": True})["coll"], 1)

    def test_v2_and_aero(self):
        for t in (b.T_V2_SWAP, b.T_AERO_SWAP):  # in0, in1, out0, out1
            d = b.decode_event({"topic0": t, "data": data(10, 0, 0, 27)}, {"coll_is_0": True})
            self.assertEqual((d["coll"], d["loan"]), (10, -27))
        for t in (b.T_V2_SYNC, b.T_AERO_SYNC):
            d = b.decode_event({"topic0": t, "data": data(7, 9)}, {"coll_is_0": False})
            self.assertEqual((d["r_coll"], d["r_loan"]), (9, 7))
        self.assertIsNone(b.decode_event({"topic0": b.T_V2_SWAP, "data": "0x"}, {"coll_is_0": True}))


class TestOracleAndWaves(unittest.TestCase):
    def test_oracle_base_over_quote_strictly_before(self):
        feeds = [dict(role="BASE_FEED_1", sources={"0xeth"}, decimals=8),
                 dict(role="QUOTE_FEED_1", sources={"0xusdc"}, decimals=8)]
        ups = [dict(block=10, log=1, agg="0xeth", answer=3000 * 10 ** 8),
               dict(block=20, log=5, agg="0xeth", answer=2700 * 10 ** 8),
               dict(block=5, log=0, agg="0xusdc", answer=int(0.9 * 10 ** 8))]
        o = b.OracleRef(feeds, ups)
        self.assertAlmostEqual(o.at(15, 0), 3000 / 0.9, places=6)
        self.assertAlmostEqual(o.at(20, 5), 3000 / 0.9, places=6)   # same log: not yet applied
        self.assertAlmostEqual(o.at(20, 6), 2700 / 0.9, places=6)
        self.assertIsNone(o.at(4, 0))

    def test_waves_and_ranges(self):
        ls = [dict(block=x, txi=0) for x in (100, 120, 400, 401, 1000)]
        self.assertEqual([[l["block"] for l in w] for w in b.waves_of(ls, 150)], [[100, 120], [400, 401], [1000]])
        self.assertEqual(b.merge_ranges([(10, 20), (15, 30), (40, 50), (31, 35)]), [(10, 35), (40, 50)])


class TestWave(unittest.TestCase):
    """UniV2 WETH/USDC pool 100 WETH / 300,000 USDC, oracle 3000 USDC/WETH, fee 0.3%.
    tx L: liquidator dumps 10 WETH.  tx B: bot buys 5 WETH back.  tx R: arb restores ~3000."""

    def setUp(self):
        self.pools = {"0xp": dict(kind="v2", coll_is_0=True, fee=0.003, used=1)}
        feeds = [dict(role="BASE_FEED_1", sources={"0xagg"}, decimals=8)]
        self.oracle = b.OracleRef(feeds, [dict(block=1, log=0, agg="0xagg", answer=3000 * 10 ** 8)])
        x, y = 100 * E18, 300_000 * E6
        out1 = y * 997 * 10 * E18 // (1000 * x + 997 * 10 * E18)            # USDC out for 10 WETH in
        x1, y1 = x + 10 * E18, y - out1
        buy = 5 * E18                                                       # WETH out for USDC in
        in2 = (x1 * 0 + y1 * buy * 1000) // ((x1 - buy) * 997) + 1
        x2, y2 = x1 - buy, y1 + in2
        self.x1, self.y1, self.in2, self.out1 = x1, y1, in2, out1
        # arb R: the optimal constant-product buy from (x2, y2) vs 3000 (consistent with x*y=k and the fee)
        _, dy = b.best_backrun(x2, y2, 3000 * E6 / E18, 0.003)
        dy = int(dy)
        out3 = x2 * 997 * dy // (1000 * y2 + 997 * dy)
        x3, y3 = x2 - out3, y2 + dy
        self.arb_coll, self.arb_loan, self.p3 = out3, dy, (y3 / E6) / (x3 / E18)
        ev = lambda blk, log, tx, actor, **k: dict(pool="0xp", block=blk, log=log, tx=tx, actor=actor,  # noqa: E731
                                                  ts=1000 + 2 * blk, txi=0, **k)
        self.events = [
            ev(9, 0, "0xold", "x", ev="sync", r_coll=x, r_loan=y),
            ev(10, 1, "0xL", "liq", ev="sync", r_coll=x1, r_loan=y1),
            ev(10, 2, "0xL", "liq", ev="swap", coll=10 * E18, loan=-out1),
            ev(10, 4, "0xB", "bot", ev="sync", r_coll=x2, r_loan=y2),
            ev(10, 5, "0xB", "bot", ev="swap", coll=-buy, loan=in2),
            ev(13, 1, "0xR", "arb", ev="sync", r_coll=x3, r_loan=y3),
            ev(13, 2, "0xR", "arb", ev="swap", coll=-out3, loan=dy),
        ]
        self.wave = [dict(block=10, ts=1020, txi=0, tx="0xL", bonus_usd=500.0, seized_h=10.0, bot="liq")]

    def test_analyse_wave(self):
        row, swaps = b.analyse_wave(self.wave, self.events, self.pools, self.oracle, 18, 6, {"0xL"}, 0.005)
        p1 = (self.y1 / E6) / (self.x1 / E18)                       # pool price after the dump
        self.assertAlmostEqual(row["dumped_coll"], 10.0)
        self.assertAlmostEqual(row["dumped_usd"], 30_000.0)
        self.assertAlmostEqual(row["dumped_share"], 1.0)
        self.assertAlmostEqual(row["worst_gap_pct"], 100 * (p1 / 3000 - 1), places=9)   # about -17.3%
        bot = swaps[1]
        self.assertTrue(bot["backrun"])
        self.assertAlmostEqual(bot["pre"], p1)
        self.assertAlmostEqual(bot["profit"], 5 * 3000 - self.in2 / E6, places=6)
        self.assertFalse(swaps[0]["backrun"])                        # the dump itself
        arb = swaps[2]                                               # pool still ~9% cheap -> also a backrun
        self.assertTrue(arb["backrun"])
        self.assertAlmostEqual(arb["profit"], self.arb_coll / E18 * 3000 - self.arb_loan / E6, places=6)
        self.assertAlmostEqual(arb["post"], self.p3)
        self.assertAlmostEqual(self.p3, 3000 * 0.997, delta=1.0)  # optimal arb stops where price = oracle x (1-fee)
        total = bot["profit"] + arb["profit"]
        self.assertAlmostEqual(row["backrun_profit_usd"], total, places=6)
        top = "bot" if bot["profit"] > arb["profit"] else "arb"
        self.assertEqual((row["backrun_swaps"], row["backrunners"], row["top_backrunner"]), (2, 2, top))
        self.assertEqual((row["recovery_blocks"], row["recovery_s"]), (3, 6))   # block 10 -> 13 (within 0.5%)
        exp, _ = b.best_backrun(self.x1, self.y1, 3000 * E6 / E18, 0.003)
        self.assertAlmostEqual(row["best_single_usd"], exp / E6, places=6)
        self.assertGreaterEqual(row["best_single_usd"], total - 0.01)  # one optimal buy >= two partial buys

    def test_dump_impact_window_2(self):
        # oracle-free: fair price = pool price before the dump (3000); arb at block 13 is outside 2 blocks
        row, swaps = b.analyse_wave(self.wave, self.events, self.pools, self.oracle, 18, 6, {"0xL"}, 0.005, 2)
        p1 = (self.y1 / E6) / (self.x1 / E18)
        self.assertEqual(row["dumps"], 1)
        self.assertAlmostEqual(row["impact_pct"], 100 * (p1 / 3000 - 1), places=9)
        bot = [x for x in swaps if x["tx"] == "0xB"][0]
        self.assertTrue(bot["impact_backrun"])
        self.assertAlmostEqual(row["impact_backrun_usd"], 5 * 3000 - self.in2 / E6, places=6)
        self.assertEqual((row["impact_buys"], row["impact_bots"], row["impact_top"]), (1, 1, "bot"))
        self.assertEqual(row["impact_recovered"], 0)       # bot alone does not restore 3000 x (1 - fee)
        exp, _ = b.best_backrun(self.x1, self.y1, 3000 * E6 / E18, 0.003)
        self.assertAlmostEqual(row["impact_best_usd"], exp / E6, places=6)

    def test_dump_impact_window_5_counts_arb_and_recovery(self):
        x3 = self.events[5]["r_coll"]
        y3 = self.events[5]["r_loan"]
        dy = 2000 * E6                                       # one more buy clearly above the floor
        out4 = x3 * 997 * dy // (1000 * y3 + 997 * dy)
        extra = [dict(pool="0xp", block=14, log=1, tx="0xZ", actor="z", ts=1028, txi=0, ev="sync",
                      r_coll=x3 - out4, r_loan=y3 + dy),
                 dict(pool="0xp", block=14, log=2, tx="0xZ", actor="z", ts=1028, txi=0, ev="swap", coll=-out4, loan=dy)]
        row, swaps = b.analyse_wave(self.wave, self.events + extra, self.pools, self.oracle, 18, 6, {"0xL"}, 0.005, 5)
        arb = [x for x in swaps if x["tx"] == "0xR"][0]
        self.assertTrue(arb["impact_backrun"])
        self.assertAlmostEqual(arb["impact_profit"], self.arb_coll / E18 * 3000 - self.arb_loan / E6, places=6)
        self.assertEqual(row["impact_recovered"], 1)
        self.assertIn(row["impact_rec_s"], (6, 8))           # recovered at block 13 or 14 (2 s blocks)

    def test_dump_impact_ignores_normal_buys_without_dump(self):
        evs = [e for e in self.events if e["tx"] != "0xL"]
        row, _ = b.analyse_wave(self.wave, evs, self.pools, self.oracle, 18, 6, {"0xL"}, 0.005, 2)
        self.assertEqual((row["dumps"], row["impact_backrun_usd"], row["impact_pct"]), (0, 0, None))

    def test_v2_swap_without_sync_has_no_price(self):
        evs = [e for e in self.events if not (e["tx"] == "0xB" and e["ev"] == "sync")]
        _, swaps = b.analyse_wave(self.wave, evs, self.pools, self.oracle, 18, 6, {"0xL"}, 0.003)
        bot = [s for s in swaps if s["tx"] == "0xB"][0]
        self.assertIsNone(bot["pre"])
        self.assertFalse(bot["backrun"])  # unknown price -> never counted as a backrun


if __name__ == "__main__":
    unittest.main(verbosity=1)
