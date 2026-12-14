#!/usr/bin/env python3
"""Offline tests for eth_bundle_liq.py (idea E): hand-computed numbers, keccak pins, no network.
Run: python3 tools/test_eth_bundle_liq.py"""
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import eth_bundle_liq as e  # noqa: E402


# ---------------------------------------------------------------- keccak-256 (own code: the check never gets skipped)
def keccak256(data):
    rc = [0x0000000000000001, 0x0000000000008082, 0x800000000000808A, 0x8000000080008000, 0x000000000000808B, 0x0000000080000001,
          0x8000000080008081, 0x8000000000008009, 0x000000000000008A, 0x0000000000000088, 0x0000000080008009, 0x000000008000000A,
          0x000000008000808B, 0x800000000000008B, 0x8000000000008089, 0x8000000000008003, 0x8000000000008002, 0x8000000000000080,
          0x000000000000800A, 0x800000008000000A, 0x8000000080008081, 0x8000000000008080, 0x0000000080000001, 0x8000000080008008]
    rot = [[0, 36, 3, 41, 18], [1, 44, 10, 45, 2], [62, 6, 43, 15, 61], [28, 55, 25, 21, 56], [27, 20, 39, 8, 14]]
    mask = (1 << 64) - 1

    def rol(v, n):
        return ((v << n) | (v >> (64 - n))) & mask if n else v

    rate = 136
    p = bytearray(data)
    p.append(0x01)
    while len(p) % rate:
        p.append(0)
    p[-1] |= 0x80
    A = [[0] * 5 for _ in range(5)]
    for off in range(0, len(p), rate):
        for i in range(rate // 8):
            A[i % 5][i // 5] ^= int.from_bytes(p[off + 8 * i: off + 8 * i + 8], "little")
        for c in rc:
            C = [A[x][0] ^ A[x][1] ^ A[x][2] ^ A[x][3] ^ A[x][4] for x in range(5)]
            D = [C[(x - 1) % 5] ^ rol(C[(x + 1) % 5], 1) for x in range(5)]
            A = [[A[x][y] ^ D[x] for y in range(5)] for x in range(5)]
            B = [[0] * 5 for _ in range(5)]
            for x in range(5):
                for y in range(5):
                    B[y][(2 * x + 3 * y) % 5] = rol(A[x][y], rot[x][y])
            A = [[B[x][y] ^ ((~B[(x + 1) % 5][y]) & B[(x + 2) % 5][y]) for y in range(5)] for x in range(5)]
            A[0][0] ^= c
    return b"".join(A[i % 5][i // 5].to_bytes(8, "little") for i in range(4))


def topic(sig):
    return "0x" + keccak256(sig.encode()).hex()


def test_keccak_pins():
    assert topic("") == "0xc5d2460186f7233c927e7db2dcc703c0e500b653ca82273b7bfad8045d85a470"   # known empty-string hash
    assert e.T_AAVE == topic("LiquidationCall(address,address,address,uint256,uint256,address,bool)")
    assert e.T_MORPHO == topic("Liquidate(bytes32,address,address,uint256,uint256,uint256,uint256,uint256)")
    assert e.T_SECONDARY == topic("SecondaryRoundIdUpdated(uint32)")
    assert e.T_ANSWER == topic("AnswerUpdated(int256,uint256,uint256)")
    assert e.T_NEWTX == topic("NewTransmission(uint32,int192,address,uint32,int192[],bytes,int192,bytes32,uint40)")
    assert e.SEL_ID_TO_PARAMS == topic("idToMarketParams(bytes32)")[:10]
    assert e.SEL_DECIMALS == topic("decimals()")[:10] and e.SEL_SYMBOL == topic("symbol()")[:10]


def test_morpho_lif():
    # LLTV 86 %: 1 / (1 - 0.3 x 0.14) = 1 / 0.958 = 1.0438413...
    assert abs(e.morpho_lif(86 * 10 ** 16) / 1e18 - 1.0438413361) < 1e-9
    # LLTV 94.5 %: 1 / (1 - 0.3 x 0.055) = 1 / 0.9835 = 1.016776817...
    assert abs(e.morpho_lif(945 * 10 ** 15) / 1e18 - 1.0167768175) < 1e-9
    # LLTV 50 %: 1 / 0.85 = 1.176 -> capped at 1.15
    assert e.morpho_lif(5 * 10 ** 17) == 115 * 10 ** 16


def test_classify():
    A, L = "0xaa", "0xbb"
    # real shape, block 26,467,682 (OBSERVED 2026-11-22): tx 4 = SVR update (3 logs), tx 5 = the liquidation
    svr = [(4, 10, A, e.T_SECONDARY), (4, 11, A, e.T_NEWTX), (4, 12, A, e.T_ANSWER)]
    assert e.classify(5, 40, L, svr) == ("SVR_BUNDLE", 4)
    # update 149 txs before (block 26,465,919 shape) -> not a backrun of it
    assert e.classify(175, 900, L, [(26, 3, A, e.T_SECONDARY)]) == ("SVR_SAMEBLOCK", 26)
    # the price written inside the liq tx itself (Atlas style)
    assert e.classify(7, 30, L, [(7, 20, L, e.T_SECONDARY)]) == ("SVR_INTX", 7)
    # public update earlier in the block, no SVR
    assert e.classify(50, 300, L, [(10, 5, A, e.T_ANSWER)]) == ("PUBLIC_SAMEBLOCK", None)
    # update AFTER the liq does not count; nothing before -> later
    assert e.classify(50, 300, L, [(60, 400, A, e.T_ANSWER), (61, 401, A, e.T_SECONDARY)]) == ("PUBLIC_LATER", None)
    assert e.classify(3, 5, L, []) == ("PUBLIC_LATER", None)
    # gap: update 4 txs before with gap 3 = not a bundle
    assert e.classify(8, 50, L, [(4, 1, A, e.T_SECONDARY)], gap=3) == ("SVR_SAMEBLOCK", 4)


def test_gross():
    # Aave: repaid 1,000 USDC (6 dec, $1), seized 0.5 WETH (18 dec, $2,100) -> $1,050 - $1,000 = $50, 5 %
    g, f = e.gross_aave(5 * 10 ** 17, 1000 * 10 ** 6, 18, 6, 2100.0, 1.0)
    assert abs(g - 50) < 1e-9 and abs(f - 0.05) < 1e-12
    # Morpho: repaid 2,000 USDC at LIF 1.05 -> $100
    assert abs(e.gross_morpho(2000 * 10 ** 6, 6, 1.0, 105 * 10 ** 16) - 100) < 1e-9


def test_split_net_pct():
    assert e.split(10, [1, 3]) == [2.5, 7.5]
    assert e.split(10, [0, 0]) == [5, 5]
    # 100 x 0.97 - 20 x 1.05 - 450k gas x 10 gwei x $2,000 = 97 - 21 - 9 = 67
    assert abs(e.net_us(100, 20, 10 * 10 ** 9, 2000, 0.97, 0.05, 450_000) - 67) < 1e-9
    assert e.pct([1, 2, 3, 4, 5], 0.5) == 3 and e.pct([], 0.5) == 0


def test_coinbase_sum():
    miner = "0x4838B106FCe9647Bdf1E7877BF73cE8B0BAD5f97"
    items = [dict(to=dict(hash=miner), value="5", type="call"),
             dict(to=dict(hash=miner.lower()), value="7", type="delegatecall"),   # no ETH moves in a delegatecall
             dict(to=dict(hash=miner), value="3", type="call", success=False),    # failed call: reverted
             dict(to=dict(hash="0x0000000000000000000000000000000000000001"), value="9", type="call"),
             dict(to=None, value="11", type="create")]
    assert e.internal_coinbase_wei(items, miner) == 5


def test_decode():
    w = lambda v: f"{v:064x}"
    t_addr = lambda a: "0x" + a[2:].rjust(64, "0")
    coll, debt, user, bot = "0x" + "11" * 20, "0x" + "22" * 20, "0x" + "33" * 20, "0x" + "44" * 20
    lg = dict(address="0x87870bca3f3fd6335c3f4ce8392d69350b4fa4e2",
              topics=[e.T_AAVE, t_addr(coll), t_addr(debt), t_addr(user)],
              data="0x" + w(1000) + w(2000) + w(int(bot, 16)) + w(0))
    d = e.decode(lg)
    assert d["venue"] == "aave_core" and d["coll"] == coll and d["debt"] == debt and d["borrower"] == user
    assert d["repaid"] == 1000 and d["seized"] == 2000 and d["liquidator"] == bot
    mid = "0x" + "ab" * 32
    lg = dict(address=e.MORPHO, topics=[e.T_MORPHO, mid, t_addr(bot), t_addr(user)],
              data="0x" + w(500) + w(480) + w(530) + w(0) + w(0))
    d = e.decode(lg)
    assert d["venue"] == "morpho" and d["market"] == mid and d["liquidator"] == bot
    assert d["repaid"] == 500 and d["seized"] == 530 and d["bad_debt"] == 0
    # wrong topic for the venue -> None
    assert e.decode(dict(lg, topics=[e.T_AAVE] + lg["topics"][1:])) is None


if __name__ == "__main__":
    n = 0
    for name, fn in sorted(globals().items()):
        if name.startswith("test_") and callable(fn):
            fn()
            n += 1
    print(f"test_eth_bundle_liq: {n} tests OK")
