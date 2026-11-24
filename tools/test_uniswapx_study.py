#!/usr/bin/env python3
"""Offline tests for tools/uniswapx_study.py: keccak of every topic/selector, the ABI decoder against an independent
encoder, order location inside a wrapped executor calldata, and the reactors' math with hand-computed numbers.
Run: python3 tools/test_uniswapx_study.py"""
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import uniswapx_study as u  # noqa: E402
from test_flash_census import keccak256  # noqa: E402  (own keccak code, never skipped)


def k(sig, n=64):
    return "0x" + keccak256(sig.encode()).hex()[:n]


def test_topics_selectors():
    assert u.T_FILL == k("Fill(bytes32,address,address,uint256)")
    assert u.T_TRANSFER == k("Transfer(address,address,uint256)")
    assert u.T_WETH_DEPOSIT == k("Deposit(address,uint256)")
    assert u.T_WETH_WITHDRAW == k("Withdrawal(address,uint256)")
    sigs = {"execute": "execute((bytes,bytes))", "executeWithCallback": "executeWithCallback((bytes,bytes),bytes)",
            "executeBatch": "executeBatch((bytes,bytes)[])",
            "executeBatchWithCallback": "executeBatchWithCallback((bytes,bytes)[],bytes)",
            "feeController": "feeController()", "permit2": "permit2()"}
    for name, sig in sigs.items():
        assert u.SEL[name] == k(sig, 8), (name, u.SEL[name], k(sig, 8))


# ------------------------------------------------------------------ independent ABI encoder (standard head/tail)
def enc(s, v):
    if s in (u.UINT, u.INT):
        return (v % (1 << 256)).to_bytes(32, "big")
    if s == u.ADDR:
        return int(v, 16).to_bytes(32, "big")
    if s == u.BYTES:
        pad = (32 - len(v) % 32) % 32
        return len(v).to_bytes(32, "big") + v + bytes(pad)
    kind, sub = s
    if kind == "array":
        return len(v).to_bytes(32, "big") + enc(("tuple", [sub] * len(v)), v)
    heads = []
    hsize = sum(32 if u.is_dyn(c) else u.static_size(c) for c in sub)
    for c, x in zip(sub, v):
        if u.is_dyn(c):
            heads.append(("off", c, x))
        else:
            heads.append(("raw", enc(c, x)))
    out, tail = b"", b""
    for h in heads:
        if h[0] == "raw":
            out += h[1]
        else:
            out += (hsize + len(tail)).to_bytes(32, "big")
            tail += enc(h[1], h[2])
    return out + tail


R = "0x00000011f84b9aa48e5f8aa8b9897600006289be"
SW = "0x" + "ab" * 20
FILLER = "0x" + "fe" * 20
EXCL = "0x" + "ee" * 20
USDC = "0x" + "11" * 20
WETH = "0x" + "22" * 20
FEE = "0x" + "33" * 20
E18 = 10 ** 18


def info(reactor=R, nonce=7):
    return [reactor, SW, nonce, 2_000_000_000, u.NATIVE, b""]


