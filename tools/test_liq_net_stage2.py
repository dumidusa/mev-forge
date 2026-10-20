#!/usr/bin/env python3
"""Offline tests for liq_net_stage2.py (no network).  Run:  python3 tools/test_liq_net_stage2.py"""
import csv
import os
import sys
import tempfile
import unittest
from fractions import Fraction

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liq_net_stage2 as s  # noqa: E402

E6 = 10 ** 6
A = "0x" + "11" * 20   # collateral (6 decimals in these tests)
B = "0x" + "22" * 20   # middle token
L = "0x" + "33" * 20   # loan token (USDC-like, 6 decimals)


def words(hexdata):
    body = hexdata[10:]   # drop 0x + 4-byte selector
    return [int(body[i:i + 64], 16) for i in range(0, len(body), 64)]


class TestSelectors(unittest.TestCase):
    def test_selectors_match_keccak(self):
        try:
            from Crypto.Hash import keccak
        except ImportError:
            self.skipTest("pycryptodome not installed (pip install pycryptodome)")

        def sel(sig):
            k = keccak.new(digest_bits=256)
            k.update(sig.encode())
            return "0x" + k.hexdigest()[:8]
        self.assertEqual(s.SEL_V3_SINGLE, sel("quoteExactInputSingle((address,address,uint256,uint24,uint160))"))
        self.assertEqual(s.SEL_CL_SINGLE, sel("quoteExactInputSingle((address,address,uint256,int24,uint160))"))
        self.assertEqual(s.SEL_PATH, sel("quoteExactInput(bytes,uint256)"))
        self.assertEqual(s.SEL_SOLIDLY, sel("getAmountsOut(uint256,(address,address,bool,address)[])"))

    def test_venue_addresses_are_lowercase_40_hex(self):
        for v in s.VENUES:
            self.assertRegex(v["quoter"], r"^0x[0-9a-f]{40}$")


