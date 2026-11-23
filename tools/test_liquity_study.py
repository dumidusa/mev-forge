#!/usr/bin/env python3
"""Offline tests for tools/liquity_study.py: keccak of every topic/selector + decoders and reward math with
hand-computed numbers (no network). Run: python3 tools/test_liquity_study.py"""
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liquity_study as L  # noqa: E402
from test_flash_census import keccak256  # noqa: E402  (own keccak code, never skipped)


def k(sig, n=64):
    return "0x" + keccak256(sig.encode()).hex()[:n]


def w(*xs):
    """ABI words (uint256 / two's complement int256) -> data hex"""
    return "0x" + "".join(format(x % (1 << 256), "064x") for x in xs)


def test_topics():
    assert L.T_LIQUIDATION == k("Liquidation(uint256,uint256,uint256,uint256,uint256,uint256,uint256,uint256,uint256,uint256)")
    assert L.T_TROVE_OP == k("TroveOperation(uint256,uint8,uint256,uint256,uint256,int256,uint256,int256)")
    assert L.T_REDEMPTION == k("Redemption(uint256,uint256,uint256,uint256,uint256,uint256)")
    assert L.T_ANSWER == k("AnswerUpdated(int256,uint256,uint256)")
    assert L.T_TRANSFER == k("Transfer(address,address,uint256)")


def test_selectors():
    sigs = {"coll_registry": "collateralRegistryAddress()", "total_colls": "totalCollaterals()",
            "get_tm": "getTroveManager(uint256)", "get_token": "getToken(uint256)", "trove_count": "getTroveIdsCount()",
            "trove_at": "getTroveFromTroveIdsArray(uint256)", "latest_trove": "getLatestTroveData(uint256)",
            "last_good": "lastGoodPrice()", "mcr": "MCR()", "bo": "borrowerOperations()", "sp": "stabilityPool()",
            "coll_token": "collToken()", "eth_usd": "ethUsdOracle()", "aggregator": "aggregator()",
            "phase_id": "phaseId()", "phase_agg": "phaseAggregators(uint16)", "symbol": "symbol()",
            "batch_liq": "batchLiquidateTroves(uint256[])", "sp_deposits": "getTotalBoldDeposits()",
            "decimals": "decimals()"}
    for key, sig in sigs.items():
        assert L.SEL[key] == k(sig, 8), (key, sig, k(sig, 8))
    assert k("boldToken()", 8) == "0x630afce5"        # used inline in discover()


def test_decode_liquidation():
    # one WETH trove: debt 10,000 BOLD fully offset by the SP, coll 6 WETH, price $1,800
    #   collGasComp = 6 / 200 = 0.03 ; collToOffset = 5.97 ; maxSeized = 10,000 * 1.05 / 1,800 = 5.8333.. -> surplus
    price = 1800 * 10 ** 18
    coll_gas = 3 * 10 ** 16
    seized = 10_000 * 10 ** 18 * (10 ** 18 + 5 * 10 ** 16) // price          # 5.833333333333333333 WETH
    surplus = 6 * 10 ** 18 - coll_gas - seized
    data = w(10_000 * 10 ** 18, 0, 375 * 10 ** 14, coll_gas, seized, 0, surplus, 0, 0, price)
    lq = L.decode_liquidation(data)
    assert lq["gas_comp"] == 375 * 10 ** 14 and lq["price"] == price and lq["coll_sp"] == seized
    v = L.liq_values(lq)
    assert v["debt"] == 10_000 * 10 ** 18 and v["coll"] == 6 * 10 ** 18
    assert abs(v["coll_usd"] - 10_800) < 1e-6 and abs(v["debt_usd"] - 10_000) < 1e-9
    assert abs(v["coll_gas_usd"] - 54.0) < 1e-9                              # 0.03 WETH x $1,800
    assert abs(L.implied_coll_divisor(lq) - 200) < 1e-9                       # (0.03 + 5.8333 + 0.1367) / 0.03
    assert L.decode_liquidation(w(1, 2, 3)) is None


