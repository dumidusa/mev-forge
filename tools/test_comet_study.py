#!/usr/bin/env python3
"""Offline tests for tools/comet_study.py: keccak of every topic/selector + decoders and math with hand-made numbers.
Run: python3 tools/test_comet_study.py"""
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import comet_study as c  # noqa: E402
from test_flash_census import keccak256  # noqa: E402  (own keccak code, never skipped)


def k(sig, n=64):
    return "0x" + keccak256(sig.encode()).hex()[:n]


def w(*xs):
    return "0x" + "".join(format(x, "064x") for x in xs)


def test_topics():
    # event signatures from contracts/CometMainInterface.sol (compound-finance/comet main, read 2026-11-22)
    assert c.T_ABSORB_COLL == k("AbsorbCollateral(address,address,address,uint256,uint256)")
    assert c.T_ABSORB_DEBT == k("AbsorbDebt(address,address,uint256,uint256)")
    assert c.T_BUY == k("BuyCollateral(address,address,uint256,uint256)")
    assert c.TOPICS == [c.T_ABSORB_COLL, c.T_ABSORB_DEBT, c.T_BUY]


def test_selectors():
    sigs = {"base_token": "baseToken()", "num_assets": "numAssets()", "asset_info": "getAssetInfo(uint8)",
            "reserves": "getReserves()", "target": "targetReserves()", "coll_reserves": "getCollateralReserves(address)",
            "quote": "quoteCollateral(address,uint256)", "store_front": "storeFrontPriceFactor()",
            "base_feed": "baseTokenPriceFeed()", "get_price": "getPrice(address)", "buy_paused": "isBuyPaused()",
            "points": "liquidatorPoints(address)", "decimals": "decimals()", "symbol": "symbol()",
            "buy_collateral": "buyCollateral(address,uint256,uint256,address)", "absorb": "absorb(address,address[])"}
    assert set(sigs) == set(c.SEL)
    for name, sig in sigs.items():
        assert c.SEL[name] == k(sig, 8), (name, c.SEL[name], k(sig, 8))


def test_known_values():
    # hand-checked against 4byte-style well-known selectors
    assert c.SEL["decimals"] == "0x313ce567" and c.SEL["symbol"] == "0x95d89b41"
    assert c.SEL["reserves"] == "0x0902f1ac"          # same signature as UniswapV2Pair.getReserves()


def test_decode_absorb_coll():
    # absorber 0xaa, borrower 0xbb, asset 0xcc; 2.5 WETH absorbed worth $5,000 (1e8 scale)
    lg = dict(topic1=w(0xaa), topic2=w(0xbb), topic3=w(0xcc), data=w(25 * 10 ** 17, 5000 * 10 ** 8))
    r = c.decode_absorb_coll(lg)
    assert r["absorber"].endswith("aa") and r["borrower"].endswith("bb") and r["asset"].endswith("cc")
    assert r["amount_raw"] == 25 * 10 ** 17 and r["value_raw"] / c.PRICE_SCALE == 5000


def test_decode_absorb_debt_and_buy():
    d = c.decode_absorb_debt(dict(topic1=w(1), topic2=w(2), data=w(4800 * 10 ** 6, 4800 * 10 ** 8)))
    assert d["base_raw"] == 4800 * 10 ** 6 and d["value_raw"] == 4800 * 10 ** 8
    b = c.decode_buy(dict(topic1=w(0xdead), topic2=w(0xcc), data=w(10_000 * 10 ** 6, 5 * 10 ** 18)))
    assert b["buyer"].endswith("dead") and b["asset"].endswith("cc")
    assert b["base_raw"] == 10_000 * 10 ** 6 and b["coll_raw"] == 5 * 10 ** 18


def test_asset_info_decode():
    data = w(3, 0xcc, 0xfeed, 10 ** 18, 825 * 10 ** 15, 895 * 10 ** 15, 95 * 10 ** 16, 10 ** 30)
    ai = c.decode_asset_info(data)
    assert ai["offset"] == 3 and ai["asset"].endswith("cc") and ai["feed"].endswith("feed")
    assert ai["scale"] == 10 ** 18 and ai["liq_factor"] == 95 * 10 ** 16 and ai["supply_cap"] == 10 ** 30
    assert c.decode_asset_info("0x" + "00" * 64) is None     # too short -> None


def test_store_discount_and_quote():
    # storeFront 0.6, liquidationFactor 0.95 -> discount 0.6 x 0.05 = 0.03 (EXACT)
    assert c.store_discount(6 * 10 ** 17, 95 * 10 ** 16) == 3 * 10 ** 16
    # 10,000 USDC (6 dec, price 1e8) for WETH at $2,000 (2000e8): discounted price 1,940 -> 5.154639175257731958 WETH
    q = c.quote_collateral(2000 * 10 ** 8, 10 ** 8, 10_000 * 10 ** 6, 10 ** 18, 10 ** 6, 6 * 10 ** 17, 95 * 10 ** 16)
    assert q == 5154639175257731958, q
    # storeFront 1.0, LF 0.93 -> 7 %
    assert c.store_discount(10 ** 18, 93 * 10 ** 16) == 7 * 10 ** 16


def test_buy_economics():
    # 10,000 USDC at $1.00 -> 5.154639 WETH at market $2,000 = $10,309.28 -> GROSS $309.28, discount 3.0 %
    base_usd, coll_usd, gross, disc = c.buy_economics(10_000, 5.154639175257732, 1.0, 2000.0)
    assert base_usd == 10_000 and abs(coll_usd - 10_309.278350515464) < 1e-6
    assert abs(gross - 309.278350515464) < 1e-6 and abs(disc - 0.03) < 1e-12
    assert c.buy_economics(1, 1, None, 2.0) == (None, None, None, None)


