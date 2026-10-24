#!/usr/bin/env python3
"""Offline tests for w3_validity_cases.py (no network).  Run:  python3 tools/test_w3_validity_cases.py"""
import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import w3_validity_cases as v  # noqa: E402
import w4_replay_cases as w4  # noqa: E402


def upd(txi, h, topic=w4.TOPIC_ANSWER_UPDATED):
    return dict(topics=[topic], transactionIndex=hex(txi), logIndex=hex(txi * 10), transactionHash=h)


class TestValidityCases(unittest.TestCase):
    def test_pick_same_block_only_biggest_first_one_per_tx(self):
        rows = [dict(tx="0xa", same_block="True", bonus_usd="10"), dict(tx="0xb", same_block="False", bonus_usd="99"),
                dict(tx="0xc", same_block="True", bonus_usd="50"), dict(tx="0xc", same_block="True", bonus_usd="40"),
                dict(tx="", same_block="True", bonus_usd="70")]
        self.assertEqual([r["tx"] for r in v.pick_same_block(rows, 10)], ["0xc", "0xa"])

    def test_update_tx_uses_gap_from_deep_study(self):
        # winner at txi 9, gap 4 -> the market's update is at txi 5, not the later one at txi 7 (another feed)
        logs = [upd(5, "0x55"), upd(7, "0x77"), upd(12, "0xcc")]
        self.assertEqual(v.update_tx(logs, 9, "4"), ("0x55", True))

    def test_update_tx_falls_back_to_last_before_winner(self):
        logs = [upd(5, "0x55"), upd(7, "0x77"), upd(12, "0xcc")]
        self.assertEqual(v.update_tx(logs, 9, ""), ("0x77", False))   # flagged: not exact
        self.assertEqual(v.update_tx(logs, 9, "1"), ("0x77", False))  # txi 8 has no update -> fallback
        self.assertEqual(v.update_tx(logs, 3, None), (None, False))   # nothing before the winner

    def test_other_topics_ignored(self):
        self.assertEqual(v.update_tx([upd(5, "0x55", topic="0x" + "11" * 32)], 9, "4"), (None, False))


if __name__ == "__main__":
    unittest.main(verbosity=1)
