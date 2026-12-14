#!/usr/bin/env python3
"""Offline tests for vault_gap_scan.py (no network). Numbers are hand-computed in the comments.
Run:  python3 tools/test_vault_gap_scan.py"""
import math
import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import vault_gap_scan as v  # noqa: E402


def word(x):
    return f"{x % (1 << 256):064x}"


class TestSignatures(unittest.TestCase):
    def test_topics_and_selectors_match_keccak(self):
        try:
            from Crypto.Hash import keccak
        except ImportError:
            self.skipTest("pycryptodome not installed")
        k = lambda s: "0x" + keccak.new(digest_bits=256, data=s.encode()).hexdigest()  # noqa: E731
        sels = {v.SEL_ASSET: "asset()", v.SEL_DECIMALS: "decimals()", v.SEL_SYMBOL: "symbol()",
                v.SEL_TOKEN0: "token0()", v.SEL_TOKEN1: "token1()", v.SEL_FEE: "fee()", v.SEL_STABLE: "stable()",
                v.SEL_FACTORY: "factory()", v.SEL_PREVIEW_REDEEM: "previewRedeem(uint256)",
                v.SEL_PREVIEW_DEPOSIT: "previewDeposit(uint256)", v.SEL_ALL_POOLS_LEN: "allPoolsLength()",
                v.SEL_ALL_POOLS: "allPools(uint256)", v.SEL_GETPOOL_U24: "getPool(address,address,uint24)",
                v.SEL_GETPOOL_I24: "getPool(address,address,int24)", v.SEL_GETPOOL_BOOL: "getPool(address,address,bool)",
                v.SEL_GETPAIR: "getPair(address,address)", v.SEL_GETFEE: "getFee(address,bool)"}
        for sel, sig in sels.items():
            self.assertEqual(sel, k(sig)[:10], sig)
        self.assertEqual(v.T_V3_SWAP, k("Swap(address,address,int256,int256,uint160,uint128,int24)"))
        self.assertEqual(v.T_PCS_SWAP, k("Swap(address,address,int256,int256,uint160,uint128,int24,uint128,uint128)"))
        self.assertEqual(v.T_V2_SYNC, k("Sync(uint112,uint112)"))
        self.assertEqual(v.T_AERO_SYNC, k("Sync(uint256,uint256)"))
        self.assertEqual(v.T_4626_DEPOSIT, k("Deposit(address,address,uint256,uint256)"))
        self.assertEqual(v.T_4626_WITHDRAW, k("Withdraw(address,address,address,uint256,uint256)"))


class TestDecode(unittest.TestCase):
    def test_v3_swap_state(self):
        # amount0 = -5, amount1 = +5, sqrtPriceX96 = 2^96 (price 1), liquidity 5000, tick 0
        data = "0x" + word(-5) + word(5) + word(2 ** 96) + word(5000) + word(0)
        self.assertEqual(v.decode_state(dict(topic0=v.T_V3_SWAP, data=data)), ("v3", (1.0, 5000.0)))
        self.assertEqual(v.decode_state(dict(topic0=v.T_PCS_SWAP, data=data + word(0) * 2)), ("v3", (1.0, 5000.0)))

    def test_rpc_log_shape(self):
        # eth_getLogs gives a 'topics' list, not 'topic0' (smoke test 2026-12-02: every RPC log was dropped)
        data = "0x" + word(-5) + word(5) + word(2 ** 96) + word(5000) + word(0)
        lg = dict(topics=[v.T_V3_SWAP, "0x" + "00" * 32, "0x" + "00" * 32], data=data)
        self.assertEqual(v.decode_state(lg), ("v3", (1.0, 5000.0)))

    def test_sync_state(self):
        data = "0x" + word(7) + word(9)
        self.assertEqual(v.decode_state(dict(topic0=v.T_V2_SYNC, data=data)), ("res", (7.0, 9.0)))
        self.assertEqual(v.decode_state(dict(topic0=v.T_AERO_SYNC, data=data)), ("res", (7.0, 9.0)))
        self.assertIsNone(v.decode_state(dict(topic0="0x" + "00" * 32, data=data)))

    def test_return_helpers(self):
        self.assertIsNone(v.ret_addr(b"\0" * 32))
        self.assertEqual(v.ret_addr((0xab).to_bytes(32, "big")), "0x" + "0" * 38 + "ab")
        abi = (32).to_bytes(32, "big") + (4).to_bytes(32, "big") + b"sDAI" + b"\0" * 28
        self.assertEqual(v.ret_symbol(abi), "sDAI")
        self.assertEqual(v.ret_symbol(b"MKR" + b"\0" * 29), "MKR")


