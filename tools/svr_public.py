#!/usr/bin/env python3
"""
H1b (2026-11-11): SVR prices that turn PUBLIC. Follow-up of results/56-h1-unexplained (one wave night) over 30 days.

A Chainlink SVR feed (DualAggregator) hides a primary update from Morpho's oracle (the oracle reads the
SECONDARY proxy). The price turns visible in one of three ways (contract rule, `_getLatestRound`):

  primary update, round r, block P, time T ──► hidden
     ├─ auction winner's tx: SecondaryRoundIdUpdated(r) + its own liquidation           → AUCTION (not ours)
     ├─ (a) ANOTHER tx wrote SecondaryRoundIdUpdated(r) earlier in the liquidation's block → public from that tx on
     └─ (b) FALLBACK: nobody did; visible in the first block with timestamp > T + cutoffTime, with NO event

  input   Morpho Liquidate logs + the aggregators' AnswerUpdated / SecondaryRoundIdUpdated / CutoffTimeSet logs
          (public eth_getLogs, publicnode: <= 50,000 blocks per call, logs carry blockTimestamp)        OBSERVED
  check   every (a) / (b) liquidation on archive state (mainnet.base.org): position + market + oracle.price() at
          block N-1 -> was it HEALTHY before the block (= the price change in block N made it liquidatable)?  OBSERVED
          (b) also: price(N-1) != price(N) although no feed event in N; late ones: healthy at V-1 (V = fallback block)
  winners receipt + block base fee of every (a) / (b) tx: bot contract, priority fee, gas, liquidations per tx
  $       GROSS = repaid x (LIF - 1) in the loan token (EXACT) x DefiLlama price of that day (ESTIMATED)
          markets whose oracle price is > 20 % off DefiLlama are listed but not counted (CLAUDE.md section 6)
  ours    bid sweep (15.5 .. 17 gwei): out-bid = our bid > the winner's priority (UPPER bound: we must also be parked
          in time); our NET = GROSS x keep (ASSUMED 0.82, R1) - 750,000 gas x (base fee + bid) (R-GAS OBSERVED p50)

No keys: public RPCs + DefiLlama only (never the env RPC URLs: the live bot's dRPC key stays out of research).
Run:   python3 tools/svr_public.py --days 1          # small sample first (~3 min)
       python3 tools/svr_public.py                   # 30 days (~20-40 min, cached under <out-dir>/cache: re-runs are fast)
Out:   results/57-svr-public/ report.txt · groups.csv (every (a)/(b) liquidation) · liqs.csv (all, with class)
"""
import argparse
import csv
import json
import os
import statistics
import sys
import time
import urllib.error
import urllib.request
from collections import defaultdict

# ---------------------------------------------------------------------------------------------- constants
# topics + selectors: keccak-checked in tools/test_svr_public.py
MORPHO = "0xbbbbbbbbbb9cc5e90e3b3af64bdaf62c37eeffcb"
T_LIQUIDATE = "0xa4946ede45d0c6f06a0f5ce92c9ad3b4751452d2fe0e25010783bcab57a67e41"
T_ANSWER = "0x0559884fd3a460db3073b7fc896cc77986f16e378210ded43186175bf646fc5f"     # AnswerUpdated(int256,uint256,uint256)
T_SECONDARY = "0x8d530b9ddc4b318d28fdd4c3a21fcfecece54c1a72a824f262985b99afef009b"  # SecondaryRoundIdUpdated(uint32)
T_CUTOFF = "0xb24a681ce3399a408a89fd0c2b59dfc24bdad592b1c7ec7671cf060596c1c4d1"     # CutoffTimeSet(uint32)
SEL = {"idToMarketParams": "0x2c3c9157", "position": "0x93c52062", "market": "0x5c60e39a", "price": "0xa035b1fe",
       "BASE_FEED_1": "0xf50a4718", "BASE_FEED_2": "0xdc53858c", "QUOTE_FEED_1": "0x56095e11", "QUOTE_FEED_2": "0xacfbd39e",
       "aggregator": "0x245a7bfc", "symbol": "0x95d89b41", "decimals": "0x313ce567", "description": "0x7284e416",
       "latestRoundData": "0xfeaf968c"}
SLOT_HOTVARS, SLOT_CUTOFF = 13, 18   # DualAggregator storage (OBSERVED on BTC/USD 0xe5ec87a3…, 2026-11-11; checked per run)
PUBLIC_LOGS_RPC = "https://base-rpc.publicnode.com"   # logs for any age (<= 50k blocks), latest state; NO archive state
PUBLIC_ARCHIVE_RPC = "https://mainnet.base.org"       # archive state + old headers / receipts; refuses eth_getLogs
LLAMA = "https://coins.llama.fi"
WAD, ORACLE_SCALE, VIRTUAL_SHARES = 10 ** 18, 10 ** 36, 10 ** 6
OUR_GAS = 750_000        # R-GAS: our single liquidation, p50 734k OBSERVED (CLAUDE.md), the bot prices 750k
KEEP = 0.82              # R1: share of GROSS left after selling the collateral (top 5 Base pairs) -> ASSUMED here
IN_TIME = 0.11           # wave night 2026-11-09: our waiting plans were in time for 163 of 1,501 liquidations (OBSERVED)
UA = {"content-type": "application/json", "user-agent": "mev-forge-research/1.0"}


def say(s=""):
    print(s, flush=True)


# ---------------------------------------------------------------------------------------------- pure helpers
def ih(v):
    return int(v, 16) if isinstance(v, str) else int(v or 0)


def words(data):
    d = data[2:] if data.startswith("0x") else data
    return [d[i:i + 64] for i in range(0, len(d), 64)]


def addr(word):
    return "0x" + word[-40:].lower()


def sint(word):
    v = int(word, 16)
    return v - (1 << 256) if v >> 255 else v


def pct(xs, q):
    xs = sorted(xs)
    return xs[min(len(xs) - 1, int(q * (len(xs) - 1) + 0.5))] if xs else None


