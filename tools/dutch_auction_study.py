#!/usr/bin/env python3
"""
Track #1 (docs/PLAN_NOV_DEC.md) - Dutch-auction liquidations: DATA STUDY, no bot code.

Question: is a "take" bot for Sky/Maker Clipper, Ajna and Euler v2 worth building for us?
Per protocol x month: auctions, size (GROSS $), price decay timing, who wins at which point of the decay,
and is the winning take flash-style (callee callback / flash loan / DEX swap in the same tx = no capital)?

  Sky/Maker  Dog.Bark -> every Clipper used -> Kick / Take / Redo logs. Take.price is the auction price (ray DAI/gem),
             slice = owe / price (EXACT), elapsed = take ts - last Kick/Redo ts, decay = price / top, keeper reward
             = Kick.coin (tip + chip x tab, paid to whoever barks/redoes). Taker GROSS = slice x market - owe.
  Ajna       every ERC20 pool of the known factories -> Kick / Take / BucketTake. Take: amount quote for
             collateral (WAD). Taker GROSS = collateral x Pc - amount x Pq. Elapsed vs the Kick of that borrower.
  Euler v2   every EVault of the eVaultFactory -> Liquidate(liquidator, violator, collateral, repayAssets,
             yieldBalance). Not time-Dutch: the discount grows as health falls (1 - HS, capped). GROSS = collateral
             value - repaid value.

Data (free only): Ethereum logs from Blockscout's public API (eth.blockscout.com, no key), state at "latest"
from publicnode, prices from DefiLlama (historical, day buckets). Base (and Ethereum, if wanted) via Envio HyperSync
when ENVIO_API_TOKEN is set (env only): base.blockscout.com sits behind a Cloudflare challenge (403, OBSERVED
2026-11-22) and publicnode serves only ~1-2 days of logs ("Archive requests require a personal token", OBSERVED).
Topics/selectors: keccak-verified in tools/test_dutch_auction_study.py.

Output (--out-dir, default results/67-dutch-auctions/<chain>/): report.txt, maker_takes.csv, maker_kicks.csv,
ajna_takes.csv, ajna_kicks.csv, euler_liqs.csv, monthly.csv, params.json.
Run:  python3 tools/dutch_auction_study.py --chains ethereum --days 365
      ENVIO_API_TOKEN=... python3 tools/dutch_auction_study.py --chains base --days 365     (Mac)
"""
import argparse
import csv
import json
import os
import statistics
import sys
import threading
import time
import urllib.error
import urllib.request
from collections import Counter, defaultdict
from concurrent.futures import ThreadPoolExecutor

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

# ------------------------------------------------------------------ topics (keccak-verified in the test)
T_CLIP_KICK = "0x7c5bfdc0a5e8192f6cd4972f382cec69116862fb62e6abff8003874c58e064b8"  # Kick(u256,u256,u256,u256,address,address,u256)
T_CLIP_TAKE = "0x05e309fd6ce72f2ab888a20056bb4210df08daed86f21f95053deb19964d86b1"  # Take(u256,u256,u256,u256,u256,u256,address)
T_CLIP_REDO = "0x275de7ecdd375b5e8049319f8b350686131c219dd4dc450a08e9cf83b03c865f"  # Redo(u256,u256,u256,u256,address,address,u256)
T_DOG_BARK = "0x85258d09e1e4ef299ff3fc11e74af99563f022d21f3f940db982229dc2a3358c"   # Bark(bytes32,address,u256,u256,u256,address,u256)
T_AJNA_KICK = "0x9f9a32e7f0271518f9b1895d0b1f2f4f73ed305e48b0a3782932094f9d00d948"  # Kick(address,u256,u256,u256)
T_AJNA_TAKE = "0x4591b2dfbebff121b3ccd19ae2407e59a9cefd959b35e12d82752cb5bc6eb757"  # Take(address,u256,u256,u256,bool)
T_AJNA_BTAKE = "0xcb6905a59200cc485bfe6d2168392e96a0f204daf9e3937dff19180cb0d796a4"  # BucketTake(address,u256,u256,u256,u256,bool)
T_EULER_LIQ = "0x8246cc71ab01533b5bebc672a636df812f10637ad720797319d5741d5ebb3962"  # Liquidate(address,address,address,u256,u256)
T_DSS_FLASH = "0x0d7d75e01ab95780d3cd1c8ec0dd6c2ce19e3a20427eec8bf53283b6fb8e95f0"  # FlashLoan(address,address,u256,u256)
T_VAT_FLASH = None  # VatDaiFlashLoan(address,uint256,uint256): set from keccak in the test (not used for decisions)

SEL = {"take_clip": "0x81a794cb", "take_ajna": "0x66ae5880", "buf": "0x15232515", "tail": "0x13d8c840",
       "cusp": "0x49ed5931", "chip": "0xb61500e4", "tip": "0x2755cd2d", "calc": "0x96f1b6be", "cut": "0xe6fd604c",
       "step": "0xe25fe175", "ilk": "0xc5ce281e", "gem": "0x41f0b723", "pools": "0x2b6983af",
       "n_pools": "0xb3d4cfa4", "proxy_len": "0x0a68b7ba", "proxy_slice": "0xc0e96df6", "asset": "0x38d52e0f",
       "decimals": "0x313ce567", "to_assets": "0x07a2d13a", "coll": "0x48d399e7", "quote": "0xbad34620"}