class TestEncoding(unittest.TestCase):
    def test_path_one_hop_by_hand(self):
        # tokenA(20) | 500 = 0x0001f4 (3 bytes) | tokenB(20)
        self.assertEqual(s.enc_path([(A, B, 500)]), "11" * 20 + "0001f4" + "22" * 20)

    def test_path_two_hops_tick_spacing(self):
        # Slipstream: tick spacing 200 = 0x0000c8, then 1 = 0x000001
        p = s.enc_path([(A, B, 200), (B, L, 1)])
        self.assertEqual(p, "11" * 20 + "0000c8" + "22" * 20 + "000001" + "33" * 20)
        self.assertEqual(len(p) // 2, 20 + 23 * 2)

    def test_v3_single(self):
        data = s.encode(dict(venue="univ3", hops=[(A, L, 3000)]), 123)
        self.assertTrue(data.startswith(s.SEL_V3_SINGLE))
        self.assertEqual(words(data), [int(A, 16), int(L, 16), 123, 3000, 0])

    def test_cl_single_uses_int24_selector(self):
        data = s.encode(dict(venue="slip", hops=[(A, L, 100)]), 7)
        self.assertTrue(data.startswith(s.SEL_CL_SINGLE))
        self.assertEqual(words(data), [int(A, 16), int(L, 16), 7, 100, 0])

    def test_two_hop_path_call(self):
        data = s.encode(dict(venue="univ3", hops=[(A, B, 3000), (B, L, 500)]), 10 ** 6)
        w = words(data)
        self.assertTrue(data.startswith(s.SEL_PATH))
        self.assertEqual(w[0], 0x40)          # offset of bytes
        self.assertEqual(w[1], 10 ** 6)       # amountIn
        self.assertEqual(w[2], 20 + 23 * 2)   # 66 bytes: token + 2 x (param + token)
        self.assertEqual(len(data[10:]) % 64, 0)   # padded to whole words
        path_hex = data[10 + 3 * 64:10 + 3 * 64 + 66 * 2]
        self.assertEqual(path_hex, s.enc_path([(A, B, 3000), (B, L, 500)]))

    def test_solidly_two_hops(self):
        data = s.encode(dict(venue="aero-v2", hops=[(A, B, False), (B, L, True)]), 5)
        w = words(data)
        f = int(s.VENUE["aero-v2"]["factory"], 16)
        self.assertTrue(data.startswith(s.SEL_SOLIDLY))
        self.assertEqual(w, [5, 0x40, 2,
                             int(A, 16), int(B, 16), 0, f,
                             int(B, 16), int(L, 16), 1, f])

    def test_decode(self):
        v3 = dict(venue="univ3", hops=[(A, L, 500)])
        sol = dict(venue="aero-v2", hops=[(A, B, False), (B, L, False)])
        word = lambda v: f"{v:064x}"   # noqa: E731
        self.assertEqual(s.decode_out(v3, "0x" + word(999) + word(1) + word(2) + word(3)), 999)
        # dynamic uint256[]: offset 0x20, length 3, amounts [100, 50, 25] -> last = 25
        self.assertEqual(s.decode_out(sol, "0x" + word(0x20) + word(3) + word(100) + word(50) + word(25)), 25)
        self.assertIsNone(s.decode_out(v3, "0x"))
        self.assertIsNone(s.decode_out(sol, "0x" + word(0x20) + word(3) + word(100)))   # truncated

    def test_route_id_unique_for_different_tokens_same_suffix(self):
        x = "0x" + "aa" * 18 + "1234"
        y = "0x" + "bb" * 18 + "1234"
        self.assertNotEqual(s.route_id(dict(venue="univ3", hops=[(x, L, 500)])),
                            s.route_id(dict(venue="univ3", hops=[(y, L, 500)])))


class TestProfit(unittest.TestCase):
    # liquidation: repay $1,000 USDC, collateral worth $1,127 at oracle (12.7% bonus), gas $0.50
    def test_net_usd(self):
        self.assertAlmostEqual(s.net_usd(1037 * E6, 6, 1.0, 1000, 1, 0.5), 36.5)
        self.assertAlmostEqual(s.net_usd(530 * E6, 6, 1.0, 1000, Fraction(1, 2), 0.5), 29.5)

    def test_best_size_full_wins(self):
        q = {Fraction(1): 1037 * E6, Fraction(1, 2): 530 * E6, Fraction(1, 4): 270 * E6}
        f, n = s.best_size(q, 6, 1.0, 1000, 0.5)
        self.assertEqual(f, 1)
        self.assertAlmostEqual(n, 36.5)

    def test_best_size_partial_wins_when_full_loses(self):
        # selling everything at once crashes the pool: 990 < 1000 repaid -> -10.5
        # half: 520 - 500 - 0.5 = 19.5   quarter: 265 - 250 - 0.5 = 14.5
        q = {Fraction(1): 990 * E6, Fraction(1, 2): 520 * E6, Fraction(1, 4): 265 * E6, Fraction(1, 10): None}
        f, n = s.best_size(q, 6, 1.0, 1000, 0.5)
        self.assertEqual(f, Fraction(1, 2))
        self.assertAlmostEqual(n, 19.5)

    def test_best_size_nothing_quoted(self):
        self.assertEqual(s.best_size({Fraction(1): None}, 6, 1.0, 1000, 0.5), (None, None))

    def test_loan_token_price_applied(self):
        # WETH loan (18 dec) at $2,500: 1.01 WETH out for 1 WETH repaid ($2,500) -> $25 - $1 gas
        self.assertAlmostEqual(s.net_usd(101 * 10 ** 16, 18, 2500.0, 2500.0, 1, 1.0), 24.0)


class FakeQuoter:
    """Constant-product pools (hand math): out = R_loan * a / (R_coll + a), no fee.
    route 'good' has 10x the depth of route 'thin'."""
    DEPTH = {"good": (100_000 * E6, 110_000 * E6), "thin": (10_000 * E6, 11_000 * E6)}

    def __init__(self):
        self.calls = []

    def quote(self, route, amount, block):
        self.calls.append((route["name"], amount, block))
        rc, rl = self.DEPTH[route["name"]]
        return rl * amount // (rc + amount)


class TestEvaluate(unittest.TestCase):
    def row(self):
        # seized 1,000 coll at oracle $1.127 -> seized_usd 1,127; repaid $1,000; gas $0.50
        return dict(block=100, seized=1000 * E6, seized_usd=1127.0, repaid_usd=1000.0, gas_usd=0.5,
                    dec_d=6, px_d=1.0)

    def test_picks_best_route_and_size(self):
        q = FakeQuoter()
        s_route_id = s.route_id
        s.route_id = lambda r: r["name"]   # fake routes have no hops
        try:
            r = s.evaluate(q, self.row(), [dict(name="thin"), dict(name="good")],
                           [Fraction(1, 2), Fraction(1, 4)], [1800], latest=10 ** 9)
        finally:
            s.route_id = s_route_id
        # good, full: 110,000e6 * 1,000e6 / 101,000e6 = 1,089.108910 USDC (integer math)
        out_full = 110_000 * E6 * 1000 * E6 // (101_000 * E6)
        self.assertEqual(r["route"], "good")
        self.assertAlmostEqual(r["sell_usd"], out_full / E6)
        self.assertAlmostEqual(r["net_full"], out_full / E6 - 1000 - 0.5)          # ~ +88.61
        self.assertAlmostEqual(r["discount"], 1 - (out_full / E6) / 1127)        # ~ 3.36%
        # half: 110,000 * 500 / 100,500 = 547.26 -> 547.26 - 500 - 0.5 = 46.76 < 88.61 -> full is best
        self.assertEqual(r["best_frac"], 1)
        self.assertAlmostEqual(r["net_best"], r["net_full"])
        self.assertIn(("good", 1000 * E6, 99), q.calls)    # quoted at block - 1
        self.assertIn(("good", 1000 * E6, 1900), q.calls)  # hold: block + 1800
        self.assertAlmostEqual(r["net_hold_1800"], r["net_full"])   # same fake pool later

    def test_thin_only_partial_beats_full(self):
        q = FakeQuoter()
        s_route_id = s.route_id
        s.route_id = lambda r: r["name"]
        try:
            r = s.evaluate(q, self.row(), [dict(name="thin")], [Fraction(1, 2), Fraction(1, 4)], [], latest=10 ** 9)
        finally:
            s.route_id = s_route_id
        # full:    11,000 * 1,000 / 11,000 = 1,000.00 -> -0.50 (loser)
        # half:    11,000 *   500 / 10,500 =   523.80952 -> 523.809523 - 500 - 0.5 = 23.309523
        # quarter: 11,000 *   250 / 10,250 =   268.29268 -> 268.292682 - 250 - 0.5 = 17.792682
        self.assertAlmostEqual(r["net_full"], -0.5, places=6)
        self.assertEqual(r["best_frac"], Fraction(1, 2))
        self.assertAlmostEqual(r["net_best"], 523.809523 - 500 - 0.5, places=5)

    def test_no_route(self):
        class Dead:
            def quote(self, *a):
                return None
        r = s.evaluate(Dead(), self.row(), [dict(venue="univ3", hops=[(A, L, 500)])], [], [], latest=0)
        self.assertIsNone(r["net_full"])
        self.assertEqual(r["route"], "")


class TestQuoterErrors(unittest.TestCase):
    class RPC:
        def __init__(self, exc):
            self.exc, self.n = exc, 0

        def call(self, method, params):
            self.n += 1
            raise self.exc

    def test_revert_is_no_route_and_cached(self):
        rpc = self.RPC(s.m.RPCError("execution reverted"))
        q = s.Quoter(rpc)
        r = dict(venue="univ3", hops=[(A, L, 500)])
        self.assertIsNone(q.quote(r, 10, 5))
        self.assertIsNone(q.quote(r, 10, 5))
        self.assertEqual((rpc.n, q.fail["univ3"], q.err["univ3"]), (1, 1, 0))   # second answer from cache

    def test_network_error_is_not_a_no_route(self):
        rpc = self.RPC(RuntimeError("HTTP 503"))
        q = s.Quoter(rpc)
        r = dict(venue="univ3", hops=[(A, L, 500)])
        self.assertIsNone(q.quote(r, 10, 5))
        self.assertIsNone(q.quote(r, 10, 5))
        self.assertEqual((rpc.n, q.fail["univ3"], q.err["univ3"]), (2, 0, 2))   # not cached, counted apart


    def test_non_revert_rpc_error_is_not_a_no_route(self):
        # no archive state: must NOT be cached as "no pool" (would silently turn liqs into 'no route')
        rpc = self.RPC(s.m.RPCError("missing trie node 0xabc (path )"))
        q = s.Quoter(rpc)
        r = dict(venue="univ3", hops=[(A, L, 500)])
        self.assertIsNone(q.quote(r, 10, 5))
        self.assertIsNone(q.quote(r, 10, 5))
        self.assertEqual((rpc.n, q.fail["univ3"], q.err["univ3"]), (2, 0, 2))

    def test_is_revert(self):
        self.assertTrue(s.is_revert(s.m.RPCError("{'code': 3, 'message': 'execution reverted'}")))
        self.assertFalse(s.is_revert(s.m.RPCError("header not found")))


class TestDiskCache(unittest.TestCase):
    class RPC:
        def __init__(self):
            self.n = 0

        def call(self, method, params):
            self.n += 1
            if params[0]["data"].endswith(f"{500:064x}" + f"{0:064x}"):   # fee 500 pool: answers 777
                return "0x" + f"{777:064x}" * 4
            raise s.m.RPCError("execution reverted")

    def test_resume_without_new_calls(self):
        with tempfile.TemporaryDirectory() as d:
            path = os.path.join(d, "quotes.tsv")
            r500 = dict(venue="univ3", hops=[(A, L, 500)])
            r3000 = dict(venue="univ3", hops=[(A, L, 3000)])
            rpc1 = self.RPC()
            q1 = s.Quoter(rpc1, path)
            self.assertEqual(q1.quote(r500, 10, 5), 777)
            self.assertIsNone(q1.quote(r3000, 10, 5))     # revert: cached as no answer
            self.assertEqual(rpc1.n, 2)
            rpc2 = self.RPC()
            q2 = s.Quoter(rpc2, path)                     # second run: both answers from the file
            self.assertEqual(q2.loaded, 2)
            self.assertEqual(q2.quote(r500, 10, 5), 777)
            self.assertIsNone(q2.quote(r3000, 10, 5))
            self.assertEqual(rpc2.n, 0)


class TestSummarize(unittest.TestCase):
    def test_totals_by_hand(self):
        base = dict(protocol="morpho", pair="cbXRP/USDC", month="2026-09")
        rows = [
            dict(base, bonus_usd=127.0, net_full=36.5, net_best=36.5, best_frac=1, discount=0.08,
                 net_hold_1800=40.5),
            dict(base, bonus_usd=127.0, net_full=-10.5, net_best=19.5, best_frac=Fraction(1, 2), discount=0.12,
                 net_hold_1800=None),
            dict(base, bonus_usd=50.0, net_full=None, net_best=None, best_frac=None, discount=None, month="2026-10"),
        ]
        out = s.summarize(rows, days=30, holds=[1800])
        self.assertEqual(len(out), 1)
        x = out[0]
        self.assertEqual((x["liqs"], x["priced"], x["no_route"], x["losers"], x["partial"]), (3, 2, 1, 1, 1))
        self.assertAlmostEqual(x["gross"], 254.0)            # only priced rows
        self.assertAlmostEqual(x["net_full"], 26.0)          # 36.5 - 10.5
        self.assertAlmostEqual(x["net_skip"], 36.5)          # loser skipped
        self.assertAlmostEqual(x["net_best"], 56.0)          # 36.5 + 19.5
        self.assertAlmostEqual(x["net_ratio"], 56.0 / 254.0)
        self.assertAlmostEqual(x["priced_bonus_share"], 254.0 / 304.0)
        self.assertAlmostEqual(x["hold_1800"], 4.0)          # 40.5 - 36.5, same liq only
        self.assertEqual(x["hold_1800_n"], 1)
        self.assertEqual(x["months"]["2026-09"], [254.0, 56.0])

    def test_spread_and_concentration_by_hand(self):
        base = dict(protocol="morpho", pair="X/USDC", discount=0.05, best_frac=1)
        rows = [dict(base, month="2026-08", bonus_usd=10.0, net_full=1.0, net_best=1.0),
                dict(base, month="2026-08", bonus_usd=10.0, net_full=-2.0, net_best=-1.0),   # all sizes lose -> 0
                dict(base, month="2026-09", bonus_usd=100.0, net_full=60.0, net_best=60.0),
                dict(base, month="2026-09", bonus_usd=20.0, net_full=None, net_best=None, best_frac=None,
                     discount=None)]
        x = s.summarize(rows, days=30, holds=[])[0]
        # kept per liq (priced) = [1, 0, 60] -> p10 0, median 1, p90 60
        self.assertEqual((x["net_p10"], x["net_med"], x["net_p90"]), (0.0, 1.0, 60.0))
        self.assertAlmostEqual(x["net_best"], 61.0)
        self.assertAlmostEqual(x["top_month_share"], 60.0 / 61.0)   # 2026-09 net
        self.assertAlmostEqual(x["top_liq_share"], 60.0 / 61.0)
        self.assertAlmostEqual(x["no_route_bonus_share"], 20.0 / 140.0)

    def test_per_30_days_scaling(self):
        rows = [dict(protocol="aave", pair="WETH/USDC", month="m", bonus_usd=90.0, net_full=30.0, net_best=30.0,
                     best_frac=1, discount=0.01)]
        x = s.summarize(rows, days=90, holds=[])[0]
        self.assertAlmostEqual(x["gross"], 30.0)
        self.assertAlmostEqual(x["net_best"], 10.0)


class TestLoad(unittest.TestCase):
    def test_filters(self):
        cols = ["chain", "protocol", "pair", "block", "ts", "tx", "bot", "seized", "seized_usd", "repaid_usd",
                "bonus_usd", "gas_usd", "tok_c", "tok_d", "px_d", "verified"]
        ok = dict(chain="base", protocol="morpho", pair="cbXRP/USDC", block=10, ts=1759276800, tx="0xa", bot="0xb",
                  seized=1000, seized_usd=1127, repaid_usd=1000, bonus_usd=127, gas_usd=0.1, tok_c=A.upper()[0:2] + A[2:],
                  tok_d=L, px_d=1.0, verified=True)
        rows = [ok,
                dict(ok, chain="arbitrum"),                 # other chain: silently ignored
                dict(ok, protocol="compv2"),                # seized = cToken -> not supported
                dict(ok, verified=False),                   # mock token / broken oracle
                dict(ok, bonus_usd=3)]                      # below --min-bonus-usd: kept but flagged small
        with tempfile.NamedTemporaryFile("w", suffix=".csv", delete=False, newline="") as fh:
            w = csv.DictWriter(fh, fieldnames=cols)
            w.writeheader()
            w.writerows(rows)
            path = fh.name
        try:
            got, skipped = s.load_rows(path, {"morpho", "aave"}, 25)
        finally:
            os.unlink(path)
        self.assertEqual(len(got), 2)
        self.assertEqual(got[0]["coll"], A)                 # lower-cased
        self.assertEqual(got[0]["month"], "2025-10")
        self.assertFalse(got[0].get("small", False))
        self.assertTrue(got[1]["small"])
        self.assertEqual(skipped["protocol not supported (seized is a share/cToken)"], 1)
        self.assertEqual(skipped["price not verified in Stage 1"], 1)


class TestMainOffline(unittest.TestCase):
    """Whole run with a fake RPC: catches crashes in input / report / CSV code before a long Mac run."""
    COLS = ["chain", "protocol", "venue", "pair", "block", "ts", "tx", "txi", "bot", "eoa", "to", "borrower",
            "repaid", "seized", "repaid_usd", "seized_usd", "bonus_usd", "gas_usd", "prio_gwei", "price_src",
            "tok_c", "px_c", "tok_d", "px_d", "verified", "check"]   # = liq_stage1.py liqs.csv header

    class FakeRPC:
        calls = 0

        def __init__(self, url, rps):
            pass

        def call(self, method, params):
            type(self).calls += 1
            if method == "eth_blockNumber":
                return hex(10 ** 6)
            data = params[0]["data"]
            if data == "0x313ce567":                 # decimals()
                return "0x" + f"{6:064x}"
            if data == "0x95d89b41":                 # symbol() -> reverts, shown as '?'
                raise s.m.RPCError("execution reverted")
            if data.startswith(s.SEL_V3_SINGLE) and data[10 + 3 * 64:10 + 4 * 64] == f"{500:064x}":
                amt = int(data[10 + 2 * 64:10 + 3 * 64], 16)
                return "0x" + f"{amt * 105 // 100:064x}" + f"{0:064x}" * 3   # 1 coll = 1.05 USDC
            raise s.m.RPCError("execution reverted")

    def run_main(self, d, argv):
        old = (sys.argv, s.m.RPC, list(s.OUT))
        sys.argv = ["liq_net_stage2.py"] + argv
        s.m.RPC = self.FakeRPC
        s.OUT.clear()
        try:
            s.main()
        except SystemExit as e:
            return e.code
        finally:
            sys.argv, s.m.RPC = old[0], old[1]
            s.OUT[:] = old[2]
        return 0

    def test_full_run_and_check(self):
        os.environ.setdefault("BASE_RPC", "http://fake")
        with tempfile.TemporaryDirectory() as d:
            inp = os.path.join(d, "liqs.csv")
            with open(inp, "w", newline="") as fh:
                w = csv.DictWriter(fh, fieldnames=self.COLS)
                w.writeheader()
                for i in range(5):
                    # seized 1,000 coll (6 dec) at oracle $1.10 = $1,100; repaid $1,000 -> bonus $100
                    w.writerow(dict(chain="base", protocol="morpho", pair="X/USDC", block=900_000 + i,
                                    ts=1759276800 + i * 86400 * 10, tx=f"0x{i}", bot="0xb", seized=1000 * E6,
                                    seized_usd=1100, repaid_usd=1000, bonus_usd=100, gas_usd=0.5,
                                    tok_c=A, tok_d=L, px_d=1.0, verified="True", check="ok"))
            out = os.path.join(d, "out")
            self.assertEqual(self.run_main(d, ["--input", inp, "--out-dir", out, "--hold-blocks", "50"]), 0)
            with open(os.path.join(out, "stage2_pairs.csv")) as fh:
                pair = list(csv.DictReader(fh))[0]
            # sell 1,000 -> 1,050 USDC: net = 1,050 - 1,000 - 0.5 = 49.5 per liq (hand math); 5 liqs over 40 days
            self.assertAlmostEqual(float(pair["net_best"]), 5 * 49.5 * 30 / 40)
            self.assertAlmostEqual(float(pair["net_ratio"]), 49.5 / 100)
            self.assertTrue(os.path.exists(os.path.join(out, "stage2_report.txt")))
            self.assertTrue(os.path.exists(os.path.join(out, "_cache", "quotes.tsv")))
            # --check with the same fake: univ3 answers, aero-v2 does not -> exit code 1, input PASS
            self.assertEqual(self.run_main(d, ["--input", inp, "--out-dir", out, "--check"]), 1)
            with open(os.path.join(out, "stage2_check.txt")) as fh:
                txt = fh.read()
            self.assertIn("PASS  5 Base rows", txt)


if __name__ == "__main__":
    unittest.main(verbosity=1)