def test_implied_divisor_none_on_redistribution():
    lq = L.decode_liquidation(w(5, 7, 0, 1, 1, 1, 0, 0, 0, 10 ** 18))
    assert L.implied_coll_divisor(lq) is None


def test_trove_op():
    # trove id 0xabc liquidated: debtChange -10,000e18, collChange -6e18 (signed int256)
    data = w(5, 0, 0, 0, -10_000 * 10 ** 18, 0, -6 * 10 ** 18)
    o = L.decode_trove_op("0x" + format(0xABC, "064x"), data)
    assert o["trove"] == 0xABC and o["op"] == L.OP_LIQUIDATE == 5
    assert o["debt_change"] == -10_000 * 10 ** 18 and o["coll_change"] == -6 * 10 ** 18


def test_latest_trove():
    r = L.decode_latest_trove(w(2_500 * 10 ** 18, 2 * 10 ** 18, 0, 0, 0, 0, 6 * 10 ** 16, 0, 0, 0))
    assert r == dict(debt=2_500 * 10 ** 18, coll=2 * 10 ** 18, rate=6 * 10 ** 16)


def test_threshold_and_crossing():
    # debt 10,000, coll 6, MCR 110 % -> p* = 10,000 * 1.1 / 6 = 1,833.33
    p = L.threshold_price(10_000 * 10 ** 18, 6 * 10 ** 18, 110 * 10 ** 16)
    assert abs(p / 1e18 - 1833.3333333) < 1e-6
    ups = [(100, 1000, 1900e18), (110, 1120, 1830e18), (115, 1180, 1820e18), (120, 1240, 1840e18),
           (130, 1360, 1825e18)]
    assert L.crossing(ups, 112, p) == (110, 1120)    # crossed at 110, still below at 112
    assert L.crossing(ups, 118, p) == (110, 1120)    # 110 and 115 both below -> run starts at 110
    assert L.crossing(ups, 125, p) == ("above", None)  # 120 back above: not driven by this feed
    assert L.crossing(ups, 131, p) == (130, 1360)    # new run
    assert L.crossing(ups, 50, p) == (None, None)    # no data before
    assert L.crossing([(1, 1, 1000e18)], 5, p) == (None, None)  # below since data start: unknown


def test_reward_for_trove():
    # 6 WETH coll at $1,800 + 0.0375 WETH gas comp at $1,800 -> 54 + 67.5 = $121.5
    r = L.reward_for_trove(6 * 10 ** 18, 1800 * 10 ** 18, 1800)
    assert abs(r - 121.5) < 1e-9
    # cap: 1,000 WETH -> coll gas = min(5, 2) = 2 WETH -> 3,600 + 67.5
    r = L.reward_for_trove(1000 * 10 ** 18, 1800 * 10 ** 18, 1800)
    assert abs(r - 3667.5) < 1e-9


def test_s256_and_constants():
    assert L.s256((1 << 256) - 1) == -1 and L.s256(5) == 5
    assert L.BOLD_CONST["ETH_GAS_COMPENSATION"] == 0.0375e18 and L.BOLD_CONST["COLL_GAS_COMPENSATION_DIVISOR"] == 200


def test_monthly():
    tx = dict(fork="BOLD", branch="WETH", month="2026-10", troves=2, debt_usd=100.0, coll_usd=120.0, reward_usd=10.0,
              gas_usd=2.0, net_usd=8.0)
    m = L.monthly_rows([tx, dict(tx, gas_usd=None, net_usd=None)], [])
    assert m == [dict(fork="BOLD", branch="WETH", month="2026-10", txs=2, troves=4, debt_usd=200.0, coll_usd=240.0,
                      reward_usd=20.0, gas_usd=2.0, net_usd=8.0)]


if __name__ == "__main__":
    n = 0
    for name, fn in list(globals().items()):
        if name.startswith("test_") and callable(fn):
            fn()
            n += 1
    print(f"OK {n} tests")
