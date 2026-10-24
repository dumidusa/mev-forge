#!/usr/bin/env python3
"""Offline tests for svr_check.py (no network).  Run:  python3 tools/test_svr_check.py"""
import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import svr_check as s  # noqa: E402

AGG = "0x" + "fa" * 20


def lg(i, addr, topic):
    return dict(logIndex=hex(i), address=addr, topics=[topic])


class TestSVR(unittest.TestCase):
    def test_topics_match_keccak(self):
        try:
            from Crypto.Hash import keccak
        except ImportError:
            self.skipTest("pycryptodome not installed (pip install pycryptodome)")
        for sig, want in [("SecondaryRoundIdUpdated(uint32)", s.TOPIC_SECONDARY),
                          ("Liquidate(bytes32,address,address,uint256,uint256,uint256,uint256,uint256)", s.TOPIC_LIQUIDATE)]:
            h = keccak.new(digest_bits=256)
            h.update(sig.encode())
            self.assertEqual("0x" + h.hexdigest(), want, sig)

    def test_svr_before_liquidate(self):   # the real cbXRP winner (2026-10-21): SVR update, IRM, accrue, Liquidate
        rc = dict(logs=[lg(580, s.MORPHO, s.TOPIC_LIQUIDATE), lg(577, AGG, s.TOPIC_SECONDARY), lg(578, "0x" + "46" * 20, "0x7120")])
        self.assertEqual(s.classify(rc), ("SVR", [AGG]))

    def test_public_and_svr_after_liquidate(self):
        rc = dict(logs=[lg(1, s.MORPHO, s.TOPIC_LIQUIDATE), lg(2, AGG, s.TOPIC_SECONDARY)])   # update AFTER: not the cause
        self.assertEqual(s.classify(rc), ("PUBLIC", []))
        self.assertEqual(s.classify(dict(logs=[lg(1, s.MORPHO, s.TOPIC_LIQUIDATE)])), ("PUBLIC", []))


if __name__ == "__main__":
    unittest.main()
