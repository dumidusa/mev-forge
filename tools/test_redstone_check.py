#!/usr/bin/env python3
"""Offline tests for redstone_check.py: keccak of every topic / selector, feed-id decoding."""
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import redstone_check as rc  # noqa: E402


def test_keccak():
    try:
        from Crypto.Hash import keccak
    except ImportError:
        print("  (pycryptodome missing: keccak check skipped)")
        return
    k = lambda s: "0x" + keccak.new(digest_bits=256, data=s.encode()).hexdigest()
    assert rc.T_VALUE_UPDATE == k("ValueUpdate(uint256,bytes32,uint256)")
    assert rc.SEL_UPDATE == k("updateDataFeedsValues(uint256)")[:10]
    assert rc.SEL_ADAPTER == k("getPriceFeedAdapter()")[:10]
    assert rc.SEL_LATEST == k("latestAnswer()")[:10]


def test_feed_name():
    assert rc.feed_name(b"HYPE".ljust(32, b"\0").hex()) == "HYPE"
    assert rc.feed_name(("ff" * 32)).startswith("0xffff")


if __name__ == "__main__":
    for name, fn in list(globals().items()):
        if name.startswith("test_"):
            fn()
            print("ok", name)
