#!/usr/bin/env python3
"""Offline tests for tools/dutch_auction_study.py: keccak of every topic/selector + decoders with hand-made numbers.
Run: python3 tools/test_dutch_auction_study.py"""
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import dutch_auction_study as d  # noqa: E402
from test_flash_census import keccak256  # noqa: E402  (own keccak code, never skipped)


def k(sig, n=64):
    return "0x" + keccak256(sig.encode()).hex()[:n]


def test_topics():
    assert d.T_CLIP_KICK == k("Kick(uint256,uint256,uint256,uint256,address,address,uint256)")
    assert d.T_CLIP_TAKE == k("Take(uint256,uint256,uint256,uint256,uint256,uint256,address)")
    assert d.T_CLIP_REDO == k("Redo(uint256,uint256,uint256,uint256,address,address,uint256)")
    assert d.T_DOG_BARK == k("Bark(bytes32,address,uint256,uint256,uint256,address,uint256)")
    assert d.T_AJNA_KICK == k("Kick(address,uint256,uint256,uint256)")
    assert d.T_AJNA_TAKE == k("Take(address,uint256,uint256,uint256,bool)")
    assert d.T_AJNA_BTAKE == k("BucketTake(address,uint256,uint256,uint256,uint256,bool)")
    assert d.T_EULER_LIQ == k("Liquidate(address,address,address,uint256,uint256)")
    assert d.T_DSS_FLASH == k("FlashLoan(address,address,uint256,uint256)")


def test_selectors():
    sigs = {"take_clip": "take(uint256,uint256,uint256,address,bytes)", "take_ajna": "take(address,uint256,address,bytes)",
            "buf": "buf()", "tail": "tail()", "cusp": "cusp()", "chip": "chip()", "tip": "tip()", "calc": "calc()",
            "cut": "cut()", "step": "step()", "ilk": "ilk()", "gem": "gem(bytes32)", "pools": "getDeployedPoolsList()",
            "n_pools": "getNumberOfDeployedPools()", "proxy_len": "getProxyListLength()",
            "proxy_slice": "getProxyListSlice(uint256,uint256)", "asset": "asset()", "decimals": "decimals()",
            "to_assets": "convertToAssets(uint256)", "coll": "collateralAddress()", "quote": "quoteTokenAddress()"}
    for name, sig in sigs.items():
        assert d.SEL[name] == k(sig, 8), (name, d.SEL[name], k(sig, 8))


def w(*xs):
    return "0x" + "".join(format(x, "064x") for x in xs)


def test_clip_take_decode():
    # 2 ETH bought at 2,000 DAI/ETH: price ray, owe rad = slice wad x price ray -> slice back EXACT
    price = 2000 * d.RAY
    owe = 2 * d.WAD * price                      # rad
    lg = dict(topic1=w(7), topic2=w(0xabc), data=w(2100 * d.RAY, price, owe, 5 * d.RAD, 3 * d.WAD))
    t = d.decode_clip_take(lg)
    assert t["id"] == 7 and t["slice"] == 2 * d.WAD and t["owe"] / d.RAD == 4000
    assert t["usr"] == "0x" + "0" * 37 + "abc" and t["lot_left"] == 3 * d.WAD


def test_clip_kick_decode():
    lg = dict(topic1=w(9), topic2=w(1), topic3=w(2), data=w(3300 * d.RAY, 100 * d.RAD, 5 * d.WAD, 250 * d.RAD))
    kk = d.decode_clip_kick(lg)
    assert kk["id"] == 9 and kk["coin"] / d.RAD == 250 and kk["lot"] == 5 * d.WAD and kk["kpr"].endswith("2")


def test_stair_price():
    # ETH-A today: cut 0.99 per 90 s -> after 900 s = 10 steps -> 0.99^10 = 0.904382
    top = 1000 * d.RAY
    p = d.stair_price(top, int(0.99 * d.RAY), 90, 900)
    assert abs(p / top - 0.99 ** 10) < 1e-9
    assert abs(d.stair_price(top, int(0.99 * d.RAY), 90, 89) / top - 1) < 1e-12   # still the first step
    assert d.stair_price(top, d.RAY, 0, 10) is None


def test_helpers():
    assert d.ilk_name("0x" + "ETH-A".encode().hex().ljust(64, "0")) == "ETH-A"
    assert d.addr_of(w(0x1234)) == "0x" + "0" * 36 + "1234"
    assert d.pct([3, 1, 2], 0.5) == 2 and d.pct([], 0.5) is None
    assert d.words("0x" + "00" * 31 + "05" + "00" * 31 + "07") == [5, 7]


if __name__ == "__main__":
    n = 0
    for name, fn in list(globals().items()):
        if name.startswith("test_") and callable(fn):
            fn()
            n += 1
    print(f"ok {n} tests")
