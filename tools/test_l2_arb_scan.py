#!/usr/bin/env python3
"""Offline tests for l2_arb_scan.py (no network).  Run:  python3 tools/test_l2_arb_scan.py"""
import io
import os
import sys
import tempfile
import types
import unittest
from collections import Counter
from contextlib import redirect_stdout

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import l2_arb_scan as s  # noqa: E402

E18 = 10 ** 18
A = lambda n: "0x" + f"{n:040x}"  # noqa: E731
WETH, X, Y, USDC = s.WRAPPED_NATIVE["base"], A(0xA1), A(0xA2), A(0xA3)


def word(v):
    return f"{v % (1 << 256):064x}"


def data(*vals):
    return "0x" + "".join(word(v) for v in vals)


def topic(addr):
    return "0x" + addr[2:].rjust(64, "0")


def L(d0, d1):
    """legs of a 2-token pool: pool received d0 of token0, d1 of token1"""
    return ((0, d0), (1, d1))


def sw(li, key, kind, d0, d1):
    return (li, key, kind, L(d0, d1))


class TestDecode(unittest.TestCase):
    def test_swap_amounts_all_kinds(self):
        self.assertEqual(s.swap_amounts({"topic0": s.T_V2_SWAP, "data": data(5, 0, 0, 7)}), ("v2", L(5, -7)))
        self.assertEqual(s.swap_amounts({"topic0": s.T_AERO_SWAP, "data": data(0, 3, 9, 0)}), ("aero", L(-9, 3)))
        self.assertEqual(s.swap_amounts({"topic0": s.T_V3_SWAP, "data": data(10, -4, 1, 1, 0)}), ("v3", L(10, -4)))
        self.assertEqual(s.swap_amounts({"topic0": s.T_PCS_SWAP, "data": data(-2, 6, 1, 1, 0, 0, 0)}), ("pcs", L(-2, 6)))
        # V4: the trader paid 100 token0 (-100) and got 95 token1 (+95) -> the POOL received +100 / -95
        self.assertEqual(s.swap_amounts({"topic0": s.T_V4_SWAP, "data": data(-100, 95, 1, 1, 0, 3000)}), ("v4", L(100, -95)))
        self.assertIsNone(s.swap_amounts({"topic0": s.T_V2_SWAP, "data": "0x"}))

    def test_swap_amounts_new_dexes(self):
        # Balancer V2: Swap(poolId, tokenIn, tokenOut | amountIn, amountOut)
        lg = {"topic0": s.T_BAL2_SWAP, "topic1": "0xPID", "topic2": topic(X), "topic3": topic(Y), "data": data(50, 40)}
        self.assertEqual(s.swap_amounts(lg), ("bal2", ((X, 50), (Y, -40))))
        # Balancer V3: Swap(pool, tokenIn, tokenOut | amountIn, amountOut, feePct, feeAmt)
        lg = {"topic0": s.T_BAL3_SWAP, "topic1": topic(A(0xB3)), "topic2": topic(Y), "topic3": topic(X),
              "data": data(7, 6, 10 ** 15, 1)}
        self.assertEqual(s.swap_amounts(lg), ("bal3", ((Y, 7), (X, -6))))
        self.assertIsNone(s.swap_amounts(dict(lg, topic3=None)))
        # DODO V2: DODOSwap(fromToken, toToken, fromAmount, toAmount, trader, receiver) - nothing indexed
        lg = {"topic0": s.T_DODO_SWAP, "data": data(int(USDC, 16), int(WETH, 16), 3000, 1, 0xE, 0xE)}
        self.assertEqual(s.swap_amounts(lg), ("dodo", ((USDC, 3000), (WETH, -1))))
        # Curve: TokenExchange(buyer | sold_id, tokens_sold, bought_id, tokens_bought [, fee, packed_price_scale])
        for t, d in ((s.T_CRV_SWAP, data(2, 100, 0, 99)), (s.T_CRV2_SWAP, data(2, 100, 0, 99)),
                     (s.T_CRVNG_SWAP, data(2, 100, 0, 99, 1, 123))):
            self.assertEqual(s.swap_amounts({"topic0": t, "topic1": topic(X), "data": d}), ("curve", ((2, 100), (0, -99))))
        self.assertIsNone(s.swap_amounts({"topic0": s.T_CRV_SWAP, "data": data(-1, 100, 0, 99)}))
        self.assertIsNone(s.swap_amounts({"topic0": s.T_CRV_SWAP, "data": data(99, 100, 0, 99)}))
        # Maverick V2: PoolSwap(sender, recipient, (amount, tokenAIn, exactOutput, tickLimit), amountIn, amountOut)
        self.assertEqual(s.swap_amounts({"topic0": s.T_MAV2_SWAP, "data": data(1, 2, 500, 1, 0, -5, 500, 480)}),
                         ("mav", ((0, 500), (1, -480))))
        self.assertEqual(s.swap_amounts({"topic0": s.T_MAV2_SWAP, "data": data(1, 2, 480, 0, 1, 7, 501, 480)}),
                         ("mav", ((1, 501), (0, -480))))
        self.assertTrue(s.needs_lookup(((0, 1), (1, -1))))
        self.assertFalse(s.needs_lookup(((X, 1), (Y, -1))))

    def test_pool_key(self):
        self.assertEqual(s.pool_key({"topic0": s.T_V3_SWAP, "address": "0xABC"}), "0xabc")
        self.assertEqual(s.pool_key({"topic0": s.T_V4_SWAP, "address": "0xPM", "topic1": "0xID"}), "v4:0xid")
        self.assertEqual(s.pool_key({"topic0": s.T_BAL2_SWAP, "address": "0xVAULT", "topic1": "0xPID"}), "bal2:0xpid")
        self.assertEqual(s.pool_key({"topic0": s.T_BAL3_SWAP, "address": "0xVAULT", "topic1": topic(A(0xB3))}), A(0xB3))
        self.assertEqual(s.pool_key({"topic0": s.T_CRV_SWAP, "address": "0xCRV"}), "0xcrv")

    def test_creation_entries(self):
        P = A(0xF0)
        cases = [
            (s.T_PAIR_V2, data(int(P, 16), 7), None),
            (s.T_PAIR_SOLIDLY, data(1, int(P, 16), 7), None),
            (s.T_POOL_V3, data(60, int(P, 16)), "0x" + word(3000)),
            (s.T_POOL_AERO, data(int(P, 16), 7), "0x" + word(1)),
            (s.T_POOL_CL, data(int(P, 16)), "0x" + word(100)),
            (s.T_POOL_ALGEBRA, data(int(P, 16)), None),
        ]
        for t0, d, t3 in cases:
            lg = {"topic0": t0, "topic1": topic(X), "topic2": topic(Y), "topic3": t3, "data": d}
            self.assertEqual(s.creation_entry(lg), (P, X, Y), t0)
        v4 = {"topic0": s.T_V4_INIT, "topic1": "0xPOOLID", "topic2": topic(s.ZERO), "topic3": topic(X), "data": "0x"}
        self.assertEqual(s.creation_entry(v4), ("v4:0xpoolid", s.ZERO, X))
        self.assertIsNone(s.creation_entry({"topic0": "0xdead", "data": "0x"}))


