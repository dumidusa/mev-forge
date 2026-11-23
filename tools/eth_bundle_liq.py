#!/usr/bin/env python3
"""
idea E (2026-11-22) - can M1 liquidate on ETHEREUM with Flashbots-style bundles (a lost bundle costs $0)?
Step 1 = data: which part of the Ethereum liquidation money is PUBLIC (a race a new bundle bot can enter),
what the winners pay the builder, and what is left for us at a 2 / 5 / 10 % share.

  venues   Aave v3 Core + Prime + EtherFi pools, SparkLend pool, Morpho Blue (addresses verified on-chain
           2026-11-22: pool.ADDRESSES_PROVIDER().getPool() == pool; Morpho code + owner())
  logs     HyperSync (ENVIO_API_TOKEN, 90 days in minutes) or any RPC with eth_getLogs (publicnode keeps ~1 day:
           smoke test only). Per liq tx: receipt (gas, fee, tx index); per block: miner, base fee; per liq block:
           the Chainlink logs of that block (SecondaryRoundIdUpdated / AnswerUpdated / NewTransmission)
  class    SVR_INTX       SecondaryRoundIdUpdated inside the liq tx, before the liq log (Atlas style)
           SVR_BUNDLE     SecondaryRoundIdUpdated 1..GAP txs before the liq in the same block = the SVR update
                          tx + its backrun (OBSERVED 2026-11-22: block 26,467,682 tx 4 = update, tx 5 = liq)
           SVR_SAMEBLOCK  an SVR update earlier in the block, but not right before (leftover of the auction)
           PUBLIC_SAMEBLOCK  a public Chainlink update earlier in the same block (no SVR) -> backrun race
           PUBLIC_LATER   no oracle update before it in the block (price public since an earlier block, or
                          interest) -> open race, anyone can send it
           ASSUMED: any Chainlink log in the block counts (feeds are not mapped to markets)
  bribe    what the winner paid the builder (OBSERVED, ETH): priority fee x gas + direct ETH transfers to the
           block's miner (Blockscout v2 internal txs, no key, paginated). A tx with several liqs: split by GROSS
  GROSS    Aave: seized x P(collateral) - repaid x P(debt); Morpho: repaid x P(debt) x (LIF - 1), LIF from the
           market's LLTV (Morpho: min(1.15, 1 / (1 - 0.3 (1 - LLTV)))). Prices = DefiLlama at the block time
           (ESTIMATED, not the protocol oracle: no free archive here). A row whose implied bonus is outside
           [-5 %, +25 %] or whose token has no DefiLlama price = UNVERIFIED, left out (CLAUDE.md §6)
  NET us   if we had won row i at the winner's price: GROSS x KEEP - winner's bribe x (1 + OUTBID) - our gas
           (OUR_GAS x base fee). KEEP / OUTBID / OUR_GAS = ASSUMED (flags). est(s) = s x sum(NET us > MIN) per 30 d

Output (--out-dir, default results/71-eth-liq-bundle): liqs.csv (one row per liquidation), report.txt, summary.json
Run:  python3 tools/eth_bundle_liq.py --days 90                  (HyperSync: needs ENVIO_API_TOKEN)
      python3 tools/eth_bundle_liq.py --blocks 6000 --source rpc (smoke: publicnode, last ~20 h, no keys)
"""
import argparse
import csv
import datetime as dt
import json
import os
import statistics
import sys
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
from collections import Counter, defaultdict

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liq_survey_multi as m  # noqa: E402

# ---------------------------------------------------------------- constants (verified 2026-11-22)
VENUES = {   # emitter -> (venue, kind). On-chain check: ADDRESSES_PROVIDER().getPool() round trip / Morpho owner()
    "0x87870bca3f3fd6335c3f4ce8392d69350b4fa4e2": ("aave_core", "aave"),
    "0x4e033931ad43597d96d6bcc25c280717730b58b1": ("aave_prime", "aave"),
    "0x0aa97c284e98396202b6a04024f5e2c65026f3c0": ("aave_etherfi", "aave"),
    "0xc13e21b648a5ee794902342038ff3adab66be987": ("spark", "aave"),
    "0xbbbbbbbbbb9cc5e90e3b3af64bdaf62c37eeffcb": ("morpho", "morpho"),
}
MORPHO = "0xbbbbbbbbbb9cc5e90e3b3af64bdaf62c37eeffcb"
# keccak256 of the signatures (internal/keccak, 2026-11-22; pinned in tools/test_eth_bundle_liq.py)
T_AAVE = "0xe413a321e8681d831f4dbccbca790d2952b56f977908e45be37335533e005286"       # LiquidationCall(address,address,address,uint256,uint256,address,bool)
T_MORPHO = "0xa4946ede45d0c6f06a0f5ce92c9ad3b4751452d2fe0e25010783bcab57a67e41"     # Liquidate(bytes32,address,address,uint256,uint256,uint256,uint256,uint256)
T_SECONDARY = "0x8d530b9ddc4b318d28fdd4c3a21fcfecece54c1a72a824f262985b99afef009b"  # SecondaryRoundIdUpdated(uint32)
T_ANSWER = "0x0559884fd3a460db3073b7fc896cc77986f16e378210ded43186175bf646fc5f"     # AnswerUpdated(int256,uint256,uint256)
T_NEWTX = "0xc797025feeeaf2cd924c99e9205acb8ec04d5cad21c41ce637a38fb6dee6016a"      # NewTransmission(uint32,int192,address,uint32,int192[],bytes,int192,bytes32,uint40)
ORACLE_TOPICS = (T_SECONDARY, T_ANSWER, T_NEWTX)
SEL_ID_TO_PARAMS = "0x2c3c9157"   # idToMarketParams(bytes32)
SEL_DECIMALS, SEL_SYMBOL = "0x313ce567", "0x95d89b41"
WETH = "0xc02aaa39b223fe8d0a0e5c4f27ead9083c756cc2"

