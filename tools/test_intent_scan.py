#!/usr/bin/env python3
"""Offline tests for intent_scan.py (no network).  Run:  python3 tools/test_intent_scan.py"""
import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import intent_scan as it  # noqa: E402
import rate_arb_scan as ra  # noqa: E402

w = lambda v: f"{v:064x}"   # noqa: E731
REL = 0xAB << 152


class TestIntents(unittest.TestCase):
    def test_topics_match_keccak(self):
        try:
            from Crypto.Hash import keccak
        except ImportError:
            self.skipTest("pycryptodome not installed")
        k = lambda s: "0x" + keccak.new(digest_bits=256, data=s.encode()).hexdigest()
        self.assertEqual(it.T_FILLED_RELAY, k("FilledRelay(bytes32,bytes32,uint256,uint256,uint256,uint256,uint256,uint32,uint32,"
                                              "bytes32,bytes32,bytes32,bytes32,bytes32,(bytes32,bytes32,uint256,uint8))"))
        self.assertEqual(ra.T_UNIX_FILL, k("Fill(bytes32,address,address,uint256)"))

    def test_decode_fill(self):
        # 1000 USDC in (origin 42161), 999.4 out, exclusive relayer = the filler, updatedOutputAmount 999.5
        data = "0x" + "".join(w(v) for v in (0xA1, 0xB1, 1000 * 10 ** 6, 9994 * 10 ** 5, 8453, 0, 0, REL, 0, 0, 0, 0, 0,
                                             9995 * 10 ** 5, 0))
        lg = dict(data=data, topic1="0x" + w(42161), topic2="0x" + w(7), topic3="0x" + w(REL))
        f = it.decode_fill(lg)
        self.assertEqual((f["origin"], f["in_amt"], f["out_amt"], f["exclusive"]), (42161, 1000 * 10 ** 6, 9995 * 10 ** 5, True))
        self.assertEqual(f["relayer"], "0x" + w(REL)[-40:])
        self.assertIsNone(it.decode_fill(dict(lg, data="0x" + w(1))))
        lg2 = dict(lg, data=data[:2 + 7 * 64] + w(0) + data[2 + 8 * 64:])     # no exclusive relayer
        self.assertFalse(it.decode_fill(lg2)["exclusive"])

    def test_summarize(self):
        rows = [dict(actor="A", usd=1.0, vol=1000), dict(actor="A", usd=3.0, vol=1000), dict(actor="B", usd=4.0, vol=2000)]
        s = it.summarize(rows, "actor", 30)
        self.assertEqual((s["n"], s["usd_30d"], s["vol_30d"], s["actors"], s["leader"], s["median"]), (3, 8, 4000, 2, 0.5, 3.0))

    def test_config(self):
        for c, a in it.SPOKE.items():
            self.assertEqual((a, len(a)), (a.lower(), 42), c)
        for c, vs in it.REACTORS.items():
            for name, addr, kind in vs:
                self.assertEqual((addr, len(addr), kind), (addr.lower(), 42, "uniswapx"), name)


if __name__ == "__main__":
    unittest.main(verbosity=1)