def lif(lltv):
    """Morpho liquidation incentive factor (WAD): min(1.15, 1 / (1 - 0.3 x (1 - LLTV))), rounded down like the contract."""
    return min(115 * WAD // 100, WAD * WAD // (WAD - 3 * WAD // 10 * (WAD - lltv) // WAD))


def gross_loan(repaid, lltv):
    """GROSS bonus in loan-token units: seized value - repaid = repaid x (LIF - 1)"""
    return repaid * (lif(lltv) - WAD) // WAD


def is_healthy(borrow_shares, collateral, tot_borrow_assets, tot_borrow_shares, price, lltv):
    """Morpho._isHealthy (exact integer math, no interest accrual): maxBorrow >= borrowed"""
    if borrow_shares == 0:
        return True
    num, den = borrow_shares * (tot_borrow_assets + 1), tot_borrow_shares + VIRTUAL_SHARES
    borrowed = (num + den - 1) // den                      # toAssetsUp
    max_borrow = collateral * price // ORACLE_SCALE * lltv // WAD
    return max_borrow >= borrowed


def fallback_block(p_block, p_ts, p_ms, cutoff, block_ms):
    """First block whose timestamp (seconds) is > p_ts + cutoff: there the secondary proxy starts to return the
    primary round (DualAggregator: recordedTimestamp + cutoffTime < block.timestamp). Blocks are block_ms apart
    (2000 before Denim, 200 after: 5 blocks share one second, so the answer is 1..5 blocks after the second flips)."""
    need_ms = (p_ts + cutoff + 1) * 1000
    k = max(1, -(-(need_ms - p_ms) // block_ms))
    return p_block + k


class Feed:
    """Event timeline of one DualAggregator: primary rounds + secondary round updates (sorted by position)."""

    def __init__(self, cutoff):
        self.rounds = {}       # roundId -> dict(block, ts, ms, txi, li, answer)
        self.sec = []          # dict(block, txi, li, round, tx)
        self.cutoffs = [(0, 0, cutoff)]   # (block, li, value); the storage value (latest) unless CutoffTimeSet logs say more
        self._order = None

    def add_round(self, rid, **kw):
        self.rounds[rid] = kw
        self._order = None

    def add_sec(self, **kw):
        self.sec.append(kw)
        self.sec.sort(key=lambda s: (s["block"], s["li"]))

    def set_cutoffs(self, changes, latest_value):
        """changes: [(block, li, value)] CutoffTimeSet logs in the window, oldest first. Before the first change the
        value is unknown -> None (the caller then reads it from archive storage)."""
        if not changes:
            self.cutoffs = [(0, 0, latest_value)]
        else:
            self.cutoffs = [(0, 0, None)] + sorted(changes)

    def cutoff_at(self, block):
        v = self.cutoffs[0][2]
        for b, _, c in self.cutoffs:
            if b <= block:
                v = c
        return v

    def order(self):
        if self._order is None:
            self._order = sorted(self.rounds)
        return self._order

    def sec_round_before(self, block, li):
        """latest secondary round id set strictly before log position (block, li); 0 if none in the window"""
        best = 0
        for s in self.sec:
            if (s["block"], s["li"]) >= (block, li):
                break
            best = max(best, s["round"])
        return best

    def visible(self, block, li, ts):
        """(round id the SECONDARY proxy returns at this log position / block time, how it got visible)
        how: 'secondary' (latestSecondaryRoundId) | 'fallback' (a newer primary round older than the cutoff)
        Mirrors DualAggregator._getLatestRound for msg.sender == secondaryProxy:
            S fresh (recorded + cutoff >= now) -> S ; else the newest round with recorded + cutoff < now (>= S)."""
        s = self.sec_round_before(block, li)
        cut = self.cutoff_at(block)
        best = 0
        if cut is not None:
            for rid in reversed(self.order()):
                r = self.rounds[rid]
                if (r["block"], r["li"]) >= (block, li):
                    continue
                if r["ts"] + cut < ts:
                    best = rid
                    break
        if best > s:
            return best, "fallback"
        return s, "secondary"


def classify(liq, feeds, block_ms):
    """liq: dict(block, txi, li, ts, tx) · feeds: the market's SVR Feed timelines (secondary-proxy feeds)
    -> (class, detail dict). Classes (first match):
       AUCTION    SecondaryRoundIdUpdated of a market feed inside the liquidation's own tx, before it
       A          ... by ANOTHER tx earlier in the same block                                  (group a)
       B          the price in force comes from the fallback and turned visible in THIS block   (group b, at V)
       B_LATE     ... turned visible in an earlier block V (winner N - V blocks late)
       SVR_OTHER  SVR market, none of the above (price public since an earlier secondary update, borrower action...)"""
    best = None
    for f in feeds:
        own = [s for s in f.sec if s["block"] == liq["block"] and s["tx"] == liq["tx"] and s["li"] < liq["li"]]
        if own:
            return "AUCTION", dict(round=own[-1]["round"])
        other = [s for s in f.sec if s["block"] == liq["block"] and s["txi"] < liq["txi"]]
        if other:
            cand = ("A", dict(round=other[-1]["round"], upd_txi=other[-1]["txi"], upd_tx=other[-1]["tx"],
                              gap_txs=liq["txi"] - other[-1]["txi"]))
            if best is None or best[0] != "A":
                best = cand
            continue
        rid, how = f.visible(liq["block"], liq["li"], liq["ts"])
        if how == "fallback":
            r = f.rounds[rid]
            v = fallback_block(r["block"], r["ts"], r["ms"], f.cutoff_at(liq["block"]), block_ms)
            v = min(v, liq["block"])       # block time changed between P and N (Denim): never after the liquidation
            cand = ("B" if v == liq["block"] else "B_LATE",
                    dict(round=rid, p_block=r["block"], v_block=v, late_blocks=liq["block"] - v,
                         wait_s=liq["ts"] - r["ts"]))
            if best is None or (best[0] == "B_LATE" and (cand[0] == "B" or cand[1]["v_block"] > best[1]["v_block"])):
                best = cand
    return best if best else ("SVR_OTHER", {})


def bid_sweep(rows, bids, eth_usd_of, keep=KEEP, our_gas=OUR_GAS, min_net=1.0):
    """rows: dict(gross_usd, prio_gwei, base_fee_gwei, day). For each bid (gwei):
    out-bid = bid > the winner's priority · our NET = GROSS x keep - our_gas x (base fee + bid) -> counted if >= min_net"""
    out = []
    n = len(rows) or 1
    tot = sum(r["gross_usd"] for r in rows) or 1.0
    for b in bids:
        beat = [r for r in rows if r.get("prio_gwei") is not None and b > r["prio_gwei"]]
        take, net = [], 0.0
        for r in beat:
            cost = our_gas * (r["base_fee_gwei"] + b) / 1e9 * eth_usd_of(r["day"])
            v = r["gross_usd"] * keep - cost
            if v >= min_net:
                take.append((r, v))
                net += v
        by_w, by_d = defaultdict(float), defaultdict(float)     # concentration of what we could take
        for r, v in take:
            by_w[r.get("winner")] += v
            by_d[r.get("day")] += v
        out.append(dict(bid=b, beat_n=len(beat), beat_share=len(beat) / n,
                        beat_gross=sum(r["gross_usd"] for r in beat), beat_gross_share=sum(r["gross_usd"] for r in beat) / tot,
                        pay_n=len(take), pay_gross=sum(r["gross_usd"] for r, _ in take), net_upper=net,
                        rival_txs=len({r.get("tx") for r, _ in take}),
                        top_rival=max(by_w.values()) / net if net > 0 else 0.0,
                        top_day=max(by_d.values()) / net if net > 0 else 0.0))
    return out


def tip_share(rows, eth_usd_of):
    """sum of the winners' tips (priority x gas per liquidation x ETH price of the day) / sum of GROSS; None if no receipts"""
    tip = gross = 0.0
    for r in rows:
        if r.get("prio_gwei") is None or not r.get("gas_per_liq"):
            continue
        tip += r["prio_gwei"] * r["gas_per_liq"] / 1e9 * eth_usd_of(r["day"])
        gross += r["gross_usd"]
    return tip / gross if gross > 0 else None


def updaters(upd_txs, txs):
    """the txs that wrote the SVR price for group (a) -> [(contract, update txs, of them with Morpho liquidations inside)]"""
    by = defaultdict(lambda: [0, 0])
    for h in upd_txs:
        t = txs.get(h)
        if not t:
            continue
        by[t["winner"]][0] += 1
        by[t["winner"]][1] += 1 if t.get("liqs") else 0
    return sorted(((w, n, k) for w, (n, k) in by.items()), key=lambda x: -x[1])


def group_stats(rows):
    """rows of one group -> dict(count, gross, p10/p50/p90 GROSS per liquidation, top-10 share)"""
    g = sorted((r["gross_usd"] for r in rows), reverse=True)
    tot = sum(g)
    return dict(n=len(g), gross=tot, p10=pct(g, .1), p50=pct(g, .5), p90=pct(g, .9),
                top10=(sum(g[:10]) / tot) if tot > 0 else 0.0)


def winners(rows):
    """per winner contract (tx.to): liqs, GROSS, share of GROSS, EOAs, priority p10/p50/p90, gas per liq p50, batch p50"""
    by = defaultdict(list)
    for r in rows:
        by[r.get("winner") or "?"].append(r)
    tot = sum(r["gross_usd"] for r in rows) or 1.0
    out = []
    for w, rs in by.items():
        pr = [r["prio_gwei"] for r in rs if r.get("prio_gwei") is not None]
        gl = [r["gas_per_liq"] for r in rs if r.get("gas_per_liq")]
        out.append(dict(winner=w, n=len(rs), gross=sum(r["gross_usd"] for r in rs),
                        share=sum(r["gross_usd"] for r in rs) / tot, eoas=len({r.get("sender") for r in rs}),
                        prio_p10=pct(pr, .1), prio_p50=pct(pr, .5), prio_p90=pct(pr, .9),
                        gas_per_liq=pct(gl, .5), batch=pct([r.get("batch") or 1 for r in rs], .5)))
    return sorted(out, key=lambda x: -x["gross"])


# ---------------------------------------------------------------------------------------------- RPC
class RPC:
    """JSON-RPC over HTTP with batches, a global rate limit and bounded retries (free public nodes: 429 / 403 / limits)."""

    def __init__(self, url, rps):
        self.url, self.gap, self.last, self.calls = url, 1.0 / rps, 0.0, 0

    def _post(self, body):
        wait = self.last + self.gap - time.time()
        if wait > 0:
            time.sleep(wait)
        self.last = time.time()
        self.calls += 1
        req = urllib.request.Request(self.url, data=json.dumps(body).encode(), headers=UA)
        with urllib.request.urlopen(req, timeout=60) as r:
            return json.load(r)

    def batch(self, reqs, retries=6):
        """reqs: [(method, params)] -> [result | RPCError] in the same order. Whole-batch transport errors and
        rate limits are retried (bounded); a per-item error (revert, missing state) comes back as an RPCError."""
        if not reqs:
            return []
        body = [{"jsonrpc": "2.0", "id": i, "method": mth, "params": prm} for i, (mth, prm) in enumerate(reqs)]
        err = None
        for attempt in range(retries):
            try:
                out = self._post(body)
            except urllib.error.HTTPError as e:
                err = f"HTTP {e.code}"
                if e.code in (401, 403) and attempt >= 1:
                    break
                time.sleep(min(2 ** attempt, 20))
                continue
            except Exception as e:  # noqa: BLE001  network hiccup
                err = str(e)[:120]
                time.sleep(min(2 ** attempt, 20))
                continue
            if isinstance(out, dict):       # the node answered the whole batch with one error object
                err = str(out.get("error"))[:160]
                time.sleep(min(2 ** attempt, 20))
                continue
            by_id = {o.get("id"): o for o in out}
            res, limited = [], False
            for i in range(len(reqs)):
                o = by_id.get(i) or {"error": "no answer"}
                if "error" in o:
                    msg = str(o["error"])
                    if any(w in msg.lower() for w in ("limit", "rate", "429", "capacity", "no answer", "timeout")):
                        limited = True
                    res.append(RPCError(msg[:200]))
                else:
                    res.append(o["result"])
            if limited and attempt < retries - 1:
                err = "rate limited"
                time.sleep(min(2 ** attempt, 20))
                continue
            return res
        raise RuntimeError(f"{provider_of(self.url)}: {err} (after {retries} tries)")

    def call(self, method, params):
        r = self.batch([(method, params)])[0]
        if isinstance(r, RPCError):
            raise r
        return r


class RPCError(Exception):
    pass


def provider_of(url):
    return (url or "").split("://", 1)[-1].split("/", 1)[0]


def eth_call(to, data, block="latest"):
    return ("eth_call", [{"to": to, "data": data}, block if isinstance(block, str) else hex(block)])


def chunks(xs, n):
    for i in range(0, len(xs), n):
        yield xs[i:i + n]


def get_logs(rpc, start, end, flt, label, window=50_000):
    """eth_getLogs over [start, end] in windows; a refused window is halved (bounded), progress every 10 s"""
    logs, frm, size, last = [], start, window, time.time()
    while frm <= end:
        to = min(frm + size - 1, end)
        r = rpc.batch([("eth_getLogs", [dict(flt, fromBlock=hex(frm), toBlock=hex(to))])])[0]
        if isinstance(r, RPCError):
            if size <= 16:
                raise RuntimeError(f"{label}: eth_getLogs refused even 16 blocks at {frm}: {r}")
            size //= 2
            continue
        logs.extend(r)
        frm = to + 1
        if len(r) < 2000:
            size = min(size * 2, window)
        if time.time() - last > 10:
            last = time.time()
            say(f"  {label}: {100 * (frm - start) / max(end - start, 1):5.1f} %  {len(logs):,} logs")
    return logs


def log_pos(lg):
    ts = ih(lg.get("blockTimestamp") or 0)
    ms = ih(lg.get("blockTimestampMs") or 0) or ts * 1000
    return dict(block=ih(lg["blockNumber"]), txi=ih(lg["transactionIndex"]), li=ih(lg["logIndex"]),
                tx=lg["transactionHash"].lower(), ts=ts, ms=ms)


def http_json(url, retries=4):
    for attempt in range(retries):
        try:
            with urllib.request.urlopen(urllib.request.Request(url, headers=UA), timeout=40) as r:
                return json.load(r)
        except Exception:  # noqa: BLE001
            if attempt == retries - 1:
                raise
            time.sleep(2 ** attempt)


def abi_string(res):
    try:
        w = words(res)
        if len(w) == 1:                       # bytes32 symbol
            return bytes.fromhex(w[0]).rstrip(b"\0").decode(errors="ignore")
        n = int(w[1], 16)
        return bytes.fromhex("".join(w[2:])[:2 * n]).decode(errors="ignore")
    except Exception:  # noqa: BLE001
        return "?"


# ---------------------------------------------------------------------------------------------- cache
class Cache:
    def __init__(self, d, key):
        self.d, self.key = d, key
        os.makedirs(d, exist_ok=True)

    def path(self, name):
        return os.path.join(self.d, f"{name}_{self.key}.json")

    def get(self, name):
        p = self.path(name)
        if os.path.exists(p):
            with open(p) as fh:
                return json.load(fh)
        return None

    def put(self, name, obj):
        tmp = self.path(name) + ".tmp"
        with open(tmp, "w") as fh:
            json.dump(obj, fh)
        os.replace(tmp, self.path(name))
        return obj


# ---------------------------------------------------------------------------------------------- steps
def find_start(arch, latest, ts_from):
    """first block with timestamp >= ts_from (binary search on the archive node: publicnode refuses old headers)"""
    lo, hi = max(latest - 16_000_000, 1), latest
    while lo < hi:
        mid = (lo + hi) // 2
        if ih(arch.call("eth_getBlockByNumber", [hex(mid), False])["timestamp"]) < ts_from:
            lo = mid + 1
        else:
            hi = mid
    return lo


def load_markets(rpc, ids):
    """market id -> dict(loan, coll, oracle, lltv, feeds[4], aggs[4], loan_sym, coll_sym, loan_dec, coll_dec)"""
    out = {}
    res = []
    for part in chunks(ids, 40):
        res += rpc.batch([eth_call(MORPHO, SEL["idToMarketParams"] + i[2:]) for i in part])
    for i, r in zip(ids, res):
        w = words(r)
        out[i] = dict(loan=addr(w[0]), coll=addr(w[1]), oracle=addr(w[2]), lltv=int(w[4], 16))
    feeds_of = {}
    oracles = sorted({mk["oracle"] for mk in out.values()})
    getters = ("BASE_FEED_1", "BASE_FEED_2", "QUOTE_FEED_1", "QUOTE_FEED_2")
    for part in chunks(oracles, 10):
        rs = rpc.batch([eth_call(o, SEL[g]) for o in part for g in getters])
        for k, o in enumerate(part):
            fs = []
            for r in rs[4 * k:4 * k + 4]:
                a = None if isinstance(r, RPCError) or len(r) < 66 else addr(words(r)[0])
                fs.append(a if a and int(a, 16) else None)
            feeds_of[o] = fs
    proxies = sorted({f for fs in feeds_of.values() for f in fs if f})
    agg_of = {}
    for part in chunks(proxies, 40):
        rs = rpc.batch([eth_call(p, SEL["aggregator"]) for p in part])
        for p, r in zip(part, rs):
            agg_of[p] = None if isinstance(r, RPCError) or len(r) < 66 else addr(words(r)[0])
    toks = sorted({t for mk in out.values() for t in (mk["loan"], mk["coll"])})
    meta = {}
    for part in chunks(toks, 20):
        rs = rpc.batch([eth_call(t, SEL[s]) for t in part for s in ("symbol", "decimals")])
        for k, t in enumerate(part):
            sy, de = rs[2 * k], rs[2 * k + 1]
            meta[t] = ("?" if isinstance(sy, RPCError) else abi_string(sy),
                       18 if isinstance(de, RPCError) or len(de) < 66 else int(de, 16))
    for mk in out.values():
        mk["feeds"] = feeds_of.get(mk["oracle"], [None] * 4)
        mk["aggs"] = [agg_of.get(f) if f else None for f in mk["feeds"]]
        mk["loan_sym"], mk["loan_dec"] = meta[mk["loan"]]
        mk["coll_sym"], mk["coll_dec"] = meta[mk["coll"]]
    return out


def decode_liq(lg):
    w = words(lg["data"])
    d = log_pos(lg)
    d.update(market=lg["topics"][1].lower(), caller=addr(lg["topics"][2]), borrower=addr(lg["topics"][3]),
             repaid=int(w[0], 16), seized=int(w[2], 16), bad_debt=int(w[3], 16))
    return d


def build_feeds(agg_logs, cutoff_now):
    """aggregator -> Feed, from its AnswerUpdated / SecondaryRoundIdUpdated / CutoffTimeSet logs"""
    feeds = {}
    cut_logs = defaultdict(list)
    for lg in agg_logs:
        a, t0 = lg["address"].lower(), lg["topics"][0].lower()
        f = feeds.setdefault(a, Feed(cutoff_now.get(a)))
        p = log_pos(lg)
        if t0 == T_ANSWER:
            f.add_round(int(lg["topics"][2], 16), answer=sint(lg["topics"][1][2:]), **{k: p[k] for k in ("block", "ts", "ms", "txi", "li")})
        elif t0 == T_SECONDARY:
            f.add_sec(round=int(lg["topics"][1], 16), **{k: p[k] for k in ("block", "txi", "li", "tx")})
        elif t0 == T_CUTOFF:
            cut_logs[a].append((p["block"], p["li"], int(words(lg["data"])[0], 16)))
    for a, f in feeds.items():
        f.set_cutoffs(cut_logs.get(a, []), cutoff_now.get(a))
    return feeds


def state_reqs(mk, liq, block):
    """3 archive calls at one block: position, market totals, oracle price"""
    b = hex(block)
    return [("eth_call", [{"to": MORPHO, "data": SEL["position"] + liq["market"][2:] + liq["borrower"][2:].rjust(64, "0")}, b]),
            ("eth_call", [{"to": MORPHO, "data": SEL["market"] + liq["market"][2:]}, b]),
            ("eth_call", [{"to": mk["oracle"], "data": SEL["price"]}, b])]


def parse_state(rs, lltv):
    """-> dict(healthy, price) or None when the node could not answer"""
    if any(isinstance(r, RPCError) or r in (None, "0x") for r in rs):
        return None
    pw, mw = words(rs[0]), words(rs[1])
    price = int(rs[2], 16)
    return dict(price=price, healthy=is_healthy(int(pw[1], 16), int(pw[2], 16), int(mw[2], 16), int(mw[3], 16), price, lltv))


def fetch_states(arch, mkts, wanted, cache, per_batch=8):
    """wanted: {(liq_key, block)} -> {'liqkey@block': dict(healthy, price) | None}, cached, progress every 10 s"""
    have = cache.get("state") or {}
    todo = [(k, b) for (k, b) in sorted(wanted) if f"{k}@{b}" not in have]
    last, done = time.time(), 0
    for part in chunks(todo, per_batch):
        reqs = []
        for k, b in part:
            mid, borrower = k.split("|")[0], k.split("|")[1]
            reqs += state_reqs(mkts[mid], dict(market=mid, borrower=borrower), b)
        rs = arch.batch(reqs)
        for j, (k, b) in enumerate(part):
            have[f"{k}@{b}"] = parse_state(rs[3 * j:3 * j + 3], mkts[k.split("|")[0]]["lltv"])
        done += len(part)
        if time.time() - last > 10:
            last = time.time()
            cache.put("state", have)
            say(f"  archive state: {done:,} / {len(todo):,}")
    cache.put("state", have)
    return have


def fetch_txs(arch, txs, cache, per_batch=10):
    """tx hash -> dict(winner, sender, gas, eff_gwei, base_fee_gwei, prio_gwei, batch, l1_fee_eth) from receipt + header"""
    have = cache.get("txs") or {}
    todo = [t for t in sorted(txs) if t not in have]
    last, done = time.time(), 0
    for part in chunks(todo, per_batch):
        rcs = arch.batch([("eth_getTransactionReceipt", [t]) for t in part])
        blocks = sorted({rc["blockNumber"] for rc in rcs if isinstance(rc, dict)})
        hdr = dict(zip(blocks, arch.batch([("eth_getBlockByNumber", [b, False]) for b in blocks])))
        for t, rc in zip(part, rcs):
            if not isinstance(rc, dict):
                have[t] = None
                continue
            h = hdr.get(rc["blockNumber"])
            base = ih(h.get("baseFeePerGas")) if isinstance(h, dict) else 0
            eff = ih(rc.get("effectiveGasPrice"))
            nliq = sum(1 for lg in rc.get("logs") or [] if lg["address"].lower() == MORPHO and lg["topics"][0].lower() == T_LIQUIDATE)
            have[t] = dict(winner=(rc.get("to") or "").lower(), sender=(rc.get("from") or "").lower(), gas=ih(rc.get("gasUsed")),
                           eff_gwei=eff / 1e9, base_fee_gwei=base / 1e9, prio_gwei=max(eff - base, 0) / 1e9,
                           batch=max(nliq, 1), liqs=nliq, l1_fee_eth=ih(rc.get("l1Fee") or 0) / 1e18, status=ih(rc.get("status")))
        done += len(part)
        if time.time() - last > 10:
            last = time.time()
            cache.put("txs", have)
            say(f"  receipts: {done:,} / {len(todo):,}")
    cache.put("txs", have)
    return have


def day_of(ts):
    return time.strftime("%Y-%m-%d", time.gmtime(ts))


def fetch_prices(tokens, days, cache):
    """day -> {token: usd} (DefiLlama historical at 12:00 UTC of the day; 'eth' = coingecko:ethereum) ESTIMATED"""
    have = cache.get("prices") or {}
    keys = ",".join([f"base:{t}" for t in sorted(tokens)] + ["coingecko:ethereum"])
    for d in sorted(days):
        if d in have:
            continue
        ts = int(time.mktime(time.strptime(d + " 12:00", "%Y-%m-%d %H:%M"))) - time.timezone
        ts = min(ts, int(time.time()) - 600)
        res = http_json(f"{LLAMA}/prices/historical/{ts}/{keys}?searchWidth=12h").get("coins") or {}
        px = {k.split(":", 1)[1].lower(): v.get("price") for k, v in res.items() if k.startswith("base:")}
        px["eth"] = (res.get("coingecko:ethereum") or {}).get("price")
        have[d] = px
    cache.put("prices", have)
    return have


# ---------------------------------------------------------------------------------------------- report
def f_usd(x):
    if x is None:
        return "-"
    return f"${x:,.0f}" if abs(x) >= 100 else f"${x:,.2f}"


def report(R, a, lines):
    L = lines.append
    L(f"H1b · SVR prices that turn PUBLIC · Base Morpho · blocks {R['start']:,}..{R['end']:,} "
      f"({day_of(R['ts0'])} → {day_of(R['ts1'])}, {R['days']:.1f} d) · public RPCs only")
    L(f"liquidations {R['n_all']:,} · on SVR-fed markets {R['n_svr']:,} · GROSS all {f_usd(R['gross_all'])} "
      f"(repaid × (LIF−1) EXACT in loan token × DefiLlama day price ESTIMATED; {R['n_unpriced']} unpriced / mismatched excluded)")
    L(f"SVR feeds: {len(R['feeds'])} aggregators · cutoffTime " + ", ".join(f"{d} {c}s" for d, c in R['feeds']) + " (storage slot 18, OBSERVED)")
    L("")
    L("HOW EACH SVR-MARKET LIQUIDATION GOT ITS PRICE (event model, OBSERVED logs)")
    L(f"{'class':46s} {'liqs':>6s} {'GROSS $':>11s} {'share':>6s}")
    for name, key in (("AUCTION (update inside the winner's tx)", "AUCTION"), ("(a) update by ANOTHER tx, same block", "A"),
                      ("(b) FALLBACK, at the block it turned visible", "B"), ("(b-late) FALLBACK, winner later", "B_LATE"),
                      ("other (public earlier / borrower / push)", "SVR_OTHER"), ("not an SVR market", "NON_SVR")):
        n, g = R["class_n"].get(key, 0), R["class_gross"].get(key, 0.0)
        L(f"{name:46s} {n:6,d} {g:11,.0f} {100 * g / (R['gross_all'] or 1):5.1f}%")
    for key, title in (("A", "(a) SVR UPDATE BY ANOTHER TX, SAME BLOCK"), ("B", "(b) SVR FALLBACK, liquidated in the block it turned visible"),
                       ("B_LATE", "(b-late) SVR FALLBACK, liquidated 1+ blocks after it turned visible")):
        G = R["groups"][key]
        s = G["stats"]
        L("")
        L(f"── {title} ──")
        L(f"count {s['n']:,} · GROSS {f_usd(s['gross'])} · per liquidation p10 {f_usd(s['p10'])} p50 {f_usd(s['p50'])} p90 {f_usd(s['p90'])} "
          f"· top 10 = {100 * s['top10']:.0f} % of GROSS")
        L(f"checked on archive state: {G['checked']:,} · HEALTHY before the block: {G['healthy']:,} ({f_usd(G['healthy_gross'])}) · "
          f"already open: {G['open']:,} ({f_usd(G['open_gross'])}) · no answer: {G['unknown']:,}"
          + (f" · price changed in the block with no feed event: {G['moved']:,} of {G['moved_of']:,}" if key == "B" else "")
          + (f" · healthy before the fallback block V: {G['v_healthy']:,} of {G['v_checked']:,}" if key == "B_LATE" else ""))
        if G.get("extra"):
            L(G["extra"])
        if G["by_day"]:
            top = sorted(G["by_day"].items(), key=lambda kv: -kv[1])[:3]
            L("biggest days: " + " · ".join(f"{d} {f_usd(v)} ({100 * v / (s['gross'] or 1):.0f} %)" for d, v in top)
              + f" · days with any: {len(G['by_day'])}")
        L("markets: " + " · ".join(f"{m} {n} / {f_usd(g)}" for m, n, g in G["markets"][:6]))
        L(f"{'winner contract':44s} {'liqs':>5s} {'GROSS $':>9s} {'share':>6s} {'EOAs':>4s} {'prio p10':>8s} {'p50':>7s} {'p90':>7s} {'gas/liq':>8s} {'batch':>5s}")
        fx = lambda x, d=2: "-" if x is None else f"{x:.{d}f}"  # noqa: E731
        for w in G["winners"][:6]:
            L(f"{w['winner']:44s} {w['n']:5d} {w['gross']:9,.0f} {100 * w['share']:5.0f}% {w['eoas']:4d} {fx(w['prio_p10']):>8s} "
              f"{fx(w['prio_p50']):>7s} {fx(w['prio_p90']):>7s} {fx(w['gas_per_liq'], 0):>8s} {fx(w['batch'], 0):>5s}")
        pr = G["prio"]
        L(f"winners' priority fee (per liquidation): p10 {fx(pr[0])} p50 {fx(pr[1])} p90 {fx(pr[2])} gwei · weighted by GROSS p50 {fx(pr[3])}")
        if G.get("tip_share") is not None:
            L(f"winners' tip (priority × their gas per liquidation) = {100 * G['tip_share']:.0f} % of the group's GROSS (ESTIMATED: ETH day price)")
        L(f"OUR BID (single tx, {a.our_gas:,} gas, keep {a.keep:.2f} ASSUMED):")
        L(f"  {'bid gwei':>8s} {'out-bid':>8s} {'of GROSS':>9s} {'pays for us':>11s} {'NET upper $':>11s} {'/30 d':>9s} {'est. you /30 d':>14s}")
        for b in G["sweep"]:
            m30 = b["net_upper"] * 30 / max(R["days"], 1e-9)
            L(f"  {b['bid']:8.1f} {100 * b['beat_share']:7.0f}% {100 * b['beat_gross_share']:8.0f}% {b['pay_n']:11,d} "
              f"{b['net_upper']:11,.0f} {m30:9,.0f} {m30 * a.in_time:14,.0f}")
        b0 = G["sweep"][0]
        if b0["pay_n"]:
            L(f"  ⚠ at {b0['bid']} gwei the NET upper sits in {b0['rival_txs']} rival txs · one rival contract = "
              f"{100 * b0['top_rival']:.0f} % · one day = {100 * b0['top_day']:.0f} %")
    L("")
    L(f"READ: out-bid = our bid > the winner's priority (UPPER bound). est. you = NET upper × {a.in_time:.2f} (share of wave-night "
      f"liquidations our waiting plans were in time for, OBSERVED on push feeds, ASSUMED to carry over). Month 1–2: expect $0.")
    L("LIMITS: health check ignores interest accrued since the market's last update (H1: 0 interest-only cases) · "
      "(b-late) is cut at --late-max blocks · USD = DefiLlama day price · winners can raise their bid once we show up.")


# ---------------------------------------------------------------------------------------------- main
def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--days", type=float, default=30)
    ap.add_argument("--end-block", type=int, default=0, help="default: latest")
    ap.add_argument("--logs-rpc", default=PUBLIC_LOGS_RPC)
    ap.add_argument("--archive-rpc", default=PUBLIC_ARCHIVE_RPC)
    ap.add_argument("--rps", type=float, default=4, help="requests per second per node (batches count once)")
    ap.add_argument("--bids", default="15.5,16,17")
    ap.add_argument("--keep", type=float, default=KEEP)
    ap.add_argument("--our-gas", type=int, default=OUR_GAS)
    ap.add_argument("--in-time", type=float, default=IN_TIME)
    ap.add_argument("--late-max", type=int, default=1500, help="(b-late): at most this many blocks after the fallback block")
    ap.add_argument("--max-check", type=int, default=0, help="archive-check only the N biggest (a)/(b) liquidations (0 = all)")
    ap.add_argument("--out-dir", default="results/57-svr-public")
    a = ap.parse_args()
    logs_rpc, arch = RPC(a.logs_rpc, a.rps), RPC(a.archive_rpc, a.rps)
    os.makedirs(a.out_dir, exist_ok=True)
    say(f"logs via {provider_of(a.logs_rpc)} · archive state via {provider_of(a.archive_rpc)} (public, no keys)")

    # 1 range (an explicit --end-block makes the run repeatable + cacheable)
    end = a.end_block or ih(logs_rpc.call("eth_blockNumber", [])) - 20
    ts1 = ih(arch.call("eth_getBlockByNumber", [hex(end), False])["timestamp"])
    cache = Cache(os.path.join(a.out_dir, "cache"), f"{end}_{a.days:g}d")
    rng = cache.get("range") or cache.put("range", dict(start=find_start(arch, end, ts1 - int(a.days * 86400))))
    start = rng["start"]
    say(f"range {start:,}..{end:,} ({end - start:,} blocks, {a.days:g} days to {time.strftime('%Y-%m-%d %H:%M', time.gmtime(ts1))} UTC)")

    # 2 liquidations
    raw = cache.get("liq_logs") or cache.put("liq_logs", get_logs(logs_rpc, start, end, {"address": MORPHO, "topics": [T_LIQUIDATE]}, "Morpho Liquidate"))
    liqs = [decode_liq(lg) for lg in raw]
    if liqs and not liqs[0]["ts"]:
        sys.exit("this logs RPC does not return blockTimestamp in logs (publicnode does): use --logs-rpc " + PUBLIC_LOGS_RPC)
    say(f"{len(liqs):,} Morpho liquidations")

    # 3 markets -> oracle -> feeds -> aggregators; which aggregators are SVR (DualAggregator)?
    ids = sorted({q["market"] for q in liqs})
    mkts = cache.get("markets") or cache.put("markets", load_markets(logs_rpc, ids))
    aggs = sorted({x for mk in mkts.values() for x in mk["aggs"] if x})
    say(f"{len(ids)} markets · {len(aggs)} feed aggregators")
    agg_logs = cache.get("agg_logs")
    if agg_logs is None:
        agg_logs = []
        for i, part in enumerate(chunks(aggs, 10)):   # publicnode: <= 10 addresses per filter
            agg_logs += get_logs(logs_rpc, start, end, {"address": part, "topics": [[T_ANSWER, T_SECONDARY, T_CUTOFF]]},
                                 f"feed logs {i + 1}/{-(-len(aggs) // 10)}")
        cache.put("agg_logs", agg_logs)
    svr_aggs = sorted({lg["address"].lower() for lg in agg_logs if lg["topics"][0].lower() == T_SECONDARY})
    info = cache.get("agg_info")
    if info is None:
        rs = logs_rpc.batch([q for x in svr_aggs for q in (("eth_getStorageAt", [x, hex(SLOT_CUTOFF), "latest"]),
                                                           eth_call(x, SEL["description"]))])
        info = cache.put("agg_info", {x: dict(cutoff=ih(rs[2 * k]), desc=abi_string(rs[2 * k + 1]) if not isinstance(rs[2 * k + 1], RPCError) else "?")
                                      for k, x in enumerate(svr_aggs)})
    feeds = build_feeds([lg for lg in agg_logs if lg["address"].lower() in info], {x: v["cutoff"] for x, v in info.items()})
    for x, f in feeds.items():
        if any(c is None for _, _, c in f.cutoffs):   # cutoff changed inside the window: read the value before it from archive
            v = ih(arch.call("eth_getStorageAt", [x, hex(SLOT_CUTOFF), hex(start)]))
            f.cutoffs[0] = (0, 0, v)
            say(f"  {info[x]['desc']}: cutoffTime changed in the window: " + " → ".join(f"{c}s" for _, _, c in f.cutoffs))
    say(f"{len(svr_aggs)} SVR aggregators with secondary updates in the window: " + ", ".join(f"{v['desc']} (cutoff {v['cutoff']} s)" for v in info.values()))

    # 3b which proxy does each market read? Only the SECONDARY proxy hides primary rounds. Test on archive state: at the
    #    block of a primary round with no secondary update in it, the secondary proxy still answers the OLD round.
    proxies = sorted({(f, x) for mk in mkts.values() for f, x in zip(mk["feeds"], mk["aggs"]) if x in feeds})
    ptype = cache.get("proxy_type") or {}
    for p, x in proxies:
        if p in ptype:
            continue
        f = feeds[x]
        sec_blocks = {s["block"] for s in f.sec}
        probe = next((rid for rid in reversed(f.order()) if f.rounds[rid]["block"] not in sec_blocks
                      and f.sec_round_before(f.rounds[rid]["block"] + 1, 0) < rid), None)
        if probe is None:
            ptype[p] = "unknown"
            continue
        r = arch.batch([eth_call(p, SEL["latestRoundData"], f.rounds[probe]["block"])])[0]
        ptype[p] = "unknown" if isinstance(r, RPCError) else ("primary" if int(words(r)[0], 16) & 0xffffffff >= probe else "secondary")
    cache.put("proxy_type", ptype)
    say("feed proxies on SVR aggregators: " + ", ".join(f"{info[x]['desc']} {p[:8]}… = {ptype[p]}" for p, x in proxies))
    svr_of = {mid: [feeds[x] for f, x in zip(mk["feeds"], mk["aggs"]) if x in feeds and ptype.get(f) != "primary"]
              for mid, mk in mkts.items()}

    # 4 classify every liquidation (events only)
    prices = fetch_prices({mk["loan"] for mk in mkts.values()}, {day_of(q["ts"]) for q in liqs}, cache)
    era_ms = {}
    by_block = sorted(liqs, key=lambda q: q["block"])
    for q in liqs:
        mk = mkts[q["market"]]
        q["day"] = day_of(q["ts"])
        px = (prices.get(q["day"]) or {}).get(mk["loan"])
        q["gross_loan"] = gross_loan(q["repaid"], mk["lltv"]) / 10 ** mk["loan_dec"]
        q["gross_usd"] = q["gross_loan"] * px if px else None
        q["pair"] = f"{mk['coll_sym']}/{mk['loan_sym']}"
        fs = svr_of.get(q["market"]) or []
        if not fs:
            q["cls"], q["det"] = "NON_SVR", {}
            continue
        # block time at this liquidation: 200 ms when the logs carry millisecond stamps that are not whole seconds nearby
        q["cls"], q["det"] = classify(q, fs, block_ms_at(q, by_block, era_ms))
        if q["cls"] == "B_LATE" and q["det"]["late_blocks"] > a.late_max:
            q["cls"] = "SVR_OTHER"

    # 5 archive checks for (a) / (b)
    cand = sorted([q for q in liqs if q["cls"] in ("A", "B", "B_LATE")], key=lambda q: -(q["gross_usd"] or 0))
    if a.max_check:
        cand = cand[: a.max_check]
    key = lambda q: f"{q['market']}|{q['borrower']}"  # noqa: E731
    wanted = set()
    for q in cand:
        wanted.add((key(q), q["block"] - 1))
        if q["cls"] == "B":
            wanted.add((key(q), q["block"]))
        if q["cls"] == "B_LATE":
            wanted.add((key(q), q["det"]["v_block"] - 1))
    say(f"(a) {sum(q['cls'] == 'A' for q in cand):,} · (b) {sum(q['cls'] == 'B' for q in cand):,} · (b-late) "
        f"{sum(q['cls'] == 'B_LATE' for q in cand):,} → {len(wanted):,} archive state reads, {len({q['tx'] for q in cand}):,} receipts")
    st = fetch_states(arch, mkts, wanted, cache)
    txs = fetch_txs(arch, {q["tx"] for q in cand} | {q["det"]["upd_tx"] for q in cand if q["cls"] == "A"}, cache)

    # 5b §6 sanity: oracle price now vs DefiLlama now for the markets in (a)/(b)
    bad = oracle_mismatch(logs_rpc, mkts, sorted({q["market"] for q in cand}), cache)

    # 6 aggregate
    R = dict(start=start, end=end, ts0=min(q["ts"] for q in liqs), ts1=ts1, days=a.days, n_all=len(liqs),
             n_svr=sum(1 for q in liqs if q["cls"] != "NON_SVR"), feeds=[(v["desc"], v["cutoff"]) for v in info.values()],
             class_n=defaultdict(int), class_gross=defaultdict(float), groups={}, n_unpriced=0)
    for q in liqs:
        R["class_n"][q["cls"]] += 1
        if q["gross_usd"] is None or q["market"] in bad:
            R["n_unpriced"] += 1
            q["gross_usd"] = None
            continue
        R["class_gross"][q["cls"]] += q["gross_usd"]
    R["gross_all"] = sum(R["class_gross"].values())
    eth_of = lambda d: (prices.get(d) or {}).get("eth") or 0.0  # noqa: E731
    bids = [float(x) for x in a.bids.split(",")]
    rows_csv = []
    for g in ("A", "B", "B_LATE"):
        rows = []
        G = dict(checked=0, healthy=0, healthy_gross=0.0, open=0, open_gross=0.0, unknown=0, moved=0, moved_of=0,
                 v_healthy=0, v_checked=0, by_day=defaultdict(float))
        for q in cand:
            if q["cls"] != g or q["gross_usd"] is None:
                continue
            s0 = st.get(f"{key(q)}@{q['block'] - 1}")
            t = txs.get(q["tx"]) or {}
            row = dict(q, healthy_before=None if s0 is None else s0["healthy"], winner=t.get("winner"), sender=t.get("sender"),
                       prio_gwei=t.get("prio_gwei"), base_fee_gwei=t.get("base_fee_gwei") or 0.0, batch=t.get("batch"),
                       gas_per_liq=(t["gas"] / t["batch"]) if t.get("gas") else None)
            if s0 is None:
                G["unknown"] += 1
            else:
                G["checked"] += 1
                G["healthy" if s0["healthy"] else "open"] += 1
                G["healthy_gross" if s0["healthy"] else "open_gross"] += q["gross_usd"]
            if g == "B":
                s1 = st.get(f"{key(q)}@{q['block']}")
                if s0 and s1:
                    G["moved_of"] += 1
                    G["moved"] += s0["price"] != s1["price"]
            if g == "B_LATE":
                sv = st.get(f"{key(q)}@{q['det']['v_block'] - 1}")
                if sv is not None:
                    G["v_checked"] += 1
                    G["v_healthy"] += sv["healthy"]
                    row["healthy_before_v"] = sv["healthy"]
            G["by_day"][q["day"]] += q["gross_usd"]
            rows.append(row)
        G["stats"] = group_stats(rows)
        G["winners"] = winners(rows)
        pr = [r["prio_gwei"] for r in rows if r["prio_gwei"] is not None]
        wp = sorted((r["prio_gwei"], r["gross_usd"]) for r in rows if r["prio_gwei"] is not None)
        half, acc, wmed = sum(w for _, w in wp) / 2, 0.0, None
        for p, w in wp:
            acc += w
            if acc >= half:
                wmed = p
                break
        G["prio"] = (pct(pr, .1), pct(pr, .5), pct(pr, .9), wmed)
        byp = defaultdict(lambda: [0, 0.0])
        for r in rows:
            byp[r["pair"]][0] += 1
            byp[r["pair"]][1] += r["gross_usd"]
        G["markets"] = sorted(((p, n, v) for p, (n, v) in byp.items()), key=lambda x: -x[2])
        G["sweep"] = bid_sweep(rows, bids, eth_of, a.keep, a.our_gas)
        G["tip_share"] = tip_share(rows, eth_of)
        if g == "A":
            gaps = [r["det"]["gap_txs"] for r in rows]
            up = updaters({r["det"]["upd_tx"] for r in rows}, txs)
            G["extra"] = (f"txs between the update and the liquidation: p50 {pct(gaps, .5)} p90 {pct(gaps, .9)} · right behind it (gap 1): "
                          f"{sum(1 for x in gaps if x == 1):,}\nwho wrote the price ({sum(n for _, n, _ in up):,} update txs): "
                          + " · ".join(f"{w[:12]}… {n} txs ({k} with their own Morpho liquidations = auction wins)" for w, n, k in up[:3]))
        if g == "B":
            tx0 = [r["txi"] for r in rows]
            ws = [r["det"]["wait_s"] for r in rows]
            G["extra"] = (f"winner's tx index in the fallback block: p50 {pct(tx0, .5)} p90 {pct(tx0, .9)} · seconds from the "
                          f"primary update to the liquidation (= how early everybody knows): p10 {pct(ws, .1)} p50 {pct(ws, .5)} p90 {pct(ws, .9)}")
        if g == "B_LATE":
            lb = [r["det"]["late_blocks"] for r in rows]
            G["extra"] = f"blocks after the fallback block: p10 {pct(lb, .1)} p50 {pct(lb, .5)} p90 {pct(lb, .9)}"
        R["groups"][g] = G
        rows_csv += rows
    # the update txs of group (a): who wrote the price (their receipts tell the contract)
    lines = []
    report(R, a, lines)
    if bad:
        lines.append("NOT COUNTED (oracle price > 20 % off DefiLlama or no price): " + ", ".join(f"{mkts[m]['coll_sym']}/{mkts[m]['loan_sym']}" for m in bad))
    say("\n" + "\n".join(lines))
    with open(os.path.join(a.out_dir, "report.txt"), "w") as fh:
        fh.write("\n".join(lines) + "\n")
    cols = ["cls", "block", "txi", "tx", "day", "pair", "market", "borrower", "gross_usd", "healthy_before", "winner", "sender",
            "prio_gwei", "base_fee_gwei", "batch", "gas_per_liq"]
    with open(os.path.join(a.out_dir, "groups.csv"), "w", newline="") as fh:
        w = csv.writer(fh)
        w.writerow(cols + ["round", "p_block", "v_block", "late_blocks", "gap_txs"])
        for r in sorted(rows_csv, key=lambda r: (r["cls"], -r["gross_usd"])):
            w.writerow([r.get(c) if not isinstance(r.get(c), float) else round(r[c], 4) for c in cols]
                       + [r["det"].get(k, "") for k in ("round", "p_block", "v_block", "late_blocks", "gap_txs")])
    with open(os.path.join(a.out_dir, "liqs.csv"), "w", newline="") as fh:
        w = csv.writer(fh)
        w.writerow(["block", "txi", "tx", "day", "pair", "cls", "gross_usd"])
        for q in liqs:
            w.writerow([q["block"], q["txi"], q["tx"], q["day"], q["pair"], q["cls"], "" if q["gross_usd"] is None else round(q["gross_usd"], 4)])
    say(f"\nwrote {a.out_dir}/report.txt · groups.csv ({len(rows_csv):,} rows) · liqs.csv · RPC calls: logs {logs_rpc.calls:,}, archive {arch.calls:,}")


def block_ms_at(q, by_block, memo):
    """block time (ms) around a liquidation, from the liquidation logs themselves: time between two logs / blocks between
    them, rounded to 200 or 2000 (Base: 2 s blocks until Denim, 200 ms after). One value per 100k-block bucket."""
    b = q["block"] // 100_000
    if b not in memo:
        near = [x for x in by_block if x["block"] // 100_000 == b]
        lo, hi = near[0], near[-1]
        if hi["block"] == lo["block"]:
            memo[b] = 200 if q["ms"] % 1000 else 2000
        else:
            memo[b] = 200 if (hi["ms"] - lo["ms"]) / (hi["block"] - lo["block"]) < 1000 else 2000
    return memo[b]


def oracle_mismatch(rpc, mkts, ids, cache, tol=0.20):
    """CLAUDE.md section 6: a market whose oracle price is > tol off DefiLlama (or has no DefiLlama price) is not counted"""
    got = cache.get("mismatch")
    if got is not None:
        return set(got)
    bad = set()
    if not ids:
        return bad
    toks = sorted({t for i in ids for t in (mkts[i]["loan"], mkts[i]["coll"])})
    coins = (http_json(f"{LLAMA}/prices/current/" + ",".join(f"base:{t}" for t in toks)).get("coins") or {})
    px = {k.split(":", 1)[1].lower(): v.get("price") for k, v in coins.items()}
    rs = rpc.batch([eth_call(mkts[i]["oracle"], SEL["price"]) for i in ids])
    for i, r in zip(ids, rs):
        mk = mkts[i]
        pl, pc = px.get(mk["loan"]), px.get(mk["coll"])
        if isinstance(r, RPCError) or not pl or not pc:
            bad.add(i)
            continue
        onchain = int(r, 16) / ORACLE_SCALE * 10 ** (mk["coll_dec"] - mk["loan_dec"])
        if abs(onchain / (pc / pl) - 1) > tol:
            bad.add(i)
    cache.put("mismatch", sorted(bad))
    return bad


if __name__ == "__main__":
    main()
