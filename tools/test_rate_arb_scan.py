#!/usr/bin/env python3
"""Offline tests for rate_arb_scan.py (no network).  Run:  python3 tools/test_rate_arb_scan.py"""
import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import rate_arb_scan as r  # noqa: E402
import l2_arb_scan as l2  # noqa: E402

BOT, EOA, USER, ROUTER = "0x" + "b0" * 20, "0x" + "e0" * 20, "0x" + "a0" * 20, "0x" + "c0" * 20
POOL, SDAI, DAI, USDC = "0x" + "11" * 20, r.VENUES["ethereum"][0][1], "0x" + "da" * 20, "0x" + "0c" * 20
E18 = 10 ** 18
t = lambda a: "0x" + "0" * 24 + a[2:]   # noqa: E731  address -> topic


def transfer(tok, src, dst, v, i):
    return dict(address=tok, topic0=r.T_TRANSFER, topic1=t(src), topic2=t(dst), data=hex(v), log_index=hex(i))


def ev(addr, topic, i):
    return dict(address=addr, topic0=topic, log_index=hex(i), data="0x")


PRICES = {DAI: (1.0, 18, "DAI"), SDAI: (1.18, 18, "sDAI"), USDC: (1.0, 6, "USDC")}
VBA = {SDAI: "sDAI"}


