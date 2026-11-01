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


def row(pair, syms, g, tip, bot, shape="2-pool"):
    return dict(token_addrs=pair, tokens=syms, gross_usd=g, net_usd=g - tip, tip_usd=tip, bot=bot, shape=shape, kinds="v3")


def test_pair_table_uncontested():
    # pair A/B: 3 arbs, tips $0 + $0.04 + $0.04 of $4 GROSS = 2 % < 5 % -> uncontested; one bot has $3 of $4 -> 75 %
    # pair A/C: 2 arbs, tips 50 % -> contested; a single arb pair is never flagged
    # pair d/e: 9 tiny arbs at 0 tip + one $10 arb paying $6: median 0 % but $-weighted 6 / 10.9 = 55 % -> contested
    rows = [row("a/b", "X/Y", 1.0, 0.0, "0x1"), row("a/b", "X/Y", 2.0, 0.04, "0x1"), row("a/b", "X/Y", 1.0, 0.04, "0x2"),
            row("a/c", "X/Z", 2.0, 1.0, "0x3"), row("a/c", "X/Z", 2.0, 1.0, "0x3"), row("b/c", "Y/Z", 9.0, 0.0, "0x4")] + \
        [row("d/e", "D/E", 0.1, 0.0, "0x5") for _ in range(9)] + [row("d/e", "D/E", 10.0, 6.0, "0x6")]
    pt = aa.pair_table(rows, total=27.9, scale=48)
    by = {p["pair"]: p for p in pt}
    assert pt[0]["pair"] == "d/e" and not by["d/e"]["uncontested"] and abs(by["d/e"]["tip_share"] - 6 / 10.9) < 1e-9
    assert pt[1]["pair"] == "b/c" and not by["b/c"]["uncontested"]        # one arb only
    assert by["a/b"]["uncontested"] and abs(by["a/b"]["tip_share"] - 0.02) < 1e-9
    assert abs(by["a/b"]["top_bot_share"] - 0.75) < 1e-9 and by["a/b"]["bots"] == 2
    assert by["a/b"]["gross_day"] == 4.0 * 48 and abs(by["a/b"]["share"] - 4 / 27.9) < 1e-9
    assert not by["a/c"]["uncontested"] and by["a/c"]["tip_share"] == 0.5


def test_tokens_line():
    weth, t1, t2 = aa.WETH, "0x" + "1" * 40, "0x" + "2" * 40
    pairs = [dict(pair=f"{t1}/{weth}", shapes="2-pool"), dict(pair=f"{t2}/{t1}", shapes="triangle"),
             dict(pair=f"{t2}/{weth}", shapes="2-pool+multi")]
    line = aa.tokens_line(pairs, {t1: (1, 18, "TO-SHI!"), t2: (1, 18, "")}, weth)
    assert line == f"weth,usdc,toshi={t1},t={t2}", line                 # names made safe for --tokens parsing


class FakeRPC:
    """Initialize logs for two ids, in different 50k windows; an older window answers like a non-archive node"""
    def __init__(self, logs, refuse_below):
        self.logs, self.refuse, self.calls = logs, refuse_below, 0

    def call(self, method, params):
        self.calls += 1
        q = params[0]
        lo, hi = int(q["fromBlock"], 16), int(q["toBlock"], 16)
        if lo < self.refuse:
            raise RuntimeError("archive requests require a token")
        ids = set(q["topics"][1])
        return [lg for b, lg in self.logs if lo <= b <= hi and lg["topics"][1] in ids]


def test_v4_by_initialize():
    def init(i, c0, c1):
        return {"topics": [la.T_V4_INIT, "0x" + i * 64, "0x" + "0" * 24 + c0 * 40, "0x" + "0" * 24 + c1 * 40]}
    rpc = FakeRPC([(990_000, init("a", "1", "2")), (930_000, init("b", "3", "4"))], refuse_below=880_000)
    pools = {"v4:0x" + "c" * 64: ("x", "y", None)}                     # already known: not asked again
    aa.v4_by_initialize(rpc, ["v4:0x" + "a" * 64, "v4:0x" + "b" * 64, "v4:0x" + "c" * 64, "v4:0x" + "d" * 64],
                        pools, "0xpm", 1_000_000, lambda *_: None)
    assert pools["v4:0x" + "a" * 64] == ("0x" + "1" * 40, "0x" + "2" * 40, None)
    assert pools["v4:0x" + "b" * 64] == ("0x" + "3" * 40, "0x" + "4" * 40, None)
    assert "v4:0x" + "d" * 64 not in pools                              # older than the node serves: stays unknown
    assert rpc.calls == 3                                               # windows 950k-1M, 900k-950k, then refused


def test_merge(tmp=None):
    import csv
    import tempfile
    d = tempfile.mkdtemp()
    for name, rows in (("s1", [("a/b", "X/Y", 100, "True"), ("a/c", "X/Z", 50, "False")]), ("s2", [("a/b", "X/Y", 300, "False")])):
        os.makedirs(os.path.join(d, name))
        with open(os.path.join(d, name, "pairs_1.csv"), "w", newline="") as f:
            w = csv.writer(f)
            w.writerow(["pair", "symbols", "gross_day", "tip_share", "uncontested"])
            for p, sy, g, u in rows:
                w.writerow([p, sy, g, 0.01, u])
    L = aa.merge([os.path.join(d, "s1"), os.path.join(d, "s2")], lambda *_: None)
    assert L[2].startswith("X/Y") and " 2 " in L[2] and "1 of 2" in L[2], L      # repeats in both samples: first
    assert L[3].startswith("X/Z") and " 1 " in L[3], L


if __name__ == "__main__":
    for name, fn in list(globals().items()):
        if name.startswith("test_"):
            fn()
            print("ok", name)
