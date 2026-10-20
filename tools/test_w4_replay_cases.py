#!/usr/bin/env python3
"""Offline tests for w4_replay_cases.py (no network).  Run:  python3 tools/test_w4_replay_cases.py"""
import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import w4_replay_cases as w  # noqa: E402

ID = "0x" + "d4" * 32
BORROWER = "0x" + "be" * 20


def wd(v):
    return f"{v:064x}"


class TestReplayCases(unittest.TestCase):
    def test_selectors_match_keccak(self):
        try:
            from Crypto.Hash import keccak
        except ImportError:
            self.skipTest("pycryptodome not installed (pip install pycryptodome)")
        for sig, want in [("Liquidate(bytes32,address,address,uint256,uint256,uint256,uint256,uint256)", w.TOPIC_LIQUIDATE),
                          ("AnswerUpdated(int256,uint256,uint256)", w.TOPIC_ANSWER_UPDATED),
                          ("idToMarketParams(bytes32)", w.SEL_ID_TO_PARAMS), ("factory()", w.SEL_FACTORY),
                          ("getPool(address,address,uint24)", w.SEL_GETPOOL_FEE),
                          ("getPool(address,address,int24)", w.SEL_GETPOOL_TICK),
                          ("getPool(address,address,bool)", w.SEL_GETPOOL_STABLE)]:
            h = keccak.new(digest_bits=256)
            h.update(sig.encode())
            self.assertTrue(want == "0x" + h.hexdigest() or want == "0x" + h.hexdigest()[:8], sig)

    def test_parse_two_liquidations_in_one_tx(self):
        log = lambda i, seized: dict(address=w.MORPHO, logIndex=hex(i), topics=[
            w.TOPIC_LIQUIDATE, ID, "0x" + "00" * 12 + "b0" * 20, "0x" + "00" * 12 + BORROWER[2:]],
            data="0x" + wd(2700) + wd(2600) + wd(seized) + wd(0) + wd(0))
        other = dict(address="0x" + "11" * 20, logIndex="0x0", topics=[w.TOPIC_LIQUIDATE], data="0x")
        got = w.parse_liquidations(dict(logs=[other, log(3, 10**18), log(5, 2 * 10**18)]))
        self.assertEqual(len(got), 2)
        self.assertEqual(got[0], dict(id=ID, borrower=BORROWER, caller="0x" + "b0" * 20, repaid=2700, seized=10**18,
                                      badDebt=0, logIndex=3, liqsInTx=2))
        self.assertEqual(got[1]["seized"], 2 * 10**18)

    def test_hop_encoding(self):
        pool, tok = "0x" + "aa" * 20, "0x" + "02" * 20
        self.assertEqual(w.hop_hex(pool, tok, False), "aa" * 20 + "00" + "02" * 20)   # CL pool
        self.assertEqual(w.hop_hex(pool, tok, True), "aa" * 20 + "02" + "02" * 20)    # Aerodrome V2
        self.assertEqual(len(w.hop_hex(pool, tok, True)), 41 * 2)

    def test_pre_updates_only_before_winner_in_order(self):
        lg = lambda txi, h, topic=None: dict(topics=[topic or w.TOPIC_ANSWER_UPDATED], transactionIndex=hex(txi),
                                              logIndex=hex(txi), transactionHash=h)
        logs = [lg(30, "0xC"), lg(5, "0xA"), lg(5, "0xA"), lg(9, "0xb", "0x" + "11" * 32), lg(12, "0xB"), lg(40, "0xD")]
        self.assertEqual(w.pre_updates(logs, 31), ["0xa", "0xb", "0xc"])

    def test_pick_biggest_one_per_tx(self):
        rows = [dict(tx="0x1", bonus_usd="10"), dict(tx="0x2", bonus_usd="500"), dict(tx="0x2", bonus_usd="400"),
                dict(tx="0x3", bonus_usd="50"), dict(tx="", bonus_usd="9999")]
        self.assertEqual([r["tx"] for r in w.pick(rows, 2)], ["0x2", "0x3"])

    def test_word_encodes_param_types(self):
        self.assertEqual(w.word(True), "0" * 63 + "1")
        self.assertEqual(w.word(-1), "f" * 64)   # int24 tick spacing would be positive; two's complement anyway
        self.assertEqual(w.word("0x" + "ab" * 20), "0" * 24 + "ab" * 20)


if __name__ == "__main__":
    unittest.main()
