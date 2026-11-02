#!/usr/bin/env python3
"""Offline tests for liq_stage1.py (no network).  Run:  python3 tools/test_liq_stage1.py"""
import io
import os
import sys
import types
import unittest
from contextlib import redirect_stdout

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liq_stage1 as s1  # noqa: E402

E18, E6 = 10 ** 18, 10 ** 6
A = lambda n: "0x" + f"{n:040x}"  # noqa: E731
USDC, WETH = A(0xA1), A(0xA2)


def word(v):
    return f"{v:064x}"


def ret(*vals):
    return "0x" + "".join(word(v if isinstance(v, int) else int(v, 16)) for v in vals)


def sym_ret(sym):
    b = sym.encode().hex().ljust(64, "0")
    return "0x" + word(32) + word(len(sym)) + b


class FakeRPC:
    """eth_call answers keyed by (to, calldata); same answer at every block unless keyed with a block."""

    def __init__(self):
        self.answers, self.calls, self.storage = {}, 0, {}

    def on(self, to, data, value, block=None):
        self.answers[(to.lower(), data.lower(), block)] = value

    def call(self, method, params):
        self.calls += 1
        if method == "eth_getStorageAt":
            return self.storage.get((params[0].lower(), params[1]), "0x" + "0" * 64)
        assert method == "eth_call", method
        to, data, blk = params[0]["to"].lower(), params[0]["data"].lower(), params[1]
        for key in ((to, data, blk), (to, data, None)):
            if key in self.answers:
                return self.answers[key]
        raise s1.m.RPCError("execution reverted")


def tokens(rpc):
    for t, sym, dec in ((USDC, "USDC", 6), (WETH, "WETH", 18)):
        rpc.on(t, "0x313ce567", ret(dec))
        rpc.on(t, "0x95d89b41", sym_ret(sym))


class FakeUSD:
    def eth(self, ts):
        return 3000.0

    def token(self, chain, addr, sym, ts):
        return 1.0 if sym == "USDC" else None


def ev(**kw):
    base = dict(block=100, ts=1_780_000_000, log=1, tx="0xt", txi=3, gas_wei=10 ** 14, prio_gwei=0.01,
                eoa="0xe", to="0xbot", bot="0xbot")
    base.update(kw)
    return base


