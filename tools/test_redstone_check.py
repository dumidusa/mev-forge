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


def test_payload_of():
    # one data package: 1 data point (32-byte feed id + 32-byte value) | ts 6 | value size 4 | count 3 | sig 65,
    # then package count 2 | unsigned metadata "ab" | its size 3 | marker, then ABI padding the parser ignores
    ts = 1_761_000_000_000
    pkg = b"\x11" * 64 + ts.to_bytes(6, "big") + (32).to_bytes(4, "big") + (1).to_bytes(3, "big") + b"\x22" * 65
    payload = pkg + (1).to_bytes(2, "big") + b"ab" + (2).to_bytes(3, "big") + rc.MARKER
    cd = b"\x9a\x90\x38\x62" + b"\x00" * 40 + payload + b"\x00" * 23
    pre, got = rc.payload_of(cd)
    assert got == ts and pre.endswith(rc.MARKER) and len(pre) == 4 + 40 + len(payload), (got, len(pre))
    assert rc.payload_of(b"no marker here") == (None, None)


def test_decode_payload():
    # 2 signed packages, 1 data point each (HYPE, BTC; 32-byte values), metadata "1.0#redstone-primary-prod"
    def pkg(feed, val, ts, sig):
        return feed.ljust(32, b"\0") + val.to_bytes(32, "big") + ts.to_bytes(6, "big") + (32).to_bytes(4, "big") + \
            (1).to_bytes(3, "big") + sig * 65
    meta = b"1.0#redstone-primary-prod"
    payload = pkg(b"HYPE", 42 * 10**8, 1_761_000_000_000, b"\x01") + pkg(b"BTC", 70000 * 10**8, 1_761_000_000_000, b"\x02") + \
        (2).to_bytes(2, "big") + meta + len(meta).to_bytes(3, "big") + rc.MARKER
    d = rc.decode_payload(b"\xb7\xa1\x62\x51" + b"\x00" * 64 + payload)
    assert d["meta"] == "1.0#redstone-primary-prod" and len(d["packages"]) == 2, d
    assert d["packages"][0]["feeds"] == [("HYPE", 42 * 10**8)] and d["packages"][1]["feeds"] == [("BTC", 70000 * 10**8)]
    assert d["packages"][0]["ts"] == 1_761_000_000_000 and d["packages"][0]["sig"].startswith("0101")
    assert rc.decode_payload(b"nothing") is None


def test_partial_selector():
    try:
        from Crypto.Hash import keccak
    except ImportError:
        return
    assert rc.SEL_PARTIAL == "0x" + keccak.new(digest_bits=256, data=b"updateDataFeedsValuesPartial(bytes32[])").hexdigest()[:8]


if __name__ == "__main__":
    for name, fn in list(globals().items()):
        if name.startswith("test_"):
            fn()
            print("ok", name)