class TestCurves(unittest.TestCase):
    def test_v3_out_hand(self):
        # s = 1, L = 1000, no fee, 10 token1 in: s' = 1.01, out0 = 1000 (1 - 1/1.01) = 9.900990...
        self.assertAlmostEqual(v.v3_out(1.0, 1000.0, 0.0, 10.0, False), 9.9009901, places=6)
        # 10 token0 in: s' = 1000 / 1010 = 0.990099, out1 = 1000 (1 - 0.990099) = 9.900990...
        self.assertAlmostEqual(v.v3_out(1.0, 1000.0, 0.0, 10.0, True), 9.9009901, places=6)
        # fee 1 %: 9.9 in -> s' = 1.0099, out0 = 1000 (1 - 1/1.0099) = 9.802951...
        self.assertAlmostEqual(v.v3_out(1.0, 1000.0, 0.01, 10.0, False), 9.8029508, places=6)

    def test_v2_out_hand(self):
        # 100 in, fee 0.3 %: 99.7 * 1000 / 1099.7 = 90.6610894
        self.assertAlmostEqual(v.v2_out(1000.0, 1000.0, 0.003, 100.0), 90.6610894, places=6)

    def test_stable_keeps_k_and_par(self):
        # equal reserves (1M each, 6 decimals): a 1-unit trade comes out ~1 unit (marginal price 1)
        r = 1_000_000 * 10 ** 6
        out = v.stable_out(r, r, 6, 6, 0.0, 10 ** 6)
        self.assertAlmostEqual(out / 10 ** 6, 1.0, places=6)
        # big trade: x^3y + y^3x is unchanged (scaled units)
        a = 300_000 * 10 ** 6
        out = v.stable_out(r, r, 6, 6, 0.0, a)
        k0 = v._stable_k(1e6, 1e6)
        k1 = v._stable_k(1e6 + 3e5, 1e6 - out / 1e6)
        self.assertAlmostEqual(k1 / k0, 1.0, places=9)
        # by hand (millions): k = 1*1*(1+1) = 2; x' = 1.3 -> 1.3 y' (1.69 + y'^2) = 2 -> y' = 0.70393 -> out 296.07k
        # (x*y=k would give only 1e6 * 0.3 / 1.3 = 230.8k: the stable curve is flatter)
        self.assertAlmostEqual(out / 10 ** 6, 296_067, delta=5)

    def test_golden_max(self):
        x, fx = v.golden_max(lambda a: -(a - 3.0) ** 2 + 5, 10.0)
        self.assertAlmostEqual(x, 3.0, places=5)
        self.assertAlmostEqual(fx, 5.0, places=8)


class TestBestArb(unittest.TestCase):
    def test_no_gap_no_arb(self):
        pool = dict(kind="v2", fee=0.003, share_is0=True, dec_share=18, dec_asset=18)
        res = v.best_arb(pool, (1000.0, 1000.0), 1.0, 1.0)
        self.assertEqual(res["buy"], (0.0, 0.0))
        self.assertEqual(res["sell"], (0.0, 0.0))

    def test_v2_buy_matches_closed_form(self):
        # share 1000, asset 980 (DEX 0.98), redeem 1.0, fee 0.3 %:
        # a* = (sqrt(r g Rs Ra) - Ra) / g with g = 0.997
        rs, ra, g, r = 1000.0, 980.0, 0.997, 1.0
        a_star = (math.sqrt(r * g * rs * ra) - ra) / g          # = 8.4885...
        p_star = r * g * a_star * rs / (ra + g * a_star) - a_star
        pool = dict(kind="v2", fee=0.003, share_is0=True, dec_share=18, dec_asset=18)
        size, prof = v.best_arb(pool, (rs, ra), r, None)["buy"]
        self.assertAlmostEqual(a_star, 8.4885, places=3)
        self.assertAlmostEqual(size, a_star, places=4)
        self.assertAlmostEqual(prof, p_star, places=8)
        # same pool with the tokens the other way round (share = token1) gives the same answer
        pool1 = dict(pool, share_is0=False)
        size1, prof1 = v.best_arb(pool1, (ra, rs), r, None)["buy"]
        self.assertAlmostEqual(prof1, p_star, places=8)

    def test_v2_sell_matches_closed_form(self):
        # share 1000, asset 1020 (DEX 1.02), deposit 1.0: a* = (sqrt(g Ra Rs) - Rs) / g
        rs, ra, g = 1000.0, 1020.0, 0.997
        a_star = (math.sqrt(g * ra * rs) - rs) / g
        p_star = g * a_star * ra / (rs + g * a_star) - a_star
        pool = dict(kind="v2", fee=0.003, share_is0=True, dec_share=18, dec_asset=18)
        size, prof = v.best_arb(pool, (rs, ra), None, 1.0)["sell"]
        self.assertGreater(p_star, 0)
        self.assertAlmostEqual(size, a_star, places=4)
        self.assertAlmostEqual(prof, p_star, places=8)

    def test_v3_buy_matches_closed_form(self):
        # share = token0, asset = token1, price 0.98 (s = sqrt 0.98), L = 1e6, fee 0.3 %, redeem 1.0
        # optimum: s' = sqrt(r (1 - f)); profit = r L (1/s - 1/s') - L (s' - s) / (1 - f)
        s, liq, f, r = math.sqrt(0.98), 1e6, 0.003, 1.0
        s2 = math.sqrt(r * (1 - f))
        p_star = r * liq * (1 / s - 1 / s2) - liq * (s2 - s) / (1 - f)
        pool = dict(kind="v3", fee=f, share_is0=True, dec_share=18, dec_asset=18)
        size, prof = v.best_arb(pool, (s, liq), r, None)["buy"]
        # the size is only known to ~sqrt(float eps) at a flat maximum: relative 1e-5
        self.assertAlmostEqual(size, liq * (s2 - s) / (1 - f), delta=1e-5 * size)
        self.assertAlmostEqual(prof, p_star, delta=1e-6)
        # share = token1: same market seen from the other side (price token1/token0 = 1/0.98)
        pool1 = dict(pool, share_is0=False)
        _, prof1 = v.best_arb(pool1, (1 / s, liq), r, None)["buy"]
        self.assertAlmostEqual(prof1, p_star, delta=1e-6)

    def test_decimals_raw_units(self):
        # share 18 decimals, asset 6 (USDC): 1 share = 1.05 USDC on redeem, DEX at 1.00
        # raw: rate = 1.05e6 / 1e18; reserves 1000 shares (1e21 raw), 1000 USDC (1e9 raw)
        pool = dict(kind="v2", fee=0.003, share_is0=True, dec_share=18, dec_asset=6)
        size, prof = v.best_arb(pool, (1e21, 1e9), 1.05e6 / 1e18, None)["buy"]
        # same market in whole units: rs = ra = 1000, r = 1.05
        g = 0.997
        a_star = (math.sqrt(1.05 * g * 1000 * 1000) - 1000) / g
        p_star = 1.05 * g * a_star * 1000 / (1000 + g * a_star) - a_star
        self.assertAlmostEqual(prof / 1e6, p_star, places=4)
        self.assertAlmostEqual(size / 1e6, a_star, places=3)

    def test_stable_dex_price_raw(self):
        pool = dict(kind="stable", fee=0.0005, share_is0=True, dec_share=18, dec_asset=6)
        # equal scaled reserves -> marginal price 1 whole unit = 1e6 / 1e18 raw
        self.assertAlmostEqual(v.dex_price(pool, (1e24, 1e12)) * 1e12, 1.0, places=9)