class TestDecode(unittest.TestCase):
    def test_aave(self):
        lg = {"address": A(0xAA), "block_number": 5, "log_index": "0x2", "transaction_hash": "0xAB",
              "topic1": "0x" + word(int(WETH, 16)), "topic2": "0x" + word(int(USDC, 16)), "topic3": "0x" + word(7),
              "data": ret(1000 * E6, 35 * E18 // 100, int(A(0xB0), 16), 0)}
        e = s1.decode("aave", lg)
        self.assertEqual((e["collateral"], e["debt"], e["repaid"], e["seized"], e["bot"], e["log"]),
                         (WETH, USDC, 1000 * E6, 35 * E18 // 100, A(0xB0), 2))

    def test_compv2(self):
        lg = {"address": A(0xC1), "block_number": 5, "log_index": 0, "transaction_hash": "0x1",
              "data": ret(int(A(0xB0), 16), int(A(0x77), 16), 500, int(A(0xC2), 16), 999)}
        e = s1.decode("compv2", lg)
        self.assertEqual((e["debt"], e["collateral"], e["repaid"], e["seized"], e["bot"], e["borrower"]),
                         (A(0xC1), A(0xC2), 500, 999, A(0xB0), A(0x77)))

    def test_morpho_and_comet(self):
        mid = "0x" + "ab" * 32
        e = s1.decode("morpho", {"address": A(0xBB), "block_number": 1, "log_index": 0, "transaction_hash": "0x1",
                                 "topic1": mid, "topic2": "0x" + word(int(A(0xB0), 16)), "topic3": "0x" + word(9),
                                 "data": ret(10, 11, 12, 13, 14)})
        self.assertEqual((e["market_id"], e["bot"], e["repaid"], e["seized"], e["bad_debt"]), (mid, A(0xB0), 10, 12, 13))
        c = s1.decode("comet", {"address": A(0xCC), "block_number": 1, "log_index": 0, "transaction_hash": "0x1",
                                "topic1": "0x" + word(int(A(0xB0), 16)), "topic2": "0x" + word(int(WETH, 16)),
                                "data": ret(7, 8)})
        self.assertEqual((c["bot"], c["collateral"], c["repaid"], c["seized"]), (A(0xB0), WETH, 7, 8))

    def test_euler_and_fluid(self):
        lg = {"address": A(0xE1), "block_number": 5, "log_index": 3, "transaction_hash": "0x1",
              "topic1": "0x" + word(int(A(0xB0), 16)), "topic2": "0x" + word(int(A(0x77), 16)),
              "data": ret(int(A(0xE2), 16), 1000 * E6, 33 * E18 // 100)}
        e = s1.decode("euler", lg)
        self.assertEqual((e["bot"], e["borrower"], e["collateral"], e["debt"], e["repaid"], e["seized"]),
                         (A(0xB0), A(0x77), A(0xE2), A(0xE1), 1000 * E6, 33 * E18 // 100))
        f = s1.decode("fluid", {"address": A(0xF5), "block_number": 5, "log_index": 1, "transaction_hash": "0x1",
                                "data": ret(int(A(0xB0), 16), 35 * E18 // 100, 1000 * E6, int(A(0xB0), 16))})
        self.assertEqual((f["bot"], f["seized"], f["repaid"], f["venue"]), (A(0xB0), 35 * E18 // 100, 1000 * E6, A(0xF5)))
        self.assertIsNone(s1.decode("euler", dict(lg, topic2=None)))
        self.assertEqual(s1.TOPICS[s1.T_EULER], "euler")
        self.assertEqual(s1.TOPICS[s1.T_FLUID], "fluid")

    def test_silo_and_dolomite_decode_and_topics(self):
        try:
            from Crypto.Hash import keccak
        except ImportError:
            self.skipTest("pycryptodome not installed")
        k = lambda sig: "0x" + keccak.new(digest_bits=256, data=sig.encode()).hexdigest()
        BU = "((bool,uint256),(bool,uint128))"
        self.assertEqual(s1.T_SILO, k("LiquidationCall(address,address,address,uint256,uint256,bool)"))
        self.assertEqual(s1.T_DOLOMITE, k(f"LogLiquidate(address,uint256,address,uint256,uint256,uint256,{BU},{BU},{BU},{BU})"))
        for name, sig in (("config", "config()"), ("getSilos", "getSilos()"), ("getConfig", "getConfig(address)"),
                          ("quote", "quote(uint256,address)"), ("quoteToken", "quoteToken()"),
                          ("getMarketPrice", "getMarketPrice(uint256)"),
                          ("getMarketTokenAddress", "getMarketTokenAddress(uint256)")):
            self.assertEqual(s1.SEL[name], k(sig)[:10], name)
        t = lambda n: "0x" + word(int(A(n), 16))
        e = s1.decode("silo", {"address": A(0x50), "block_number": 5, "log_index": 1, "transaction_hash": "0x1",
                               "topic1": t(0xB0), "topic2": t(0xD1), "topic3": t(0x77), "data": ret(1000 * E6, 35 * E18 // 100, 0)})
        self.assertEqual((e["bot"], e["debt_silo"], e["borrower"], e["repaid"], e["seized"]),
                         (A(0xB0), A(0xD1), A(0x77), 1000 * E6, 35 * E18 // 100))
        # Dolomite: solid (liquidator) gets +0.35 WETH held, pays -1000 USDC owed; liquid side mirrors it
        data = ret(0, 0, 0, 2, 1, 35 * E18 // 100, 1, 0, 0, 1000 * E6, 0, 0, 0, 35 * E18 // 100, 1, 5, 1, 1000 * E6, 0, 0)
        d = s1.decode("dolomite", {"address": A(0xD0), "block_number": 5, "log_index": 1, "transaction_hash": "0x1",
                                   "topic1": t(0xB0), "topic2": t(0x77), "data": data})
        self.assertEqual((d["bot"], d["borrower"], d["held_market"], d["owed_market"], d["seized"], d["repaid"]),
                         (A(0xB0), A(0x77), 0, 2, 35 * E18 // 100, 1000 * E6))
        self.assertIsNone(s1.decode("dolomite", dict({"address": A(0xD0), "block_number": 5, "log_index": 1,
                                                       "transaction_hash": "0x1", "topic1": t(0xB0), "topic2": t(0x77)},
                                                      data=ret(1, 2, 3))))

    def test_liquity2_topic_and_decode(self):
        try:
            from Crypto.Hash import keccak
        except ImportError:
            self.skipTest("pycryptodome not installed")
        k = lambda sig: "0x" + keccak.new(digest_bits=256, data=sig.encode()).hexdigest()
        self.assertEqual(s1.T_LIQUITY2, k("Liquidation(" + ",".join(["uint256"] * 10) + ")"))
        self.assertEqual(s1.SEL["activePool"], k("activePool()")[:10])
        self.assertEqual(s1.SEL["collToken"], k("collToken()")[:10])
        self.assertEqual(s1.TOPICS[s1.T_LIQUITY2], "liquity2")
        vals = [5000 * E18, 0, 375 * E18 // 10000, 5 * E18 // 100, 995 * E18 // 100, 0, 0, 1, 1, 2000 * E18]
        lg = dict(block_number="0x10", log_index="0x1", transaction_hash="0xT", address=A(0x77), topic0=s1.T_LIQUITY2,
                  data="0x" + "".join(word(v) for v in vals))
        e = s1.decode("liquity2", lg)
        self.assertEqual((e["eth_gas"], e["coll_gas"], e["price"], e["repaid"]), (vals[2], vals[3], vals[9], 0))
        self.assertIsNone(s1.decode("liquity2", dict(lg, data="0x" + word(1))))

    def test_malformed_is_skipped(self):
        self.assertIsNone(s1.decode("aave", {"address": A(1), "block_number": 1, "log_index": 0,
                                             "transaction_hash": "0x1", "data": "0x"}))


class TestValuation(unittest.TestCase):
    """Every case: repay 1000 USDC, receive collateral worth ~$1050 -> bonus ~$50."""

    def setUp(self):
        self.rpc = FakeRPC()
        tokens(self.rpc)
        self.v = s1.Valuer(self.rpc, "base", FakeUSD())

    def aave_setup(self, usd_oracle=True):
        pool, prov, orc = A(0xAA), A(0xAB), A(0xAC)
        self.rpc.on(pool, s1.SEL["ADDRESSES_PROVIDER"], ret(int(prov, 16)))
        self.rpc.on(prov, s1.SEL["getPriceOracle"], ret(int(orc, 16)))
        if usd_oracle:
            self.rpc.on(orc, s1.SEL["BASE_CURRENCY_UNIT"], ret(10 ** 8))
            self.rpc.on(orc, s1.SEL["getAssetPrice"] + s1.w32(WETH), ret(3000 * 10 ** 8))
            self.rpc.on(orc, s1.SEL["getAssetPrice"] + s1.w32(USDC), ret(10 ** 8))
        else:  # Aave V2 style: prices in ETH, 18 decimals, no BASE_CURRENCY_UNIT
            self.rpc.on(orc, s1.SEL["getAssetPrice"] + s1.w32(WETH), ret(E18))
            self.rpc.on(orc, s1.SEL["getAssetPrice"] + s1.w32(USDC), ret(E18 // 3000))
        return pool

    def test_aave_usd_oracle(self):
        e = self.v.value(ev(protocol="aave", venue=self.aave_setup(), collateral=WETH, debt=USDC,
                            repaid=1000 * E6, seized=35 * E18 // 100))
        self.assertAlmostEqual(e["repaid_usd"], 1000.0, places=6)
        self.assertAlmostEqual(e["bonus_usd"], 50.0, places=6)
        self.assertEqual(e["pair"], "WETH/USDC")
        self.assertIn("aave oracle@block", e["price_src"])

    def test_aave_eth_based_oracle(self):
        e = self.v.value(ev(protocol="aave", venue=self.aave_setup(False), collateral=WETH, debt=USDC,
                            repaid=1000 * E6, seized=35 * E18 // 100))
        self.assertAlmostEqual(e["bonus_usd"], 50.0, places=2)
        self.assertIn("ETH-based", e["price_src"])

    def test_aave_price_at_block_is_used(self):
        pool = self.aave_setup()
        orc = A(0xAC)  # at block 0x64 (100) WETH crashed to 2000 -> bonus becomes 700 - 1000 = negative
        self.rpc.on(orc, s1.SEL["getAssetPrice"] + s1.w32(WETH), ret(2858 * 10 ** 8), block=s1.m.hx(100))
        e = self.v.value(ev(protocol="aave", venue=pool, collateral=WETH, debt=USDC, repaid=1000 * E6,
                            seized=35 * E18 // 100))
        self.assertAlmostEqual(e["bonus_usd"], 0.35 * 2858 - 1000, places=6)

    def test_aave_v2_pool_uses_getAddressesProvider(self):
        pool, prov, orc = A(0xA9), A(0xAB), A(0xAC)
        self.rpc.on(pool, s1.SEL["getAddressesProvider"], ret(int(prov, 16)))  # no ADDRESSES_PROVIDER()
        self.rpc.on(prov, s1.SEL["getPriceOracle"], ret(int(orc, 16)))
        self.rpc.on(orc, s1.SEL["getAssetPrice"] + s1.w32(WETH), ret(E18))         # V2: priced in ETH
        self.rpc.on(orc, s1.SEL["getAssetPrice"] + s1.w32(USDC), ret(E18 // 3000))
        e = self.v.value(ev(protocol="aave", venue=pool, collateral=WETH, debt=USDC, repaid=1000 * E6,
                            seized=35 * E18 // 100))
        self.assertAlmostEqual(e["bonus_usd"], 50.0, places=2)
        self.assertIn("aave v2 oracle@block (ETH-based)", e["price_src"])

    def test_compv2_with_seize_share_and_native_collateral(self):
        cusdc, ceth, comp, orc = A(0xC1), A(0xC2), A(0xC3), A(0xC4)
        self.rpc.on(cusdc, s1.SEL["comptroller"], ret(int(comp, 16)))
        self.rpc.on(comp, s1.SEL["oracle"], ret(int(orc, 16)))
        self.rpc.on(cusdc, s1.SEL["underlying"], ret(int(USDC, 16)))   # ceth has no underlying() -> "native"
        self.rpc.on(orc, s1.SEL["getUnderlyingPrice"] + s1.w32(cusdc), ret(10 ** 30))           # $1, 6 dec
        self.rpc.on(orc, s1.SEL["getUnderlyingPrice"] + s1.w32(ceth), ret(3000 * 10 ** 18))     # $3000, 18 dec
        self.rpc.on(ceth, s1.SEL["exchangeRateStored"], ret(2 * 10 ** 26))  # 1 cETH(8dec) = 0.02 ETH
        self.rpc.on(ceth, s1.SEL["protocolSeizeShareMantissa"], ret(28 * 10 ** 15))  # 2.8%
        e = self.v.value(ev(protocol="compv2", venue=cusdc, debt=cusdc, collateral=ceth,
                            repaid=1000 * E6, seized=18 * 10 ** 8))  # 18 cETH = 0.36 ETH
        self.assertAlmostEqual(e["repaid_usd"], 1000.0, places=6)
        self.assertAlmostEqual(e["seized_usd"], 0.36 * 0.972 * 3000, places=4)  # 1049.76
        self.assertAlmostEqual(e["bonus_usd"], 49.76, places=4)
        self.assertEqual(e["pair"], "native/USDC")

    def test_comet_buy_collateral(self):
        comet, bfeed, cfeed = A(0xCC), A(0xF1), A(0xF2)
        self.rpc.on(comet, s1.SEL["baseTokenPriceFeed"], ret(int(bfeed, 16)))
        self.rpc.on(comet, s1.SEL["baseScale"], ret(E6))
        self.rpc.on(comet, s1.SEL["baseToken"], ret(int(USDC, 16)))
        # AssetInfo(offset, asset, priceFeed, scale, borrowCF, liquidateCF, liquidationFactor, supplyCap)
        self.rpc.on(comet, s1.SEL["getAssetInfoByAddress"] + s1.w32(WETH),
                    ret(0, int(WETH, 16), int(cfeed, 16), E18, 0, 0, 0, 0))
        self.rpc.on(comet, s1.SEL["getPrice"] + s1.w32(bfeed), ret(10 ** 8))
        self.rpc.on(comet, s1.SEL["getPrice"] + s1.w32(cfeed), ret(3000 * 10 ** 8))
        e = self.v.value(ev(protocol="comet", venue=comet, collateral=WETH, repaid=1000 * E6, seized=35 * E18 // 100))
        self.assertAlmostEqual(e["bonus_usd"], 50.0, places=6)
        self.assertEqual(e["pair"], "WETH/USDC")

    def test_morpho(self):
        morpho, orc, mid = A(0xBB), A(0x0C), "0x" + "ab" * 32
        self.rpc.on(morpho, s1.SEL["idToMarketParams"] + mid[2:],
                    ret(int(USDC, 16), int(WETH, 16), int(orc, 16), int(A(1), 16), 86 * 10 ** 16))
        self.rpc.on(orc, s1.SEL["price"], ret(3000 * 10 ** 24))  # 1e36 * 10^(6-18) * 3000
        e = self.v.value(ev(protocol="morpho", venue=morpho, market_id=mid, repaid=1000 * E6, seized=35 * E18 // 100))
        self.assertAlmostEqual(e["bonus_usd"], 50.0, places=6)
        self.assertEqual(e["pair"], "WETH/USDC")

    def euler_setup(self, unit=None):
        vault, cvault, orc = A(0xE1), A(0xE2), A(0xE3)
        unit = unit or s1.USD_UNIT
        self.rpc.on(vault, s1.SEL["oracle"], ret(int(orc, 16)))
        self.rpc.on(vault, s1.SEL["unitOfAccount"], ret(int(unit, 16)))
        self.rpc.on(vault, s1.SEL["asset"], ret(int(USDC, 16)))
        self.rpc.on(cvault, s1.SEL["asset"], ret(int(WETH, 16)))
        shares = 33 * E18 // 100
        self.rpc.on(cvault, s1.SEL["convertToAssets"] + s1.w32(shares), ret(35 * E18 // 100))   # 0.35 WETH
        self.rpc.on(orc, s1.SEL["getQuote"] + s1.w32(1000 * E6) + s1.w32(USDC) + s1.w32(unit), ret(1000 * E18))
        self.rpc.on(orc, s1.SEL["getQuote"] + s1.w32(shares) + s1.w32(cvault) + s1.w32(unit), ret(1050 * E18))
        return ev(protocol="euler", venue=vault, debt=vault, collateral=cvault, repaid=1000 * E6, seized=shares)

    def test_euler_usd_unit(self):
        e = self.v.value(self.euler_setup())
        self.assertAlmostEqual(e["repaid_usd"], 1000.0, places=6)
        self.assertAlmostEqual(e["bonus_usd"], 50.0, places=6)
        self.assertEqual(e["pair"], "WETH/USDC")
        self.assertEqual((e["tok_c"], e["tok_d"]), (WETH, USDC))
        self.assertAlmostEqual(e["px_c"], 3000.0, places=6)      # $1050 / 0.35 WETH (shares -> assets)
        self.assertAlmostEqual(e["px_d"], 1.0, places=6)
        # an ISO currency unit other than USD (e.g. EUR = 978) is not supported -> not priced
        self.setUp()                                             # fresh Valuer (its call cache)
        e = self.v.value(self.euler_setup(unit=A(978)))
        self.assertIsNone(e["bonus_usd"])

    def fluid_setup(self, t1=True):
        vault, orc = A(0xF5), A(0xF6)
        if t1:
            self.rpc.on(vault, s1.SEL["constantsView"],
                        ret(1, 2, 3, 4, int(WETH, 16), int(USDC, 16), 18, 6, 7, 0, 0, 0, 0))
        else:   # T2-T4 layout: structs, not token addresses at words 4..7
            self.rpc.on(vault, s1.SEL["constantsView"], ret(1, 2, 3, 4, 5, 6, int(A(0x99), 16), int(A(0x98), 16)))
        self.rpc.storage[(vault, "0x1")] = "0x" + word((int(orc, 16) << 96) | 12345)
        self.rpc.on(orc, s1.SEL["getExchangeRateLiquidate"], ret(3 * E18))   # ETH/USDC 3000: 3000*1e6/1e18*1e27
        return ev(protocol="fluid", venue=vault, repaid=1000 * E6, seized=35 * E18 // 100)

    def test_fluid_t1(self):
        e = self.v.value(self.fluid_setup())
        self.assertAlmostEqual(e["seized_usd"], 1050.0, places=6)
        self.assertAlmostEqual(e["bonus_usd"], 50.0, places=6)
        self.assertEqual(e["pair"], "WETH/USDC")
        self.assertAlmostEqual(e["px_c"], 3000.0, places=6)
        self.setUp()
        e = self.v.value(self.fluid_setup(t1=False))
        self.assertIsNone(e["bonus_usd"])
        self.assertIn("not a T1 vault", e["price_src"])

    def test_silo_v2_hand_computed(self):
        # debt silo D: USDC, no oracle (= the quote token) · collateral silo C: WETH, oracle O quotes in USDC
        # quote(0.35 WETH) = 1050 USDC -> seized $1050, repaid 1000 USDC = $1000 -> bonus $50
        D, C, CFG, O = A(0xD1), A(0xC1), A(0xCF), A(0x0C)
        self.rpc.on(D, s1.SEL["config"], ret(int(CFG, 16)))
        self.rpc.on(CFG, s1.SEL["getSilos"], ret(int(C, 16), int(D, 16)))
        conf = lambda silo, tok, orc: ret(0, 0, int(silo, 16), int(tok, 16), 1, 2, 3, int(orc, 16), 0, 0, 0, 0, 0, 0, 0, 0, 0)
        self.rpc.on(CFG, s1.SEL["getConfig"] + s1.w32(D), conf(D, USDC, A(0)))
        self.rpc.on(CFG, s1.SEL["getConfig"] + s1.w32(C), conf(C, WETH, O))
        self.rpc.on(O, s1.SEL["quote"] + s1.w32(35 * E18 // 100) + s1.w32(WETH), ret(1050 * E6))
        self.rpc.on(O, s1.SEL["quoteToken"], ret(int(USDC, 16)))
        e = self.v.value(ev(protocol="silo", venue=A(0x50), debt_silo=D, repaid=1000 * E6, seized=35 * E18 // 100))
        self.assertAlmostEqual(e["repaid_usd"], 1000.0, places=6)
        self.assertAlmostEqual(e["bonus_usd"], 50.0, places=6)
        self.assertEqual(e["pair"], "WETH/USDC")
        self.assertAlmostEqual(e["px_c"], 3000.0, places=6)

    def test_dolomite_hand_computed(self):
        # getMarketPrice: USD x 1e36 / 10^decimals -> WETH 3000e18 (= 3000 x 1e36 / 1e18), USDC 1e30
        M = A(0xD0)
        self.rpc.on(M, s1.SEL["getMarketPrice"] + s1.w32(0), ret(3000 * E18))
        self.rpc.on(M, s1.SEL["getMarketPrice"] + s1.w32(2), ret(10 ** 30))
        self.rpc.on(M, s1.SEL["getMarketTokenAddress"] + s1.w32(0), ret(int(WETH, 16)))
        self.rpc.on(M, s1.SEL["getMarketTokenAddress"] + s1.w32(2), ret(int(USDC, 16)))
        e = self.v.value(ev(protocol="dolomite", venue=M, held_market=0, owed_market=2,
                            repaid=1000 * E6, seized=35 * E18 // 100))
        self.assertAlmostEqual(e["seized_usd"], 1050.0, places=6)    # 0.35e18 x 3000e18 / 1e36
        self.assertAlmostEqual(e["bonus_usd"], 50.0, places=6)
        self.assertEqual((e["pair"], e["tok_c"]), ("WETH/USDC", WETH))
        self.assertAlmostEqual(e["px_c"], 3000.0, places=6)
        self.assertAlmostEqual(e["px_d"], 1.0, places=6)

    def test_liquity2_gas_compensation_hand_computed(self):
        # one 10-WETH trove at $2,000 (branch oracle): 0.0375 WETH x $3,000 (FakeUSD eth; no ref -> eth) = $112.50
        # + 0.5 % x 10 = 0.05 WETH x $2,000 = $100 -> GROSS for the liquidator $212.50, nothing repaid
        TM, AP = A(0x71), A(0x72)
        self.rpc.on(TM, s1.SEL["activePool"], ret(int(AP, 16)))
        self.rpc.on(AP, s1.SEL["collToken"], ret(int(WETH, 16)))
        e = self.v.value(ev(protocol="liquity2", venue=TM, eth_gas=375 * E18 // 10000, coll_gas=5 * E18 // 100,
                            coll_sp=995 * E18 // 100, debt_offset=15000 * E18, price=2000 * E18, repaid=0, seized=5 * E18 // 100))
        self.assertAlmostEqual(e["bonus_usd"], 212.5, places=6)
        self.assertAlmostEqual(e["repaid_usd"], 0.0)
        self.assertEqual((e["pair"], e["tok_c"], e["tok_d"]), ("WETH/gas-comp", WETH, WETH))
        self.assertAlmostEqual(e["px_c"], 2000.0, places=6)
        self.assertAlmostEqual(e["sp_bonus_usd"], 9.95 * 2000 - 15000, places=6)   # the SP's $4,900, not ours
        self.assertAlmostEqual(s1.liquity2_usd(375 * E18 // 10000, 5 * E18 // 100, 2000 * E18, 18, 3000.0), 212.5)

    def test_suspicious_and_missing_prices_are_excluded(self):
        pool = self.aave_setup()
        e = self.v.value(ev(protocol="aave", venue=pool, collateral=WETH, debt=USDC, repaid=1000 * E6,
                            seized=35 * E18))  # 100x too much collateral -> misread
        self.assertIsNone(e["bonus_usd"])
        self.assertIn("SUSPICIOUS", e["price_src"])
        e = self.v.value(ev(protocol="compv2", venue=A(0x99), debt=A(0x99), collateral=A(0x98), repaid=1, seized=1))
        self.assertIsNone(e["bonus_usd"])
        self.assertEqual(e["price_src"], "no comptroller oracle")


class FakeRef:
    """DefiLlama stand-in: WETH $3000, USDC $1, native $3000; anything else unlisted."""

    def ref(self, chain, addr, ts, native_id):
        return {WETH: 3000.0, USDC: 1.0, "native": 3000.0}.get(addr)


class TestSafetyChecks(unittest.TestCase):
    def setUp(self):
        self.rpc = FakeRPC()
        tokens(self.rpc)
        self.v = s1.Valuer(self.rpc, "base", FakeUSD())

    def comet(self, coll_price_usd):
        comet, bfeed, cfeed = A(0xCC), A(0xF1), A(0xF2)
        self.rpc.on(comet, s1.SEL["baseTokenPriceFeed"], ret(int(bfeed, 16)))
        self.rpc.on(comet, s1.SEL["baseScale"], ret(E6))
        self.rpc.on(comet, s1.SEL["baseToken"], ret(int(USDC, 16)))
        self.rpc.on(comet, s1.SEL["getAssetInfoByAddress"] + s1.w32(WETH),
                    ret(0, int(WETH, 16), int(cfeed, 16), E18, 0, 0, 0, 0))
        self.rpc.on(comet, s1.SEL["getPrice"] + s1.w32(bfeed), ret(10 ** 8))
        self.rpc.on(comet, s1.SEL["getPrice"] + s1.w32(cfeed), ret(int(coll_price_usd * 10 ** 8)))
        return comet

    def test_real_market_is_verified(self):
        e = self.v.value(ev(protocol="comet", venue=self.comet(3000), collateral=WETH, repaid=1000 * E6,
                            seized=35 * E18 // 100))
        s1.verify([e], FakeRef(), "base", "ethereum")
        self.assertTrue(e["verified"], e["check"])
        self.assertAlmostEqual(e["px_c"], 3000.0)

    def test_mock_market_with_wrong_price_is_excluded(self):
        # like the mETH/mUSD test market: the oracle says $800 for a token the market prices at $3000
        e = self.v.value(ev(protocol="comet", venue=self.comet(800), collateral=WETH, repaid=688 * E6,
                            seized=1 * E18))
        self.assertIsNotNone(e["bonus_usd"])          # the bonus itself looks plausible (+16%)...
        s1.verify([e], FakeRef(), "base", "ethereum")
        self.assertFalse(e["verified"])               # ...but the oracle price is not real
        self.assertIn("vs DefiLlama", e["check"])
        r = s1.aggregate([dict(e, chain="base", gas_usd=0.0)], 30, 1000, lambda x: x["protocol"])[0]
        self.assertEqual((r["bonus_usd_30d"], r["bots"], r["priced_share"]), (0, 0, 0.0))

    def test_native_quoted_oracle_is_converted(self):
        # Comet WETH market / ETH-based Compound V2 forks: WBTC "$30" and USDC "$0.000333" = prices in ETH
        e = ev(bonus_usd=0.02, seized_usd=1.02, repaid_usd=1.0, price_src="comet getPrice@block",
               pair="WETH/USDC", tok_c=WETH, px_c=1.0, tok_d=USDC, px_d=1 / 3000)
        s1.verify([e], FakeRef(), "base", "ethereum")
        self.assertTrue(e["verified"], e["check"])
        self.assertIn("native coin", e["check"])
        self.assertAlmostEqual(e["bonus_usd"], 60.0)          # 0.02 ETH x $3000
        self.assertAlmostEqual(e["repaid_usd"], 3000.0)
        # a mock token wrong by a random factor is still excluded
        e = ev(bonus_usd=0.02, seized_usd=1.02, repaid_usd=1.0, price_src="", pair="WETH/USDC",
               tok_c=WETH, px_c=0.27, tok_d=USDC, px_d=1 / 3000)
        s1.verify([e], FakeRef(), "base", "ethereum")
        self.assertFalse(e["verified"])

    def test_usd_oracle_read_as_eth_is_divided_back(self):
        # Mantle Aave fork (2026-11-02 run): no BASE_CURRENCY_UNIT -> taken as ETH-based -> every price x $3000
        # USDC "$3000", WETH "$9,000,000" -> divided by the native / ETH price -> $1 and $3000, verified
        e = ev(bonus_usd=150.0, seized_usd=3150.0, repaid_usd=3000.0, price_src="aave v2 oracle@block (ETH-based)",
               pair="WETH/USDC", tok_c=WETH, px_c=9_000_000.0, tok_d=USDC, px_d=3000.0)
        s1.verify([e], FakeRef(), "base", "ethereum")
        self.assertTrue(e["verified"], e["check"])
        self.assertIn("divided back", e["check"])
        self.assertAlmostEqual(e["bonus_usd"], 0.05)
        self.assertAlmostEqual(e["px_d"], 1.0)

    def test_wrong_decimals_unit_is_converted(self):
        # an oracle in USD with 8 decimals read as 18 -> both prices 1e10 too small
        e = ev(bonus_usd=50e-10, seized_usd=1050e-10, repaid_usd=1000e-10, price_src="aave oracle@block",
               pair="WETH/USDC", tok_c=WETH, px_c=3000e-10, tok_d=USDC, px_d=1e-10)
        s1.verify([e], FakeRef(), "base", "ethereum")
        self.assertTrue(e["verified"], e["check"])
        self.assertIn("USD x 1e10", e["check"])
        self.assertAlmostEqual(e["bonus_usd"], 50.0, places=6)

    def test_unlisted_token_is_excluded(self):
        e = ev(bonus_usd=10.0, pair="MOCK/USDC", tok_c=A(0xDEAD), px_c=5.0, tok_d=USDC, px_d=1.0)
        s1.verify([e], FakeRef(), "base", "ethereum")
        self.assertEqual((e["verified"], e["check"]), (False, "MOCK not listed on DefiLlama"))

    def test_constant_loss_is_suspicious(self):
        # like the compv2 'native/native' fork: liquidator gets 0.7175x the repaid value
        pool = TestValuation.aave_setup(self)
        e = self.v.value(ev(protocol="aave", venue=pool, collateral=WETH, debt=USDC, repaid=1000 * E6,
                            seized=int(0.7175 * 1000 / 3000 * E18)))
        self.assertIsNone(e["bonus_usd"])
        self.assertIn("loss > 5%", e["price_src"])
        e = self.v.value(ev(protocol="aave", venue=pool, collateral=WETH, debt=USDC, repaid=1000 * E6,
                            seized=int(0.98 * 1000 / 3000 * E18)))  # -2%: real (e.g. rounding, dust) -> kept
        self.assertAlmostEqual(e["bonus_usd"], -20.0, places=3)


class TestCollectAndAggregate(unittest.TestCase):
    def test_collect_pages_merges_tx_and_drops_reverted(self):
        pages = [
            {"data": [{"blocks": [{"number": 10, "timestamp": "0x64", "base_fee_per_gas": 10 ** 9}],
                       "transactions": [{"hash": "0xT1", "from": "0xE", "to": "0xB", "transaction_index": 4,
                                         "gas_used": 100000, "effective_gas_price": 2 * 10 ** 9, "l1_fee": "0x5",
                                         "status": 1}],
                       "logs": [{"topic0": s1.T_BUY, "address": A(0xCC), "block_number": 10, "log_index": 1,
                                 "transaction_hash": "0xT1", "topic1": "0x" + word(int(A(0xB0), 16)),
                                 "topic2": "0x" + word(int(WETH, 16)), "data": ret(1, 2)}]}],
             "next_block": 11},
            {"data": {"transactions": [{"hash": "0xT2", "status": 0}],
                      "logs": [{"topic0": s1.T_BUY, "address": A(0xCC), "block_number": 12, "log_index": 0,
                                "transaction_hash": "0xT2", "topic1": "0x" + word(1), "topic2": "0x" + word(2),
                                "data": ret(1, 2)}]},
             "next_block": 21},
        ]

        class FakeHS(s1.HyperSync):
            def __init__(self):
                self.calls, self.q = 0, []

            def query(self, q, attempts=10):
                self.q.append(q)
                self.calls += 1
                return pages[self.calls - 1]

        hs = FakeHS()
        with redirect_stdout(io.StringIO()):
            evs = s1.collect(hs, 10, 20)
        self.assertEqual([q["from_block"] for q in hs.q], [10, 11])
        self.assertEqual(len(evs), 1)  # the reverted tx is dropped
        e = evs[0]
        self.assertEqual((e["ts"], e["txi"], e["eoa"], e["gas_wei"]), (100, 4, "0xe", 100000 * 2 * 10 ** 9 + 5))
        self.assertAlmostEqual(e["prio_gwei"], 1.0)

    def test_collect_asks_only_for_the_chosen_protocols(self):
        class OneShot(s1.HyperSync):
            def __init__(self):
                self.q = None

            def query(self, q, attempts=10):
                self.q = q
                return {"data": [], "next_block": q["to_block"]}

        hs = OneShot()
        with redirect_stdout(io.StringIO()):
            s1.collect(hs, 10, 20, {"silo", "dolomite"})
        self.assertEqual(sorted(hs.q["logs"][0]["topics"][0]), sorted([s1.T_SILO, s1.T_DOLOMITE]))
        with redirect_stdout(io.StringIO()):
            s1.collect(hs, 10, 20)
        self.assertEqual(len(hs.q["logs"][0]["topics"][0]), len(s1.TOPICS))

    def test_all_splits_a_range_that_keeps_failing(self):
        # 2026-10-21: a 1-day Base query was cut off (IncompleteRead) on every retry -> ask for 1/4 of the range
        class FlakyHS(s1.HyperSync):
            def __init__(self):
                self.q = []

            def query(self, q, attempts=10):
                self.q.append((q["from_block"], q["to_block"]))
                if q["to_block"] - q["from_block"] > 300:
                    raise IOError("IncompleteRead")
                return {"data": [{"n": q["from_block"]}], "next_block": q["to_block"]}

        hs = FlakyHS()
        with redirect_stdout(io.StringIO()):
            got = [b["n"] for b in hs.all({}, 0, 999, "x")]
        self.assertEqual(hs.q[:3], [(0, 1000), (0, 250), (250, 500)])
        self.assertEqual(got, [0, 250, 500, 750])

    def test_all_skips_a_range_that_fails_at_min_span(self):
        class Bad(s1.HyperSync):
            def __init__(self):
                pass

            def query(self, q, attempts=10):
                if q["from_block"] < 300 <= q["to_block"] - 1 or 300 <= q["from_block"] < 302:
                    raise IOError("IncompleteRead")
                return {"data": [{"f": q["from_block"]}], "next_block": q["to_block"]}

        hs = Bad()
        with redirect_stdout(io.StringIO()):
            got = [b["f"] for b in hs.all({}, 0, 399, "x", min_span=2, skip_failed=True)]
        self.assertEqual(hs.skipped_blocks, 2)              # only blocks 300..301 lost
        self.assertIn(0, got)
        self.assertTrue(any(f >= 302 for f in got))

    def test_all_waits_on_429_without_shrinking(self):
        class RateLimited(s1.HyperSync):
            def __init__(self):
                self.q, self.n = [], 0

            def query(self, q, attempts=10):
                self.q.append(q["to_block"] - q["from_block"])
                self.n += 1
                if self.n <= 2:
                    raise RuntimeError("HyperSync HTTP 429: ")
                return {"data": [], "next_block": q["to_block"]}

        hs = RateLimited()
        orig, s1.time.sleep = s1.time.sleep, lambda x: None
        try:
            with redirect_stdout(io.StringIO()):
                list(hs.all({}, 0, 999, "x"))
        finally:
            s1.time.sleep = orig
        self.assertEqual(hs.q, [1000, 1000, 1000])     # same range each time, no split

    def test_all_min_span_goes_lower_for_spam_queries(self):
        # bot txs: > 1 MB even per 200 blocks (2026-10-22) -> min_span=5 keeps splitting
        class TinyHS(s1.HyperSync):
            def __init__(self):
                self.q = []

            def query(self, q, attempts=10):
                self.q.append(q["to_block"] - q["from_block"])
                if q["to_block"] - q["from_block"] > 10:
                    raise IOError("IncompleteRead")
                return {"data": [], "next_block": q["to_block"]}

        hs = TinyHS()
        with redirect_stdout(io.StringIO()):
            list(hs.all({}, 0, 199, "x", min_span=5))
        self.assertEqual(hs.q[:4], [200, 50, 12, 5])
        with redirect_stdout(io.StringIO()), self.assertRaises(IOError):
            list(TinyHS().all({}, 0, 199, "x"))   # default 200: gives up as before

    def test_aggregate(self):
        rows = []
        for bot, bonus in (("a", 600), ("a", 300), ("b", 60), ("c", 40), ("d", None)):
            rows.append(ev(bot=bot, bonus_usd=bonus, chain="base", protocol="aave", gas_usd=0.01))
        r = s1.aggregate(rows, 30, 500, lambda e: e["protocol"])[0]
        self.assertEqual(r["liquidations"], 5)
        self.assertEqual(r["bonus_usd_30d"], 1000)
        self.assertEqual(r["bots"], 3)          # d had no price -> not counted as a winner
        self.assertEqual(r["leader_share"], 0.9)
        self.assertEqual(r["rank2_10_usd_30d"], 100)
        self.assertEqual(r["est_capture_30d"], 50)  # average of b and c
        self.assertEqual((r["big_liqs"], r["big_share"]), (1, 0.6))
        self.assertEqual(r["priced_share"], 0.8)

    def test_report_runs(self):
        evs = [ev(chain="base", protocol="aave", venue="0xp", pair="WETH/USDC", bonus_usd=50.0, gas_usd=0.01),
               ev(chain="base", protocol="morpho", venue="0xm", pair="cbBTC/USDC", bonus_usd=None, gas_usd=None)]
        a = types.SimpleNamespace(start_s="2026-07-01", end_s="2026-10-01", big_usd=1000, top=10)
        buf = io.StringIO()
        with redirect_stdout(buf):
            s1.report(evs, 30, a, lambda x="": print(x))
        out = buf.getvalue()
        self.assertIn("BY PROTOCOL", out)
        self.assertIn("MONTH BY MONTH", out)
        self.assertIn("WETH/USDC", out)


if __name__ == "__main__":
    unittest.main(verbosity=1)
