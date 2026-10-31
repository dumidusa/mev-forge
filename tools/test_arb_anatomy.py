#!/usr/bin/env python3
"""Offline tests for arb_anatomy.py (hand-made logs / pools, no network)."""
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import arb_anatomy as aa  # noqa: E402
import l2_arb_scan as la  # noqa: E402

A, B, C = "0x" + "a" * 40, "0x" + "b" * 40, "0x" + "c" * 40
P1, P2, P3 = "0x" + "1" * 40, "0x" + "2" * 40, "0x" + "3" * 40


def w(v):
    return f"{v % (1 << 256):064x}"


def v3log(pool, idx, a0, a1):
    return {"address": pool, "topic0": la.T_V3_SWAP, "topic1": None, "topic2": None, "topic3": None,
            "data": "0x" + w(a0) + w(a1) + w(0) * 3, "log_index": idx}


def test_two_pool_arb():
    # pool 1 receives 100 A, pays 50 B; pool 2 receives 50 B, pays 103 A -> trader +3 A (paid first) = arb
    sw = aa.tx_swaps([v3log(P1, 0, 100, -50), v3log(P2, 1, -103, 50)])
    assert [s[2] for s in sw] == ["v3", "v3"], sw
    pools = {P1: (A, B, None), P2: (A, B, None)}
    arb = la.detect_arb(sw, pools, la.ZERO, aa.WETH)
    assert arb and arb["profit"] == {A: 3}, arb
    assert aa.shape(arb, pools) == "2-pool"
    assert aa.m3_visible(arb, "2-pool")
    assert not aa.m3_visible(dict(arb, kinds=["v3", "v4"]), "2-pool")
    ours = {"0xf0"}
    assert aa.m3_visible(arb, "2-pool", {P1: "0xf0", P2: "0xf0"}, ours)
    assert not aa.m3_visible(arb, "2-pool", {P1: "0xf0", P2: "0xf1"}, ours)  # a V3 fork m3-detect does not load
    # a plain trade A -> B is never an arb
    assert la.detect_arb(aa.tx_swaps([v3log(P1, 0, 100, -50), v3log(P2, 1, 0, 0)]), pools, la.ZERO, aa.WETH) is None


def test_triangle_and_multi():
    pools = {P1: (A, B, None), P2: (B, C, None), P3: (A, C, None)}
    # A->B on P1, B->C on P2, C->A on P3: +2 A
    sw = aa.tx_swaps([v3log(P1, 0, 100, -50), v3log(P2, 1, 50, -70), v3log(P3, 2, -102, 70)])
    arb = la.detect_arb(sw, pools, la.ZERO, aa.WETH)
    assert arb and arb["profit"] == {A: 2}, arb
    assert aa.shape(arb, pools) == "triangle"
    assert not aa.m3_visible(arb, "triangle")
    assert aa.shape(dict(arb, pools=[P1, P2]), {P1: (A, B, None), P2: (B, C, None)}) == "multi"  # 2 pools, 2 pairs


def test_trigger():
    assert aa.trigger(8, {P1, P2}, {P1: [3, 7, 8], P2: [8]}) == "NEXT"   # tx 7 swapped on P1, the arb is tx 8
    assert aa.trigger(9, {P1, P2}, {P1: [3, 9], P2: [6, 9]}) == "LATER"  # last earlier = tx 6, then 7 + 8 landed
    assert aa.trigger(3, {P1}, {P1: [3, 7]}) == "NONE"                   # nothing before it on its pools
    assert aa.trigger(5, {P1}, {P1: [5], P3: [4]}) == "NONE"             # tx 4 swapped on another pool only


if __name__ == "__main__":
    for name, fn in list(globals().items()):
        if name.startswith("test_"):
            fn()
            print("ok", name)