CHAIN_CFG = {
    "ethereum": dict(
        id=1, blockscout="https://eth.blockscout.com", rpc="https://ethereum-rpc.publicnode.com", block_s=12.0,
        dog="0x135954d155898d42c90d2a57824c690e0c7bef1b",            # MCD_DOG (Bark topic seen on it, OBSERVED)
        ilk_registry="0x5a464c28d19848f44199d003bef5ecc87d090f87",   # gem(ETH-A) = WETH (OBSERVED 2026-11-22)
        # Ajna ERC20PoolFactory contracts (Blockscout name search, verified source; pool counts via eth_call)
        ajna_factories=["0x6146dd43c5622bb6d12a5240ab9cf4de14edc625", "0xe6f4d9711121e5304b30ac2aae57e3b085ad3c4d",
                        "0xc7a731709a38e613362ad39ac11fb87774475b8a", "0x03907900d4120956ba3e253e7580b29e618091a4",
                        "0x33960c912b67fe1abf4738e2b754d299d99cf2f1"],
        euler_factory="0x29a56a1b8214d9cf7c5561811750d5cbdb45cc8e",   # euler-interfaces addresses/1/CoreAddresses.json
        llama="ethereum"),
    "base": dict(
        id=8453, blockscout=None, rpc="https://base-rpc.publicnode.com", block_s=2.0,
        dog=None,                                                     # no Maker vaults/clippers on Base
        ajna_factories=["0x214f62b5836d83f3d6c4f71f174209097b1a779c"],  # 159 pools via eth_call (OBSERVED)
        euler_factory="0x7f321498a801a191a93c840750ed637149ddf8d0",   # euler-interfaces addresses/8453
        llama="base"),
}
SWAP_TOPICS = None  # filled lazily from l2_arb_scan.SWAPS (same DEX topic set as the other studies)
UA = {"Content-Type": "application/json", "User-Agent": "dutch-auction-study/1.0"}
LLAMA = "https://coins.llama.fi"
RAY, WAD, RAD = 10 ** 27, 10 ** 18, 10 ** 45


# ------------------------------------------------------------------ small helpers
def words(data_hex):
    d = (data_hex or "0x")[2:]
    return [int(d[i:i + 64], 16) for i in range(0, len(d) - len(d) % 64, 64)]


def addr_of(word_hex_or_int):
    v = word_hex_or_int if isinstance(word_hex_or_int, int) else int(word_hex_or_int, 16)
    return "0x" + format(v, "064x")[-40:]


def ilk_name(topic):
    raw = bytes.fromhex(topic[2:]).rstrip(b"\0")
    try:
        return raw.decode()
    except UnicodeDecodeError:
        return topic[:18]


def pct(xs, q):
    xs = sorted(x for x in xs if x is not None)
    if not xs:
        return None
    return xs[min(len(xs) - 1, int(q * (len(xs) - 1) + 0.5))]


def month(ts):
    return time.strftime("%Y-%m", time.gmtime(ts))


def fmt(x, d=0):
    return "-" if x is None else f"{x:,.{d}f}"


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
    """GET (body None) or POST JSON with bounded retries on 429 / 5xx / timeouts (CLAUDE.md §9 rule 3)"""
    data = json.dumps(body).encode() if body is not None else None
    for attempt in range(retries):
        if lim:
            lim.wait()
        try:
            req = urllib.request.Request(url, data=data, headers=headers or UA)
            with urllib.request.urlopen(req, timeout=timeout) as r:
                return json.load(r)
        except urllib.error.HTTPError as e:
            if e.code == 429:              # Blockscout free tier: back off hard (OBSERVED 429 bursts at 4 rps)
                time.sleep(min(5 * 2 ** attempt, 120))
                continue
            if e.code >= 500:
                time.sleep(min(2 ** attempt, 30))
                continue
            raise RuntimeError(f"HTTP {e.code} {url.split('?')[0]}: {e.read()[:200]!r}")
        except Exception:
            if attempt == retries - 1:
                raise
            time.sleep(min(2 ** attempt, 30))
    raise RuntimeError(f"too many retries: {url.split('?')[0]}")


