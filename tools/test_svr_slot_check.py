#!/usr/bin/env python3
"""Offline tests for tools/svr_slot_check.py (hand-made words)."""
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import svr_slot_check as s  # noqa: E402


def test_keccak():
    try:
        from Crypto.Hash import keccak
    except ImportError:
        print("  (pycryptodome missing: keccak check skipped)")
        return
    assert "0x" + keccak.new(digest_bits=256, data=b"SecondaryRoundIdUpdated(uint32)").hexdigest() == s.T_SECONDARY


def test_field():
    w = hex((12345 << 80) | (0xdead << 112) | 0xbeef)  # neighbours above and below must not leak in
    assert s.field(w) == 12345
    assert s.field("0x" + "0" * 64) == 0
    assert s.field(hex(((1 << 32) - 1) << 80)) == (1 << 32) - 1


def test_last_updates():
    lg = lambda a, b, r: {"address": a, "blockNumber": hex(b), "topics": [s.T_SECONDARY, hex(r)], "data": "0x"}  # noqa: E731
    got = s.last_updates([lg("0xA", 10, 5), lg("0xa", 30, 7), lg("0xa", 20, 6), lg("0xb", 5, 1),
                          {"address": "0xc", "blockNumber": "0x1", "topics": ["0xother"], "data": "0x"}])
    assert got == {"0xa": (30, 7), "0xb": (5, 1)}


def test_verdict():
    assert s.verdict(7, 7, 6).startswith("PASS")
    assert s.verdict(7, 6, 6).startswith("FAIL slot")
    assert "did not change" in s.verdict(7, 7, 7)


if __name__ == "__main__":
    for n, f in list(globals().items()):
        if n.startswith("test_"):
            f()
            print("ok", n)