def test_oracle_mismatch():
    # 2026-05-09 rsETH case (OBSERVED): 12,426 rsETH bought for 0.000124 WETH -> discount 100 % vs protocol 2.8 %
    assert c.oracle_mismatch(1.0, 0.028) is True
    assert c.oracle_mismatch(0.0603, 0.06) is False          # normal buy: market discount = protocol discount
    assert c.oracle_mismatch(0.213, 0.15) is False           # COMP 21.3 % vs 15 %: inside +10 pp (5-min price lag)
    assert c.oracle_mismatch(0.26, None) is True             # asset gone: cap 15 % + 10 pp = 25 %
    assert c.oracle_mismatch(-0.11, 0.05) is True            # paid 11 % ABOVE market -> wrong price too
    assert c.oracle_mismatch(None, 0.05) is False


def test_verdict_text():
    assert c.verdict_text(600, 550).startswith("✅")
    assert c.verdict_text(4332, 83).startswith("🟡")          # ETH 365 d: crash months carry the mean
    assert c.verdict_text(400, 900).startswith("❌")


def test_int256():
    assert c.to_int256(5) == 5
    assert c.to_int256((1 << 256) - 7) == -7          # negative reserves -> always open (reserves < target)


def test_link_absorbs_buys():
    A = lambda blk, ts, tx, li=0, asset="x": dict(comet="m", asset=asset, block=blk, ts=ts, tx=tx, log_index=li)
    absorbs = [A(100, 1000, "t1", 1), A(200, 2000, "t2", 1), A(300, 3000, "t3", 1), A(150, 1500, "ty", 0, asset="y")]
    buys = [A(100, 1000, "t1", 5),       # same tx as absorb t1 -> 0 blocks
            A(250, 2500, "b2", 0),       # after t2 -> 50 blocks, 500 s
            A(90, 900, "b0", 0)]         # before any absorb -> None
    c.link_absorbs_buys(absorbs, buys)
    b1, b2, b0 = buys
    assert b1["since_absorb_blocks"] == 0 and b1["same_tx_absorb"] is True
    assert b2["since_absorb_blocks"] == 50 and b2["since_absorb_s"] == 500 and b2["same_tx_absorb"] is False
    assert b0["since_absorb_blocks"] is None
    a1, a2, a3, ay = absorbs
    assert a1["to_buy_blocks"] == 0 and a1["same_tx_buy"] is True   # buy log 5 comes after absorb log 1 in the tx
    assert a2["to_buy_blocks"] == 50 and a2["to_buy_s"] == 500
    assert a3["to_buy_blocks"] is None                              # never bought in the window
    assert ay["to_buy_blocks"] is None                              # asset y has no buy at all (keys stay separate)


def test_share_and_concentration():
    lead, s, n = c.share_table({"a": 60.0, "b": 30.0, "c": 10.0})
    assert lead == "a" and abs(s - 0.6) < 1e-12 and n == 3
    assert c.share_table({}) == (None, None, 0)
    rows = [dict(m="usdc", net=70.0), dict(m="weth", net=30.0), dict(m="weth", net=-50.0)]
    k_, s_ = c.concentration(rows, lambda r: r["m"], "net")       # negatives count 0
    assert k_ == "usdc" and abs(s_ - 0.7) < 1e-12


def test_decode_string():
    abi = "0x" + format(32, "064x") + format(4, "064x") + b"USDC".hex().ljust(64, "0")
    assert c.decode_string(abi) == "USDC"
    assert c.decode_string("0x" + b"MKR".hex().ljust(64, "0")) == "MKR"
    assert c.decode_string("0x") is None


def test_month_days_and_per30():
    # 2026-10-30 00:00 UTC -> 2026-11-10 00:00 UTC: 2 days in Oct, 9 in Nov
    a, b = 1793318400, 1793318400 + 11 * 86400
    md = c.month_days(a, b)
    assert abs(md["2026-10"] - 2) < 1e-9 and abs(md["2026-11"] - 9) < 1e-9
    rows = [dict(ts=a + 86400 * 5, net=90.0), dict(ts=a + 86400 * 6, net=-10.0), dict(ts=a + 3600, net=50.0)]
    m = c.per30_by_month(rows, "net", a, b, min_days=7)
    assert set(m) == {"2026-11"} and abs(m["2026-11"] - 90 * 30 / 9) < 1e-9   # Oct (2 d) dropped, negative = 0


def test_transfer_topic():
    assert c.T_TRANSFER == k("Transfer(address,address,uint256)")
    assert c.WETH_ETH == "0xc02aaa39b223fe8d0a0e5c4f27ead9083c756cc2"


def test_find_block():
    ts = {n: 1000 + 12 * n for n in range(0, 1001)}        # 12 s blocks
    assert c.find_block(ts.__getitem__, 1000 + 12 * 400, 0, 1000) == 400
    assert c.find_block(ts.__getitem__, 1000 + 12 * 400 + 1, 0, 1000) == 401


def test_markets_table():
    # every comet address is 20 bytes lower-case; roots.json: Base usdbc and Arbitrum usdc share one address (OBSERVED)
    for chain, mk in c.MARKETS.items():
        assert chain in c.CHAINS
        for name, a in mk.items():
            assert a.startswith("0x") and len(a) == 42 and a == a.lower(), (chain, name)
    assert c.MARKETS["base"]["usdbc"] == c.MARKETS["arbitrum"]["usdc"]
    assert sum(len(v) for v in c.MARKETS.values()) == 28      # roots.json files on main, 2026-11-22


if __name__ == "__main__":
    n = 0
    for name, f in list(globals().items()):
        if name.startswith("test_") and callable(f):
            f()
            n += 1
    print(f"test_comet_study: {n} tests OK")