# ------------------------------------------------------------------ chain access
class Chain:
    def __init__(self, name, rps, say):
        self.name, self.cfg, self.say = name, CHAIN_CFG[name], say
        self.lim_bs, self.lim_rpc = Limiter(rps), Limiter(rps)
        self.token = os.environ.get("ENVIO_API_TOKEN")
        self.use_hs = bool(self.token) and (self.cfg["blockscout"] is None or os.environ.get("DUTCH_HYPERSYNC") == "1")
        self.ts_cache = {}
        self.failed = []
        self.cache_dir = None

    # --- latest state (publicnode answers eth_call at "latest" without a key)
    def call(self, to, data):
        out = http_json(self.cfg["rpc"], {"jsonrpc": "2.0", "id": 1, "method": "eth_call",
                                          "params": [{"to": to, "data": data}, "latest"]}, lim=self.lim_rpc)
        if "error" in out:
            return None
        return out.get("result")

    def call_uint(self, to, data):
        r = self.call(to, data)
        return int(r, 16) if r and r != "0x" else None

    def call_addr(self, to, data):
        r = self.call(to, data)
        return addr_of(r[:66]) if r and len(r) >= 66 else None

    def call_addr_list(self, to, data):
        r = self.call(to, data)
        if not r or len(r) < 130:
            return []
        w = words(r)
        n = w[1]
        return [addr_of(x) for x in w[2:2 + n]]

    def head(self):
        out = http_json(self.cfg["rpc"], {"jsonrpc": "2.0", "id": 1, "method": "eth_getBlockByNumber",
                                          "params": ["latest", False]}, lim=self.lim_rpc)["result"]
        return int(out["number"], 16), int(out["timestamp"], 16)

    # --- logs: Blockscout (address + topic0, <= 1000 per answer -> split the range) or HyperSync
    def logs(self, address, topic0, start, end):
        """cached on disk per (address, topic, range rounded to 1,000 blocks): a re-run within hours re-fetches nothing"""
        key = f"{self.name}_{address}_{topic0[:10]}_{start // 1000}_{end // 1000}.json"
        path = os.path.join(self.cache_dir, key) if self.cache_dir else None
        if path and os.path.exists(path):
            with open(path) as f:
                return json.load(f)
        got = self._logs(address, topic0, start, end)
        if path:
            with open(path, "w") as f:
                json.dump(got, f)
        return got

    def _logs(self, address, topic0, start, end):
        if self.use_hs:
            return self._logs_hs([address], [topic0], start, end)
        if not self.cfg["blockscout"]:
            raise RuntimeError(f"{self.name}: no free log source here (set ENVIO_API_TOKEN for HyperSync)")
        out, stack = [], [(start, end)]
        while stack:
            a, b = stack.pop()
            url = (f"{self.cfg['blockscout']}/api?module=logs&action=getLogs&fromBlock={a}&toBlock={b}"
                   f"&address={address}&topic0={topic0}")
            d = http_json(url, lim=self.lim_bs, timeout=90)
            res = d.get("result") or []
            if not isinstance(res, list):
                raise RuntimeError(f"blockscout: {str(d)[:200]}")
            if len(res) >= 1000 and b > a:
                mid = (a + b) // 2
                stack += [(mid + 1, b), (a, mid)]
                continue
            for x in res:
                t = x["topics"] + [None] * (4 - len(x["topics"]))
                out.append(dict(address=x["address"].lower(), topic0=t[0], topic1=t[1], topic2=t[2], topic3=t[3],
                                data=x["data"], block=int(x["blockNumber"], 16), ts=int(x["timeStamp"], 16),
                                tx=x["transactionHash"].lower(), log_index=int(x["logIndex"] or "0x0", 16)))
        return sorted(out, key=lambda r: (r["block"], r["log_index"]))

    def logs_many(self, addresses, topics, start, end, threads=1):
        """{address: [logs]} for many addresses x topics (HyperSync: one query; Blockscout: a call per pair)"""
        addresses = sorted(set(addresses))
        if self.use_hs:
            res = defaultdict(list)
            for i in range(0, len(addresses), 500):
                for lg in self._logs_hs(addresses[i:i + 500], topics, start, end):
                    res[lg["address"]].append(lg)
            return res
        res, done, last = defaultdict(list), [0], [time.time()]
        pairs = [(a, t) for a in addresses for t in topics]

        def one(p):
            try:
                got = self.logs(p[0], p[1], start, end)
            except Exception as e:           # one address must not kill a 1,000-address study: count it, report it
                self.failed.append((p[0], p[1], str(e)[:80]))
                got = []
            done[0] += 1
            if time.time() - last[0] > 15:
                last[0] = time.time()
                self.say(f"    logs {done[0]}/{len(pairs)} address x topic calls")
            return p[0], got

        with ThreadPoolExecutor(threads) as ex:
            for a, got in ex.map(one, pairs):
                res[a].extend(got)
        for a in res:
            res[a].sort(key=lambda r: (r["block"], r["log_index"]))
        return res

    def _logs_hs(self, addresses, topics, start, end):
        url = f"https://{self.cfg['id']}.hypersync.xyz/query"
        hdr = dict(UA, Authorization=f"Bearer {self.token}")
        fields = {"log": ["block_number", "transaction_hash", "log_index", "address", "topic0", "topic1", "topic2",
                          "topic3", "data"], "block": ["number", "timestamp"],
                  "transaction": ["hash", "from", "to", "input"]}
        out, frm = [], start
        while frm <= end:
            q = {"from_block": frm, "to_block": end + 1, "logs": [{"address": addresses, "topics": [topics]}],
                 "field_selection": fields}
            d = http_json(url, q, headers=hdr, timeout=120)
            for part in d.get("data", []):
                for b in part.get("blocks") or []:
                    self.ts_cache[int(b["number"])] = int(b["timestamp"], 16) if isinstance(b["timestamp"], str) \
                        else int(b["timestamp"])
                for t in part.get("transactions") or []:
                    self.tx_cache[t["hash"].lower()] = dict(frm=(t.get("from") or "").lower(),
                                                            to=(t.get("to") or "").lower(), input=t.get("input") or "")
                for lg in part.get("logs") or []:
                    out.append(dict(address=lg["address"].lower(), topic0=lg.get("topic0"), topic1=lg.get("topic1"),
                                    topic2=lg.get("topic2"), topic3=lg.get("topic3"), data=lg.get("data") or "0x",
                                    block=int(lg["block_number"]), ts=None, tx=lg["transaction_hash"].lower(),
                                    log_index=int(lg["log_index"])))
            nxt = d.get("next_block")
            if not nxt or nxt <= frm:
                break
            frm = nxt
        for lg in out:
            lg["ts"] = self.ts_cache.get(lg["block"], 0)
        return out

    tx_cache = {}

    # --- one tx: from / to / input selector / DEX swaps + flash loans in it (Blockscout v2; HyperSync = from/to only)
    def tx_info(self, h):
        if h in self.tx_cache and "swaps" in self.tx_cache[h]:
            return self.tx_cache[h]
        info = dict(self.tx_cache.get(h, {}))
        if self.cfg["blockscout"] and not self.use_hs:
            try:
                t = http_json(f"{self.cfg['blockscout']}/api/v2/transactions/{h}", lim=self.lim_bs)
                info.update(frm=(t.get("from") or {}).get("hash", "").lower(),
                            to=((t.get("to") or {}) or {}).get("hash", "").lower(), input=t.get("raw_input") or "",
                            gas_used=int(t.get("gas_used") or 0), gas_price=int(t.get("gas_price") or 0),
                            prio=int(t.get("max_priority_fee_per_gas") or 0))
                lg = http_json(f"{self.cfg['blockscout']}/api/v2/transactions/{h}/logs", lim=self.lim_bs)
                tops = [((x.get("topics") or [None])[0] or "").lower() for x in lg.get("items") or []]
                info["swaps"] = sum(1 for t0 in tops if t0 in swap_topics())
                info["flash"] = sum(1 for t0 in tops if t0 in flash_topics())
                info["n_logs"] = len(tops)
            except Exception as e:
                info["err"] = str(e)[:80]
        info.setdefault("swaps", None)
        info.setdefault("flash", None)
        self.tx_cache[h] = info
        return info


