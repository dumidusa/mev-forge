#!/usr/bin/env python3
"""
STAGE 1 - wide liquidation screen: every supported lending protocol on every chain you pass.

For each liquidation in the period:
  OBSERVED  event, block time, winning bot, tx position, gas paid (incl. L1 fee)
  EXACT     bonus = value of collateral the liquidator got - value of debt repaid,
            both priced with THE PROTOCOL'S OWN ORACLE AT THAT BLOCK (archive eth_call),
            i.e. the prices the bots saw. Handles per-asset bonuses, Aave eMode, fees.
  ESTIMATED USD of Morpho non-stable loan tokens (daily DefiLlama price), gas USD (native price now)

Protocols (every fork using the same event + interface is found automatically):
  aave    LiquidationCall    Aave V3, Spark, Seamless, ... (V3 oracle in USD; V2-style ETH oracles converted)
  compv2  LiquidateBorrow    Compound V2 forks: Moonwell, Venus, ... (protocol seize share removed)
  comet   BuyCollateral      Compound III: absorb pays nothing; profit = buying collateral at a discount
  morpho  Liquidate          Morpho Blue (oracle price at block)
  euler   Liquidate          Euler V2 (EVK): liquidator takes over the debt and gets collateral vault shares;
                             both valued with the vault's own oracle getQuote() in its unit of account
  fluid   LogLiquidate       Fluid vaults (T1: normal col + normal debt): collateral valued in debt token
                             with the vault oracle getExchangeRateLiquidate() (1e27) at the block
Not yet: Fluid smart-col/debt vaults (T2-T4, DEX shares), Silo, Dolomite, Liquity-style.

Safety checks (an event that fails is EXCLUDED from totals and listed separately):
  - both token prices from the protocol oracle must match DefiLlama within 25% on that day
    (catches mock/test markets, fake "USDC", broken or manipulated oracles)
  - bonus must be between -5% and +50% of the repaid value (else a decoding/decimals error)

Per market and per protocol it reports: liquidations, bonus $ per 30 days, month by month,
bots, leader share, money won by bots #2-#10, est. capture for a new good bot, big-liq share,
median gas, median tx position. Speed (delay after oracle update) and failed attempts = Stage 2.

Needs: ENVIO_API_TOKEN (HyperSync, logs+txs+blocks) and ALCHEMY_KEY (archive eth_call).
Run:   python3 tools/liq_stage1.py --chains base --days 90
       python3 tools/liq_stage1.py --chains base,arbitrum,optimism --start 2026-04-01
Output: results/04-stage1-lending/<chains>/report.txt, liqs.csv, markets.csv, months.csv
"""
import argparse
import csv
import datetime as dt
import json
import math
import os
import statistics
import sys
import threading
import time
import urllib.error
import urllib.request
from collections import defaultdict
from concurrent.futures import ThreadPoolExecutor

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liq_survey_multi as m  # noqa: E402  (RPC, block search, token info, constants)

# ---------------------------------------------------------------- constants (keccak-verified)
T_AAVE = "0xe413a321e8681d831f4dbccbca790d2952b56f977908e45be37335533e005286"    # LiquidationCall
T_COMPV2 = "0x298637f684da70674f26509b10f07ec2fbc77a335ab1e7d6215a4b2484d8bb52"  # LiquidateBorrow
T_MORPHO = "0xa4946ede45d0c6f06a0f5ce92c9ad3b4751452d2fe0e25010783bcab57a67e41"  # Liquidate (Morpho Blue)
T_BUY = "0xf891b2a411b0e66a5f0a6ff1368670fefa287a13f541eb633a386a1a9cc7046b"     # BuyCollateral (Comet)
T_EULER = "0x8246cc71ab01533b5bebc672a636df812f10637ad720797319d5741d5ebb3962"   # Liquidate(a idx,a idx,a,u,u) Euler V2
T_FLUID = "0x80fd9cc6b1821f4a510e45ffce6852ea3404807b5d3d833ffa85664408afcb66"   # LogLiquidate(a,u,u,a) Fluid vault
# I2 (2026-10-22), signatures from the sources, topics keccak-verified (pinned in test_liq_stage1.py):
#   Silo v2  silo-core/contracts/interfaces/IPartialLiquidation.sol (emitted by the hook; `silo` = the DEBT silo)
T_SILO = "0x3a84f64446e8eada995aa9da2ddbfcd9b5d5d650503b19f024096d04c05ef2a9"    # LiquidationCall(a idx,a idx,a idx,u,u,bool)
#   Dolomite dolomite-margin contracts/protocol/lib/Events.sol (4 x BalanceUpdate = ((bool,uint256),(bool,uint128)))
T_DOLOMITE = "0x1b9e65b359b871d74b1af1fc8b13b11635bfb097c4631b091eb762fda7e67dc7"  # LogLiquidate(a idx,u,a idx,u,u,u,BU,BU,BU,BU)
#   Liquity v2 (BOLD) + forks (Felix, Nerite, ...) liquity/bold contracts/src/Interfaces/ITroveEvents.sol, emitted by
#   each branch's TroveManager. The bonus goes to the Stability Pool; the LIQUIDATOR gets only the gas compensation
#   (TroveManager._sendGasCompensation: ETH_GAS_COMPENSATION 0.0375 WETH per trove + min(0.5 % coll, 2 coll)) = a
#   bounty with no repay and no collateral sale (idea C, 2026-11-01). Fields used: [2] ETHGasCompensation (the 3rd
#   field is named _boldGasCompensation but TroveManager emits totals.ETHGasCompensation), [3] collGasCompensation,
#   [9] price (the branch oracle, BOLD 18-dec per coll)
T_LIQUITY2 = "0x7243af9a1cff94d3429b2ee00b78c1c10589259f20dc167cb67704f38f9e824e"  # Liquidation(10 x uint256)
# Not covered (honest): Fluid smart vaults T2-T4 (collateral = DEX shares, no exact simple price)
TOPICS = {T_AAVE: "aave", T_COMPV2: "compv2", T_MORPHO: "morpho", T_BUY: "comet", T_EULER: "euler",
          T_FLUID: "fluid", T_SILO: "silo", T_DOLOMITE: "dolomite", T_LIQUITY2: "liquity2"}
USD_UNIT = "0x0000000000000000000000000000000000000348"   # Euler unit of account "USD" (ISO 4217 code 840)
NATIVE_EEE = "0xeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"   # Fluid native coin placeholder

