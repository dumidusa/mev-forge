#!/usr/bin/env python3
"""offline tests for arb_token_check (hand-computed numbers, no network)"""
import json
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import arb_token_check as c  # noqa: E402


class A:
    max_diff, min_conf, max_profit_share, min_liq = 0.25, 0.9, 0.10, 50_000


def test_verdict():
    ok_ll = dict(price=1.00, confidence=0.99)
    v = c.verdict(ok_ll, dict(price=1.10, liq=1_000_000), 5_000, A)        # 10 % diff, profit 0.5 % of liq
    assert v == ([], False), v
    v = c.verdict(ok_ll, dict(price=2.00, liq=1_000_000), 5_000, A)        # llama/dex - 1 = -50 %
    assert v[1] and v[0] == ["PRICE_DIFF 50%"], v
    v = c.verdict(ok_ll, None, 5_000, A)
    assert v == (["NO_DEX_PRICE"], True), v
    assert c.verdict(ok_ll, None, 5_000, A, dex_checked=False) == ([], False)   # GeckoTerminal down: no verdict from it
    v = c.verdict(dict(price=1.0, confidence=0.5), dict(price=1.0, liq=1_000_000), 0, A)
    assert v == (["LOW_CONF 0.50"], True), v
    v = c.verdict(dict(price=1.0, confidence=None), dict(price=1.0, liq=1_000_000), 0, A)  # no confidence sent
    assert v == ([], False), v
    v = c.verdict(ok_ll, dict(price=1.0, liq=100_000), 20_000, A)          # 20k/d profit on 100k liquidity
    assert v == (["PROFIT 20% OF LIQ"], True), v
    v = c.verdict(None, dict(price=0.02, liq=3_000_000), 0, A)             # GROW: DEX yes, DefiLlama no
    assert v == (["UNPRICED (valued $0 in study 06)"], False), v
    assert c.verdict(None, None, 0, A)[1]                                  # neither source: suspect
    v = c.verdict(ok_ll, dict(price=1.0, liq=20_000), 100, A)              # small but real
    assert v == (["THIN"], False), v


def test_profit_per_token_and_without():
    T, U = "0xaaa", "0xbbb"
    arbs = [dict(net_usd="100", tokens=f"{T} {U}", profit_raw=json.dumps({T: str(5 * 10**18)})),
            dict(net_usd="40", tokens=f"{U}", profit_raw=json.dumps({U: str(2 * 10**6)})),
            dict(net_usd="10", tokens=f"{T} {U}", profit_raw=json.dumps({U: str(1 * 10**6)})),
            dict(net_usd="-3", tokens="", profit_raw="not json")]
    amt, n = c.profit_per_token(arbs, {T: 18, U: 6})
    assert amt == {T: 5.0, U: 3.0} and n == {T: 1, U: 2}, (amt, n)
    tot, paid, touch = c.without(arbs, {T})
    assert (tot, paid, touch) == (147.0, 47.0, 37.0), (tot, paid, touch)   # paid: drops row 1 · touch: rows 1 + 3


def test_r9_without():
    T = "0xaaa"
    rows = [dict(tx="0x1", cls="BACKRUN-NEXT", profit_usd=1000.0, tip_usd=10.0, prio_gwei=0.1, bot="b1"),
            dict(tx="0x2", cls="BACKRUN-NEXT", profit_usd=500.0, tip_usd=5.0, prio_gwei=0.1, bot="b2")]
    k_all, k_clean, dropped = c.r9_without(rows, {"0x1": {T}}, {T}, 1.0)
    # all: 1,500 $/d x30 = 45,000; tip p50 = 1 % -> 5 % share keeps 45,000 x 0.05 x 0.99 = 2,227.5
    assert round(k_all[0.05], 1) == 2227.5 and dropped == 1, k_all
    # clean: 500 x30 = 15,000 x 0.05 x 0.99 = 742.5
    assert round(k_clean[0.05], 1) == 742.5, k_clean


def test_sources_parse():
    ll = c.llama("base", ["0xaaa"], opener=lambda u: {"coins": {"base:0xAAA": {"price": 2.5, "decimals": 6, "symbol": "X",
                                                                               "confidence": 0.95}}})
    assert ll == {"0xaaa": dict(price=2.5, decimals=6, symbol="X", confidence=0.95)}, ll
    g = c.gecko("base", "0xaaa", opener=lambda u: {"data": {"attributes": {"price_usd": "2.4", "total_reserve_in_usd": "123456.7",
                                                                            "volume_usd": {"h24": "999"}, "symbol": "X", "name": "Ex"}}})
    assert g == dict(price=2.4, liq=123456.7, vol24=999.0, symbol="X", name="Ex"), g
    assert c.gecko("base", "0xaaa", opener=lambda u: {"errors": [{"status": "404"}]}) is None


if __name__ == "__main__":
    for name, fn in list(globals().items()):
        if name.startswith("test_"):
            fn()
            print("ok", name)