class TestDetect(unittest.TestCase):
    pools = {"p1": (WETH, X, 100), "p2": (X, WETH, 200), "p3": (X, Y, 300), "p4": (Y, USDC, 400),
             "v4:1": (s.ZERO, X, 500), "crv": (USDC, WETH, Y, None)}

    def det(self, swaps):
        return s.detect_arb(swaps, self.pools, s.ZERO, WETH)

    def test_two_pool_cycle(self):
        # p1 (WETH,X): trader pays 1 WETH, gets 100 X -> pool +1 WETH, -100 X
        # p2 (X,WETH): trader pays 100 X, gets 1.01 WETH -> pool +100 X, -1.01 WETH
        r = self.det([sw(1, "p1", "v2", E18, -100 * E18), sw(2, "p2", "v3", 100 * E18, -101 * E18 // 100)])
        self.assertEqual(r["profit"], {WETH: E18 // 100})
        self.assertEqual(r["tokens"], {WETH, X})
        self.assertEqual(r["kinds"], ["v2", "v3"])
        self.assertEqual(r["leak"], {})

    def test_normal_trade_is_not_arb(self):
        # WETH -> X -> Y -> USDC: trader ends with -WETH, +USDC
        self.assertIsNone(self.det([sw(1, "p1", "v2", E18, -100), sw(2, "p3", "v3", 100, -50), sw(3, "p4", "v3", 50, -3000)]))

    def test_fee_on_transfer_leak_ignored(self):
        # pool p1 sends 100 X, pool p2 only receives 90 X (10% tax): X "+10" is a leak, not profit
        r = self.det([sw(1, "p1", "v2", E18, -100), sw(2, "p2", "v2", 90, -101 * E18 // 100)])
        self.assertEqual(r["profit"], {WETH: E18 // 100})
        self.assertEqual(r["leak"], {X: 10})
        # same, but no WETH profit: only the leak is positive -> not an arbitrage
        self.assertIsNone(self.det([sw(1, "p1", "v2", E18, -100), sw(2, "p2", "v2", 90, -E18)]))

    def test_v4_native_eth_counts_as_weth(self):
        # v4 pool (ETH, X): trader pays 1 ETH gets 100 X; p2 (X, WETH): pays 100 X gets 1.02 WETH
        r = self.det([sw(1, "v4:1", "v4", E18, -100), sw(2, "p2", "v2", 100, -102 * E18 // 100)])
        self.assertEqual(r["profit"], {WETH: 2 * E18 // 100})
        self.assertIn(WETH, r["tokens"])
        self.assertNotIn(s.ZERO, r["tokens"])

    def test_same_pool_twice_and_unknown_pool(self):
        self.assertIsNone(self.det([sw(1, "p1", "v2", E18, -100), sw(2, "p1", "v2", -E18 - 1, 100)]))
        with self.assertRaises(KeyError):
            self.det([sw(1, "p1", "v2", E18, -100), sw(2, "nope", "v2", 100, -E18)])


    def test_balancer_and_uni_cycle(self):
        # bal2 pool (no registry entry needed): trader pays 1 WETH, gets 100 X; then p2 (X,WETH) 100 X -> 1.03 WETH
        r = self.det([(1, "bal2:0x1", "bal2", ((WETH, E18), (X, -100))), sw(2, "p2", "v3", 100, -103 * E18 // 100)])
        self.assertEqual(r["profit"], {WETH: 3 * E18 // 100})
        self.assertEqual(r["kinds"], ["bal2", "v3"])

    def test_curve_three_coin_and_dodo(self):
        # crv coins (USDC, WETH, Y): trader sells 3000 USDC (coin 0), buys 1 WETH (coin 1);
        # dodo pool: trader sells 1 WETH, gets 3010 USDC -> +10 USDC, Y untouched
        r = self.det([(1, "crv", "curve", ((0, 3000), (1, -E18))),
                      (2, "0xdodo", "dodo", ((WETH, E18), (USDC, -3010)))])
        self.assertEqual(r["profit"], {USDC: 10})
        self.assertEqual(r["tokens"], {USDC, WETH})
        with self.assertRaises(KeyError):          # coin index 5 not known
            self.det([(1, "crv", "curve", ((5, 1), (1, -1))), (2, "p1", "v2", L(1, -1))])

    def test_maverick_token_b_in(self):
        pools = dict(self.pools, mav=(X, WETH, None))   # tokenA = X, tokenB = WETH
        # mav: trader pays 1 WETH (tokenB in) gets 100 X; p2 (X,WETH): 100 X -> 1.01 WETH
        r = s.detect_arb([(1, "mav", "mav", ((1, E18), (0, -100))), sw(2, "p2", "v2", 100, -101 * E18 // 100)],
                         pools, s.ZERO, WETH)
        self.assertEqual(r["profit"], {WETH: E18 // 100})


class TestAggregate(unittest.TestCase):
    def test_summarize(self):
        rows = [dict(bot=b, net_usd=v) for b, v in (("a", 600), ("a", 300), ("b", 60), ("c", 40), ("d", -5))]
        r = s.summarize(rows, 30)
        self.assertEqual((r["n"], r["bots"], r["net"]), (5, 4, 995))
        self.assertAlmostEqual(r["leader"], 900 / 1000)
        self.assertAlmostEqual(r["est_you_30d"], (60 + 40 - 5) / 3)
        self.assertIsNone(s.summarize([dict(bot="x", net_usd=-1)], 1)["leader"])

    def test_classify_and_age(self):
        self.assertEqual(s.classify({WETH, USDC}, {WETH, USDC}), "major")
        self.assertEqual(s.classify({WETH, X}, {WETH, USDC}), "long-tail")
        self.assertEqual([s.age_bucket(v) for v in (0.5, 3, 10, 90, None)],
                         ["< 1 day", "1-7 days", "7-30 days", "> 30 days", "unknown"])


def decode_agg3(hexdata):
    """test helper: aggregate3 calldata -> [(target, calldata_hex)] (written apart from the scanner's code)"""
    b = bytes.fromhex(hexdata[10:])
    u = lambda i: int.from_bytes(b[i:i + 32], "big")  # noqa: E731
    arr = u(0)
    out = []
    for j in range(u(arr)):
        t = arr + 32 + u(arr + 32 + 32 * j)
        off = u(t + 64)
        ln = u(t + off)
        out.append(("0x" + b[t + 12:t + 32].hex(), "0x" + b[t + off + 32:t + off + 32 + ln].hex()))
    return out


def encode_agg3_result(res):
    """test helper: [(success, bytes)] -> ABI (bool,bytes)[] hex"""
    heads, tails, pos = [], [], 32 * len(res)
    for ok, r in res:
        t = word(int(ok)) + word(64) + word(len(r)) + (r + b"\0" * (-len(r) % 32)).hex()
        heads.append(word(pos))
        tails.append(t)
        pos += len(t) // 2
    return word(32) + word(len(res)) + "".join(heads) + "".join(tails)


class FakeHS:
    def __init__(self, pages):
        self.pages, self.calls = pages, 0

    def all(self, q, start, end, label, min_span=200):
        for p in self.pages:
            self.calls += 1
            yield p


class RangeHS:
    """Fake HyperSync: one swap tx with 2 pools per block in [start, end]; can die on one range (a lost run)."""
    def __init__(self, die_at=None):
        self.ranges, self.die_at = [], die_at

    def all(self, q, start, end, label, min_span=200):
        self.ranges.append((start, end))
        if self.die_at is not None and start == self.die_at:
            raise ConnectionResetError("peer reset")
        for b in range(start, end + 1):
            h = f"0x{b:x}"
            yield {"blocks": [{"number": b, "timestamp": 1000 + b}], "transactions": [{"hash": h, "to": "0xbot"}],
                   "logs": [{"topic0": s.T_V2_SWAP, "address": "0xP1", "block_number": b, "log_index": 1,
                             "transaction_hash": h, "data": data(1, 0, 0, 2)},
                            {"topic0": s.T_V2_SWAP, "address": "0xP2", "block_number": b, "log_index": 2,
                             "transaction_hash": h, "data": data(0, 2, 1, 0)}]}


class TestResume(unittest.TestCase):
    def test_resume_after_a_dead_piece(self):
        with tempfile.TemporaryDirectory() as d, redirect_stdout(io.StringIO()):
            hs = RangeHS(die_at=20)                          # pieces 10..14, 15..19, 20..24 (dies), 25..27
            with self.assertRaises(ConnectionResetError):
                s.fetch_swaps_resumable(hs, 10, 27, lambda x: None, d, "base", piece=5)
            self.assertEqual(hs.ranges, [(10, 14), (15, 19), (20, 24)])
            hs2 = RangeHS()
            txs, counts, info = s.fetch_swaps_resumable(hs2, 10, 27, lambda x: None, d, "base", piece=5)
            self.assertEqual(hs2.ranges, [(20, 24), (25, 27)])          # the 2 saved pieces are not fetched again
            self.assertEqual(len(txs), 18)                               # blocks 10..27, one 2-pool tx each
            self.assertEqual(counts, {"0xp1": 18, "0xp2": 18})
            self.assertEqual(info["kind"], {"0xp1": "v2", "0xp2": "v2"})

    def test_merge_pass1(self):
        a = ({"0xa": 1}, Counter({"p": 2}), dict(kind={"p": "v2"}, maxidx={"p": 1}, tokens=Counter({"T": 1})))
        b = ({"0xb": 2}, Counter({"p": 1, "q": 4}), dict(kind={"q": "v3"}, maxidx={"p": 3}, tokens=Counter({"T": 2})))
        txs, counts, info = s.merge_pass1([a, b])
        self.assertEqual((txs, counts), ({"0xa": 1, "0xb": 2}, {"p": 3, "q": 4}))
        self.assertEqual((info["kind"], info["maxidx"], info["tokens"]), ({"p": "v2", "q": "v3"}, {"p": 3}, {"T": 3}))


class TestFetch(unittest.TestCase):
    def test_fetch_swaps_groups_by_tx(self):
        page = {"blocks": [{"number": 10, "timestamp": 1000}],
                "transactions": [{"hash": "0xT", "from": "0xE", "to": "0xBOT", "transaction_index": 3,
                                  "gas_used": 100, "effective_gas_price": 5, "l1_fee": 7},
                                 {"hash": "0xU", "from": "0xE", "to": "0xR"}],
                "logs": [{"topic0": s.T_V2_SWAP, "address": "0xP1", "block_number": 10, "log_index": 1,
                          "transaction_hash": "0xT", "data": data(1, 0, 0, 2)},
                         {"topic0": s.T_V3_SWAP, "address": "0xP2", "block_number": 10, "log_index": 2,
                          "transaction_hash": "0xT", "data": data(-1, 3, 1, 1, 0)},
                         {"topic0": s.T_V2_SWAP, "address": "0xP1", "block_number": 10, "log_index": 5,
                          "transaction_hash": "0xU", "data": data(1, 0, 0, 2)}]}
        with redirect_stdout(io.StringIO()):
            keep, counts, info = s.fetch_swaps(FakeHS([page]), 10, 10, lambda x: None)
        self.assertEqual(list(keep), ["0xt"])            # 0xU has 1 swap -> dropped
        t = keep["0xt"]
        self.assertEqual((t["bot"], t["eoa"], t["txi"], t["ts"], t["cost_wei"]), ("0xbot", "0xe", 3, 1000, 507))
        self.assertEqual(t["swaps"], [sw(1, "0xp1", "v2", 1, -2), sw(2, "0xp2", "v3", -1, 3)])
        self.assertEqual(counts, {"0xp1": 2, "0xp2": 1})
        self.assertEqual(info["kind"], {"0xp1": "v2", "0xp2": "v3"})

    def test_fetch_swaps_mixed_new_dexes(self):
        page = {"blocks": [{"number": 10, "timestamp": 1000}],
                "transactions": [{"hash": "0xT", "from": "0xE", "to": "0xBOT"}],
                "logs": [{"topic0": s.T_BAL2_SWAP, "address": "0xVAULT", "topic1": "0xPID", "topic2": topic(X),
                          "topic3": topic(Y), "block_number": 10, "log_index": 1, "transaction_hash": "0xT",
                          "data": data(5, 4)},
                         {"topic0": s.T_CRV_SWAP, "address": "0xCRV", "topic1": topic(X), "block_number": 10,
                          "log_index": 2, "transaction_hash": "0xT", "data": data(3, 4, 0, 6)}]}
        with redirect_stdout(io.StringIO()):
            keep, counts, info = s.fetch_swaps(FakeHS([page]), 10, 10, lambda x: None)
        self.assertEqual(keep["0xt"]["swaps"], [(1, "bal2:0xpid", "bal2", ((X, 5), (Y, -4))),
                                                (2, "0xcrv", "curve", ((3, 4), (0, -6)))])
        self.assertEqual(info["maxidx"], {"0xcrv": 3})
        self.assertEqual(info["tokens"], {X: 1, Y: 1})

    def test_resolve_by_call_multicall(self):
        class FakeRPC:
            """Plays Multicall3: decodes the batch, answers each sub-call, encodes the reply."""
            def __init__(self):
                self.n = 0

            def call(self, method, params):
                to, d = params[0]["to"], params[0]["data"]
                assert to == s.MULTICALL3 and d.startswith(s.SEL_AGGREGATE3)
                self.n += 1
                out = []
                for tgt, cd in decode_agg3(d):
                    sel, i = cd[:10], int(cd[10:] or "0", 16)
                    if tgt == CRVOLD and sel == s.SEL_COINS_U:
                        out.append((False, b""))
                        continue
                    if tgt == DEAD:                                # no code: success, empty data
                        out.append((True, b""))
                        continue
                    v = {s.SEL_TOKEN0: X, s.SEL_TOKEN1: Y, s.SEL_TOKEN_A: Y, s.SEL_TOKEN_B: X,
                         s.SEL_COINS_U: [USDC, WETH, X][i] if i < 3 else None,
                         s.SEL_COINS_I: [WETH, USDC][i] if i < 2 else None}[sel]
                    out.append((v is not None, bytes.fromhex(word(int(v, 16))) if v else b""))
                return "0x" + encode_agg3_result(out)

        UNI, MAV, CRV, CRVOLD, DEAD = A(0xC1), A(0xC2), A(0xC3), A(0xC4), A(0xDEAD)
        keys = ["known", "v4:0x1", "bal2:0x2", UNI, MAV, CRV, CRVOLD, DEAD]
        info = dict(kind={UNI: "v3", MAV: "mav", CRV: "curve", CRVOLD: "curve"}, maxidx={CRV: 2, CRVOLD: 1})
        rpc, pools = FakeRPC(), {"known": (X, Y, 1)}
        with redirect_stdout(io.StringIO()):
            s.resolve_by_call(rpc, keys, pools, 100, print, info, batch=4)
        self.assertEqual(pools[UNI], (X, Y, None))
        self.assertEqual(pools[MAV], (Y, X, None))
        self.assertEqual(pools[CRV], (USDC, WETH, X, None))
        self.assertEqual(pools[CRVOLD], (WETH, USDC, None))      # coins(int128) second round
        self.assertNotIn(DEAD, pools)
        self.assertNotIn("v4:0x1", pools)
        self.assertEqual(pools["known"], (X, Y, 1))
        # budget: 1 eth_call with batch=4 -> only the first group (uni + mav) is resolved
        pools2 = {}
        with redirect_stdout(io.StringIO()):
            s.resolve_by_call(FakeRPC(), [UNI, MAV, CRV], pools2, 1, print, info, batch=4)
        self.assertEqual(sorted(pools2), sorted([UNI, MAV]))

    def test_multicall_encoding_matches_abi(self):
        calls = [(X, s.SEL_TOKEN0), (Y, s.SEL_COINS_U + word(2)), (USDC, "0x")]
        self.assertEqual(decode_agg3(s.mc_encode(calls)), [(c[0], c[1]) for c in calls])
        res = [(True, bytes.fromhex(word(5))), (False, b"\x01\x02"), (True, b"")]
        self.assertEqual(s.mc_decode("0x" + encode_agg3_result(res)), res)
        try:
            from eth_abi import encode
        except ImportError:
            return            # optional extra check against the reference ABI library
        want = encode(["(address,bool,bytes)[]"], [[(c[0], True, bytes.fromhex(c[1][2:])) for c in calls]])
        self.assertEqual(s.mc_encode(calls), s.SEL_AGGREGATE3 + want.hex())
        self.assertEqual(s.mc_decode("0x" + encode(["(bool,bytes)[]"], [res]).hex()), res)

    def test_resolve_v4_by_call(self):
        PM = A(0x4444)
        ID1, ID2 = "v4:0x" + "ab" * 32, "v4:0x" + "cd" * 32

        class FakeRPC:
            def call(self, method, params):
                out = []
                for tgt, cd in decode_agg3(params[0]["data"]):
                    assert tgt == PM and cd.startswith(s.SEL_POOLKEYS) and len(cd) == 10 + 64
                    assert cd[10 + 50:] == "0" * 14                 # bytes25: id truncated, right-padded
                    if cd[10:60] == "ab" * 25:                      # stored: ETH / X, fee 3000, tickSpacing 60
                        out.append((True, bytes.fromhex(word(0) + word(int(X, 16)) + word(3000) + word(60) + word(0))))
                    else:                                           # never stored -> all zero
                        out.append((True, bytes(160)))
                return "0x" + encode_agg3_result(out)

        pools = {}
        with redirect_stdout(io.StringIO()):
            s.resolve_v4_by_call(FakeRPC(), {ID1, ID2}, pools, PM, 10, print)
        self.assertEqual(pools, {ID1: (s.ZERO, X, None)})

    def test_v4_pools_and_ages(self):
        v4 = {"topic0": s.T_V4_INIT, "topic1": "0xID1", "topic2": topic(s.ZERO), "topic3": topic(X), "data": "0x",
              "block_number": 7}
        pools = {}
        s.fetch_v4_pools(FakeHS([{"logs": [v4]}]), 100, {"v4:0xid1", "v4:0xid2"}, pools, lambda x: None)
        self.assertEqual(pools, {"v4:0xid1": (s.ZERO, X, 7)})
        P, Q = A(0xF0), A(0xF1)
        logs = [{"topic0": s.T_PAIR_V2, "topic1": topic(X), "topic2": topic(Y), "data": data(int(P, 16), 1),
                 "block_number": 5},
                {"topic0": s.T_PAIR_V2, "topic1": topic(X), "topic2": topic(Y), "data": data(int(Q, 16), 2),
                 "block_number": 6}]
        pools = {P: (X, Y, None), "0xcrv": (USDC, X, Y, None)}
        s.fetch_ages(FakeHS([{"logs": logs}]), 100, {X}, {P, Q, "0xcrv"}, pools, lambda x: None)
        self.assertEqual(pools, {P: (X, Y, 5), "0xcrv": (USDC, X, Y, None)})   # Q: not one of our pools

    def test_cache_roundtrip(self):
        import tempfile
        with tempfile.TemporaryDirectory() as d:
            path = os.path.join(d, "_cache", "base_pools.json")
            s.save_cache(path, {"0xp": (X, Y, None), "0xc": (X, Y, USDC, 9)})
            self.assertEqual(s.load_cache(path), {"0xp": (X, Y, None), "0xc": (X, Y, USDC, 9)})
            self.assertEqual(s.load_cache(os.path.join(d, "missing.json")), {})

    def test_bot_spend(self):
        page = {"transactions": [{"to": "0xb", "status": 1, "gas_used": 10, "effective_gas_price": 2, "l1_fee": 1},
                                 {"to": "0xb", "status": 0, "gas_used": 5, "effective_gas_price": 2, "l1_fee": 0},
                                 {"to": "0xother", "status": 0, "gas_used": 5, "effective_gas_price": 2}]}
        sp = s.bot_spend(FakeHS([page]), {"0xb"}, 1, 2, lambda x: None)
        self.assertEqual(dict(sp), {"0xb": [2, 1, 31]})


class TestReport(unittest.TestCase):
    def test_report_runs(self):
        def arb(bot, net, cls, age, tx):
            return dict(tx=tx, bot=bot, net_usd=net, profit_usd=net + 0.1, cost_usd=0.1, cls=cls, age=age,
                        dex="v2+v3", tokens={WETH, X} if cls == "long-tail" else {WETH})
        P = [arb("0xb1", 100.0, "long-tail", "< 1 day", "0x1"), arb("0xb2", 20.0, "major", "> 30 days", "0x2")]
        r = dict(chain="base", days=1.0, start=1, end=2, arbs=P, priced=P, huge=[], skipped=0, leaks=0, unpriced=0,
                 majors={WETH}, prices={X: (1.0, 18, "XTOK")}, nat_px=3000.0,
                 spend={"0xb1": [10, 9, int(0.01 * E18)]}, n_multi=5, n_pools=3, hs_calls=1, rpc_calls=1)
        out = []
        a = types.SimpleNamespace(max_usd=50_000, top_bots=10)
        bots = s.report(r, a, out.append)
        text = "\n".join(out)
        self.assertIn("MAJOR vs LONG-TAIL", text)
        self.assertIn("XTOK", text)
        b1 = [b for b in bots if b["bot"] == "0xb1"][0]
        self.assertEqual((b1["txs"], b1["failed"]), (10, 9))
        self.assertAlmostEqual(b1["spam_usd"], 0.01 * 3000 - 0.1, places=6)   # all tx cost - its arb tx cost
        self.assertAlmostEqual(b1["pnl_usd"], 100 - 29.9, places=6)


if __name__ == "__main__":
    unittest.main(verbosity=1)