def swap_topics():
    global SWAP_TOPICS
    if SWAP_TOPICS is None:
        import l2_arb_scan as la
        SWAP_TOPICS = {t.lower() for t in la.SWAPS}
    return SWAP_TOPICS


def flash_topics():
    import flash_census as fc
    return {t.lower() for t in fc.FLASH_SRC} | {T_DSS_FLASH}


def llama_at(chain_llama, tokens, ts, cache, bucket=300):
    """DefiLlama price nearest to ts (5-min bucket, searchWidth 1h) for many tokens -> {token: (usd, decimals, symbol)}.
    Not a day price: liquidations cluster in crashes, and a noon price can be 5-10 % away from the take's moment."""
    b = int(ts) // bucket
    need = sorted(t for t in tokens if (b, t) not in cache)
    for i in range(0, len(need), 60):
        keys = ",".join(f"{chain_llama}:{t}" for t in need[i:i + 60])
        try:
            d = http_json(f"{LLAMA}/prices/historical/{b * bucket + bucket // 2}/{keys}?searchWidth=1h", retries=3)
        except Exception:
            d = {}
        got = {k.split(":", 1)[1].lower(): v for k, v in (d.get("coins") or {}).items()}
        for t in need[i:i + 60]:
            v = got.get(t)
            cache[(b, t)] = (float(v["price"]), int(v.get("decimals") or 18), v.get("symbol") or "?") \
                if v and v.get("price") is not None else None
    return {t: cache.get((b, t)) for t in tokens}


# ------------------------------------------------------------------ Sky / Maker clippers
def decode_clip_kick(lg):
    w = words(lg["data"])           # top, tab, lot, coin  (id, usr, kpr indexed)
    return dict(id=int(lg["topic1"], 16), top=w[0], tab=w[1], lot=w[2], coin=w[3], usr=addr_of(lg["topic2"]),
                kpr=addr_of(lg["topic3"]))