SEL = {
    "ADDRESSES_PROVIDER": "0x0542975c", "getAddressesProvider": "0xfe65acfe", "getPriceOracle": "0xfca513a8", "getAssetPrice": "0xb3596f07",
    "BASE_CURRENCY_UNIT": "0x8c89b64f", "comptroller": "0x5fe3b567", "oracle": "0x7dc0d1d0",
    "getUnderlyingPrice": "0xfc57d4df", "exchangeRateStored": "0x182df0f5",
    "protocolSeizeShareMantissa": "0x6752e702", "underlying": "0x6f307dc3", "getPrice": "0x41976e09",
    "baseTokenPriceFeed": "0xe7dad6bd", "getAssetInfoByAddress": "0x3b3bec2e", "baseScale": "0x44c1e5eb",
    "baseToken": "0xc55dae63", "idToMarketParams": "0x2c3c9157", "price": "0xa035b1fe",
    "activePool": "0x7f7dde4a", "collToken": "0x31b8c946",
    "unitOfAccount": "0x3e833364", "asset": "0x38d52e0f", "getQuote": "0xae68676c",
    "convertToAssets": "0x07a2d13a", "constantsView": "0xb7791bf2", "getExchangeRateLiquidate": "0xf3190c89",
    # Silo v2 (ISilo.config, ISiloConfig.getSilos / getConfig, ISiloOracle.quote / quoteToken)
    "config": "0x79502c55", "getSilos": "0xaecc90cb", "getConfig": "0xe48a5f7b", "quote": "0x13b0be33",
    "quoteToken": "0x217a4b70",
    # Dolomite (IDolomiteMargin)
    "getMarketPrice": "0x8928378e", "getMarketTokenAddress": "0x062bd3e9",
}
UA = {"Content-Type": "application/json", "User-Agent": "liq-stage1/1.0"}
LLAMA = os.environ.get("LLAMA_COINS_URL", "https://coins.llama.fi")
LLAMA_CHAIN = {"ethereum": "ethereum", "arbitrum": "arbitrum", "optimism": "optimism", "base": "base",
               "polygon": "polygon", "bsc": "bsc", "avalanche": "avax", "linea": "linea", "scroll": "scroll",
               "zksync": "era", "blast": "blast", "mantle": "mantle", "gnosis": "xdai", "sonic": "sonic",
               "unichain": "unichain", "hyperevm": "hyperliquid", "plasma": "plasma", "berachain": "berachain",
               "katana": "katana", "monad": "monad", "sei": "sei", "worldchain": "wc", "ink": "ink", "celo": "celo",
               "fraxtal": "fraxtal", "metis": "metis", "mode": "mode"}
MAX_ABS_BONUS = 0.5   # bonus > +50% of repaid = misread price/decimals -> SUSPICIOUS, excluded
MAX_LOSS = 0.05       # bonus < -5% of repaid: liquidators do not take losses at the protocol's own price -> SUSPICIOUS
MAX_PRICE_DIFF = 0.25  # oracle price vs DefiLlama (same day) differs more -> UNVERIFIED (mock / broken oracle)


def w32(addr_or_int):
    """32-byte ABI word for an address (0x..) or an int."""
    if isinstance(addr_or_int, int):
        return f"{addr_or_int:064x}"
    return addr_or_int.lower().replace("0x", "").rjust(64, "0")


def word_addr(w):
    return "0x" + f"{w:064x}"[-40:]