class TestRatesAndEpisodes(unittest.TestCase):
    def test_interp(self):
        s = [(0, 1.0), (100, 1.01), (200, None)]
        r, unsure = v.interp_rate(s, 50, jump_bps=50)       # 100 bps move > 50 -> unsure
        self.assertAlmostEqual(r, 1.005)
        self.assertTrue(unsure)
        r, unsure = v.interp_rate(s, 50, jump_bps=200)
        self.assertFalse(unsure)
        self.assertEqual(v.interp_rate(s, -5, 50), (1.0, False))
        self.assertEqual(v.interp_rate(s, 150, 50), (1.01, True))   # next sample missing -> unsure

    def test_episodes(self):
        nets = {"a": 5.0, "b": 3.0, "c": -1.0, "d": 4.0, "e": 2.0, "f": -0.03}
        states = [(10, 0, "a"), (10, 1, "b"), (12, 0, "c"), (20, 0, "d"), (25, 0, "f"), (30, 0, "e"), (30, 1, "f")]
        eps = v.episodes(states, lambda b, s: (nets[s], False), end_block=40, min_net=0.01, react=3)
        self.assertEqual(len(eps), 3)
        e1, e2, e3 = eps
        # a + b at block 10, closed at 12: 2 blocks, never alive at 13 -> slow 0
        self.assertEqual((e1["start"], e1["close"], e1["duration"], e1["first"], e1["max"], e1["slow"]),
                         (10, 12, 2, 5.0, 5.0, 0.0))
        # d at 20, closed at 25: alive at 23 -> slow = 4
        self.assertEqual((e2["duration"], e2["slow"], e2["states"]), (5, 4.0, 1))
        # e at 30 closed in the SAME block -> duration 0 (a backrun race)
        self.assertEqual((e3["start"], e3["close"], e3["duration"], e3["slow"]), (30, 30, 0, 0.0))

    def test_open_at_end(self):
        eps = v.episodes([(38, 0, "x")], lambda b, s: (2.0, True), end_block=40, min_net=0.01, react=1)
        self.assertEqual((eps[0]["close"], eps[0]["duration"], eps[0]["slow"], eps[0]["unsure"]), (None, 3, 2.0, True))

    def test_verdict(self):
        self.assertTrue(v.verdict(2500).startswith("FOCUS"))
        self.assertTrue(v.verdict(800).startswith("cheap"))
        self.assertTrue(v.verdict(50).startswith("no extra"))


if __name__ == "__main__":
    unittest.main(verbosity=1)