def decode_clip_take(lg):
    w = words(lg["data"])           # max, price, owe, tab, lot  (id, usr indexed)
    owe, price = w[2], w[1]
    return dict(id=int(lg["topic1"], 16), max=w[0], price=price, owe=owe, tab_left=w[3], lot_left=w[4],
                usr=addr_of(lg["topic2"]), slice=(owe // price) if price else 0)  # wad = rad / ray (EXACT)


def stair_price(top, cut, step, dur):
    """StairstepExponentialDecrease.price = top * cut^(dur / step) (abaci.sol), float is enough for a check"""
    if not step:
        return None
    return top * (cut / RAY) ** (dur // step)


def maker(ch, start, end, a, say):
    cfg = ch.cfg
    if not cfg.get("dog"):
        return None
    say("  maker: Dog.Bark ...")
    barks = ch.logs(cfg["dog"], T_DOG_BARK, start, end)
    clips = {}
    for lg in barks:
        w = words(lg["data"])        # ink, art, due, clip
        clips.setdefault(addr_of(w[3]), ilk_name(lg["topic1"]))
    say(f"  maker: {len(barks)} barks on {len(clips)} clippers")
    params = {}
    for c, ilk in clips.items():
        calc = ch.call_addr(c, SEL["calc"])
        ilk_hex = "0x" + ilk.encode().hex().ljust(64, "0")
        params[c] = dict(ilk=ilk, buf=ch.call_uint(c, SEL["buf"]), tail=ch.call_uint(c, SEL["tail"]),
                         cusp=ch.call_uint(c, SEL["cusp"]), chip=ch.call_uint(c, SEL["chip"]),
                         tip=ch.call_uint(c, SEL["tip"]), calc=calc,
                         cut=ch.call_uint(calc, SEL["cut"]) if calc else None,
                         step=ch.call_uint(calc, SEL["step"]) if calc else None,
                         gem=ch.call_addr(cfg["ilk_registry"], SEL["gem"] + ilk_hex[2:]))
    logs = ch.logs_many(list(clips), [T_CLIP_KICK, T_CLIP_TAKE, T_CLIP_REDO], start, end)
    kicks, takes, cache = [], [], {}
    for c, lgs in logs.items():
        p, last = params[c], {}
        for lg in lgs:
            if lg["topic0"] in (T_CLIP_KICK, T_CLIP_REDO):
                k = decode_clip_kick(lg)
                k.update(clip=c, ilk=p["ilk"], ts=lg["ts"], tx=lg["tx"], kind="kick" if lg["topic0"] == T_CLIP_KICK else "redo")
                last[k["id"]] = k
                kicks.append(k)
            elif lg["topic0"] == T_CLIP_TAKE:
                t = decode_clip_take(lg)
                k = last.get(t["id"])
                t.update(clip=c, ilk=p["ilk"], ts=lg["ts"], tx=lg["tx"], block=lg["block"])
                if k:
                    t["elapsed"] = lg["ts"] - k["ts"]
                    t["decay"] = t["price"] / k["top"] if k["top"] else None
                    sp = stair_price(k["top"], p["cut"] or 0, p["step"] or 0, t["elapsed"])
                    t["curve_check"] = (t["price"] / sp) if sp else None    # ~1.0 = event matches the abacus
                    t["oracle"] = k["top"] / p["buf"] if p["buf"] else None  # ray DAI per gem at kick (buf now, ASSUMED same)
                takes.append(t)
    # prices: DefiLlama gem price that day; else the oracle at kick (top / buf) -> source column
    for t in takes:
        gem = (params[t["clip"]]["gem"] or "").lower()
        px = llama_at(cfg["llama"], [gem], t["ts"], cache).get(gem) if gem else None
        slice_ = t["slice"] / WAD
        owe = t["owe"] / RAD
        if px:
            mkt, src = px[0], "llama"
        elif t.get("oracle"):
            mkt, src = t["oracle"] / RAY, "oracle@kick"
        else:
            mkt, src = None, "none"
        t.update(slice_units=slice_, owe_dai=owe, price_dai=t["price"] / RAY, mkt=mkt, px_src=src,
                 lot_usd=slice_ * mkt if mkt else None,
                 gross=(slice_ * mkt - owe) if mkt else None,
                 disc_mkt=(1 - (t["price"] / RAY) / mkt) if mkt else None)
    for k in kicks:
        k.update(coin_dai=k["coin"] / RAD, tab_dai=k["tab"] / RAD, lot_units=k["lot"] / WAD)
    tx_details(ch, takes, a.max_tx, say)
    return dict(barks=barks, kicks=kicks, takes=takes, params=params)


def tx_details(ch, rows, max_tx, say):
    """winner (tx.from), contract (tx.to), direct call or via a contract, DEX swaps / flash loans in the same tx"""
    big = sorted(rows, key=lambda r: -(r.get("gross") or r.get("lot_usd") or 0))[:max_tx]
    for i, r in enumerate(big):
        info = ch.tx_info(r["tx"])
        r.update(winner=info.get("frm", ""), contract=info.get("to", ""), swaps=info.get("swaps"),
                 flash=info.get("flash"), sel=(info.get("input") or "")[:10], gas_used=info.get("gas_used"),
                 prio_gwei=(info.get("prio") or 0) / 1e9 if info.get("prio") is not None else None)
        if (i + 1) % 50 == 0:
            say(f"    tx details {i + 1}/{len(big)}")


# ------------------------------------------------------------------ Ajna
def ajna(ch, start, end, a, say):
    pools = []
    for f in ch.cfg.get("ajna_factories") or []:
        pools += ch.call_addr_list(f, SEL["pools"])
    pools = sorted(set(pools))
    if not pools:
        return None
    say(f"  ajna: {len(pools)} pools")
    # Kick first (one call per pool), then Take / BucketTake only where a kick happened: a take needs a kick in the
    # window or just before it (one --kick-lookback-days earlier). 282 pools x 3 topics was too many for Blockscout's free tier
    kick_logs = ch.logs_many(pools, [T_AJNA_KICK], max(start - int(a.kick_lookback_days * 86400 / ch.cfg["block_s"]), 1), end)
    kicked = [p for p, l in kick_logs.items() if l]
    say(f"  ajna: {sum(len(l) for l in kick_logs.values())} kicks on {len(kicked)} pools -> takes on those")
    logs = ch.logs_many(kicked, [T_AJNA_TAKE, T_AJNA_BTAKE], start, end)
    for p in kicked:
        logs[p] = sorted(kick_logs[p] + logs.get(p, []), key=lambda r: (r["block"], r["log_index"]))
    meta = {}
    for p in [p for p, l in logs.items() if l]:
        meta[p] = dict(coll=(ch.call_addr(p, SEL["coll"]) or "").lower(), quote=(ch.call_addr(p, SEL["quote"]) or "").lower())
    kicks, takes, cache = [], [], {}
    for p, lgs in logs.items():
        last = {}
        for lg in lgs:
            w = words(lg["data"])
            b = addr_of(lg["topic1"]) if lg["topic1"] else ""
            if lg["topic0"] == T_AJNA_KICK:          # debt, collateral, bond (WAD)
                k = dict(pool=p, borrower=b, debt=w[0] / WAD, coll=w[1] / WAD, bond=w[2] / WAD, ts=lg["ts"], tx=lg["tx"])
                last[b] = k
                kicks.append(k)
                continue
            if lg["topic0"] == T_AJNA_TAKE:           # amount (quote), collateral, bondChange, isReward
                t = dict(kind="take", amount=w[0] / WAD, coll_amt=w[1] / WAD, bond_change=w[2] / WAD, is_reward=bool(w[3]))
            else:                                     # BucketTake: index, amount, collateral, bondChange, isReward
                t = dict(kind="bucketTake", index=w[0], amount=w[1] / WAD, coll_amt=w[2] / WAD, bond_change=w[3] / WAD,
                         is_reward=bool(w[4]))
            t.update(pool=p, borrower=b, ts=lg["ts"], tx=lg["tx"], block=lg["block"])
            k = last.get(b)
            t["elapsed"] = lg["ts"] - k["ts"] if k else None
            takes.append(t)
    for t in takes:
        m = meta.get(t["pool"], {})
        px = llama_at(ch.cfg["llama"], [x for x in (m.get("coll"), m.get("quote")) if x], t["ts"], cache)
        pc, pq = px.get(m.get("coll")), px.get(m.get("quote"))
        t.update(coll_token=m.get("coll"), quote_token=m.get("quote"),
                 sym=f"{(pc or (0, 0, '?'))[2]}/{(pq or (0, 0, '?'))[2]}",
                 lot_usd=t["coll_amt"] * pc[0] if pc else None,
                 gross=(t["coll_amt"] * pc[0] - t["amount"] * pq[0]) if pc and pq else None,
                 disc_mkt=(1 - (t["amount"] * pq[0]) / (t["coll_amt"] * pc[0])) if pc and pq and t["coll_amt"] else None)
    tx_details(ch, [t for t in takes], a.max_tx, say)
    for k in kicks:
        m = meta.get(k["pool"], {})
        px = llama_at(ch.cfg["llama"], [x for x in (m.get("quote"),) if x], k["ts"], cache, bucket=86400)
        pq = px.get(m.get("quote"))
        k["debt_usd"] = k["debt"] * pq[0] if pq else None
        k["bond_usd"] = k["bond"] * pq[0] if pq else None
    return dict(pools=pools, kicks=kicks, takes=takes)


# ------------------------------------------------------------------ Euler v2
def euler(ch, start, end, a, say):
    f = ch.cfg.get("euler_factory")
    if not f:
        return None
    n = ch.call_uint(f, SEL["proxy_len"]) or 0
    vaults = []
    for i in range(0, n, 200):
        data = SEL["proxy_slice"] + format(i, "064x") + format(min(i + 200, n), "064x")
        vaults += ch.call_addr_list(f, data)
    if a.max_vaults:
        vaults = vaults[:a.max_vaults]
    say(f"  euler: {len(vaults)} of {n} vaults")
    logs = ch.logs_many(vaults, [T_EULER_LIQ], start, end)
    liqs, cache, meta = [], {}, {}

    def asset_of(v):
        if v not in meta:
            asset = ch.call_addr(v, SEL["asset"])
            meta[v] = (asset or v).lower()
        return meta[v]

    for v, lgs in logs.items():
        for lg in lgs:
            w = words(lg["data"])                       # collateral (address word), repayAssets, yieldBalance
            coll_v = addr_of(w[0])
            liqs.append(dict(vault=v, liquidator=addr_of(lg["topic1"]), violator=addr_of(lg["topic2"]), coll_vault=coll_v,
                             repay_raw=w[1], yield_raw=w[2], ts=lg["ts"], tx=lg["tx"], block=lg["block"]))
    for r in liqs:
        debt_t, coll_t = asset_of(r["vault"]), asset_of(r["coll_vault"])
        # shares -> assets at "latest" (share price drift since the liquidation = small, ESTIMATED)
        assets = ch.call_uint(r["coll_vault"], SEL["to_assets"] + format(r["yield_raw"], "064x")) if r["coll_vault"] != coll_t else r["yield_raw"]
        px = llama_at(ch.cfg["llama"], [debt_t, coll_t], r["ts"], cache)
        pd, pc = px.get(debt_t), px.get(coll_t)
        rep = r["repay_raw"] / 10 ** pd[1] * pd[0] if pd else None
        col = (assets or 0) / 10 ** pc[1] * pc[0] if pc and assets is not None else None
        r.update(debt_token=debt_t, coll_token=coll_t, sym=f"{(pc or (0, 0, '?'))[2]}/{(pd or (0, 0, '?'))[2]}",
                 repay_usd=rep, lot_usd=col, gross=(col - rep) if rep is not None and col is not None else None,
                 disc_mkt=(1 - rep / col) if rep and col else None)
    tx_details(ch, liqs, a.max_tx, say)
    for r in liqs:
        r.setdefault("winner", r["liquidator"])
    return dict(vaults=vaults, liqs=liqs)


# ------------------------------------------------------------------ report
def summarize(name, rows, kicks_n, days, L, money_key="gross", elapsed=True):
    """one protocol: totals, per-month, size, decay point, winners, flash share"""
    scale = 30.0 / days
    g = [r[money_key] for r in rows if r.get(money_key) is not None]
    lot = [r["lot_usd"] for r in rows if r.get("lot_usd") is not None]
    L.append(f"\n== {name} ==")
    L.append(f"  auctions started {kicks_n:,} · winning takes {len(rows):,} ({len(rows) * scale:.1f}/30 d)")
    if not rows:
        return dict(gross30=0.0, lot30=0.0, leader=None)
    tot_g = sum(x for x in g if x > 0)
    L.append(f"  size (collateral bought, USD): total ${sum(lot):,.0f} (≈ ${sum(lot) * scale:,.0f}/30 d) · per take p50 "
             f"${fmt(pct(lot, .5))} p90 ${fmt(pct(lot, .9))} max ${fmt(max(lot) if lot else None)}")
    L.append(f"  taker GROSS (collateral at market - paid, ESTIMATED): positive sum ${tot_g:,.0f} "
             f"(≈ ${tot_g * scale:,.0f}/30 d) · per take p10 ${fmt(pct(g, .1))} p50 ${fmt(pct(g, .5))} p90 ${fmt(pct(g, .9))}"
             f" · priced {len(g)}/{len(rows)}")
    d = [r["disc_mkt"] for r in rows if r.get("disc_mkt") is not None]
    if d:
        L.append(f"  discount vs market at the take: p10 {100 * pct(d, .1):.1f} % p50 {100 * pct(d, .5):.1f} % "
                 f"p90 {100 * pct(d, .9):.1f} %")
    if elapsed:
        e = [r["elapsed"] for r in rows if r.get("elapsed") is not None]
        if e:
            L.append(f"  time from auction start to the take: p10 {pct(e, .1) / 60:.1f} min p50 {pct(e, .5) / 60:.1f} min "
                     f"p90 {pct(e, .9) / 60:.1f} min · in the first 60 s: {100 * sum(1 for x in e if x <= 60) / len(e):.0f} %")
    by_m = defaultdict(lambda: [0, 0.0])
    for r in rows:
        by_m[month(r["ts"])][0] += 1
        by_m[month(r["ts"])][1] += max(r.get(money_key) or 0, 0)
    L.append("  per month (takes · GROSS $): " + " · ".join(f"{k} {v[0]} ${v[1]:,.0f}" for k, v in sorted(by_m.items())))
    top_m = max(v[1] for v in by_m.values()) / tot_g if tot_g else 0
    if top_m > 0.5:
        L.append(f"  ⚠ one month = {100 * top_m:.0f} % of GROSS (concentration)")
    who = Counter()
    for r in rows:
        if r.get("winner"):
            who[r["winner"]] += max(r.get(money_key) or 0, 0)
    lead = None
    if who and sum(who.values()) > 0:
        tw = sum(who.values())
        lead, lv = who.most_common(1)[0]
        L.append(f"  winners (tx.from, $-weighted on the {sum(1 for r in rows if r.get('winner'))} looked-up takes): "
                 f"{len(who)} distinct · leader {lead} {100 * lv / tw:.0f} % · top 3 "
                 f"{100 * sum(v for _, v in who.most_common(3)) / tw:.0f} %")
        conts = Counter(r.get("contract") for r in rows if r.get("winner"))
        L.append("  called contract (tx.to) top 3: " + " · ".join(f"{c[:12]}… {n}" for c, n in conts.most_common(3)))
    sw = [r for r in rows if r.get("swaps") is not None]
    if sw:
        atom = sum(1 for r in sw if (r["swaps"] or 0) > 0 or (r["flash"] or 0) > 0)
        fl = sum(1 for r in sw if (r["flash"] or 0) > 0)
        gw = sum(max(r.get(money_key) or 0, 0) for r in sw if (r["swaps"] or 0) > 0 or (r["flash"] or 0) > 0)
        gall = sum(max(r.get(money_key) or 0, 0) for r in sw)
        L.append(f"  flash-style (DEX swap or flash loan in the same tx): {atom}/{len(sw)} takes"
                 f" ({100 * gw / gall:.0f} % of their GROSS) · with a flash loan {fl}" if gall else
                 f"  flash-style: {atom}/{len(sw)} takes")
    pr = [r["prio_gwei"] for r in rows if r.get("prio_gwei") is not None]
    if pr:
        L.append(f"  winners' max priority fee: p50 {pct(pr, .5):.2f} gwei p90 {pct(pr, .9):.2f} gwei")
    return dict(gross30=tot_g * scale, lot30=sum(lot) * scale, leader=lead,
                lead_share=(who.most_common(1)[0][1] / sum(who.values())) if who and sum(who.values()) else None)


def write_csv(path, rows, cols):
    with open(path, "w", newline="") as f:
        w = csv.DictWriter(f, fieldnames=cols, extrasaction="ignore")
        w.writeheader()
        for r in rows:
            w.writerow({c: (round(v, 6) if isinstance(v, float) else v) for c, v in r.items() if c in cols})


def run_chain(name, a, say):
    ch = Chain(name, a.rps, say)
    ch.cache_dir = os.path.join(a.out_dir, "_cache")
    os.makedirs(ch.cache_dir, exist_ok=True)
    if not ch.cfg["blockscout"] and not ch.token:
        say(f"\n{name}: SKIPPED - no free log source from here (Blockscout 403 / publicnode ~1-2 days). "
            f"Run with ENVIO_API_TOKEN set (HyperSync).")
        return None
    head, now = ch.head()
    if a.end_block:                                   # pinned window: a re-run reuses the disk cache exactly
        head = a.end_block
    start = max(head - int(a.days * 86400 / ch.cfg["block_s"]), 1)
    say(f"\n{name}: blocks {start:,}-{head:,} (~{a.days} d, block time {ch.cfg['block_s']} s ASSUMED for the range) "
        f"· logs via {'HyperSync' if ch.use_hs else 'Blockscout'}")
    out = os.path.join(a.out_dir, name)
    os.makedirs(out, exist_ok=True)
    only = set(a.only.split(","))
    L = [f"DUTCH-AUCTION LIQUIDATIONS · {name} · last {a.days} days · {time.strftime('%Y-%m-%d', time.gmtime(now))}"
         f" · OBSERVED unless marked"]
    res, summ = {}, {}
    if "maker" in only:
        res["maker"] = mk = maker(ch, start, head, a, say)
        if mk:
            summ["maker"] = summarize("Sky/Maker Clipper (take)", mk["takes"],
                                      sum(1 for k in mk["kicks"] if k["kind"] == "kick"), a.days, L)
            coin = [k["coin_dai"] for k in mk["kicks"]]
            kp = Counter(k["kpr"] for k in mk["kicks"])
            L.append(f"  keeper reward for bark/redo (Kick.coin = tip + chip x tab, DAI, EXACT): sum ${sum(coin):,.0f} · "
                     f"per kick p50 ${fmt(pct(coin, .5), 2)} max ${fmt(max(coin) if coin else None, 2)} · "
                     f"redo {sum(1 for k in mk['kicks'] if k['kind'] == 'redo')} · barkers {len(kp)}")
            cc = [t["curve_check"] for t in mk["takes"] if t.get("curve_check")]
            if cc:
                L.append(f"  curve check (event price / abacus price from today's cut+step): p50 {pct(cc, .5):.4f} "
                         f"(1.0000 = curve unchanged since the take)")
            for c, p in mk["params"].items():
                if p.get("step") and p.get("cut"):
                    half = None
                    import math
                    if p["cut"] < RAY:
                        half = math.log(0.5) / math.log(p["cut"] / RAY) * p["step"]
                    L.append(f"  {p['ilk']:<20} buf {p['buf'] / RAY if p['buf'] else 0:.2f} · cut {p['cut'] / RAY:.4f}/"
                             f"{p['step']} s → price halves in {fmt(half / 60 if half else None, 1)} min · tail "
                             f"{(p['tail'] or 0) / 60:.0f} min · cusp {(p['cusp'] or 0) / RAY:.2f} · chip "
                             f"{100 * (p['chip'] or 0) / WAD:.3f} % · tip ${(p['tip'] or 0) / RAD:,.0f}")
            write_csv(os.path.join(out, "maker_takes.csv"), mk["takes"],
                      ["ts", "block", "tx", "ilk", "clip", "id", "elapsed", "decay", "curve_check", "price_dai", "mkt",
                       "px_src", "disc_mkt", "slice_units", "owe_dai", "lot_usd", "gross", "winner", "contract", "sel",
                       "swaps", "flash", "gas_used", "prio_gwei"])
            write_csv(os.path.join(out, "maker_kicks.csv"), mk["kicks"],
                      ["ts", "tx", "kind", "ilk", "clip", "id", "tab_dai", "lot_units", "coin_dai", "kpr", "usr"])
    if "ajna" in only:
        res["ajna"] = aj = ajna(ch, start, head, a, say)
        if aj:
            tk = [t for t in aj["takes"] if t["kind"] == "take"]
            bt = [t for t in aj["takes"] if t["kind"] == "bucketTake"]
            summ["ajna"] = summarize("Ajna take (auction price, callee callback)", tk, len(aj["kicks"]), a.days, L)
            summ["ajna_bucket"] = summarize("Ajna bucketTake (pays with bucket deposit, no quote token)", bt, 0, a.days, L)
            bond = [k["bond_usd"] for k in aj["kicks"] if k.get("bond_usd") is not None]
            L.append(f"  ajna kicks {len(aj['kicks'])} · kicker bond (capital locked) p50 ${fmt(pct(bond, .5))} "
                     f"max ${fmt(max(bond) if bond else None)}")
            write_csv(os.path.join(out, "ajna_takes.csv"), aj["takes"],
                      ["ts", "block", "tx", "kind", "pool", "sym", "borrower", "elapsed", "amount", "coll_amt",
                       "bond_change", "is_reward", "disc_mkt", "lot_usd", "gross", "winner", "contract", "sel", "swaps",
                       "flash", "prio_gwei"])
            write_csv(os.path.join(out, "ajna_kicks.csv"), aj["kicks"],
                      ["ts", "tx", "pool", "borrower", "debt", "coll", "bond", "debt_usd", "bond_usd"])
    if "euler" in only:
        res["euler"] = eu = euler(ch, start, head, a, say)
        if eu:
            summ["euler"] = summarize("Euler v2 Liquidate (health-based discount, not time)", eu["liqs"], len(eu["liqs"]),
                                      a.days, L, elapsed=False)
            write_csv(os.path.join(out, "euler_liqs.csv"), eu["liqs"],
                      ["ts", "block", "tx", "vault", "coll_vault", "sym", "liquidator", "violator", "repay_usd", "lot_usd",
                       "gross", "disc_mkt", "winner", "contract", "swaps", "flash", "prio_gwei"])
    # monthly table, all protocols
    with open(os.path.join(out, "monthly.csv"), "w", newline="") as f:
        w = csv.writer(f)
        w.writerow(["protocol", "month", "takes", "lot_usd", "gross_usd"])
        for proto, rows in (("maker", (res.get("maker") or {}).get("takes", [])),
                            ("ajna", [t for t in (res.get("ajna") or {}).get("takes", []) if t["kind"] == "take"]),
                            ("ajna_bucket", [t for t in (res.get("ajna") or {}).get("takes", []) if t["kind"] != "take"]),
                            ("euler", (res.get("euler") or {}).get("liqs", []))):
            by = defaultdict(lambda: [0, 0.0, 0.0])
            for r in rows:
                b = by[month(r["ts"])]
                b[0] += 1
                b[1] += r.get("lot_usd") or 0
                b[2] += max(r.get("gross") or 0, 0)
            for mth, (n, lot, g) in sorted(by.items()):
                w.writerow([proto, mth, n, round(lot, 2), round(g, 2)])
    if ch.failed:
        L.append(f"\n⚠ {len(ch.failed)} address x topic log calls FAILED (counted as 0 logs -> numbers are a LOWER bound): "
                 + "; ".join(f"{x[0][:10]}… {x[2][:40]}" for x in ch.failed[:5]))
    L.append("\n== est. NET for us (ESTIMATED; CLAUDE.md §6: ≥ $2k focus · $500-2k cheap add-on · < $500 no work) ==")
    for k, s in summ.items():
        g30 = s["gross30"]
        # NET ≈ GROSS - gas - DEX slippage; our share = 5-20 % (new bot) - a lead > 80 % means no extra work
        L.append(f"  {k:<12} GROSS all takers ≈ ${g30:,.0f}/30 d · leader {100 * (s.get('lead_share') or 0):.0f} % · "
                 f"us at 5 % ≈ ${0.05 * g30:,.0f} · at 20 % ≈ ${0.2 * g30:,.0f} (before gas)")
    with open(os.path.join(out, "report.txt"), "w") as f:
        f.write("\n".join(L) + "\n")
    with open(os.path.join(out, "params.json"), "w") as f:
        json.dump(dict(chain=name, start_block=start, head=head, days=a.days,
                       maker_params=(res.get("maker") or {}).get("params"),
                       ajna_pools=len((res.get("ajna") or {}).get("pools", [])),
                       euler_vaults=len((res.get("euler") or {}).get("vaults", []))), f, indent=1, default=str)
    say("\n".join(L))
    return summ


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--chains", default="ethereum,base")
    ap.add_argument("--days", type=float, default=365)
    ap.add_argument("--only", default="maker,ajna", help="maker,ajna,euler (Euler = health-based, already EXACT in "
                    "results/04: add it only for a fresh window)")
    ap.add_argument("--kick-lookback-days", type=float, default=3, help="Ajna: kicks this long before the window too")
    ap.add_argument("--rps", type=float, default=1.0, help="per host (Blockscout, publicnode); Blockscout /api bans ~16 min after bursts of ~4/s (OBSERVED)")
    ap.add_argument("--max-tx", type=int, default=400, help="tx look-ups (winner, swaps) per protocol, biggest first")
    ap.add_argument("--max-vaults", type=int, default=0, help="Euler: first N vaults only (0 = all; smoke tests)")
    ap.add_argument("--out-dir", default="results/67-dutch-auctions")
    ap.add_argument("--end-block", type=int, default=0, help="pin the window end (0 = head); same value = cache hits")
    a = ap.parse_args()
    for c in a.chains.split(","):
        if c.strip() not in CHAIN_CFG:
            sys.exit(f"unknown chain {c}: {list(CHAIN_CFG)}")
    t0 = time.time()
    for c in a.chains.split(","):
        run_chain(c.strip(), a, lambda s: print(s, flush=True))
    print(f"\ndone in {(time.time() - t0) / 60:.1f} min")


if __name__ == "__main__":
    main()