# ======================================================================== HyperSync
class HyperSync:
    def __init__(self, chain, token, rps=3.0):
        cid = m.CHAIN_ID[chain]
        host = m.HYPERSYNC_SLUG.get(chain, cid)
        self.url = os.environ.get(f"HYPERSYNC_URL_{chain.upper()}") or f"https://{host}.hypersync.xyz/query"
        self.token, self.gap, self.lock, self.last, self.calls = token, 1.0 / rps, threading.Lock(), 0.0, 0

    def query(self, q, attempts=10):
        req = urllib.request.Request(self.url, data=json.dumps(q).encode(),
                                     headers={**UA, "Authorization": f"Bearer {self.token}"})
        for attempt in range(attempts):
            with self.lock:
                wait = self.last + self.gap - time.time()
                if wait > 0:
                    time.sleep(wait)
                self.last = time.time()
                self.calls += 1
            try:
                with urllib.request.urlopen(req, timeout=180) as r:
                    return json.load(r)
            except urllib.error.HTTPError as e:
                if e.code in (401, 403):
                    sys.exit("HyperSync auth failed: check ENVIO_API_TOKEN")
                body = ""
                try:
                    body = e.read()[:300].decode(errors="ignore")
                except Exception:
                    pass
                if e.code == 400 or attempt == attempts - 1:
                    raise RuntimeError(f"HyperSync HTTP {e.code}: {body}")
                print(f"    HyperSync HTTP {e.code}, retry {attempt + 1}", flush=True)
                time.sleep(min(2 ** attempt, 60))
            except Exception as e:
                if attempt == attempts - 1:
                    raise
                print(f"    HyperSync error ({e}), retry {attempt + 1}", flush=True)
                time.sleep(min(2 ** attempt, 60))

    def all(self, base_q, start, end, label, min_span=200, skip_failed=False):
        """skip_failed: a range that fails even at min_span is SKIPPED (counted in self.skipped_blocks) instead of
        stopping the whole study (2026-10-22: Ethereum JoinAll responses > 1 MB per 20 blocks)."""
        self.skipped_blocks = getattr(self, "skipped_blocks", 0)
        """Yield response batches for [start, end], following next_block."""
        frm, t0, last = start, time.time(), 0.0
        span = end + 1 - start
        while frm <= end:
            # a failing (huge) response is retried as a smaller block range, not resent as-is
            # (2026-10-21: l2_arb_scan, 1 day of Base swaps: IncompleteRead at ~1 MB, 10 times in a row)
            try:
                res = self.query(dict(base_q, from_block=frm, to_block=min(frm + span, end + 1)), attempts=3)
            except Exception as e:
                if "429" in str(e):    # rate limit = too FAST, not too big: wait, same range (2026-10-22 run)
                    waited = getattr(self, "_waited", 0)
                    if waited >= 90 * 60:
                        raise
                    pause = min(60, 10 + waited // 10)
                    print(f"    HyperSync rate limit (429): waiting {pause} s ({waited // 60} min so far)", flush=True)
                    time.sleep(pause)
                    self._waited = waited + pause
                    continue
                if span <= min_span:
                    if not skip_failed:
                        raise
                    to = min(frm + span, end + 1)
                    self.skipped_blocks += to - frm
                    print(f"    HyperSync: blocks {frm:,}..{to:,} SKIPPED ({str(e)[:50]}); {self.skipped_blocks:,} skipped so far", flush=True)
                    frm = to
                    continue
                span = max(span // 4, min_span)
                print(f"    HyperSync: range too big ({str(e)[:60]}), now {span} blocks per request", flush=True)
                continue
            d = res.get("data") or []
            for bt in (d if isinstance(d, list) else [d]):
                yield bt
            nxt = res.get("next_block")
            if time.time() - last > 10:
                last = time.time()
                done = (min(nxt or end, end) - start) / max(end - start, 1)
                print(f"    {label}: {100 * done:5.1f}%  ({(time.time() - t0) / 60:.1f} min)", flush=True)
            if nxt is None or nxt <= frm:
                break
            frm = nxt


def collect(hs, start, end, protocols=None):
    """All supported liquidation logs (or only those of `protocols`) + their tx and block data in [start, end]."""
    want = [t for t, k in TOPICS.items() if not protocols or k in protocols]
    q = {"logs": [{"topics": [want]}],
         "field_selection": {
             "log": ["block_number", "log_index", "transaction_hash", "address", "topic0", "topic1", "topic2",
                     "topic3", "data"],
             "transaction": ["hash", "from", "to", "transaction_index", "gas_used", "effective_gas_price",
                             "l1_fee", "status"],
             "block": ["number", "timestamp", "base_fee_per_gas"]}}
    logs, txs, blocks = [], {}, {}
    for bt in hs.all(q, start, end, "liquidation logs"):
        for b in bt.get("blocks") or []:
            blocks[m.ih(b["number"])] = (m.ih(b.get("timestamp") or 0), m.ih(b.get("base_fee_per_gas") or 0))
        for t in bt.get("transactions") or []:
            txs[t["hash"].lower()] = t
        logs.extend(bt.get("logs") or [])
    events = []
    for lg in logs:
        t0 = (lg.get("topic0") or "").lower()
        kind = TOPICS.get(t0)
        if not kind:
            continue
        e = decode(kind, lg)
        if e is None:
            continue
        tx = txs.get(e["tx"], {})
        if tx and m.ih(tx.get("status", 1)) != 1:
            continue
        ts, bf = blocks.get(e["block"], (0, 0))
        eff = m.ih(tx.get("effective_gas_price") or 0)
        if not e.get("bot"):
            e["bot"] = (tx.get("to") or tx.get("from") or "").lower()   # liquity2: no liquidator field -> the called contract
        e.update(ts=ts, eoa=(tx.get("from") or "").lower(), to=(tx.get("to") or "").lower(),
                 txi=m.ih(tx.get("transaction_index") or 0),
                 gas_wei=m.ih(tx.get("gas_used") or 0) * eff + m.ih(tx.get("l1_fee") or 0),
                 prio_gwei=max(eff - bf, 0) / 1e9)
        events.append(e)
    events.sort(key=lambda e: (e["block"], e["log"]))
    return events


# ======================================================================== decoding (pure)
def _topic_addr(t):
    return m.addr_from_topic(t) if t else None


def decode(kind, lg):
    """Raw HyperSync log -> event dict, or None if malformed."""
    w = m.words(lg.get("data") or "0x")
    base = dict(protocol=kind, venue=(lg.get("address") or "").lower(), block=m.ih(lg["block_number"]),
                log=m.ih(lg["log_index"]), tx=lg["transaction_hash"].lower())
    t1, t2, t3 = lg.get("topic1"), lg.get("topic2"), lg.get("topic3")
    if kind == "aave":
        # LiquidationCall(collateral idx, debt idx, user idx, debtToCover, liquidatedCollateralAmount, liquidator, receiveAToken)
        if len(w) < 3 or not (t1 and t2 and t3):
            return None
        return dict(base, collateral=_topic_addr(t1), debt=_topic_addr(t2), borrower=_topic_addr(t3),
                    repaid=w[0], seized=w[1], bot=word_addr(w[2]))
    if kind == "compv2":
        # LiquidateBorrow(liquidator, borrower, repayAmount, cTokenCollateral, seizeTokens); emitter = borrowed cToken
        if len(w) < 5:
            return None
        return dict(base, debt=base["venue"], collateral=word_addr(w[3]), borrower=word_addr(w[1]),
                    repaid=w[2], seized=w[4], bot=word_addr(w[0]))
    if kind == "morpho":
        # Liquidate(id idx, caller idx, borrower idx, repaidAssets, repaidShares, seizedAssets, badDebtAssets, badDebtShares)
        if len(w) < 3 or not (t1 and t2 and t3):
            return None
        return dict(base, market_id=t1.lower(), bot=_topic_addr(t2), borrower=_topic_addr(t3),
                    repaid=w[0], seized=w[2], bad_debt=w[3] if len(w) > 3 else 0)
    if kind == "comet":
        # BuyCollateral(buyer idx, asset idx, baseAmount, collateralAmount); emitter = Comet
        if len(w) < 2 or not (t1 and t2):
            return None
        return dict(base, bot=_topic_addr(t1), collateral=_topic_addr(t2), borrower="",
                    repaid=w[0], seized=w[1])
    if kind == "euler":
        # Liquidate(liquidator idx, violator idx, collateral, repayAssets, yieldBalance); emitter = liability vault
        if len(w) < 3 or not (t1 and t2):
            return None
        return dict(base, bot=_topic_addr(t1), borrower=_topic_addr(t2), collateral=word_addr(w[0]),
                    debt=base["venue"], repaid=w[1], seized=w[2])
    if kind == "silo":
        # LiquidationCall(liquidator idx, debtSilo idx, borrower idx, repayDebtAssets, withdrawCollateral, receiveSToken)
        if len(w) < 2 or not (t1 and t2 and t3):
            return None
        return dict(base, bot=_topic_addr(t1), debt_silo=_topic_addr(t2), borrower=_topic_addr(t3),
                    repaid=w[0], seized=w[1])
    if kind == "dolomite":
        # LogLiquidate(solidOwner idx, solidNum, liquidOwner idx, liquidNum, heldMarket, owedMarket,
        #              solidHeld, solidOwed, liquidHeld, liquidOwed); each update = deltaWei(sign, value), newPar(sign, value)
        # the solid account (liquidator) receives held (collateral) and pays owed (debt): |deltaWei| of each
        if len(w) < 20 or not (t1 and t2):
            return None
        return dict(base, bot=_topic_addr(t1), borrower=_topic_addr(t2), held_market=w[2], owed_market=w[3],
                    seized=w[5], repaid=w[9])
    if kind == "liquity2":
        # Liquidation(debtOffsetBySP, debtRedistributed, ETHGasComp, collGasComp, collSentToSP, collRedistributed,
        #             collSurplus, L_coll, L_boldDebt, price); nothing indexed; emitter = TroveManager; no liquidator
        #             field -> the tx sender (filled in collect)
        if len(w) < 10:
            return None
        return dict(base, bot="", borrower="", eth_gas=w[2], coll_gas=w[3], coll_sp=w[4], debt_offset=w[0],
                    price=w[9], repaid=0, seized=w[3])
    if kind == "fluid":
        # LogLiquidate(liquidator, colAmt, debtAmt, to); nothing indexed; emitter = vault
        if len(w) < 4:
            return None
        return dict(base, bot=word_addr(w[0]), borrower="", seized=w[1], repaid=w[2])
    return None


# ======================================================================== valuation
class Valuer:
    """Prices every event with the protocol's own oracle at the event block. Thread-safe caches."""

    def __init__(self, rpc, chain, usd):
        self.rpc, self.chain, self.usd = rpc, chain, usd
        self.lock = threading.Lock()
        self.cache, self.tok = {}, m.Tokens(rpc, m.CHAINS[chain][1], None, {})

    # ---- low level
    def call(self, to, data, block="latest"):
        key = (to, data, block)
        with self.lock:
            if key in self.cache:
                return self.cache[key]
        try:
            raw = self.rpc.call("eth_call", [{"to": to, "data": data}, block])
        except Exception:
            raw = None
        if raw in ("0x", ""):
            raw = None
        with self.lock:
            self.cache[key] = raw
        return raw

    def word(self, to, data, block="latest", i=0):
        raw = self.call(to, data, block)
        w = m.words(raw) if raw else []
        return w[i] if len(w) > i else None

    def addr(self, to, data, block="latest"):
        v = self.word(to, data, block)
        return word_addr(v) if v else None

    def token(self, t):
        with self.lock:
            hit = self.tok.meta.get(t)
        if hit:
            return hit
        sym, dec = self.tok.info(t)
        return sym, dec

    # ---- per protocol
    def value(self, e):
        """Adds repaid_usd, seized_usd, bonus_usd, pair, price_src. Leaves None when it cannot price."""
        e.update(repaid_usd=None, seized_usd=None, bonus_usd=None, price_src="", pair="?")
        try:
            getattr(self, "_" + e["protocol"])(e)
        except Exception as ex:  # one bad market must not stop the run
            e["price_src"] = f"error: {str(ex)[:60]}"
        if e["repaid_usd"] is not None and e["seized_usd"] is not None:
            bonus = e["seized_usd"] - e["repaid_usd"]
            if e["repaid_usd"] > 0 and bonus > MAX_ABS_BONUS * e["repaid_usd"]:
                e["price_src"] += " SUSPICIOUS (bonus > 50% of repaid, excluded)"
            elif e["repaid_usd"] > 0 and bonus < -MAX_LOSS * e["repaid_usd"]:
                e["price_src"] += " SUSPICIOUS (loss > 5% at protocol price, excluded)"
            else:
                e["bonus_usd"] = bonus
        return e

    def _aave(self, e):
        pool, blk = e["venue"], m.hx(e["block"])
        provider = self.addr(pool, SEL["ADDRESSES_PROVIDER"])            # Aave V3 + forks
        v2 = provider is None
        if v2:
            provider = self.addr(pool, SEL["getAddressesProvider"])      # Aave V2 + forks
        oracle = self.addr(provider, SEL["getPriceOracle"]) if provider else None
        if not oracle:
            e["price_src"] = "no aave oracle"
            return
        unit = self.word(oracle, SEL["BASE_CURRENCY_UNIT"])
        eth_based = unit is None  # Aave V2-style oracles quote in ETH (1e18)
        unit = unit or 10 ** 18
        sym_c, dec_c = self.token(e["collateral"])
        sym_d, dec_d = self.token(e["debt"])
        e["pair"] = f"{sym_c}/{sym_d}"
        p_c = self.word(oracle, SEL["getAssetPrice"] + w32(e["collateral"]), blk)
        p_d = self.word(oracle, SEL["getAssetPrice"] + w32(e["debt"]), blk)
        if None in (p_c, p_d, dec_c, dec_d):
            e["price_src"] = "aave price/decimals missing"
            return
        k = 1.0
        if eth_based:
            k = self.usd.eth(e["ts"])
            if k is None:
                e["price_src"] = "eth price missing"
                return
        e["seized_usd"] = e["seized"] / 10 ** dec_c * p_c / unit * k
        e["repaid_usd"] = e["repaid"] / 10 ** dec_d * p_d / unit * k
        e.update(tok_c=e["collateral"], tok_d=e["debt"], px_c=p_c / unit * k, px_d=p_d / unit * k)
        e["price_src"] = ("aave v2" if v2 else "aave") + " oracle@block" + (" (ETH-based)" if eth_based else "")

    def _compv2(self, e):
        blk = m.hx(e["block"])
        comp = self.addr(e["debt"], SEL["comptroller"])
        oracle = self.addr(comp, SEL["oracle"]) if comp else None
        if not oracle:
            e["price_src"] = "no comptroller oracle"
            return
        und_d = self.addr(e["debt"], SEL["underlying"])  # None for native cETH-style tokens
        und_c = self.addr(e["collateral"], SEL["underlying"])
        sym_d = self.token(und_d)[0] if und_d else "native"
        sym_c = self.token(und_c)[0] if und_c else "native"
        e["pair"] = f"{sym_c}/{sym_d}"
        p_d = self.word(oracle, SEL["getUnderlyingPrice"] + w32(e["debt"]), blk)
        p_c = self.word(oracle, SEL["getUnderlyingPrice"] + w32(e["collateral"]), blk)
        rate = self.word(e["collateral"], SEL["exchangeRateStored"], blk)
        if None in (p_d, p_c, rate):
            e["price_src"] = "compv2 price/rate missing"
            return
        share = self.word(e["collateral"], SEL["protocolSeizeShareMantissa"]) or 0  # part kept by the protocol
        underlying = e["seized"] * rate // 10 ** 18          # collateral underlying, base units
        to_liquidator = underlying * (10 ** 18 - share) // 10 ** 18
        # Compound oracle convention: USD = amount_base_units * price / 1e36
        e["seized_usd"] = to_liquidator * p_c / 1e36
        e["repaid_usd"] = e["repaid"] * p_d / 1e36
        dc = (self.token(und_c)[1] if und_c else 18) or 18
        dd = (self.token(und_d)[1] if und_d else 18) or 18
        e.update(tok_c=und_c or "native", tok_d=und_d or "native",
                 px_c=p_c * 10 ** dc / 1e36, px_d=p_d * 10 ** dd / 1e36)
        e["price_src"] = "comptroller oracle@block"

    def _comet(self, e):
        comet, blk = e["venue"], m.hx(e["block"])
        base_feed = self.addr(comet, SEL["baseTokenPriceFeed"])
        base_scale = self.word(comet, SEL["baseScale"])
        info = self.call(comet, SEL["getAssetInfoByAddress"] + w32(e["collateral"]))
        iw = m.words(info) if info else []
        if not base_feed or not base_scale or len(iw) < 4:
            e["price_src"] = "comet config missing"
            return
        feed, scale = word_addr(iw[2]), iw[3]
        base_tok = self.addr(comet, SEL["baseToken"])
        e["pair"] = f"{self.token(e['collateral'])[0]}/{self.token(base_tok)[0] if base_tok else '?'}"
        p_c = self.word(comet, SEL["getPrice"] + w32(feed), blk)
        p_b = self.word(comet, SEL["getPrice"] + w32(base_feed), blk)
        if None in (p_c, p_b) or not scale:
            e["price_src"] = "comet price missing"
            return
        e["seized_usd"] = e["seized"] / scale * p_c / 1e8   # Comet prices: USD, 8 decimals
        e["repaid_usd"] = e["repaid"] / base_scale * p_b / 1e8
        e.update(tok_c=e["collateral"], tok_d=base_tok or "", px_c=p_c / 1e8, px_d=p_b / 1e8)
        e["price_src"] = "comet getPrice@block"

    def _morpho(self, e):
        mid, blk = e["market_id"], m.hx(e["block"])
        raw = self.call(e["venue"], SEL["idToMarketParams"] + mid[2:])
        w = m.words(raw) if raw else []
        if len(w) < 5:
            e["price_src"] = "morpho params missing"
            return
        loan, coll, oracle = word_addr(w[0]), word_addr(w[1]), word_addr(w[2])
        sym_l, dec_l = self.token(loan)
        sym_c, dec_c = self.token(coll)
        e["pair"] = f"{sym_c}/{sym_l}"
        p = self.word(oracle, SEL["price"], blk)
        loan_px = self.usd.token(self.chain, loan, sym_l, e["ts"])
        if p is None or dec_l is None or loan_px is None:
            e["price_src"] = "morpho price missing"
            return
        seized_in_loan = e["seized"] * p // 10 ** 36   # Morpho oracle: 1e36-scaled, collateral -> loan units
        e["seized_usd"] = seized_in_loan / 10 ** dec_l * loan_px
        e["repaid_usd"] = e["repaid"] / 10 ** dec_l * loan_px
        e.update(tok_c=coll, tok_d=loan, px_d=loan_px,
                 px_c=p * 10 ** (dec_c or 18) / 1e36 / 10 ** dec_l * loan_px)
        e["price_src"] = "morpho oracle@block" + ("" if (sym_l or "").upper() in m.STABLE else " x daily USD")


    def _unit_usd(self, unit, ts):
        """(decimals, USD price) of a Euler unit of account."""
        if unit == USD_UNIT:
            return 18, 1.0
        if int(unit, 16) < 1 << 16:           # other ISO 4217 currency codes: not supported
            return None, None
        sym, dec = self.token(unit)
        return dec, self.usd.token(self.chain, unit, sym, ts)

    def _euler(self, e):
        vault, blk = e["venue"], m.hx(e["block"])
        oracle = self.addr(vault, SEL["oracle"], blk)
        unit = self.addr(vault, SEL["unitOfAccount"], blk)
        asset_d = self.addr(vault, SEL["asset"])
        asset_c = self.addr(e["collateral"], SEL["asset"])
        if not (oracle and unit and asset_d):
            e["price_src"] = "euler vault config missing"
            return
        sym_d, dec_d = self.token(asset_d)
        sym_c, dec_c = self.token(asset_c) if asset_c else ("?", None)
        e["pair"] = f"{sym_c}/{sym_d}"
        q_d = self.word(oracle, SEL["getQuote"] + w32(e["repaid"]) + w32(asset_d) + w32(unit), blk)
        # collateral = vault SHARES; the router resolves shares -> assets (same call EVK makes when liquidating)
        q_c = self.word(oracle, SEL["getQuote"] + w32(e["seized"]) + w32(e["collateral"]) + w32(unit), blk)
        dec_u, px_u = self._unit_usd(unit, e["ts"])
        if None in (q_d, q_c, dec_u, px_u, dec_d):
            e["price_src"] = "euler quote missing"
            return
        e["repaid_usd"] = q_d / 10 ** dec_u * px_u
        e["seized_usd"] = q_c / 10 ** dec_u * px_u
        assets_c = self.word(e["collateral"], SEL["convertToAssets"] + w32(e["seized"]), blk) if asset_c else None
        e.update(tok_d=asset_d, px_d=(e["repaid_usd"] / (e["repaid"] / 10 ** dec_d)) if e["repaid"] else None,
                 tok_c=asset_c, px_c=(e["seized_usd"] / (assets_c / 10 ** dec_c))
                 if assets_c and dec_c is not None else None)
        e["price_src"] = "euler getQuote@block" + ("" if unit == USD_UNIT else " (unit x daily USD)")

    def _fluid(self, e):
        vault, blk = e["venue"], m.hx(e["block"])
        raw = self.call(vault, SEL["constantsView"])
        w = m.words(raw) if raw else []
        if len(w) < 8:
            e["price_src"] = "fluid constantsView missing (not a T1 vault?)"
            return
        col, debt, dec_c, dec_d = word_addr(w[4]), word_addr(w[5]), w[6], w[7]
        if dec_c > 36 or dec_d > 36:
            e["price_src"] = "fluid: not a T1 vault (smart col/debt)"
            return
        sym_c = "native" if col == NATIVE_EEE else self.token(col)[0]
        sym_d = "native" if debt == NATIVE_EEE else self.token(debt)[0]
        e["pair"] = f"{sym_c}/{sym_d}"
        # oracle address = bits 96..255 of storage slot 1 (vaultVariables2)
        slot = self.rpc.call("eth_getStorageAt", [vault, "0x1", blk])
        oracle = word_addr(int(slot, 16) >> 96) if slot else None
        rate = self.word(oracle, SEL["getExchangeRateLiquidate"], blk) if oracle else None
        nat = m.CHAINS[self.chain][2]
        if debt == NATIVE_EEE:
            px_d = self.usd._at(f"coingecko:{nat}", e["ts"])
        else:
            px_d = self.usd.token(self.chain, debt, sym_d, e["ts"])
        if not rate or px_d is None:
            e["price_src"] = "fluid oracle/price missing"
            return
        col_in_debt = e["seized"] * rate // 10 ** 27   # 1e27 rate: collateral raw units -> debt raw units
        e["seized_usd"] = col_in_debt / 10 ** dec_d * px_d
        e["repaid_usd"] = e["repaid"] / 10 ** dec_d * px_d
        e.update(tok_c="native" if col == NATIVE_EEE else col, tok_d="native" if debt == NATIVE_EEE else debt,
                 px_d=px_d, px_c=rate / 1e27 * 10 ** dec_c / 10 ** dec_d * px_d)
        e["price_src"] = "fluid oracle@block" + ("" if (sym_d or "").upper() in m.STABLE else " x daily USD")


def _silo_q(v, oracle, amount, token, blk):
    """Silo solvency value of `amount` of `token` in the pair's quote token. Silo: no oracle = price 1
    (that token IS the quote token) - SiloSolvencyLib."""
    if int(oracle, 16) == 0:
        return amount
    return v.word(oracle, SEL["quote"] + w32(amount) + w32(token), blk)


def _silo(self, e):
    blk = m.hx(e["block"])
    cfg = self.addr(e["debt_silo"], SEL["config"])
    pair = self.call(cfg, SEL["getSilos"]) if cfg else None
    pw = m.words(pair) if pair else []
    if len(pw) < 2:
        e["price_src"] = "silo config missing"
        return
    s0, s1_ = word_addr(pw[0]), word_addr(pw[1])
    coll_silo = s1_ if s0 == e["debt_silo"] else s0
    d = m.words(self.call(cfg, SEL["getConfig"] + w32(e["debt_silo"])) or "0x")
    c = m.words(self.call(cfg, SEL["getConfig"] + w32(coll_silo)) or "0x")
    if len(d) < 8 or len(c) < 8:
        e["price_src"] = "silo getConfig missing"
        return
    tok_d, orc_d, tok_c, orc_c = word_addr(d[3]), word_addr(d[7]), word_addr(c[3]), word_addr(c[7])
    sym_d, dec_d = self.token(tok_d)
    sym_c, dec_c = self.token(tok_c)
    e["pair"] = f"{sym_c}/{sym_d}"
    q_d = _silo_q(self, orc_d, e["repaid"], tok_d, blk)
    q_c = _silo_q(self, orc_c, e["seized"], tok_c, blk)
    # the quote token: whichever side has an oracle tells it; no oracle on both = the debt token
    qt = None
    for o, t in ((orc_d, tok_d), (orc_c, tok_c)):
        if int(o, 16) != 0:
            qt = self.addr(o, SEL["quoteToken"])
            break
    qt = qt or tok_d
    sym_q, dec_q = self.token(qt)
    px_q = self.usd.token(self.chain, qt, sym_q, e["ts"])
    if None in (q_d, q_c, dec_q, px_q, dec_c, dec_d):
        e["price_src"] = "silo quote missing"
        return
    e["repaid_usd"] = q_d / 10 ** dec_q * px_q
    e["seized_usd"] = q_c / 10 ** dec_q * px_q
    e.update(tok_c=tok_c, tok_d=tok_d,
             px_c=e["seized_usd"] / (e["seized"] / 10 ** dec_c) if e["seized"] else None,
             px_d=e["repaid_usd"] / (e["repaid"] / 10 ** dec_d) if e["repaid"] else None)
    e["price_src"] = "silo solvencyOracle@block" + ("" if (sym_q or "").upper() in m.STABLE else " x daily USD")


def _dolomite(self, e):
    """DolomiteMargin.getMarketPrice(id) = USD with (36 - token decimals) decimals -> USD = amount * price / 1e36."""
    margin, blk = e["venue"], m.hx(e["block"])
    p_h = self.word(margin, SEL["getMarketPrice"] + w32(e["held_market"]), blk)
    p_o = self.word(margin, SEL["getMarketPrice"] + w32(e["owed_market"]), blk)
    tok_c = self.addr(margin, SEL["getMarketTokenAddress"] + w32(e["held_market"]))
    tok_d = self.addr(margin, SEL["getMarketTokenAddress"] + w32(e["owed_market"]))
    if None in (p_h, p_o, tok_c, tok_d):
        e["price_src"] = "dolomite price/market missing"
        return
    sym_c, dec_c = self.token(tok_c)
    sym_d, dec_d = self.token(tok_d)
    e["pair"] = f"{sym_c}/{sym_d}"
    e["seized_usd"] = e["seized"] * p_h / 1e36
    e["repaid_usd"] = e["repaid"] * p_o / 1e36
    e.update(tok_c=tok_c, tok_d=tok_d, px_c=p_h * 10 ** (dec_c or 18) / 1e36, px_d=p_o * 10 ** (dec_d or 18) / 1e36)
    e["price_src"] = "dolomite getMarketPrice@block"


def liquity2_usd(eth_gas, coll_gas, price, coll_dec, native_px):
    """the liquidator's GROSS of one Liquidation event: gas-comp native (wei) x native price + coll gas-comp x the
    branch oracle price (BOLD with 18 decimals per whole coll unit)"""
    return eth_gas / 1e18 * native_px + coll_gas / 10 ** coll_dec * price / 1e18


def _liquity2(self, e):
    ap = self.addr(e["venue"], SEL["activePool"])
    tok_c = self.addr(ap, SEL["collToken"]) if ap else None
    if not tok_c:
        e["price_src"] = "liquity2 activePool / collToken missing"
        return
    sym_c, dec_c = self.token(tok_c)
    ref = getattr(self.usd, "ref", None)
    nat = ref(self.chain, "native", e["ts"], m.CHAINS[self.chain][2]) if ref else None
    nat = nat if nat else self.usd.eth(e["ts"])      # gas comp = the chain's wrapped native (BOLD: WETH; forks ASSUMED)
    if None in (dec_c, nat):
        e["price_src"] = "liquity2 decimals / native price missing"
        return
    px_c = e["price"] / 1e18
    e["pair"] = f"{sym_c}/gas-comp"
    e["seized_usd"] = liquity2_usd(e["eth_gas"], e["coll_gas"], e["price"], dec_c, nat)
    e["repaid_usd"] = 0.0                              # nothing repaid by the liquidator (the Stability Pool offsets)
    e.update(tok_c=tok_c, tok_d=tok_c, px_c=px_c, px_d=px_c)  # both sides = the collateral: DefiLlama-checked once
    e["sp_bonus_usd"] = e["coll_sp"] / 10 ** dec_c * px_c - e["debt_offset"] / 1e18   # NOT ours: the SP depositors'
    e["price_src"] = "liquity2 gas compensation (branch oracle price + native)"


Valuer._silo, Valuer._dolomite, Valuer._liquity2 = _silo, _dolomite, _liquity2


class UsdPrices:
    """USD prices that are only second-order in Stage 1 (Morpho loan token, ETH-based Aave forks).
    Stablecoins = $1; others: daily DefiLlama history; fallback: current CoinGecko price."""

    def __init__(self, start_ts, end_ts):
        self.t0, self.t1 = start_ts - 86400, end_ts + 86400
        self.series, self.lock = {}, threading.Lock()

    def _load(self, key):
        with self.lock:
            if key in self.series:
                return self.series[key]
        days = int((self.t1 - self.t0) / 86400) + 2
        url = f"{LLAMA}/chart/{key}?start={self.t0}&span={days}&period=1d"
        pts = []
        for attempt in range(3):
            try:
                with urllib.request.urlopen(urllib.request.Request(url, headers=UA), timeout=30) as r:
                    data = json.load(r)
                pts = sorted((int(p["timestamp"]), float(p["price"]))
                             for p in (data.get("coins", {}).get(key, {}).get("prices") or []))
                break
            except Exception as ex:
                if attempt == 2:
                    print(f"    DefiLlama {key}: {str(ex)[:80]}", flush=True)
                time.sleep(2 * (attempt + 1))
        with self.lock:
            self.series[key] = pts
        return pts

    def _at(self, key, ts):
        pts = self._load(key)
        if not pts:
            return None
        return min(pts, key=lambda p: abs(p[0] - ts))[1]

    def eth(self, ts):
        return self._at("coingecko:ethereum", ts)

    def token(self, chain, addr, sym, ts):
        s = (sym or "").upper()
        if s in m.STABLE and s != "EURC":
            return 1.0
        if s in m.ETHLIKE:
            return self.eth(ts)
        if s in m.BTCLIKE:
            return self._at("coingecko:bitcoin", ts)
        return self._at(f"{LLAMA_CHAIN.get(chain, chain)}:{addr}", ts)

    def ref(self, chain, addr, ts, native_id):
        """Independent DefiLlama price of a token (no symbol shortcuts), for cross-checking oracles."""
        if addr == "native":
            return self._at(f"coingecko:{native_id}", ts)
        return self._at(f"{LLAMA_CHAIN.get(chain, chain)}:{addr}", ts)


def _check_side(usd, chain, tok, px, ts, native_id, k=1.0):
    """None if the oracle price (x k) matches DefiLlama within MAX_PRICE_DIFF, else a reason."""
    ref = usd.ref(chain, tok, ts, native_id)
    if not ref:
        return "not listed on DefiLlama", None
    if abs(px * k / ref - 1) > MAX_PRICE_DIFF:
        return f"oracle ${px * k:,.4g} vs DefiLlama ${ref:,.4g}", ref
    return None, ref


UNIT_POWERS = [10 ** n for n in range(-18, 19) if n != 0]


def unit_factor(usd, chain, sides, ts, native_id):
    """One factor that makes BOTH oracle prices match DefiLlama: the oracle's quote unit is
    the native coin, ETH, or USD with other decimals (e.g. 8 decimals read as 18 -> 1e10).
    A mock token is wrong by a random factor and fails this. Returns (factor, label) or (None, None)."""
    cands = []
    nat = usd.ref(chain, "native", ts, native_id)
    if nat:
        cands.append((nat, "native coin"))
    eth = usd.eth(ts) if hasattr(usd, "eth") else None
    if eth and (not nat or abs(eth / nat - 1) > 0.01):
        cands.append((eth, "ETH"))
    # the reverse: a USD oracle we took for ETH-based (Aave fork without BASE_CURRENCY_UNIT, e.g. Mantle 2026-11-02:
    # every price x the ETH price of that day) -> divide back. Both sides must still match DefiLlama after it.
    cands += [(1 / k, f"USD read as {label}-based, divided back") for k, label in list(cands) if k]
    cands += [(p, f"USD x 1e{round(math.log10(p))}") for p in UNIT_POWERS]
    for k, label in cands:
        if all(px and _check_side(usd, chain, tok, px, ts, native_id, k)[0] is None for _, tok, px in sides):
            return k, label
    return None, None


def verify(events, usd, chain, native_id, say=None):
    """Cross-check the oracle price of both tokens of every priced event against DefiLlama (same day).
    Sets e["verified"] and e["check"]. Catches mock tokens, fake 'USDC', broken or manipulated oracles.
    Markets whose oracle quotes in the native coin (Comet WETH market, some Compound V2 forks) are
    detected - BOTH prices off by exactly the native coin's USD price - and converted to USD."""
    tokens = {(e["tok_c"]) for e in events if e.get("tok_c")} | {(e["tok_d"]) for e in events if e.get("tok_d")}
    if say:
        say(f"[{chain}] cross-checking {len(tokens)} token prices with DefiLlama...")
    rescaled = 0
    for e in events:
        if e["bonus_usd"] is None:
            e["verified"], e["check"] = False, "not priced"
            continue
        syms = (e.get("pair") or "?/?").split("/")
        sides = [(syms[0], e.get("tok_c"), e.get("px_c")), (syms[-1], e.get("tok_d"), e.get("px_d"))]
        missing = next((sym for sym, tok, px in sides if not tok or px is None), None)
        if missing is not None:
            e["verified"], e["check"] = False, f"no oracle price for {missing}"
            continue
        fails = [(sym, _check_side(usd, chain, tok, px, e["ts"], native_id)[0]) for sym, tok, px in sides]
        bad = [(sym, why) for sym, why in fails if why]
        if not bad:
            e["verified"], e["check"] = True, "ok"
            continue
        k, unit = unit_factor(usd, chain, sides, e["ts"], native_id)
        if k is not None:
            for f in ("seized_usd", "repaid_usd", "bonus_usd", "px_c", "px_d"):
                e[f] *= k
            e["verified"], e["check"] = True, f"ok (oracle quoted in {unit}, converted to USD)"
            e["price_src"] += f" x {unit}"
            rescaled += 1
            continue
        sym, why = bad[0]
        e["verified"], e["check"] = False, f"{sym} {why}"
    if say and rescaled:
        say(f"[{chain}]   {rescaled} events had oracles quoted in another unit (native coin / ETH / decimals)"
            " -> converted to USD")
    return events


# ======================================================================== aggregation (pure)
def month(ts):
    return dt.datetime.fromtimestamp(ts, dt.timezone.utc).strftime("%Y-%m") if ts else "unknown"


def aggregate(events, days, big_usd, key_fn):
    """Group priced events by key_fn -> one summary row per group."""
    groups = defaultdict(list)
    for e in events:
        groups[key_fn(e)].append(e)
    rows = []
    scale = 30 / max(days, 1e-9)
    for key, es in groups.items():
        priced = [e for e in es if e["bonus_usd"] is not None and e.get("verified", True)]
        by_bot = defaultdict(float)
        for e in priced:
            by_bot[e["bot"]] += e["bonus_usd"]
        ranked = sorted(by_bot.values(), reverse=True)
        total = sum(ranked)
        leader = ranked[0] if ranked else 0.0
        rest = ranked[1:10]
        months = defaultdict(float)
        for e in priced:
            months[month(e["ts"])] += e["bonus_usd"]
        big = [e for e in priced if e["bonus_usd"] >= big_usd]
        gas = [e["gas_usd"] for e in es if e.get("gas_usd") is not None]
        rows.append(dict(
            key=key, liquidations=len(es), priced_share=round(len(priced) / len(es), 3),
            bonus_usd=round(total, 2), bonus_usd_30d=round(total * scale, 2),
            bots=len(by_bot), leader_share=round(leader / total, 3) if total > 0 else None,
            rank2_10_usd_30d=round(sum(rest) * scale, 2),
            # ESTIMATED: what an average bot among #2-#10 made -> a good new bot's realistic target
            est_capture_30d=round(sum(rest) / len(rest) * scale, 2) if rest else 0.0,
            big_liqs=len(big), big_share=round(sum(e["bonus_usd"] for e in big) / total, 3) if total > 0 else None,
            months_active=sum(1 for v in months.values() if v > 0),
            best_month=max(months.items(), key=lambda x: x[1])[0] if months else "",
            median_bonus_usd=round(statistics.median(e["bonus_usd"] for e in priced), 2) if priced else None,
            median_gas_usd=round(statistics.median(gas), 4) if gas else None,
            median_txi=statistics.median(e["txi"] for e in es),
        ))
    rows.sort(key=lambda r: -r["bonus_usd_30d"])
    return rows


def month_table(events):
    """{(chain, protocol): {month: bonus_usd}}"""
    out = defaultdict(lambda: defaultdict(float))
    for e in events:
        if e["bonus_usd"] is not None and e.get("verified", True):
            out[(e["chain"], e["protocol"])][month(e["ts"])] += e["bonus_usd"]
    return out


# ======================================================================== main
def scan_chain(chain, a, t0, t1, say):
    url = os.environ.get(f"RPC_{chain.upper()}") or f"https://{m.CHAINS[chain][0]}.g.alchemy.com/v2/{a.key}"
    rpc = m.RPC(url, a.rps)
    latest = m.ih(rpc.call("eth_blockNumber", []))
    head = rpc.call("eth_getBlockByNumber", [m.hx(latest), False])
    if not head:
        raise RuntimeError("RPC returned no block: is this network enabled in your Alchemy app?")
    now = m.ih(head["timestamp"])
    try:
        start = m.block_at(rpc, t0, m.FIRST_EVM_BLOCK.get(chain, 0), latest)
        end = m.block_at(rpc, min(t1, now), start, latest)
    except TypeError:
        raise RuntimeError("RPC returned no data for an old block: the provider may not serve full "
                           "history for this chain (try RPC_<CHAIN>=<archive url>)")
    say(f"[{chain}] blocks {start:,} .. {end:,}")
    hs = HyperSync(chain, a.envio_token)
    events = collect(hs, start, end, a.protocols or None)
    say(f"[{chain}] {len(events)} liquidation events ({hs.calls} HyperSync requests); "
        + ", ".join(f"{k} {sum(1 for e in events if e['protocol'] == k)}" for k in sorted(set(TOPICS.values()))))
    if a.protocols:
        events = [e for e in events if e["protocol"] in a.protocols]
    usd = UsdPrices(t0, t1)
    val = Valuer(rpc, chain, usd)
    native_id = m.CHAINS[chain][2]
    native_px = m.simple_prices([native_id]).get(native_id)
    say(f"[{chain}] pricing {len(events)} events with protocol oracles at their blocks (archive)...")
    done = [0]

    def work(e):
        val.value(e)
        done[0] += 1
        if done[0] % 500 == 0:
            say(f"[{chain}]   {done[0]}/{len(events)}  ({rpc.calls} RPC calls)")
        return e

    with ThreadPoolExecutor(max_workers=a.workers) as ex:
        list(ex.map(work, events))
    for e in events:
        e["chain"] = chain
        e["gas_usd"] = e["gas_wei"] / 1e18 * native_px if native_px else None
    if a.verify:
        verify(events, usd, chain, native_id, say)
    else:
        for e in events:
            e["verified"], e["check"] = e["bonus_usd"] is not None, "not checked"
    bad = sum(1 for e in events if e["bonus_usd"] is None)
    if bad:
        reasons = defaultdict(int)
        for e in events:
            if e["bonus_usd"] is None:
                reasons[e["price_src"] or "?"] += 1
        say(f"[{chain}] NOT priced: {bad} events -> " + "; ".join(f"{k}: {v}" for k, v in reasons.items()))
    say(f"[{chain}] done ({rpc.calls} RPC calls)")
    return events


def report(events, days, a, say):
    say("\n" + "=" * 118)
    say(f"STAGE 1 LIQUIDATION SCREEN   {a.start_s} .. {a.end_s} ({days:.0f} days)   bonus = EXACT (protocol oracle @ block)")
    say("=" * 118)

    say("\nBY PROTOCOL")
    say(f"{'chain':9} {'protocol':8} {'liqs':>6} {'bonus $/30d':>12} {'bots':>5} {'leader':>7} {'#2-#10 $/30d':>13} "
        f"{'est. you $/30d':>14} {'months':>6} {'big%':>5} {'gas $':>7} {'checked':>7}")
    proto = aggregate(events, days, a.big_usd, lambda e: (e["chain"], e["protocol"]))
    for r in proto:
        c, p = r["key"]
        say(f"{c:9} {p:8} {r['liquidations']:6d} {r['bonus_usd_30d']:12,.0f} {r['bots']:5d} "
            f"{fmt_pct(r['leader_share']):>7} {r['rank2_10_usd_30d']:13,.0f} {r['est_capture_30d']:14,.0f} "
            f"{r['months_active']:6d} {fmt_pct(r['big_share']):>5} {fmt_num(r['median_gas_usd'], 3):>7} "
            f"{fmt_pct(r['priced_share']):>7}")
    tot = sum(r["bonus_usd_30d"] for r in proto)
    cap = sum(r["est_capture_30d"] for r in proto)
    say(f"{'TOTAL':18} {sum(r['liquidations'] for r in proto):6d} {tot:12,.0f} {'':5} {'':7} {'':13} {cap:14,.0f}")

    mt = month_table(events)
    all_months = sorted({mo for d in mt.values() for mo in d})
    if all_months:
        say("\nMONTH BY MONTH  (bonus $, all bots together)")
        say(f"{'chain/protocol':18} " + " ".join(f"{mo:>9}" for mo in all_months))
        for (c, p), d in sorted(mt.items()):
            say(f"{(c + '/' + p)[:18]:18} " + " ".join(f"{d.get(mo, 0):9,.0f}" for mo in all_months))

    say(f"\nTOP MARKETS (by bonus $/30d; est. you = average of bots #2-#10)")
    say(f"{'chain':9} {'protocol':8} {'pair':22} {'liqs':>6} {'bonus $/30d':>12} {'bots':>5} {'leader':>7} "
        f"{'est. you':>9} {'med $':>8} {'big':>4} {'best month':>10}")
    mk = aggregate(events, days, a.big_usd, lambda e: (e["chain"], e["protocol"], e["venue"], e["pair"]))
    for r in mk[:a.top]:
        c, p, _, pair = r["key"]
        say(f"{c:9} {p:8} {pair[:22]:22} {r['liquidations']:6d} {r['bonus_usd_30d']:12,.0f} {r['bots']:5d} "
            f"{fmt_pct(r['leader_share']):>7} {r['est_capture_30d']:9,.0f} {fmt_num(r['median_bonus_usd'], 0):>8} "
            f"{r['big_liqs']:4d} {r['best_month']:>10}")

    excl = defaultdict(lambda: [0, 0.0, defaultdict(int)])
    for e in events:
        if e["bonus_usd"] is not None and not e.get("verified", True):
            x = excl[(e["chain"], e["protocol"], e["pair"])]
            x[0] += 1
            x[1] += e["bonus_usd"]
            x[2][e["check"]] += 1
    if excl:
        say("\nEXCLUDED from all totals above: oracle price could not be confirmed (mock token or broken oracle?)")
        say(f"{'chain':9} {'protocol':8} {'pair':22} {'liqs':>6} {'claimed bonus $':>16}  reason")
        for (c, p, pair), (n, bon, why) in sorted(excl.items(), key=lambda x: -abs(x[1][1])):
            reason = max(why.items(), key=lambda x: x[1])[0]
            say(f"{c:9} {p:8} {pair[:22]:22} {n:6d} {bon:16,.0f}  {reason}")

    say(f"""
bonus $   = collateral value the liquidator received - debt value repaid, both at the protocol's own
            oracle price AT THAT BLOCK [EXACT]. Gross: before gas, DEX swap cost and builder/priority fees.
checked   = both token prices match DefiLlama within {int(100 * MAX_PRICE_DIFF)}% on that day; others are EXCLUDED (listed above).
leader    = share of bonus won by the #1 bot.   #2-#10 = bonus won by the next 9 bots together.
est. you  = average of bots #2-#10 [ESTIMATED heuristic: what a good new bot could realistically take].
big%      = share of bonus from liquidations with bonus >= ${a.big_usd:,.0f}.   gas $ = median, native price now.
comet     = BuyCollateral (absorb pays no bonus; profit = discount when buying the absorbed collateral).
Not in Stage 1: speed after oracle update, failed attempts, DEX depth -> Stage 2 on the top markets.""")
    return proto, mk


def fmt_pct(x):
    return "-" if x is None else f"{100 * x:.0f}%"


def fmt_num(x, d):
    return "-" if x is None else f"{x:,.{d}f}"


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--chains", default="base", help=f"comma list from: {','.join(m.CHAINS)}")
    ap.add_argument("--days", type=int, default=90)
    ap.add_argument("--start", help="YYYY-MM-DD (overrides --days)")
    ap.add_argument("--end", help="YYYY-MM-DD (default: now)")
    ap.add_argument("--protocols", default="", help="limit to: aave,compv2,comet,morpho,euler,fluid,silo,dolomite,liquity2")
    ap.add_argument("--big-usd", type=float, default=1000)
    ap.add_argument("--top", type=int, default=30)
    ap.add_argument("--rps", type=float, default=15, help="RPC requests/second per chain")
    ap.add_argument("--workers", type=int, default=8)
    ap.add_argument("--key", default=os.environ.get("ALCHEMY_KEY"))
    ap.add_argument("--envio-token", default=os.environ.get("ENVIO_API_TOKEN"))
    ap.add_argument("--out-dir", default=os.path.join("results", "04-stage1-lending"),
                    help="results go to <out-dir>/<chains>/ (one folder per run, never overwritten by other chains)")
    ap.add_argument("--no-verify", dest="verify", action="store_false",
                    help="skip the DefiLlama cross-check of oracle prices (not recommended)")
    a = ap.parse_args()
    chains = [c.strip() for c in a.chains.split(",") if c.strip()]
    bad = [c for c in chains if c not in m.CHAINS]
    if bad:
        sys.exit(f"unknown chains {bad}; choose from {list(m.CHAINS)}")
    if not a.envio_token:
        sys.exit("need ENVIO_API_TOKEN (HyperSync)")
    if not a.key and not all(os.environ.get(f"RPC_{c.upper()}") for c in chains):
        sys.exit("need ALCHEMY_KEY (or RPC_<CHAIN>=url for every chain)")
    a.protocols = {p.strip() for p in a.protocols.split(",") if p.strip()}
    unknown = a.protocols - set(TOPICS.values())
    if unknown:
        sys.exit(f"unknown protocols {unknown}")

    now = int(time.time())
    t1 = int(dt.datetime.fromisoformat(a.end).replace(tzinfo=dt.timezone.utc).timestamp()) if a.end else now
    t0 = (int(dt.datetime.fromisoformat(a.start).replace(tzinfo=dt.timezone.utc).timestamp())
          if a.start else t1 - a.days * 86400)
    a.start_s, a.end_s = month(t0) + utc_day(t0), month(t1) + utc_day(t1)
    days = (t1 - t0) / 86400

    out = []

    def say(s=""):
        print(s, flush=True)
        out.append(s)

    events = []
    for c in chains:
        try:
            events += scan_chain(c, a, t0, t1, say)
        except Exception as ex:
            say(f"[{c}] SKIPPED: {str(ex)[:200]}")
    if not events:
        sys.exit("no liquidations collected")
    proto, mk = report(events, days, a, say)
    out_dir = os.path.join(a.out_dir, "_".join(chains))
    os.makedirs(out_dir, exist_ok=True)
    P = lambda name: os.path.join(out_dir, name)  # noqa: E731

    cols = ["chain", "protocol", "venue", "pair", "block", "ts", "tx", "txi", "bot", "eoa", "to", "borrower",
            "repaid", "seized", "repaid_usd", "seized_usd", "bonus_usd", "gas_usd", "prio_gwei", "price_src",
            "tok_c", "px_c", "tok_d", "px_d", "verified", "check"]
    with open(P("liqs.csv"), "w", newline="") as f:
        wr = csv.DictWriter(f, fieldnames=cols, extrasaction="ignore")
        wr.writeheader()
        wr.writerows(events)
    with open(P("markets.csv"), "w", newline="") as f:
        wr = csv.writer(f)
        wr.writerow(["chain", "protocol", "venue", "pair"] + [k for k in mk[0] if k != "key"])
        for r in mk:
            wr.writerow(list(r["key"]) + [v for k, v in r.items() if k != "key"])
    with open(P("months.csv"), "w", newline="") as f:
        wr = csv.writer(f)
        wr.writerow(["chain", "protocol", "month", "bonus_usd"])
        for (c, p), d in sorted(month_table(events).items()):
            for mo in sorted(d):
                wr.writerow([c, p, mo, round(d[mo], 2)])
    with open(P("report.txt"), "w") as f:
        f.write("\n".join(out) + "\n")
    say(f"\nsaved in {out_dir}/: report.txt liqs.csv markets.csv months.csv")


def utc_day(ts):
    return dt.datetime.fromtimestamp(ts, dt.timezone.utc).strftime("-%d")


if __name__ == "__main__":
    main()