CLASSES = ("SVR_INTX", "SVR_BUNDLE", "SVR_SAMEBLOCK", "PUBLIC_SAMEBLOCK", "PUBLIC_LATER")
AUCTION = ("SVR_INTX", "SVR_BUNDLE")
OPEN = ("PUBLIC_SAMEBLOCK", "PUBLIC_LATER")
BLOCKS_PER_DAY = 7200      # 12 s slots (OBSERVED Blockscout average_block_time 12.0 s, 2026-11-22)
BLOCKSCOUT = "https://eth.blockscout.com"
LLAMA = os.environ.get("LLAMA_COINS_URL", "https://coins.llama.fi")
UA = {"Content-Type": "application/json", "User-Agent": "eth-bundle-liq/1.0"}
WAD = 10 ** 18

OUT = []


def say(s=""):
    print(s, flush=True)
    OUT.append(s)


# ---------------------------------------------------------------- pure helpers (unit-tested)
def morpho_lif(lltv_wad):
    """Morpho Blue liquidation incentive factor (WAD): min(1.15, 1 / (1 - 0.3 x (1 - lltv))), rounding down
    like MathLib.wDivDown / wMulDown (Morpho.sol, ConstantsLib: MAX_LIF 1.15e18, CURSOR 0.3e18)."""
    cursor, max_lif = 3 * 10 ** 17, 115 * 10 ** 16
    denom = WAD - (cursor * (WAD - lltv_wad)) // WAD
    return min(max_lif, (WAD * WAD) // denom)


def classify(liq_txi, liq_logi, liq_tx, oracle_logs, gap=3):
    """oracle_logs: [(tx_index, log_index, tx_hash, topic0)] of the liq's block. Returns (class, svr_txi)."""
    sec_in, sec_bundle, sec_before, pub_before = None, None, None, False
    for txi, logi, h, t0 in oracle_logs:
        if t0 == T_SECONDARY:
            if h == liq_tx and logi < liq_logi:
                sec_in = txi
            elif liq_txi - gap <= txi < liq_txi:
                sec_bundle = txi if sec_bundle is None else max(sec_bundle, txi)
            elif txi < liq_txi:
                sec_before = txi
        elif t0 in (T_ANSWER, T_NEWTX) and (txi < liq_txi or (h == liq_tx and logi < liq_logi)):
            pub_before = True
    if sec_in is not None:
        return "SVR_INTX", sec_in
    if sec_bundle is not None:
        return "SVR_BUNDLE", sec_bundle
    if sec_before is not None:
        return "SVR_SAMEBLOCK", sec_before
    return ("PUBLIC_SAMEBLOCK" if pub_before else "PUBLIC_LATER"), None


def gross_aave(seized, repaid, dec_c, dec_d, px_c, px_d):
    """(GROSS USD, implied bonus fraction) for an Aave-style LiquidationCall. seized = collateral to the
    liquidator (the protocol fee is already taken out in the event amount, Aave v3 LiquidationLogic)."""
    rep = repaid / 10 ** dec_d * px_d
    got = seized / 10 ** dec_c * px_c
    return got - rep, (got / rep - 1) if rep > 0 else None


def gross_morpho(repaid, dec_d, px_d, lif_wad):
    return repaid / 10 ** dec_d * px_d * (lif_wad - WAD) / WAD


def split(total, weights):
    """split total over rows by weight (equal split if all weights are 0)"""
    s = sum(max(w, 0) for w in weights)
    if s <= 0:
        return [total / len(weights)] * len(weights) if weights else []
    return [total * max(w, 0) / s for w in weights]


def net_us(gross, bribe_usd, base_fee_wei, eth_usd, keep, outbid, our_gas):
    """our NET if we had won this row, paying a bit more than the winner's bribe, with our own (single) gas"""
    return gross * keep - bribe_usd * (1 + outbid) - our_gas * base_fee_wei / 1e18 * eth_usd


def pct(xs, q):
    if not xs:
        return 0.0
    xs = sorted(xs)
    k = (len(xs) - 1) * q
    lo, hi = int(k), min(int(k) + 1, len(xs) - 1)
    return xs[lo] + (xs[hi] - xs[lo]) * (k - lo)


def internal_coinbase_wei(items, miner):
    """sum of the ETH value of internal calls (not delegatecalls) to the block's miner"""
    miner = miner.lower()
    tot = 0
    for x in items:
        to = ((x.get("to") or {}).get("hash") or "").lower()
        if to == miner and (x.get("type") or "call") != "delegatecall" and x.get("success", True) is not False:
            tot += int(x.get("value") or 0)
    return tot


# ---------------------------------------------------------------- network
class Limiter:
    def __init__(self, rps):
        self.gap, self.lock, self.last = 1.0 / rps, threading.Lock(), 0.0

    def wait(self):
        with self.lock:
            w = self.last + self.gap - time.time()
            if w > 0:
                time.sleep(w)
            self.last = time.time()


def http_json(url, body=None, headers=None, lim=None, retries=8, timeout=60):
    """GET / POST JSON, bounded retries on 429 / 5xx / network errors (CLAUDE.md §9 rule 3)"""
    data = json.dumps(body).encode() if body is not None else None
    for attempt in range(retries):
        if lim:
            lim.wait()
        try:
            req = urllib.request.Request(url, data=data, headers=headers or UA)
            with urllib.request.urlopen(req, timeout=timeout) as r:
                return json.load(r)
        except urllib.error.HTTPError as e:
            if e.code == 429 or e.code >= 500:
                time.sleep(min(3 * 2 ** attempt, 60))
                continue
            raise RuntimeError(f"HTTP {e.code} {url.split('?')[0]}: {e.read()[:200]!r}")
        except Exception:
            if attempt == retries - 1:
                raise
            time.sleep(min(2 ** attempt, 30))
    raise RuntimeError(f"too many retries: {url.split('?')[0]}")


class Source:
    """liquidation logs + tx + block data + oracle logs per block, from HyperSync or a plain RPC"""

    def __init__(self, a, rpc):
        self.a, self.rpc = a, rpc
        self.token = os.environ.get("ENVIO_API_TOKEN")
        self.use_hs = a.source == "hypersync" or (a.source == "auto" and bool(self.token))
        if a.source == "hypersync" and not self.token:
            sys.exit("--source hypersync needs ENVIO_API_TOKEN (env only)")
        self.hs_url = os.environ.get("HYPERSYNC_URL_ETHEREUM") or "https://1.hypersync.xyz/query"
        self.hs_lim = Limiter(3)

    # -- HyperSync
    def _hs(self, q):
        hdr = {**UA, "Authorization": f"Bearer {self.token}"}
        for attempt in range(8):
            self.hs_lim.wait()
            try:
                req = urllib.request.Request(self.hs_url, data=json.dumps(q).encode(), headers=hdr)
                with urllib.request.urlopen(req, timeout=180) as r:
                    return json.load(r)
            except urllib.error.HTTPError as e:
                if e.code in (401, 403):
                    sys.exit(f"HyperSync auth failed ({e.code}): check ENVIO_API_TOKEN")
                if attempt == 7:
                    raise
                time.sleep(min(2 ** attempt * 2, 60))
            except Exception:
                if attempt == 7:
                    raise
                time.sleep(min(2 ** attempt * 2, 60))

    def _hs_all(self, q, start, end, label):
        frm, last = start, 0.0
        while frm <= end:
            res = self._hs(dict(q, from_block=frm, to_block=end + 1))
            d = res.get("data") or []
            for bt in (d if isinstance(d, list) else [d]):
                yield bt
            nxt = res.get("next_block")
            if time.time() - last > 10:
                last = time.time()
                say(f"    {label}: {100 * (min(nxt or end, end) - start) / max(end - start, 1):5.1f} %")
            if nxt is None or nxt <= frm:
                break
            frm = nxt

    def liq_rows(self, start, end):
        """[(log, tx, block)] with plain dicts: log{block,txi,logi,tx,address,topics,data}, tx{...}, block{...}"""
        if self.use_hs:
            return self._liq_hs(start, end)
        return self._liq_rpc(start, end)

    def _liq_hs(self, start, end):
        q = {"logs": [{"address": list(VENUES), "topics": [[T_AAVE, T_MORPHO]]}],
             "field_selection": {
                 "log": ["block_number", "log_index", "transaction_index", "transaction_hash", "address",
                         "topic0", "topic1", "topic2", "topic3", "data"],
                 "transaction": ["hash", "from", "to", "transaction_index", "gas_used", "effective_gas_price", "status"],
                 "block": ["number", "timestamp", "base_fee_per_gas", "miner"]}}
        logs, txs, blocks = [], {}, {}
        for bt in self._hs_all(q, start, end, "liquidation logs"):
            for b in bt.get("blocks") or []:
                blocks[m.ih(b["number"])] = dict(ts=m.ih(b["timestamp"]), base_fee=m.ih(b.get("base_fee_per_gas") or 0),
                                                 miner=(b.get("miner") or "").lower())
            for t in bt.get("transactions") or []:
                txs[t["hash"].lower()] = dict(frm=(t.get("from") or "").lower(), to=(t.get("to") or "").lower(),
                                              txi=m.ih(t["transaction_index"]), gas_used=m.ih(t["gas_used"]),
                                              eff=m.ih(t["effective_gas_price"]), status=m.ih(t.get("status", 1)))
            for lg in bt.get("logs") or []:
                logs.append(dict(block=m.ih(lg["block_number"]), logi=m.ih(lg["log_index"]),
                                 txi=m.ih(lg["transaction_index"]), tx=lg["transaction_hash"].lower(),
                                 address=lg["address"].lower(),
                                 topics=[t for t in (lg.get("topic0"), lg.get("topic1"), lg.get("topic2"), lg.get("topic3")) if t],
                                 data=lg.get("data") or "0x"))
        return [(lg, txs.get(lg["tx"]), blocks.get(lg["block"])) for lg in logs]

    def _liq_rpc(self, start, end):
        raw, frm, size, last = [], start, self.a.chunk, 0.0
        while frm <= end:
            to = min(frm + size - 1, end)
            try:
                res = self.rpc.call("eth_getLogs", [{"fromBlock": m.hx(frm), "toBlock": m.hx(to),
                                                     "address": list(VENUES), "topics": [[T_AAVE, T_MORPHO]]}])
            except m.RPCError as e:
                if size <= 50:
                    raise RuntimeError(f"eth_getLogs keeps failing at {frm}: {str(e)[:120]} "
                                       "(publicnode keeps only ~1 day of logs: use --source hypersync)")
                size //= 2
                continue
            raw += res
            frm = to + 1
            if time.time() - last > 10:
                last = time.time()
                say(f"    logs {100 * (frm - start) / max(end - start, 1):5.1f} %  found {len(raw)}")
        logs = [dict(block=m.ih(x["blockNumber"]), logi=m.ih(x["logIndex"]), txi=m.ih(x["transactionIndex"]),
                     tx=x["transactionHash"].lower(), address=x["address"].lower(), topics=[t.lower() for t in x["topics"]],
                     data=x["data"]) for x in raw if not x.get("removed")]
        txs, blocks = {}, {}
        for i, h in enumerate(dict.fromkeys(lg["tx"] for lg in logs)):
            r = self.rpc.call("eth_getTransactionReceipt", [h])
            if r:
                txs[h] = dict(frm=r["from"].lower(), to=(r.get("to") or "").lower(), txi=m.ih(r["transactionIndex"]),
                              gas_used=m.ih(r["gasUsed"]), eff=m.ih(r["effectiveGasPrice"]), status=m.ih(r["status"]))
            if (i + 1) % 100 == 0:
                say(f"    receipts {i + 1}")
        for b in sorted({lg["block"] for lg in logs}):
            h = self.rpc.call("eth_getBlockByNumber", [m.hx(b), False])
            blocks[b] = dict(ts=m.ih(h["timestamp"]), base_fee=m.ih(h.get("baseFeePerGas") or 0), miner=h["miner"].lower())
        return [(lg, txs.get(lg["tx"]), blocks.get(lg["block"])) for lg in logs]

    def oracle_logs(self, blocks, start, end):
        """{block: [(txi, logi, tx, topic0)]} for the given blocks"""
        want, out = set(blocks), defaultdict(list)
        if self.use_hs:
            q = {"logs": [{"topics": [list(ORACLE_TOPICS)]}],
                 "field_selection": {"log": ["block_number", "log_index", "transaction_index", "transaction_hash", "topic0"]}}
            for bt in self._hs_all(q, start, end, "oracle logs"):
                for lg in bt.get("logs") or []:
                    b = m.ih(lg["block_number"])
                    if b in want:
                        out[b].append((m.ih(lg["transaction_index"]), m.ih(lg["log_index"]),
                                       lg["transaction_hash"].lower(), (lg.get("topic0") or "").lower()))
            return out
        for i, b in enumerate(sorted(want)):   # publicnode: address-free getLogs for ONE block is allowed
            for x in self.rpc.call("eth_getLogs", [{"fromBlock": m.hx(b), "toBlock": m.hx(b), "topics": [list(ORACLE_TOPICS)]}]):
                out[b].append((m.ih(x["transactionIndex"]), m.ih(x["logIndex"]), x["transactionHash"].lower(), x["topics"][0].lower()))
            if (i + 1) % 100 == 0:
                say(f"    oracle logs {i + 1}/{len(want)} blocks")
        return out


# ---------------------------------------------------------------- tokens, markets, prices
class Meta:
    def __init__(self, rpc, cache):
        self.rpc, self.cache = rpc, cache
        self.cache.setdefault("tok", {})
        self.cache.setdefault("mkt", {})

    def token(self, addr):
        c = self.cache["tok"]
        if addr not in c:
            try:
                dec = m.ih(self.rpc.call("eth_call", [{"to": addr, "data": SEL_DECIMALS}, "latest"]))
            except Exception:
                dec = None
            sym = "?"
            try:
                raw = self.rpc.call("eth_call", [{"to": addr, "data": SEL_SYMBOL}, "latest"])
                b = bytes.fromhex(raw[2:])
                if len(b) >= 96:
                    n = int.from_bytes(b[32:64], "big")
                    sym = b[64:64 + n].decode(errors="ignore")
                elif len(b) == 32:
                    sym = b.rstrip(b"\0").decode(errors="ignore")
            except Exception:
                pass
            c[addr] = dict(dec=dec, sym=sym or "?")
        return c[addr]

    def market(self, mid):
        c = self.cache["mkt"]
        if mid not in c:
            raw = self.rpc.call("eth_call", [{"to": MORPHO, "data": SEL_ID_TO_PARAMS + mid[2:].rjust(64, "0")}, "latest"])
            w = m.words(raw)
            c[mid] = dict(loan="0x" + f"{w[0]:064x}"[-40:], coll="0x" + f"{w[1]:064x}"[-40:],
                          oracle="0x" + f"{w[2]:064x}"[-40:], lltv=w[4])
        return c[mid]


class Prices:
    """DefiLlama batchHistorical: price of (token, ts) within +-1 h (ESTIMATED: DEX/CEX aggregate, not the oracle)"""

    def __init__(self, cache, lim):
        self.cache, self.lim = cache.setdefault("px", {}), lim

    @staticmethod
    def key(coin, ts):
        return f"{coin}@{ts // 300 * 300}"   # 5-minute buckets

    def load(self, pairs):
        todo = defaultdict(set)
        for coin, ts in pairs:
            if self.key(coin, ts) not in self.cache:
                todo[coin].add(ts // 300 * 300)
        items = [(c, t) for c, ts in todo.items() for t in sorted(ts)]
        for i in range(0, len(items), 80):
            part = defaultdict(list)
            for c, t in items[i:i + 80]:
                part[c].append(t)
            url = f"{LLAMA}/batchHistorical?coins={urllib.parse.quote(json.dumps(part))}&searchWidth=3600"
            try:
                d = http_json(url, lim=self.lim, timeout=60)
            except Exception as ex:
                say(f"    DefiLlama batch failed: {str(ex)[:100]}")
                continue
            for c, ts in part.items():
                pts = (d.get("coins", {}).get(c, {}) or {}).get("prices") or []
                for t in ts:
                    best = min(pts, key=lambda p: abs(p["timestamp"] - t), default=None)
                    ok = best and abs(best["timestamp"] - t) <= 3600
                    self.cache[self.key(c, t)] = float(best["price"]) if ok else None
            if (i // 80) % 10 == 9:
                say(f"    prices {min(i + 80, len(items))}/{len(items)}")

    def get(self, coin, ts):
        return self.cache.get(self.key(coin, ts))


def bribe_of(tx, miner, cache, lim, max_pages):
    """direct ETH to the miner inside the tx (wei), from Blockscout v2 internal txs; None if not readable"""
    if tx in cache:
        return cache[tx]
    items, params, truncated = [], None, False
    for page in range(max_pages):
        q = ("?" + urllib.parse.urlencode({k: (str(v).lower() if isinstance(v, bool) else v) for k, v in params.items()})) if params else ""
        try:
            d = http_json(f"{BLOCKSCOUT}/api/v2/transactions/{tx}/internal-transactions{q}", lim=lim, timeout=60)
        except Exception as ex:
            say(f"    Blockscout {tx[:12]}: {str(ex)[:80]}")
            cache[tx] = None
            return None
        items += d.get("items") or []
        params = d.get("next_page_params")
        if not params:
            break
    else:
        truncated = True
    v = internal_coinbase_wei(items, miner)
    cache[tx] = dict(wei=v, truncated=truncated)
    return cache[tx]


# ---------------------------------------------------------------- main study
def decode(lg):
    venue, kind = VENUES[lg["address"]]
    w = m.words(lg["data"])
    t = lg["topics"]
    if kind == "aave" and t[0] == T_AAVE and len(t) == 4 and len(w) >= 3:
        return dict(venue=venue, kind=kind, coll=m.addr_from_topic(t[1]), debt=m.addr_from_topic(t[2]),
                    borrower=m.addr_from_topic(t[3]), repaid=w[0], seized=w[1], liquidator="0x" + f"{w[2]:064x}"[-40:])
    if kind == "morpho" and t[0] == T_MORPHO and len(t) == 4 and len(w) >= 5:
        return dict(venue=venue, kind=kind, market=t[1].lower(), liquidator=m.addr_from_topic(t[2]),
                    borrower=m.addr_from_topic(t[3]), repaid=w[0], seized=w[2], bad_debt=w[3])
    return None


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--days", type=float, default=90)
    ap.add_argument("--blocks", type=int, default=0, help="window in blocks (overrides --days; smoke test)")
    ap.add_argument("--end-block", type=int, default=0, help="last block (default: head - 5)")
    ap.add_argument("--source", choices=("auto", "hypersync", "rpc"), default="auto")
    ap.add_argument("--chunk", type=int, default=1000, help="eth_getLogs window (rpc source)")
    ap.add_argument("--rps", type=float, default=6, help="RPC calls per second")
    ap.add_argument("--bs-rps", type=float, default=4, help="Blockscout calls per second (free: 10 per s burst)")
    ap.add_argument("--max-pages", type=int, default=60, help="Blockscout internal-tx pages per tx (50 per page)")
    ap.add_argument("--svr-sample", type=int, default=40, help="biggest auction rows whose builder payment is read")
    ap.add_argument("--gap", type=int, default=3, help="SVR_BUNDLE: update at most this many txs before (ASSUMED)")
    ap.add_argument("--keep", type=float, default=0.97, help="share of GROSS kept after selling the collateral (ASSUMED)")
    ap.add_argument("--outbid", type=float, default=0.05, help="we pay the winner's bribe x (1 + this) to win (ASSUMED)")
    ap.add_argument("--our-gas", type=int, default=450_000, help="our gas for flash loan + liq + swap (ASSUMED)")
    ap.add_argument("--min-profit", type=float, default=1.0, help="USD; rows below are skipped (RULE 1)")
    ap.add_argument("--out-dir", default="results/71-eth-liq-bundle")
    a = ap.parse_args()

    os.makedirs(a.out_dir, exist_ok=True)
    cache_path = os.path.join(a.out_dir, "cache.json")
    cache = {}
    if os.path.exists(cache_path):
        with open(cache_path) as fh:
            cache = json.load(fh)
    url = m.rpc_url("ethereum", os.environ.get("ALCHEMY_KEY")) or m.PUBLIC_RPC["ethereum"]
    rpc = m.RPC(url, a.rps)
    src = Source(a, rpc)
    head = m.ih(rpc.call("eth_blockNumber", []))
    end = a.end_block or head - 5
    start = end - (a.blocks or int(a.days * BLOCKS_PER_DAY)) + 1
    say(f"ETH BUNDLE LIQ STUDY (idea E) - blocks {start:,}..{end:,} ({end - start + 1:,} blocks) · logs via "
        f"{'HyperSync' if src.use_hs else 'RPC ' + m.provider_of(url)} · bribes via Blockscout · prices DefiLlama")
    say(f"  run {dt.datetime.now(dt.timezone.utc):%Y-%m-%d %H:%M} UTC · ASSUMED keep {a.keep:.0%} · outbid {a.outbid:.0%} "
        f"· our gas {a.our_gas:,} · min profit ${a.min_profit} · bundle gap {a.gap} txs")

    # 1. liquidation logs + tx + block
    t0 = time.time()
    triples = src.liq_rows(start, end)
    say(f"  {len(triples)} liquidation logs ({time.time() - t0:.0f} s)")
    rows = []
    for lg, tx, blk in triples:
        e = decode(lg)
        if not e or not tx or not blk or tx["status"] != 1:
            continue
        e.update(block=lg["block"], logi=lg["logi"], txi=lg["txi"], tx=lg["tx"], ts=blk["ts"], miner=blk["miner"],
                 base_fee=blk["base_fee"], eoa=tx["frm"], to=tx["to"], gas_used=tx["gas_used"], eff=tx["eff"])
        rows.append(e)
    if not rows:
        say("no liquidations in the window")
    t_first = min((r["ts"] for r in rows), default=0)
    t_last = max((r["ts"] for r in rows), default=0)
    days = max((end - start + 1) / BLOCKS_PER_DAY, 1e-9)

    # 2. oracle logs per liq block -> class
    orl = src.oracle_logs({r["block"] for r in rows}, start, end)
    for r in rows:
        r["cls"], r["svr_txi"] = classify(r["txi"], r["logi"], r["tx"], orl.get(r["block"], []), a.gap)

    # 3. tokens, markets, prices
    meta = Meta(rpc, cache)
    for r in rows:
        if r["kind"] == "morpho":
            mk = meta.market(r["market"])
            r["coll"], r["debt"], r["lltv"] = mk["coll"], mk["loan"], mk["lltv"]
        r["tc"], r["td"] = meta.token(r["coll"]), meta.token(r["debt"])
        r["pair"] = f"{r['tc']['sym']}/{r['td']['sym']}"
    prices = Prices(cache, Limiter(3))
    prices.load([(f"ethereum:{r[k]}", r["ts"]) for r in rows for k in ("coll", "debt")] +
                [("coingecko:ethereum", r["ts"]) for r in rows])
    for r in rows:
        pc, pd = prices.get(f"ethereum:{r['coll']}", r["ts"]), prices.get(f"ethereum:{r['debt']}", r["ts"])
        r["eth_usd"] = prices.get("coingecko:ethereum", r["ts"]) or 0.0
        r["px_c"], r["px_d"] = pc, pd
        dc, dd = r["tc"]["dec"], r["td"]["dec"]
        r["gross"], r["frac"], r["verified"], r["why"] = None, None, False, ""
        if pc is None or pd is None or dc is None or dd is None:
            r["why"] = "no DefiLlama price" if (pc is None or pd is None) else "no decimals"
            continue
        if r["kind"] == "aave":
            g, f = gross_aave(r["seized"], r["repaid"], dc, dd, pc, pd)
        else:
            lif = morpho_lif(r["lltv"])
            g = gross_morpho(r["repaid"], dd, pd, lif)
            rep = r["repaid"] / 10 ** dd * pd
            f = (r["seized"] / 10 ** dc * pc / rep - 1) if rep > 0 else None   # price cross-check of the LIF math
            if f is not None and abs(f - (lif - WAD) / WAD) > 0.25:
                r["why"] = f"collateral price off: implied {f:+.1%} vs LIF {(lif - WAD) / WAD:+.1%}"
                r["gross"], r["frac"] = g, f
                continue
        r["gross"], r["frac"] = g, f
        if f is None or not (-0.05 <= f <= 0.25):
            r["why"] = f"implied bonus {f if f is None else round(f, 4)} outside [-5 %, +25 %]"
            continue
        r["verified"] = True

    # 4. gas + bribe per tx (split over the tx's liq rows by GROSS)
    by_tx = defaultdict(list)
    for r in rows:
        by_tx[r["tx"]].append(r)
    bribe_cache = cache.setdefault("bribe", {})
    want_bribe = {r["tx"] for r in rows if r["cls"] not in AUCTION}
    auction_tx = sorted({r["tx"] for r in rows if r["cls"] in AUCTION},
                        key=lambda h: -sum(x["gross"] or 0 for x in by_tx[h]))[:a.svr_sample]
    want_bribe |= set(auction_tx)
    lim_bs = Limiter(a.bs_rps)
    say(f"  builder payments: {len(want_bribe)} txs via Blockscout ({len(auction_tx)} auction txs sampled)")
    for i, h in enumerate(sorted(want_bribe)):
        bribe_of(h, by_tx[h][0]["miner"], bribe_cache, lim_bs, a.max_pages)
        if (i + 1) % 50 == 0:
            say(f"    {i + 1}/{len(want_bribe)} txs")
            with open(cache_path, "w") as fh:
                json.dump(cache, fh)
    for h, rs in by_tx.items():
        r0 = rs[0]
        prio_wei = max(r0["eff"] - r0["base_fee"], 0) * r0["gas_used"]
        burn_wei = r0["base_fee"] * r0["gas_used"]
        b = bribe_cache.get(h) if h in want_bribe else None
        cb_wei = b["wei"] if b else None
        ws = [x["gross"] or 0 for x in rs]
        for x, prio_s, burn_s, cb_s, gas_s in zip(rs, split(prio_wei, ws), split(burn_wei, ws),
                                                  split(cb_wei or 0, ws), split(r0["gas_used"], ws)):
            x["n_in_tx"] = len(rs)
            x["gas_share"] = gas_s
            x["prio_usd"] = prio_s / 1e18 * x["eth_usd"]
            x["burn_usd"] = burn_s / 1e18 * x["eth_usd"]
            x["coinbase_usd"] = cb_s / 1e18 * x["eth_usd"] if cb_wei is not None else None
            x["bribe_read"] = cb_wei is not None
            x["bribe_trunc"] = bool(b and b.get("truncated"))
            x["bribe_usd"] = x["prio_usd"] + (x["coinbase_usd"] or 0)
            if x["gross"] is not None:
                x["net_winner"] = x["gross"] * a.keep - x["bribe_usd"] - x["burn_usd"]
                x["net_us"] = net_us(x["gross"], x["bribe_usd"], x["base_fee"], x["eth_usd"], a.keep, a.outbid, a.our_gas)
    with open(cache_path, "w") as fh:
        json.dump(cache, fh)

    report(rows, a, start, end, days, t_first, t_last)


def fmt_day(ts):
    return dt.datetime.fromtimestamp(ts, dt.timezone.utc).strftime("%Y-%m-%d")


def report(rows, a, start, end, days, t_first, t_last):
    per30 = 30 / days
    ver = [r for r in rows if r["verified"]]
    unv = [r for r in rows if not r["verified"]]
    say(f"\n1. LIQUIDATIONS ({len(rows)} rows, {days:.1f} days; first {fmt_day(t_first) if t_first else '-'} "
        f"last {fmt_day(t_last) if t_last else '-'})")
    say(f"   verified {len(ver)} · UNVERIFIED {len(unv)} (left out: "
        f"{', '.join(f'{k} {v}' for k, v in Counter(r['why'].split(':')[0] for r in unv).most_common(4))})")
    tot = sum(r["gross"] for r in ver)
    say(f"   GROSS all bots ${tot:,.0f} in the window = ${tot * per30:,.0f} / 30 d (ESTIMATED, DefiLlama prices)")
    say("\n   by class              rows      GROSS $   share   → who can take it")
    for c in CLASSES:
        rs = [r for r in ver if r["cls"] == c]
        g = sum(r["gross"] for r in rs)
        who = {"SVR_INTX": "auction (in tx)", "SVR_BUNDLE": "SVR auction (bundle backrun)",
               "SVR_SAMEBLOCK": "after an SVR update, not right after", "PUBLIC_SAMEBLOCK": "public update, same block",
               "PUBLIC_LATER": "public, later block / interest"}[c]
        say(f"   {c:18s} {len(rs):5d} {g:>12,.0f}  {100 * g / max(tot, 1e-9):5.1f} %  {who}")
    say("\n   by venue              rows      GROSS $   SVR share (of $)")
    for v in sorted({r["venue"] for r in ver}):
        rs = [r for r in ver if r["venue"] == v]
        g = sum(r["gross"] for r in rs)
        s = sum(r["gross"] for r in rs if r["cls"] in AUCTION)
        say(f"   {v:18s} {len(rs):5d} {g:>12,.0f}  {100 * s / max(g, 1e-9):5.1f} %")
    say("\n   top markets (pair @ venue)      rows      GROSS $   SVR %   OPEN $")
    by_mkt = defaultdict(list)
    for r in ver:
        by_mkt[f"{r['pair']} @ {r['venue']}"].append(r)
    for k, rs in sorted(by_mkt.items(), key=lambda kv: -sum(r["gross"] for r in kv[1]))[:12]:
        g = sum(r["gross"] for r in rs)
        s = sum(r["gross"] for r in rs if r["cls"] in AUCTION)
        o = sum(r["gross"] for r in rs if r["cls"] in OPEN)
        say(f"   {k[:30]:30s} {len(rs):5d} {g:>12,.0f}  {100 * s / max(g, 1e-9):5.1f}  {o:>9,.0f}")

    # auction sample: what SVR winners pay
    aus = [r for r in ver if r["cls"] in AUCTION and r.get("bribe_read")]
    if aus:
        g = sum(r["gross"] for r in aus)
        b = sum(r["bribe_usd"] for r in aus)
        say(f"\n   SVR auction sample ({len(aus)} biggest rows read): builder payment ${b:,.0f} = {100 * b / max(g, 1e-9):.0f} % "
            f"of GROSS ${g:,.0f} (OBSERVED payment, ESTIMATED GROSS) → auction = bid war, not for us")

    # 2. the open part
    op = [r for r in ver if r["cls"] in OPEN]
    say(f"\n2. OPEN PART (PUBLIC_SAMEBLOCK + PUBLIC_LATER): {len(op)} rows, GROSS ${sum(r['gross'] for r in op):,.0f} "
        f"= ${sum(r['gross'] for r in op) * per30:,.0f} / 30 d all bots")
    if op:
        g = sum(r["gross"] for r in op)
        bribe = sum(r["bribe_usd"] for r in op)
        prio = sum(r["prio_usd"] for r in op)
        cb = sum(r["coinbase_usd"] or 0 for r in op)
        burn = sum(r["burn_usd"] for r in op)
        say(f"   winners paid the builder ${bribe:,.0f} = {100 * bribe / max(g, 1e-9):.1f} % of GROSS "
            f"(priority ${prio:,.0f} + coinbase ${cb:,.0f}) · base fee burnt ${burn:,.0f}")
        unread = sum(1 for r in op if not r["bribe_read"])
        trunc = sum(1 for r in op if r["bribe_trunc"])
        if unread or trunc:
            say(f"   ⚠ coinbase not read for {unread} rows, truncated for {trunc} (bribe = LOWER bound there)")
        shares = [r["bribe_usd"] / r["gross"] for r in op if r["gross"] > 0]
        say(f"   bribe / GROSS per row: p10 {pct(shares, .1):.1%} · median {pct(shares, .5):.1%} · p90 {pct(shares, .9):.1%}")
        sb = [r for r in op if r["cls"] == "PUBLIC_SAMEBLOCK"]
        say(f"   same block as a public price update: {len(sb)} rows ${sum(r['gross'] for r in sb):,.0f} "
            f"({100 * sum(r['gross'] for r in sb) / max(g, 1e-9):.0f} % of open $) · later: {len(op) - len(sb)} rows")
        top_pos = Counter()
        for r in op:
            top_pos["top of block (tx 0-2)" if r["txi"] <= 2 else "tx 3-20" if r["txi"] <= 20 else "tx > 20"] += 1
        say(f"   position in block: " + " · ".join(f"{k} {v}" for k, v in top_pos.most_common()))
        win = defaultdict(float)
        for r in op:
            win[r["liquidator"]] += r["gross"]   # the event's liquidator / caller (tx.to can be Morpho itself)
        say("   winners (event liquidator)            GROSS $   share")
        for w, v in sorted(win.items(), key=lambda kv: -kv[1])[:8]:
            say(f"     {w}  {v:>10,.0f}  {100 * v / g:5.1f} %")
        lead = max(win.values()) / g
        say(f"   {len(win)} winners · leader {lead:.0%}" + ("  ⚠ leader > 80 % → no extra work (CLAUDE.md §6)" if lead > 0.8 else ""))

    # 3. est for us
    say("\n3. EST. FOR US (ESTIMATED; we pay the winner's bribe + "
        f"{a.outbid:.0%}, our own gas {a.our_gas:,} x base fee, keep {a.keep:.0%} after the DEX sale)")
    pos = [r for r in op if r.get("net_us") is not None and r["net_us"] >= a.min_profit]
    tot_pos = sum(r["net_us"] for r in pos)
    nets = [r["net_us"] for r in pos]
    say(f"   rows worth doing (NET us >= ${a.min_profit}): {len(pos)} of {len(op)} · NET sum ${tot_pos:,.0f} in the window "
        f"= ${tot_pos * per30:,.0f} / 30 d at 100 % share")
    if nets:
        say(f"   NET us per row: p10 ${pct(nets, .1):,.2f} · median ${pct(nets, .5):,.2f} · p90 ${pct(nets, .9):,.2f}")
    est = {}
    for s in (0.02, 0.05, 0.10):
        est[s] = tot_pos * per30 * s
        say(f"   share {s:4.0%}  →  ${est[s]:>9,.0f} / 30 d NET")
    conc = []
    if pos:
        big = max(nets) / tot_pos
        dayd = defaultdict(float)
        mk = defaultdict(float)
        for r in pos:
            dayd[fmt_day(r["ts"])] += r["net_us"]
            mk[f"{r['pair']} @ {r['venue']}"] += r["net_us"]
        dmax = max(dayd.items(), key=lambda kv: kv[1])
        mmax = max(mk.items(), key=lambda kv: kv[1])
        conc = [("one liquidation", big, ""), ("one day", dmax[1] / tot_pos, dmax[0]), ("one market", mmax[1] / tot_pos, mmax[0])]
        for name, sh, lab in conc:
            say(f"   concentration: {name:16s} {sh:5.0%} {lab}" + ("  ⚠ > 50 %" if sh > 0.5 else ""))
    verdict = est.get(0.05, 0) >= 100
    say(f"\nGATE (first-dollar mode: est. NET >= $100 / month at a realistic share, use 5 %): "
        f"{'PASS' if verdict else 'FAIL'}  (5 % → ${est.get(0.05, 0):,.0f} / 30 d)")

    with open(os.path.join(a.out_dir, "liqs.csv"), "w", newline="") as fh:
        cols = ["block", "txi", "logi", "tx", "ts", "venue", "pair", "cls", "svr_txi", "verified", "why", "gross", "frac",
                "eoa", "to", "liquidator", "n_in_tx", "gas_share", "base_fee", "prio_usd", "coinbase_usd", "bribe_read",
                "bribe_trunc", "bribe_usd", "burn_usd", "net_winner", "net_us", "eth_usd", "miner"]
        w = csv.DictWriter(fh, fieldnames=cols, extrasaction="ignore")
        w.writeheader()
        for r in sorted(rows, key=lambda r: (r["block"], r["logi"])):
            w.writerow({k: r.get(k) for k in cols})
    summ = dict(start=start, end=end, days=days, rows=len(rows), verified=len(ver),
                gross_30d=tot * per30,
                by_class={c: sum(r["gross"] for r in ver if r["cls"] == c) * per30 for c in CLASSES},
                open_rows=len(op), open_gross_30d=sum(r["gross"] for r in op) * per30,
                est_30d={str(k): v for k, v in est.items()}, gate_pass=verdict,
                assumed=dict(keep=a.keep, outbid=a.outbid, our_gas=a.our_gas, min_profit=a.min_profit, gap=a.gap))
    with open(os.path.join(a.out_dir, "summary.json"), "w") as fh:
        json.dump(summ, fh, indent=1)
    with open(os.path.join(a.out_dir, "report.txt"), "w") as fh:
        fh.write("\n".join(OUT) + "\n")
    print(f"saved {a.out_dir}/report.txt · liqs.csv · summary.json")


if __name__ == "__main__":
    main()