class TestRateArb(unittest.TestCase):
    def test_topics_and_selectors_match_keccak(self):
        try:
            from Crypto.Hash import keccak
        except ImportError:
            self.skipTest("pycryptodome not installed")
        k = lambda s: "0x" + keccak.new(digest_bits=256, data=s.encode()).hexdigest()
        self.assertEqual(r.T_DEPOSIT, k("Deposit(address,address,uint256,uint256)"))
        self.assertEqual(r.T_WITHDRAW, k("Withdraw(address,address,address,uint256,uint256)"))
        self.assertEqual(r.T_SELLGEM, k("SellGem(address,uint256,uint256)"))
        self.assertEqual(r.T_BUYGEM, k("BuyGem(address,uint256,uint256)"))
        self.assertEqual(r.T_PSM3_SWAP, k("Swap(address,address,address,address,uint256,uint256,uint256)"))
        self.assertEqual(r.T_TRANSFER, k("Transfer(address,address,uint256)"))
        self.assertEqual(r.KIND_CHECK, {"4626": k("asset()")[:10], "litepsm": k("gem()")[:10], "psm3": k("usdc()")[:10]})

    def test_venue_config(self):
        for chain, vs in r.VENUES.items():
            for name, addr, kind in vs:
                self.assertEqual(addr, addr.lower(), name)
                self.assertEqual(len(addr), 42, name)
                self.assertIn(kind, r.KIND_TOPICS, name)

    def test_arb_hand_computed(self):
        # bot buys 1000 sDAI on a DEX for 1170 DAI, redeems them at the vault for 1180 DAI: +10 DAI, gas $2 -> $8
        logs = [ev(POOL, next(iter(l2.SWAPS)), 1),
                transfer(DAI, BOT, POOL, 1170 * E18, 2), transfer(SDAI, POOL, BOT, 1000 * E18, 3),
                ev(SDAI, r.T_WITHDRAW, 4),
                transfer(SDAI, BOT, "0x" + "00" * 20, 1000 * E18, 5), transfer(DAI, SDAI, BOT, 1180 * E18, 6)]
        tx = dict(**{"from": EOA, "to": BOT}, gas_used=hex(200_000), effective_gas_price=hex(4_000_000_000))  # 0.0008 ETH
        a = r.analyse(tx, logs, VBA, PRICES, 2500.0)
        self.assertAlmostEqual(a["net_usd"], 10.0, places=6)
        self.assertAlmostEqual(a["gas_usd"], 2.0, places=6)
        self.assertAlmostEqual(a["profit_usd"], 8.0, places=6)
        self.assertTrue(r.is_arb(a))
        self.assertEqual(a["venues"], ["sDAI"])
        self.assertAlmostEqual(a["out_usd"], 1170 + 1000 * 1.18, places=6)   # DAI to the pool + sDAI burned

    def test_user_zap_is_not_an_arb(self):
        # a user deposits 1000 USDC through a router into sDAI: router pays the pool, user gets 847 sDAI (~$999.5)
        logs = [transfer(USDC, USER, ROUTER, 1000 * 10 ** 6, 1), transfer(USDC, ROUTER, POOL, 1000 * 10 ** 6, 2),
                ev(POOL, next(iter(l2.SWAPS)), 3), transfer(DAI, POOL, SDAI, 1000 * E18, 4),
                ev(SDAI, r.T_DEPOSIT, 5), transfer(SDAI, "0x" + "00" * 20, USER, 847 * E18, 6)]
        a = r.analyse({"from": USER, "to": ROUTER, "gas_used": hex(1), "effective_gas_price": hex(1)}, logs, VBA, PRICES, 2500.0)
        self.assertLess(a["net_usd"], 0)
        self.assertFalse(r.is_arb(a))

    def test_native_eth_zap_is_not_an_arb(self):
        # user sends 0.4 ETH ($1000) as msg.value, router wraps + swaps + deposits: no Transfer for the ETH in
        logs = [ev(POOL, next(iter(l2.SWAPS)), 1), ev(SDAI, r.T_DEPOSIT, 2), transfer(SDAI, "0x" + "00" * 20, USER, 847 * E18, 3)]
        tx = {"from": USER, "to": ROUTER, "value": hex(4 * E18 // 10), "gas_used": hex(1), "effective_gas_price": hex(1)}
        a = r.analyse(tx, logs, VBA, PRICES, 2500.0)
        self.assertAlmostEqual(a["net_usd"], 847 * 1.18 - 1000, places=6)
        self.assertFalse(r.is_arb(a))
        # and even without tx.value (e.g. a source that drops it), nothing went out -> not an arb
        self.assertFalse(r.is_arb(r.analyse(dict(tx, value="0x0"), logs, VBA, PRICES, 2500.0)))

    def test_no_swap_or_unpriced_or_no_venue(self):
        no_swap = [ev(SDAI, r.T_WITHDRAW, 1), transfer(DAI, SDAI, BOT, 5 * E18, 2)]
        self.assertFalse(r.is_arb(r.analyse({"from": EOA, "to": BOT}, no_swap, VBA, PRICES, 1.0)))
        odd = "0x" + "99" * 20
        unpriced = [ev(POOL, next(iter(l2.SWAPS)), 1), ev(SDAI, r.T_DEPOSIT, 2), transfer(odd, POOL, BOT, 5, 3)]
        self.assertFalse(r.analyse({"from": EOA, "to": BOT}, unpriced, VBA, PRICES, 1.0)["priced"])
        self.assertIsNone(r.analyse({"from": EOA, "to": BOT}, [ev(POOL, next(iter(l2.SWAPS)), 1)], VBA, PRICES, 1.0))

    def test_internal_moves_cancel(self):
        # bot contract -> its own EOA: not a flow out of the actor set
        self.assertEqual(r.flows([transfer(DAI, BOT, EOA, 7, 1)], {BOT, EOA}), {})

    def test_bot_filter(self):
        arbs = [dict(bot=BOT, eoa=EOA), dict(bot=ROUTER, eoa=USER), dict(bot=USER, eoa=USER)]
        senders = {BOT: {EOA}, ROUTER: {"0x%040x" % i for i in range(9)}}
        kept, drop = r.bot_filter(arbs, senders)
        self.assertEqual([k["bot"] for k in kept], [BOT])
        self.assertEqual(drop, dict(router=1, self_call=1))

    def test_edge_cap(self):
        base = dict(swap=True, priced=True, venues=["sDAI"])
        self.assertTrue(r.is_arb(dict(base, profit_usd=4.0, out_usd=100.0)))      # 4 %
        self.assertFalse(r.is_arb(dict(base, profit_usd=10.5, out_usd=100.0)))    # 10.5 %: smoke-test false arb

    def test_native_correction(self):
        # a fill / zap paying 0.4 ETH ($1000) to the user in NATIVE ETH: logs show only the $1000 coming in
        class Bal:
            def call(self, method, params):
                assert method == "eth_getBalance"
                a, blk = params[0], int(params[1], 16)
                start = {BOT: 10 * E18, EOA: E18}[a]
                spent = {BOT: 4 * E18 // 10, EOA: 2 * 10 ** 15}[a]       # 0.4 ETH out, 0.002 ETH gas
                return hex(start - spent if blk == 100 else start)
        r0 = dict(swap=True, priced=True, out_usd=1000.0, profit_usd=999.0, token_usd=1000.0, actors=[BOT, EOA])
        c = r.correct_native(r0, Bal(), 100, 2500.0)
        self.assertAlmostEqual(c["profit_usd"], 1000 - 1000 - 5.0, places=6)   # -0.402 ETH x 2500
        self.assertFalse(r.is_arb(c))
        small = dict(r0, profit_usd=5.0)                                   # 0.5 % edge: not checked (no calls)
        self.assertIs(r.correct_native(small, None, 100, 2500.0), small)

    def test_weth_unwrap_is_an_outflow(self):
        # the real smoke-test fill: swapper USDC -> filler, filler USDC -> pool, pool WETH -> filler, filler unwraps
        # the WETH (Withdrawal, no Transfer) and pays the swapper in ETH. Before the fix: +$13,270 "profit"
        WETH, SW = "0x" + "77" * 20, "0x" + "5a" * 20
        logs = [transfer(USDC, SW, BOT, 13265 * 10 ** 6, 1), transfer(USDC, BOT, POOL, 13265 * 10 ** 6, 2),
                transfer(WETH, POOL, BOT, 5 * E18, 3),
                dict(address=WETH, topic0=r.T_WETH_WITHDRAWAL, topic1=t(BOT), data=hex(5 * E18), log_index=hex(4))]
        sent = {}
        net = r.flows(logs, {BOT, EOA}, sent, WETH)
        self.assertEqual(net, {})   # USDC in = out, WETH in = unwrapped out
        self.assertEqual(sent[WETH], 5 * E18)
        self.assertNotEqual(r.flows(logs, {BOT, EOA}), {})             # without weth: the bug (WETH +5 kept)
        try:
            from Crypto.Hash import keccak
        except ImportError:
            return
        k = lambda s: "0x" + keccak.new(digest_bits=256, data=s.encode()).hexdigest()
        self.assertEqual((r.T_WETH_DEPOSIT, r.T_WETH_WITHDRAWAL), (k("Deposit(address,uint256)"), k("Withdrawal(address,uint256)")))

    def test_summarize(self):
        day = 1_780_000_000
        arbs = [dict(venues=["sDAI"], profit_usd=p, bot=b, ts=day + i * 86400) for i, (p, b) in
                enumerate([(10.0, "A"), (30.0, "A"), (60.0, "B")])]
        s = r.summarize(arbs, 30)[0]
        self.assertEqual((s["arbs"], s["profit_30d"], s["bots"], s["leader"], s["median"], s["best_day"]),
                         (3, 100, 2, 0.6, 30.0, 0.6))

    def test_receipt_logs_shape(self):
        rc = {"logs": [{"address": DAI, "topics": [r.T_TRANSFER, t(BOT), t(EOA)], "data": "0x5", "logIndex": "0x1",
                        "blockNumber": "0x9", "transactionHash": "0xab"}]}
        lg = r.receipt_logs(rc)[0]
        self.assertEqual((lg["topic0"], lg["topic2"], lg["topic3"]), (r.T_TRANSFER, t(EOA), None))
        self.assertEqual(r.flows([lg], {EOA}), {DAI: 5})


if __name__ == "__main__":
    unittest.main(verbosity=1)