def v2_order(excl=u.NATIVE, obps=0, out_ovr=0):
    # sell 1000 USDC for WETH: 0.50 -> 0.45 between t=1000 and t=1060; fee output 0.001 WETH (no decay)
    return [info(), "0x" + "c0" * 20, [USDC, 1000 * 10 ** 6, 1000 * 10 ** 6],
            [[WETH, 5 * E18 // 10, 45 * E18 // 100, SW], [WETH, E18 // 1000, E18 // 1000, FEE]],
            [1000, 1060, excl, obps, 0, [out_ovr, 0]], b"\x01" * 65]


def wrap(order_bytes):
    """a made-up executor call: fn(uint256 x, (bytes,bytes) signedOrder, bytes callback) - the reactor never sees it"""
    spec = ("tuple", [u.UINT, ("tuple", [u.BYTES, u.BYTES]), u.BYTES])
    return b"\xde\xad\xbe\xef" + enc(spec, [42, [order_bytes, b"\x02" * 65], b"\x03" * 10])


def test_head_sizes():
    # head sizes in words: excl 9, v2 8, v3 7, prio 10 (struct layouts in UniswapX src/lib/*OrderLib.sol)
    assert [u.head_size(u.SPEC[x]) for x in ("excl", "v2", "v3", "prio")] == [0x120, 0x100, 0xe0, 0x140]


def test_locate_and_decode_v2_wrapped():
    o = v2_order()
    order_bytes = enc(("tuple", [u.SPEC["v2"]]), [o])          # abi.encode(V2DutchOrder) = offset 0x20 + struct
    assert order_bytes[:32] == (0x20).to_bytes(32, "big")
    found = u.locate_orders("0x" + wrap(order_bytes).hex(), "v2", R, SW)
    assert len(found) == 1
    got = found[0]
    assert got[0][1] == SW and got[0][2] == 7 and got[2][1] == 1000 * 10 ** 6 and got[3][1][2] == E18 // 1000
    assert got[4][5] == [0, 0] and got[5] == b"\x01" * 65
    assert u.locate_orders("0x" + wrap(order_bytes).hex(), "v2", R, "0x" + "99" * 20) == []   # other swapper
    assert u.locate_orders("0x" + wrap(order_bytes).hex(), "excl", R, SW) == []              # wrong layout


def test_v2_resolve_hand_numbers():
    # t=1030 = half of the decay: 0.50 - 0.05 x 30/60 = 0.475 WETH (EXACT, mulDivDown of 0.05e18*30/60 = 0.025e18)
    r = u.resolve("v2", v2_order(), FILLER, 1030, 0)
    assert r["input"] == (USDC, 1000 * 10 ** 6)
    assert r["outputs"][0] == (WETH, 475 * E18 // 1000, SW) and r["outputs"][1][1] == E18 // 1000
    assert r["phase"] == "decay" and abs(r["decay_frac"] - 0.5) < 1e-12 and r["after_start"] == 30
    # cosigner override 0.51: start 0.51, end 0.45 -> 0.51 - 0.06 x 0.5 = 0.48
    r = u.resolve("v2", v2_order(out_ovr=51 * E18 // 100), FILLER, 1030, 0)
    assert r["outputs"][0][1] == 48 * E18 // 100
    # after decayEnd -> floor; before start, no exclusive filler -> "open" at the start price
    assert u.resolve("v2", v2_order(), FILLER, 1100, 0)["outputs"][0][1] == 45 * E18 // 100
    r = u.resolve("v2", v2_order(), FILLER, 990, 0)
    assert r["phase"] == "open" and r["outputs"][0][1] == 5 * E18 // 10


def test_exclusivity():
    # RFQ winner EXCL inside the window (t <= decayStart): phase exclusive, no scaling
    r = u.resolve("v2", v2_order(excl=EXCL, obps=100), EXCL, 1000, 0)
    assert r["phase"] == "exclusive" and r["excl_winner"] and r["outputs"][0][1] == 5 * E18 // 10
    # someone else at t=1000 (rights only when now > end): override, outputs x 1.01 rounded up
    r = u.resolve("v2", v2_order(excl=EXCL, obps=100), FILLER, 1000, 0)
    assert r["phase"] == "override" and r["outputs"][0][1] == 505 * E18 // 1000
    assert r["outputs"][1][1] == 101 * E18 // 100000                    # 0.001 x 1.01 = 0.00101
    # t=1001: window over -> decay, no scaling
    assert u.resolve("v2", v2_order(excl=EXCL, obps=100), FILLER, 1001, 0)["phase"] == "decay"


def test_v3_nonlinear_hand_numbers():
    # curve: relative blocks [10, 20] packed as uint16s, relative amounts [0.1, 0.2] ETH (output goes DOWN by them)
    rel = 10 | (20 << 16)
    curve = [rel, [E18 // 10, 2 * E18 // 10]]
    inp = [USDC, 1000 * 10 ** 6, [0, []], 1000 * 10 ** 6, 0]
    out = [WETH, E18, curve, SW, E18 // 2, 0]
    o = [info("0x" + "b2" * 20), "0x" + "c0" * 20, 0, inp, [out], [100, u.NATIVE, 0, 0, [0]], b"\x01" * 65]
    # block 115: delta 15 -> segment (10,20): 0.1 + 0.1 x 5/10 = 0.15 -> 1 - 0.15 = 0.85 ETH
    r = u.resolve("v3", o, FILLER, 0, 115)
    assert r["outputs"][0][1] == 85 * E18 // 100 and r["phase"] == "decay" and r["after_start"] == 15
    # block 105: delta 5 <= first point -> segment (0,10): 0 -> 0.1 x 5/10 = 0.05 -> 0.95 ; v3 output decay rounds UP
    assert u.resolve("v3", o, FILLER, 0, 105)["outputs"][0][1] == 95 * E18 // 100
    # block 200: past the curve -> last amount 0.2 -> 0.8 ; after_decay (curve end = block 120)
    r = u.resolve("v3", o, FILLER, 0, 200)
    assert r["outputs"][0][1] == 8 * E18 // 10 and r["phase"] == "after_decay" and r["decay_end"] == 120
    # block <= decayStart: start amount
    assert u.resolve("v3", o, FILLER, 0, 100)["outputs"][0][1] == E18
    # round-trip through calldata
    ob = enc(("tuple", [u.SPEC["v3"]]), [o])
    found = u.locate_orders(wrap(ob), "v3", "0x" + "b2" * 20, SW)
    assert len(found) == 1 and found[0][4][0][2][0] == rel


def test_priority_hand_numbers():
    # docs example: 1 ETH in, min 1000 USDC out, fill pays 900,000 wei priority above baseline, mps 1 per wei
    # -> output x (1e7 + 9e5) / 1e7 = 1090 USDC
    o = [info("0x" + "b0" * 20), u.NATIVE, 50, 0, [WETH, E18, 0], [[USDC, 1000 * 10 ** 6, 1, SW]], [0], b""]
    r = u.resolve("prio", o, FILLER, 0, 60, base_fee=10 ** 7, tx_gas_price=10 ** 7 + 900_000)
    assert r["outputs"][0][1] == 1090 * 10 ** 6 and r["prio_fee_wei"] == 900_000 and r["after_start"] == 10
    assert r["improve_mps"] == 900_000 and r["phase"] == "priority"
    # baseline 400,000 -> only 500,000 counts -> 1050 USDC
    o[3] = 400_000
    assert u.resolve("prio", o, FILLER, 0, 60, 10 ** 7, 10 ** 7 + 900_000)["outputs"][0][1] == 1050 * 10 ** 6
    # cosigner moves the start earlier: target 40 < start 50 and block 45 < 50 -> effective start 40
    o2 = [info("0x" + "b0" * 20), "0x" + "c0" * 20, 50, 0, [WETH, E18, 0], [[USDC, 1000 * 10 ** 6, 1, SW]], [40], b""]
    assert u.resolve("prio", o2, FILLER, 0, 45, 10 ** 7, 10 ** 7)["after_start"] == 5


def test_fill_log_and_transfer_check():
    lg = dict(topics=[u.T_FILL, "0x" + "aa" * 32, "0x" + "00" * 12 + "fe" * 20, "0x" + "00" * 12 + "ab" * 20],
              data="0x" + format(7, "064x"))
    d = u.decode_fill_log(lg)
    assert d["filler"] == FILLER and d["swapper"] == SW and d["nonce"] == 7
    rec = dict(decoded=True, swapper=SW, input_token=USDC, input_amt=str(1000 * 10 ** 6),
               outputs=[[WETH, str(475 * E18 // 1000), SW], [u.NATIVE, "5", FEE]])

    def tr(token, frm, to, amt):
        return dict(address=token, topics=[u.T_TRANSFER, "0x" + "00" * 12 + frm[2:], "0x" + "00" * 12 + to[2:]],
                    data="0x" + format(amt, "064x"))
    logs = [tr(USDC, SW, FILLER, 1000 * 10 ** 6), tr(WETH, FILLER, SW, 475 * E18 // 1000)]
    assert u.transfer_check(rec, logs) is True                    # native output is not a log: skipped
    assert u.transfer_check(rec, logs[:1]) is False
    assert u.transfer_check(rec, None) is None


def test_iso_ts_and_gas():
    assert u.iso_ts("2026-09-03T23:13:59.000000Z") == 1788477239       # date -u -d @1788477239 = that time
    # filler A: one sampled tx used 200k gas for 2 fills -> 100k per fill; the unsampled single fill gets 100k
    recs = [dict(filler="A", fills_in_tx=2, gas_used=200_000, gas_price=10 ** 9, l1_fee=0, eth_usd=3000.0, gross=5.0),
            dict(filler="A", fills_in_tx=1, gas_used=None, gas_price=2 * 10 ** 9, l1_fee=0, eth_usd=3000.0, gross=1.0)]
    u.apply_gas(recs)
    assert abs(recs[0]["gas_usd"] - 0.3) < 1e-9 and abs(recs[0]["net"] - 4.7) < 1e-9 and not recs[0].get("gas_est")
    # 100k x 2 gwei = 0.0002 ETH = $0.60
    assert recs[1]["gas_est"] and recs[1]["gas_used"] == 100_000 and abs(recs[1]["net"] - 0.4) < 1e-9


def test_tx_flows():
    POOL, EOA = "0x" + "77" * 20, "0x" + "e0" * 20

    def tr(token, frm, to, amt):
        return dict(address=token, topics=[u.T_TRANSFER, "0x" + "00" * 12 + frm[2:], "0x" + "00" * 12 + to[2:]],
                    data="0x" + format(amt, "064x"))
    # callback: 1000 USDC in -> pool -> 0.50 WETH back -> 0.49 to the swapper -> 0.01 WETH left = profit (flat)
    cb = [tr(USDC, SW, FILLER, 1000 * 10 ** 6), tr(USDC, FILLER, POOL, 1000 * 10 ** 6),
          tr(WETH, POOL, FILLER, 5 * E18 // 10), tr(WETH, FILLER, SW, 49 * E18 // 100),
          tr(WETH, FILLER, EOA, E18 // 100)]                       # sweep to the sender EOA = internal, not a loss
    assert u.tx_flows(cb, {FILLER, EOA}) == {WETH: str(E18 // 100)}
    # inventory: USDC stays, WETH leaves -> two big legs (not flat)
    inv = [tr(USDC, SW, FILLER, 1000 * 10 ** 6), tr(WETH, FILLER, SW, 49 * E18 // 100)]
    assert u.tx_flows(inv, {FILLER, EOA}) == {USDC: str(1000 * 10 ** 6), WETH: str(-49 * E18 // 100)}
    assert u.tx_flows(None, {FILLER}) is None


def test_tx_flows_native_full_accounting():
    # 1000 USDC -> pool -> 0.50 WETH to the filler -> filler unwraps (Withdrawal, WETH sends 0.50 ETH back, internal)
    # -> pays 0.49 ETH to the reactor (internal) -> +0.01 ETH left. Without `native` this tx looks like +0.50 WETH;
    # with it the native legs and the unwrap cancel and the leftover is exact. Nothing may be subtracted later.
    POOL, REACTOR, EOA = "0x" + "77" * 20, "0x" + "88" * 20, "0x" + "e0" * 20

    def tr(token, frm, to, amt):
        return dict(address=token, topics=[u.T_TRANSFER, "0x" + "00" * 12 + frm[2:], "0x" + "00" * 12 + to[2:]],
                    data="0x" + format(amt, "064x"))
    wd = dict(address=WETH, topics=[u.T_WETH_WITHDRAW, "0x" + "00" * 12 + FILLER[2:]], data="0x" + format(E18 // 2, "064x"))
    logs = [tr(USDC, SW, FILLER, 1000 * 10 ** 6), tr(USDC, FILLER, POOL, 1000 * 10 ** 6), tr(WETH, POOL, FILLER, E18 // 2), wd]
    native = [(WETH, FILLER, str(E18 // 2)), (FILLER, REACTOR, str(49 * E18 // 100)), (EOA, FILLER, "0")]
    f = u.tx_flows(logs, {FILLER, EOA}, native=native, weth=WETH)
    assert f == {WETH: str(E18 // 100)}, f
    # router pays native ETH straight to the filler (no WETH log at all) -> still +0.01 ETH, now visible
    logs2 = [tr(USDC, SW, FILLER, 1000 * 10 ** 6), tr(USDC, FILLER, POOL, 1000 * 10 ** 6)]
    native2 = [(POOL, FILLER, str(E18 // 2)), (FILLER, REACTOR, str(49 * E18 // 100))]
    assert u.tx_flows(logs2, {FILLER, EOA}, native=native2, weth=WETH) == {WETH: str(E18 // 100)}
    # Deposit by the filler: -0.2 ETH to WETH (native) + Deposit 0.2 -> cancels
    dp = dict(address=WETH, topics=[u.T_WETH_DEPOSIT, "0x" + "00" * 12 + FILLER[2:]], data="0x" + format(E18 // 5, "064x"))
    assert u.tx_flows([dp], {FILLER}, native=[(FILLER, WETH, str(E18 // 5))], weth=WETH) == {}
    # realize: native_seen -> the native output is NOT subtracted again ($30 at $3,000, flat)
    c = {(0, WETH): (3000.0, 18, "WETH")}
    r = dict(tx="n", ts=0, decoded=True, flows=f, native_seen=True, outputs=[[u.NATIVE, str(49 * E18 // 100), SW]],
             in_usd=1500.0)
    u.realize([r], c, 300, WETH)
    assert abs(r["realized"] - 30.0) < 1e-9 and r["flat"] is True


def test_realize_native_and_flat():
    c = {(0, WETH): (3000.0, 18, "WETH")}
    # native-out callback: +0.50 WETH from the pool, 0.49 ETH paid to the swapper -> +0.01 ETH = $30, flat
    r = dict(tx="t", ts=0, decoded=True, flows={WETH: str(E18 // 2)}, outputs=[[u.NATIVE, str(49 * E18 // 100), SW]],
             in_usd=1500.0)
    u.realize([r], c, 300, WETH)
    assert abs(r["realized"] - 30.0) < 1e-9 and r["flat"] is True
    # DEX paid native ETH straight to the filler (no log): -0.49 ETH leg -> NOT flat (excluded, not a $1,470 loss)
    r2 = dict(tx="t2", ts=0, decoded=True, flows={}, outputs=[[u.NATIVE, str(49 * E18 // 100), SW]], in_usd=1500.0)
    u.realize([r2], c, 300, WETH)
    assert r2["flat"] is False
    # batch of 2 fills: the tx's realized $ is split by input $ (1:3)
    a = dict(tx="b", ts=0, decoded=True, flows={WETH: str(E18 // 100)}, outputs=[], in_usd=100.0)
    b = dict(tx="b", ts=0, decoded=True, flows={WETH: str(E18 // 100)}, outputs=[], in_usd=300.0)
    u.realize([a, b], c, 300, WETH)
    assert abs(a["realized"] - 7.5) < 1e-9 and abs(b["realized"] - 22.5) < 1e-9


def test_abi_guards():
    # garbage must not decode (dirty address / offsets out of range)
    bad = b"\x00" * 31 + b"\x20" + b"\xff" * 64
    try:
        u.abi_decode(u.SPEC["v2"], bad, 0)
        assert False, "decoded garbage"
    except ValueError:
        pass


def test_sample_per_reactor_and_tail():
    # 2 reactors: A has 1,000 addressable fills, B only 10 -> B must still be sampled; the top-2 |GROSS| of A are TAIL
    import tempfile

    class FakeSrc:
        v2 = False

        def bs_get(self, url):
            return {"items": []}

        def bs_pages(self, url):
            return []

    recs = []
    for i in range(1000):
        recs.append(dict(tx=f"0xa{i:05d}", reactor="A", in_usd=100.0, gross=float(i % 7), phase="open",
                         filler="0xf", tx_from="0xe", outputs=[], ts=0, fills_in_tx=1, outlier=False))
    recs[3]["gross"], recs[9]["gross"] = 50_000.0, -80_000.0          # the tail (|GROSS|), sign does not matter
    recs[5]["gross"], recs[5]["outlier"] = 9e9, True                   # price outlier never counts as tail
    for i in range(10):
        recs.append(dict(tx=f"0xb{i:05d}", reactor="B", in_usd=100.0, gross=1.0, phase="decay",
                         filler="0xf", tx_from="0xe", outputs=[], ts=0, fills_in_tx=1, outlier=False))
    with tempfile.TemporaryDirectory() as d:
        n = u.dex_sample_eth(FakeSrc(), recs, 20, d, lambda *_: None, tail=2)
    tails = sorted(r["tx"] for r in recs if r.get("tail"))
    assert len(tails) == 4, tails                                       # 2 per reactor
    assert {"0xa00003", "0xa00009"} <= set(tails) and "0xa00005" not in tails
    sampled_b = sum(1 for r in recs if r["reactor"] == "B" and r.get("flows") is not None)
    assert sampled_b == 10                                             # all of B (10 < n) despite A's 1,000
    sampled_a = sum(1 for r in recs if r["reactor"] == "A" and r.get("flows") is not None)
    assert sampled_a == 22 and n == 32                                 # A: 2 tail + 20 body (no non-addressable rows)


def test_stable_sample_keeps_days():
    # 2 days x 100 rows; only day 1 rows 0-49 are cached. Any drawn uncached day-1 row is swapped for a cached
    # day-1 row; day-0 rows stay (no cached spare that day) -> same size, same day mix, no duplicates
    import random
    rows = [dict(tx=f"0x{d}{i:03d}", ts=d * 86400 + i) for d in (0, 1) for i in range(100)]
    cache = {f"0x1{i:03d}": {"logs": []} for i in range(50)}
    rng = random.Random(1)
    draw = random.Random(1).sample(rows, 60)
    got = u.stable_sample(rng, rows, 60, cache)
    assert len(got) == 60 and len({r["tx"] for r in got}) == 60
    assert sum(r["ts"] // 86400 for r in got) == sum(r["ts"] // 86400 for r in draw)     # day mix unchanged
    d1 = [r for r in got if r["ts"] // 86400 == 1]
    assert all(r["tx"] in cache for r in d1[:min(len(d1), 50)]) or len(d1) > 50


if __name__ == "__main__":
    n = 0
    for name, fn in list(globals().items()):
        if name.startswith("test_") and callable(fn):
            fn()
            n += 1
    print(f"test_uniswapx_study: {n} tests OK")
