#!/usr/bin/env python3
"""Offline tests for market_oracle_check.py (no network).  Run:  python3 tools/test_market_oracle_check.py"""
import os
import sys
import unittest
from collections import Counter

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import market_oracle_check as o  # noqa: E402


class TestSelectors(unittest.TestCase):
    def test_keccak(self):
        try:
            from Crypto.Hash import keccak
        except ImportError:
            self.skipTest("pycryptodome not installed (pip install pycryptodome)")

        def sel(sig):
            k = keccak.new(digest_bits=256)
            k.update(sig.encode())
            return "0x" + k.hexdigest()[:8]
        self.assertEqual(o.SEL_TRANSMIT, sel("transmit(bytes32[3],bytes,bytes32[],bytes32[],bytes32)"))
        self.assertEqual(o.SEL_SECONDARY, sel("transmitSecondary(bytes32[3],bytes,bytes32[],bytes32[],bytes32)"))
        self.assertEqual(o.SEL_PYTH_ID, sel("priceId()"))
        self.assertEqual(o.SEL_REDSTONE_ID, sel("getDataFeedId()"))
        self.assertEqual(o.SEL_FORWARD, sel("forward(address,bytes)"))


class TestTxKind(unittest.TestCase):
    def test_kinds(self):
        self.assertEqual(o.tx_kind("0xb1dc65a4" + "00" * 100), "transmit")
        self.assertEqual(o.tx_kind("0xBA0CB29E" + "00" * 100), "transmitSecondary")   # case-insensitive
        self.assertEqual(o.tx_kind("0x12345678abcd"), "other:0x12345678")
        self.assertEqual(o.tx_kind(None), "other:none")

    def fwd(self, inner_hex):
        """forward(to, data) calldata built by hand: selector | to | 0x40 | len | data (padded)."""
        to = "00" * 12 + "ab" * 20
        n = len(inner_hex) // 2
        pad = inner_hex + "0" * ((-len(inner_hex)) % 64)
        return o.SEL_FORWARD + to + f"{0x40:064x}" + f"{n:064x}" + pad

    def test_unwraps_forwarder(self):
        self.assertEqual(o.tx_kind(self.fwd("b1dc65a4" + "11" * 40)), "transmit (via forwarder)")
        self.assertEqual(o.tx_kind(self.fwd("ba0cb29e" + "11" * 40)), "transmitSecondary (via forwarder)")
        self.assertEqual(o.tx_kind(self.fwd("deadbeef")), "other:0xdeadbeef (via forwarder)")
        self.assertEqual(o.tx_kind(o.SEL_FORWARD + "00" * 10), "forward:?")   # truncated

    def test_count_kind(self):
        from collections import Counter
        k = Counter({"transmit": 2, "transmit (via forwarder)": 3, "transmitSecondary (via forwarder)": 4})
        self.assertEqual(o.count_kind(k, "transmit"), 5)
        self.assertEqual(o.count_kind(k, "transmitSecondary"), 4)


class TestFeedStats(unittest.TestCase):
    def test_by_hand(self):
        # heartbeat 3600 s; price-triggered updates after 60 s and 120 s with +0.5% and -1% moves
        ups = [(0, 100_000, "transmit"),
               (60, 100_500, "transmit"),        # +0.5%, fast  -> deviation update
               (180, 99_495, "transmit"),        # -1.0%, fast  -> deviation update
               (3780, 99_495, "transmit"),       # heartbeat (no move)
               (7380, 99_500, "transmit")]       # heartbeat
        st = o.feed_stats(ups)
        self.assertEqual(st["n"], 5)
        self.assertEqual(st["gap_med"], (120 + 3600) / 2)   # gaps 60,120,3600,3600 -> median 1860
        self.assertEqual(st["heartbeat"], 3600)
        self.assertAlmostEqual(st["dev_step"], 0.005)        # smallest of the fast moves (p10 of [0.5%, 1%])
        self.assertEqual(st["kinds"], Counter(transmit=5))

    def test_too_few(self):
        st = o.feed_stats([(0, 1, "transmit")])
        self.assertIsNone(st["heartbeat"])


class TestVerdict(unittest.TestCase):
    push = [dict(kind="push")]

    def test_custom(self):
        self.assertTrue(o.verdict([], Counter(), None).startswith("CUSTOM"))

    def test_svr(self):
        self.assertTrue(o.verdict(self.push, Counter(transmit=9, transmitSecondary=1), 0.0).startswith("AUCTION:"))
        self.assertTrue(o.verdict(self.push, Counter({"transmitSecondary (via forwarder)": 1}), 0.0)
                        .startswith("AUCTION:"))

    def test_pull(self):
        self.assertTrue(o.verdict([dict(kind="pull-pyth")], Counter(), 0.9).startswith("PULL"))

    def test_bundled(self):
        self.assertTrue(o.verdict(self.push, Counter(transmit=5), 0.25).startswith("AUCTION signs"))

    def test_push(self):
        self.assertTrue(o.verdict(self.push, Counter(transmit=5), 0.05).startswith("PUSH"))


class TestSameTx(unittest.TestCase):
    def test_share(self):
        self.assertEqual(o.same_tx_share({"a", "b", "c", "d"}, {"b", "x"}), 0.25)
        self.assertIsNone(o.same_tx_share(set(), {"x"}))


if __name__ == "__main__":
    unittest.main(verbosity=1)
