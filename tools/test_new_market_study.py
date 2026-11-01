#!/usr/bin/env python3
"""Offline tests for new_market_study.py (hand-made logs, no network)."""
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import new_market_study as nm  # noqa: E402

W = lambda v: f"{v:064x}"
LOAN, COLL, ORA, IRM = "0x" + "1" * 40, "0x" + "2" * 40, "0x" + "3" * 40, "0x" + "4" * 40


def test_keccak():
    try:
        from Crypto.Hash import keccak
    except ImportError:
        print("  (pycryptodome missing: skipped)")
        return
    k = lambda s: "0x" + keccak.new(digest_bits=256, data=s.encode()).hexdigest()
    assert nm.T_CREATE == k("CreateMarket(bytes32,(address,address,address,address,uint256))")
    assert nm.T_LIQ == k("Liquidate(bytes32,address,address,uint256,uint256,uint256,uint256,uint256)")
    assert nm.SEL_PARAMS == k("idToMarketParams(bytes32)")[:10], k("idToMarketParams(bytes32)")[:10]


def test_parse():
    mid = "0x" + "ab" * 32
    c = nm.parse_create({"topics": [nm.T_CREATE, mid], "blockNumber": "0x10",
                         "data": "0x" + W(int(LOAN, 16)) + W(int(COLL, 16)) + W(int(ORA, 16)) + W(int(IRM, 16)) + W(860 * 10**15)})
    assert c == dict(id=mid, loan=LOAN, coll=COLL, oracle=ORA, irm=IRM, lltv=0.86, block=16), c
    t = lambda a: "0x" + "0" * 24 + a[2:]
    q = nm.parse_liq({"topics": [nm.T_LIQ, mid, t("0x" + "c" * 40), t("0x" + "d" * 40)], "blockNumber": "0x20",
                      "transactionHash": "0xAA", "data": "0x" + W(1000) + W(7) + W(2000) + W(0) + W(0)})
    assert q["caller"] == "0x" + "c" * 40 and q["repaid"] == 1000 and q["seized"] == 2000 and q["block"] == 32 and q["tx"] == "0xaa"
    assert nm.parse_liq({"topics": [nm.T_LIQ], "data": "0x"}) is None


def test_gross_bucket_concentration():
    # repaid 1,000 USDC (6 dec, $1); seized 0.5 WETH (18 dec, $2,100) = $1,050 -> GROSS $50
    mk = dict(loan=LOAN, coll=COLL)
    px = {LOAN: (1.0, 6, "USDC"), COLL: (2100.0, 18, "WETH")}
    g = nm.gross_usd(dict(repaid=1000 * 10**6, seized=5 * 10**17), mk, px)
    assert abs(g - 50.0) < 1e-9
    assert nm.gross_usd(dict(repaid=1, seized=1), mk, {LOAN: px[LOAN]}) is None       # no collateral price
    assert nm.bucket(3600) == "< 1 day" and nm.bucket(3 * 86400) == "1-7 days" and nm.bucket(10 * 86400) == "7-30 days"
    assert nm.bucket(40 * 86400) == "> 30 days"
    c = nm.concentration([dict(caller="a", gross_usd=30.0), dict(caller="a", gross_usd=10.0), dict(caller="b", gross_usd=10.0)])
    assert c["winners"] == 2 and abs(c["top_share"] - 0.8) < 1e-9 and c["p50"] == 10.0 and c["gross"] == 50.0


if __name__ == "__main__":
    for name, fn in list(globals().items()):
        if name.startswith("test_"):
            fn()
            print("ok", name)
