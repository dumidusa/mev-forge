#!/usr/bin/env python3
"""Offline tests for svr_bids.py (no network).  Run:  python3 tools/test_svr_bids.py"""
import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import svr_bids as b  # noqa: E402


def w(v):
    return f"{v:064x}"


class TestBids(unittest.TestCase):
    def test_topics_match_keccak(self):
        try:
            from Crypto.Hash import keccak
        except ImportError:
            self.skipTest("pycryptodome not installed (pip install pycryptodome)")
        for sig, want in [("SolverTxResult(address,address,address,address,uint256,bool,bool,uint256)", b.TOPIC_SOLVER_TX_RESULT),
                          ("latestRoundData()", b.SEL_LATEST_ROUND)]:
            h = keccak.new(digest_bits=256)
            h.update(sig.encode())
            self.assertTrue(want in ("0x" + h.hexdigest(), "0x" + h.hexdigest()[:8]), sig)

    def test_parse_solver_results(self):
        sol, eoa = "0x" + "aa" * 20, "0x" + "bb" * 20
        log = dict(address=b.ATLAS, topics=[b.TOPIC_SOLVER_TX_RESULT, "0x" + "00" * 12 + sol[2:], "0x" + "00" * 12 + eoa[2:],
                                            "0x" + "cc" * 32],
                   data="0x" + w(0) + w(5 * 10**17) + w(1) + w(1) + w(0))
        other = dict(address="0x" + "11" * 20, topics=[b.TOPIC_SOLVER_TX_RESULT], data="0x")
        got = b.solver_results(dict(logs=[other, log]))
        self.assertEqual(got, [dict(solver=sol, eoa=eoa, bid_token="0x" + "0" * 40, bid=5 * 10**17, executed=True, success=True)])

    def test_bid_usd(self):
        self.assertEqual(b.bid_usd("0x" + "0" * 40, 5 * 10**17, 4000), 2000.0)   # 0.5 ETH at $4,000
        self.assertEqual(b.bid_usd(b.WETH, 10**18, 2500), 2500.0)
        self.assertEqual(b.bid_usd(b.USDC, 1_500_000, 4000), 1.5)
        self.assertIsNone(b.bid_usd("0x" + "12" * 20, 1, 4000))


if __name__ == "__main__":
    unittest.main()
