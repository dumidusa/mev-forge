#!/usr/bin/env python3
"""
Multi-chain liquidation survey (any EVM chain, via JSON-RPC, e.g. Alchemy).

For each chain, last N days:
  1. eth_getLogs for liquidation events (adaptive block ranges)
  2. eth_getBlockReceipts for blocks that contain a liquidation
       -> winner bot, gas paid, repay Transfer (size), Chainlink update before it (race)
  3. token symbol/decimals via eth_call, USD prices via CoinGecko (+ stablecoin fallback)
  4. rank markets across ALL chains by bonus money per competing bot

Events (every fork that uses the same event is found automatically):
  aave_style   LiquidationCall    Aave V2/V3, Spark, Radiant and forks
  compound_v2  LiquidateBorrow    Compound V2 forks (Venus, Moonwell, ...), per cToken
  compound_v3  AbsorbCollateral   Compound III
  morpho_blue  Liquidate          Morpho Blue, per market id
Not covered: other event formats (Euler, Dolomite, Silo, Fluid, Liquity, perps).

Labels: OBSERVED (on-chain), ESTIMATED (current prices, race proxy), ASSUMED (bonus %).

Usage:
  export ALCHEMY_KEY=...      # receipts / blocks / token info (or pass --key)
  export ENVIO_API_TOKEN=...  # free HyperSync token: fast log search (Alchemy free tier allows only 10-block log queries)
  python3 tools/liq_survey_multi.py --days 30                       # default chain set
  python3 tools/liq_survey_multi.py --chains base,optimism --days 14
  python3 tools/liq_survey_multi.py --chains bsc --rpc bsc=https://...   # custom RPC
"""
import argparse
import csv
import json
import os
import statistics
import sys
import threading
import time
import urllib.request
from collections import defaultdict
from concurrent.futures import ThreadPoolExecutor

LIQ_TOPICS = {
    "0xe413a321e8681d831f4dbccbca790d2952b56f977908e45be37335533e005286": "aave_style",
    "0x298637f684da70674f26509b10f07ec2fbc77a335ab1e7d6215a4b2484d8bb52": "compound_v2",
    "0x9850ab1af75177e4a9201c65a2cf7976d5d28e40ef63494b44366f86b2f9412e": "compound_v3",
    "0xa4946ede45d0c6f06a0f5ce92c9ad3b4751452d2fe0e25010783bcab57a67e41": "morpho_blue",
}
T_ANSWER = "0x0559884fd3a460db3073b7fc896cc77986f16e378210ded43186175bf646fc5f"
T_TRANSFER = "0xddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef"

# name: (alchemy slug, coingecko platform, coingecko id of native gas token)
CHAINS = {
    "ethereum": ("eth-mainnet", "ethereum", "ethereum"),
    "arbitrum": ("arb-mainnet", "arbitrum-one", "ethereum"),
    "optimism": ("opt-mainnet", "optimistic-ethereum", "ethereum"),
    "base": ("base-mainnet", "base", "ethereum"),
    "polygon": ("polygon-mainnet", "polygon-pos", "polygon-ecosystem-token"),
    "bsc": ("bnb-mainnet", "binance-smart-chain", "binancecoin"),
    "avalanche": ("avax-mainnet", "avalanche", "avalanche-2"),
    "linea": ("linea-mainnet", "linea", "ethereum"),
    "scroll": ("scroll-mainnet", "scroll", "ethereum"),
    "zksync": ("zksync-mainnet", "zksync", "ethereum"),
    "blast": ("blast-mainnet", "blast", "ethereum"),
    "mantle": ("mantle-mainnet", "mantle", "mantle"),
    "gnosis": ("gnosis-mainnet", "xdai", "xdai"),
    "sonic": ("sonic-mainnet", "sonic", "sonic-3"),
    # newer chains (Alchemy subdomains from alchemy.com/rpc/<chain>; HyperSync: docs.envio.dev)
    "unichain": ("unichain-mainnet", "unichain", "ethereum"),
    "hyperevm": ("hyperliquid-mainnet", "hyperevm", "hyperliquid"),
    "plasma": ("plasma-mainnet", "plasma", "plasma"),
    "berachain": ("berachain-mainnet", "berachain", "berachain-bera"),
    "katana": ("katana-mainnet", "katana", "ethereum"),
    "monad": ("monad-mainnet", "monad", "monad"),
    "sei": ("sei-mainnet", "sei-v2", "sei-network"),
    "worldchain": ("worldchain-mainnet", "world-chain", "ethereum"),
    "ink": ("ink-mainnet", "ink", "ethereum"),
    "celo": ("celo-mainnet", "celo", "celo"),
    # I5 (2026-10-22): Alchemy subdomains follow <chain>-mainnet but are NOT verified for these three ->
    # tools/chain_probe.py tests every chain (RPC, archive, HyperSync) before Stage 1 uses it
    "fraxtal": ("frax-mainnet", "fraxtal", "frax-share"),
    "metis": ("metis-mainnet", "metis-andromeda", "metis-token"),
    "mode": ("mode-mainnet", "mode", "ethereum"),
}
CHAIN_ID = {"ethereum": 1, "arbitrum": 42161, "optimism": 10, "base": 8453, "polygon": 137, "bsc": 56,
            "avalanche": 43114, "linea": 59144, "scroll": 534352, "zksync": 324, "blast": 81457, "mantle": 5000,
            "gnosis": 100, "sonic": 146, "unichain": 130, "hyperevm": 999, "plasma": 9745, "berachain": 80094,
            "katana": 747474, "monad": 143, "sei": 1329, "worldchain": 480, "ink": 57073, "celo": 42220,
            "fraxtal": 252, "metis": 1088, "mode": 34443}
# first EVM block (block search must not go below it: earlier blocks crash some RPCs)
FIRST_EVM_BLOCK = {"sei": 79_123_881}
# HyperSync host when <chain-id>.hypersync.xyz does not resolve (docs.envio.dev supported networks)
HYPERSYNC_SLUG = {"celo": "celo", "sei": "sei", "hyperevm": "hyperliquid"}  # hyperliquid = config/hyperevm.json (Go bot)
DEFAULT_CHAINS = "base,optimism,polygon,bsc,avalanche,linea,scroll,gnosis,sonic,mantle"

STABLE = {"USDC", "USDC.E", "USDBC", "USDT", "USDT0", "DAI", "XDAI", "WXDAI", "FDUSD", "USDE", "GHO", "LUSD",
          "FRAX", "USDS", "PYUSD", "TUSD", "BUSD", "USD+", "USDM", "EURC"}
ETHLIKE = {"WETH", "ETH"}
BTCLIKE = {"WBTC", "CBBTC", "BTCB", "TBTC", "BTC.B"}

UA = {"Content-Type": "application/json", "User-Agent": "liq-survey/1.0"}


# ======================================================================== RPC
# Free public RPCs, no key (RPC_PUBLIC_ONLY=1: research that must not touch the live bot's dRPC key, 2026-11-08).
# publicnode: base / ethereum / arbitrum / optimism / unichain used by tools/arb_anatomy.py; the other hosts follow
# publicnode's naming (ASSUMED: a chain that does not answer is reported and skipped by the tool). publicnode
# limits: no archive state, <= 10 addresses and 1 block for address-less getLogs -> pair with ENVIO_API_TOKEN.
PUBLIC_RPC = {
    "ethereum": "https://ethereum-rpc.publicnode.com", "base": "https://base-rpc.publicnode.com",
    "arbitrum": "https://arbitrum-one-rpc.publicnode.com", "optimism": "https://optimism-rpc.publicnode.com",
    "unichain": "https://unichain-rpc.publicnode.com", "polygon": "https://polygon-bor-rpc.publicnode.com",
    "bsc": "https://bsc-rpc.publicnode.com", "avalanche": "https://avalanche-c-chain-rpc.publicnode.com/ext/bc/C/rpc",
    "gnosis": "https://gnosis-rpc.publicnode.com", "linea": "https://linea-rpc.publicnode.com",
    "scroll": "https://scroll-rpc.publicnode.com", "mantle": "https://mantle-rpc.publicnode.com",
    "sonic": "https://sonic-rpc.publicnode.com", "celo": "https://celo-rpc.publicnode.com",
    "berachain": "https://berachain-rpc.publicnode.com", "blast": "https://blast-rpc.publicnode.com",
    "fraxtal": "https://fraxtal-rpc.publicnode.com", "sei": "https://sei-evm-rpc.publicnode.com",
    "hyperevm": "https://rpc.hyperliquid.xyz/evm",
}


def rpc_url(chain, key=None):
    """RPC URL for a chain (2026-11-04: Alchemy's free 30M CU/month ran out in 3.5 days -> any provider).
    First set wins: <CHAIN>_RPC_URL (the same name the Go bot reads, e.g. BASE_RPC_URL) · RPC_<CHAIN> ·
    BASE_RPC (old name, Base only) · Alchemy from the key. None = no URL (no env and no key / unknown chain)."""
    c = chain.lower()
    if os.environ.get("RPC_PUBLIC_ONLY") == "1":  # never the env URLs (dRPC) or Alchemy: free public nodes only
        return PUBLIC_RPC.get(c)
    for name in (f"{c.upper()}_RPC_URL", f"RPC_{c.upper()}") + (("BASE_RPC",) if c == "base" else ()):
        v = os.environ.get(name)
        if v:
            return v
    if key and c in CHAINS:
        return f"https://{CHAINS[c][0]}.g.alchemy.com/v2/{key}"
    return None


def need_rpcs(chains, key=None):
    """exit with one clear line when a chain has no RPC at all (2026-11-08: tools no longer demand ALCHEMY_KEY)"""
    missing = [c.strip() for c in chains if c.strip() and not rpc_url(c.strip(), key)]
    if missing:
        sys.exit(f"no RPC for {missing}: set <CHAIN>_RPC_URL, RPC_PUBLIC_ONLY=1 (publicnode) or ALCHEMY_KEY")


def provider_of(url):
    """host of an RPC URL, for logs (never the key / path)"""
    u = (url or "").split("://", 1)[-1]
    return u.split("/", 1)[0].split("?", 1)[0] or "?"


class RPC:
    def __init__(self, url, rps):
        self.url, self.gap, self.lock, self.last, self.calls = url, 1.0 / rps, threading.Lock(), 0.0, 0

    def call(self, method, params, retries=6):
        body = json.dumps({"jsonrpc": "2.0", "id": 1, "method": method, "params": params}).encode()
        for attempt in range(retries):
            with self.lock:  # global rate limit
                wait = self.last + self.gap - time.time()
                if wait > 0:
                    time.sleep(wait)
                self.last = time.time()
                self.calls += 1
            try:
                req = urllib.request.Request(self.url, data=body, headers=UA)
                with urllib.request.urlopen(req, timeout=60) as r:
                    out = json.load(r)
            except urllib.error.HTTPError as e:
                body_txt = e.read()[:400].decode(errors="ignore")
                # 403 "Just a moment..." = a temporary Cloudflare challenge (publicnode, OBSERVED 2026-11-24): retry
                if e.code == 429 or e.code >= 500 or (e.code == 403 and "Just a moment" in body_txt):
                    time.sleep(min(2 ** attempt, 30))
                    continue
                if e.code == 400 and '"error"' in body_txt:
                    raise RPCError(body_txt)
                raise RuntimeError(f"HTTP {e.code}: {body_txt}")
            except Exception as e:  # network hiccup
                if attempt == retries - 1:
                    raise
                time.sleep(min(2 ** attempt, 30))
                continue
            if "error" in out:
                msg = str(out["error"])
                if "rate" in msg.lower() or "429" in msg or "capacity" in msg.lower():
                    time.sleep(min(2 ** attempt, 30))
                    continue
                raise RPCError(msg)
            return out["result"]
        raise RuntimeError(f"{method}: too many retries")


class RPCError(Exception):
    pass


def hx(n):
    return hex(n)


def ih(s):
    if isinstance(s, bool):
        return int(s)
    if isinstance(s, int):
        return s
    return int(s, 16) if isinstance(s, str) and s.startswith("0x") else int(s or 0)


# ======================================================================== range
def block_at(rpc, ts, lo, hi):
    """First block with timestamp >= ts. Steps back from hi first (1k, 2k, 4k … blocks), then binary search:
    only recent blocks are read. 2026-11-08: a plain binary search from block 0 read very old headers, and
    publicnode answers those with HTTP 403 "Archive requests require a personal token" (OBSERVED)."""
    step = 1024
    while hi - step > lo:
        probe = hi - step
        if ih(rpc.call("eth_getBlockByNumber", [hx(probe), False])["timestamp"]) < ts:
            lo = probe
            break
        hi, step = probe, step * 2
    while lo < hi:
        mid = (lo + hi) // 2
        t = ih(rpc.call("eth_getBlockByNumber", [hx(mid), False])["timestamp"])
        if t < ts:
            lo = mid + 1
        else:
            hi = mid
    return lo


def get_logs(rpc, start, end, chunk, say):
    topics = [list(LIQ_TOPICS)]
    logs, frm, size, last = [], start, chunk, time.time()
    ceiling = 100_000  # learned provider limit: never grow back above a window that failed
    while frm <= end:
        to = min(frm + size - 1, end)
        try:
            res = rpc.call("eth_getLogs", [{"fromBlock": hx(frm), "toBlock": hx(to), "topics": topics}])
        except RPCError as e:
            if size <= 1:
                raise
            ceiling = size - 1
            size = max(size // 2, 1)  # provider range/result limit -> smaller window
            continue
        logs.extend(res)
        frm = to + 1
        if len(res) < 200:
            size = min(size * 2, ceiling)
        if time.time() - last > 10:
            last = time.time()
            done = (frm - start) / max(end - start, 1)
            say(f"logs {100 * done:5.1f}%  found {len(logs)}  window {size} blocks  "
                f"(~{(end - frm) / max(size, 1) * rpc.gap / 60:.0f} min left)")
    return logs


def get_logs_hypersync(chain, token, start, end, say):
    """All liquidation logs in [start, end] from Envio HyperSync (no block-range limits)."""
    url = os.environ.get(f"HYPERSYNC_URL_{chain.upper()}") or f"https://{CHAIN_ID[chain]}.hypersync.xyz/query"
    fields = ["block_number", "transaction_hash", "log_index", "address", "topic0", "topic1", "topic2", "topic3", "data"]
    logs, frm, last = [], start, time.time()
    while frm <= end:
        q = {"from_block": frm, "to_block": end + 1, "logs": [{"topics": [list(LIQ_TOPICS)]}],
             "field_selection": {"log": fields}}
        req = urllib.request.Request(url, data=json.dumps(q).encode(),
                                     headers={**UA, "Authorization": f"Bearer {token}"})
        for attempt in range(6):
            try:
                with urllib.request.urlopen(req, timeout=120) as r:
                    res = json.load(r)
                break
            except urllib.error.HTTPError as e:
                if e.code in (401, 403):
                    raise RuntimeError(f"HyperSync auth failed ({e.code}): check ENVIO_API_TOKEN")
                if attempt == 5:
                    raise
                time.sleep(2 ** attempt)
            except Exception:
                if attempt == 5:
                    raise
                time.sleep(2 ** attempt)
        data = res.get("data") or []
        batches = data if isinstance(data, list) else [data]
        for bt in batches:
            for lg in (bt.get("logs") or []):
                topics = [lg.get(f"topic{i}") for i in range(4)]
                bn = lg["block_number"]
                logs.append({"blockNumber": bn if isinstance(bn, str) else hex(bn),
                             "transactionHash": lg["transaction_hash"],
                             "logIndex": lg["log_index"] if isinstance(lg["log_index"], str) else hex(lg["log_index"]),
                             "address": lg["address"], "topics": [t for t in topics if t], "data": lg.get("data") or "0x"})
        nxt = res.get("next_block")
        if nxt is None or nxt <= frm:
            break
        frm = nxt
        if time.time() - last > 10:
            last = time.time()
            say(f"hypersync {100 * (frm - start) / max(end - start, 1):5.1f}%  found {len(logs)}")
    return logs


def hypersync_block(chain, token, b, liq_tx):
    """One block from HyperSync, shaped like eth_getBlockReceipts output (only txs we need).
    Returns (block, receipts, base_fee). Logs kept: liquidation, Transfer, Chainlink AnswerUpdated."""
    url = os.environ.get(f"HYPERSYNC_URL_{chain.upper()}") or f"https://{CHAIN_ID[chain]}.hypersync.xyz/query"
    q = {"from_block": b, "to_block": b + 1,
         "logs": [{"topics": [list(LIQ_TOPICS) + [T_TRANSFER, T_ANSWER]]}],
         "field_selection": {
             "log": ["transaction_hash", "log_index", "address", "topic0", "topic1", "topic2", "topic3", "data"],
             "transaction": ["hash", "from", "to", "gas_used", "effective_gas_price", "status", "transaction_index"],
             "block": ["number", "base_fee_per_gas"]}}
    req = urllib.request.Request(url, data=json.dumps(q).encode(), headers={**UA, "Authorization": f"Bearer {token}"})
    res = None
    for attempt in range(6):
        try:
            with urllib.request.urlopen(req, timeout=60) as r:
                res = json.load(r)
            break
        except Exception:
            if attempt == 5:
                return b, None, 0
            time.sleep(2 ** attempt)
    data = res.get("data") or []
    batches = data if isinstance(data, list) else [data]
    txs, logs_by_tx, all_logs, bf = {}, defaultdict(list), [], 0
    for bt in batches:
        for blk in (bt.get("blocks") or []):
            bf = ih(blk.get("base_fee_per_gas") or 0)
        for t in (bt.get("transactions") or []):
            txs[t["hash"].lower()] = t
        for lg in (bt.get("logs") or []):
            d = {"logIndex": lg["log_index"], "address": lg["address"],
                 "topics": [lg.get(f"topic{i}") for i in range(4) if lg.get(f"topic{i}")], "data": lg.get("data") or "0x"}
            all_logs.append(d)
            logs_by_tx[lg["transaction_hash"].lower()].append(d)
    rs = []
    for h in liq_tx:
        t = txs.get(h)
        if t is None:
            continue
        rs.append({"transactionHash": h, "from": t.get("from") or "", "to": t.get("to") or "",
                   "status": t.get("status", 1), "gasUsed": t.get("gas_used", 0),
                   "effectiveGasPrice": t.get("effective_gas_price", 0),
                   "transactionIndex": t.get("transaction_index", 0), "logs": logs_by_tx.get(h, [])})
    # oracle logs from other txs are needed for the race check: attach them to a dummy receipt
    rs.append({"transactionHash": "0x-oracles", "from": "", "to": "", "status": 1, "gasUsed": 0,
               "effectiveGasPrice": 0, "transactionIndex": 0,
               "logs": [l for l in all_logs if l["topics"] and l["topics"][0].lower() == T_ANSWER]})
    return b, rs, bf


# ======================================================================== decoding
def words(data):
    h = data[2:] if data and data.startswith("0x") else (data or "")
    return [int(h[i:i + 64], 16) for i in range(0, len(h) - 63, 64)]


def addr_from_topic(t):
    return ("0x" + t[-40:]).lower() if t else None


class Tokens:
    def __init__(self, rpc, platform, native_price, prices_cache):
        self.rpc, self.platform, self.native = rpc, platform, native_price
        self.meta, self.px = {}, prices_cache

    def info(self, token):
        if token in self.meta:
            return self.meta[token]
        dec, sym = None, "?"
        try:
            dec = ih(self.rpc.call("eth_call", [{"to": token, "data": "0x313ce567"}, "latest"]))
        except Exception:
            pass
        try:
            raw = self.rpc.call("eth_call", [{"to": token, "data": "0x95d89b41"}, "latest"])
            b = bytes.fromhex(raw[2:])
            if len(b) >= 96:
                n = int.from_bytes(b[32:64], "big")
                sym = b[64:64 + n].decode(errors="ignore")
            elif len(b) == 32:
                sym = b.rstrip(b"\0").decode(errors="ignore")
        except Exception:
            pass
        self.meta[token] = (sym or "?", dec)
        return self.meta[token]

    def price_batch(self, tokens):
        need = [t for t in tokens if (self.platform, t) not in self.px]
        for i in range(0, len(need), 30):
            part = need[i:i + 30]
            url = (f"https://api.coingecko.com/api/v3/simple/token_price/{self.platform}"
                   f"?vs_currencies=usd&contract_addresses={','.join(part)}")
            data = {}
            for attempt in range(3):
                try:
                    with urllib.request.urlopen(urllib.request.Request(url, headers=UA), timeout=20) as r:
                        data = json.load(r)
                    break
                except Exception:
                    time.sleep(15 * (attempt + 1))  # free API rate limit
            for t in part:
                v = (data.get(t) or data.get(t.lower()) or {}).get("usd")
                self.px[(self.platform, t)] = float(v) if v else None
            time.sleep(3)

    def usd(self, token, amount, eth_px, btc_px):
        sym, dec = self.info(token)
        if dec is None:
            return None, sym
        p = self.px.get((self.platform, token))
        s = (sym or "").upper()
        if p is None:  # fallbacks by symbol
            if s in STABLE:
                p = 1.0
            elif s in ETHLIKE:
                p = eth_px
            elif s in BTCLIKE:
                p = btc_px
        if p is None:
            return None, sym
        return amount / 10 ** dec * p, sym


def simple_prices(ids):
    url = "https://api.coingecko.com/api/v3/simple/price?vs_currencies=usd&ids=" + ",".join(sorted(set(ids)))
    try:
        with urllib.request.urlopen(urllib.request.Request(url, headers=UA), timeout=20) as r:
            return {k: float(v["usd"]) for k, v in json.load(r).items()}
    except Exception as e:
        print(f"  price fetch failed: {e}")
        return {}


# ======================================================================== per chain
def scan_chain(name, url, a, px_native, eth_px, btc_px, price_cache):
    say = lambda m: print(f"  [{name}] {m}", flush=True)
    rpc = RPC(url, a.rps)
    slug, platform, native_id = CHAINS[name]
    native_px = px_native.get(native_id)
    if native_px is None:
        say(f"no price for native token {native_id}; gas USD will be empty")
    latest = ih(rpc.call("eth_blockNumber", []))
    now_ts = ih(rpc.call("eth_getBlockByNumber", [hx(latest), False])["timestamp"])
    start = block_at(rpc, now_ts - a.days * 86400, max(latest - 50_000_000, 0), latest)
    say(f"blocks {start:,} .. {latest:,} ({latest - start:,} blocks, {a.days} days)")
    if a.envio_token:
        say("reading logs via HyperSync...")
        logs = get_logs_hypersync(name, a.envio_token, start, latest, say)
    else:
        logs = get_logs(rpc, start, latest, a.chunk, say)
    say(f"liquidation events: {len(logs)}")
    if not logs:
        return []

    blocks = sorted({ih(l["blockNumber"]) for l in logs})
    say(f"reading receipts of {len(blocks)} blocks...")
    receipts, basefee = {}, {}
    if a.envio_token:
        liq_tx = {l["transactionHash"].lower() for l in logs}
        with ThreadPoolExecutor(max_workers=a.workers) as ex:
            for i, (b, rs, bf) in enumerate(ex.map(
                    lambda b: hypersync_block(name, a.envio_token, b, liq_tx), blocks)):
                receipts[b], basefee[b] = rs, bf
                if i and i % 200 == 0:
                    say(f"receipts {i}/{len(blocks)}")
    else:  # Alchemy free tier: expensive call, go slowly
        def load(b):
            try:
                rs = rpc.call("eth_getBlockReceipts", [hx(b)])
            except RPCError:
                rs = None
            blk = rpc.call("eth_getBlockByNumber", [hx(b), False])
            return b, rs, ih(blk.get("baseFeePerGas") or "0x0")
        with ThreadPoolExecutor(max_workers=1) as ex:
            for b, rs, bf in ex.map(load, blocks):
                receipts[b], basefee[b] = rs, bf

    tok = Tokens(rpc, platform, native_px, price_cache)
    rows, want_tokens = [], set()
    by_tx_cache = {}
    for l in logs:
        b = ih(l["blockNumber"])
        txh = l["transactionHash"].lower()
        rs = receipts.get(b)
        rec = None
        if rs is not None:
            rec = next((r for r in rs if r["transactionHash"].lower() == txh), None)
        if rec is None:
            if txh not in by_tx_cache:
                by_tx_cache[txh] = rpc.call("eth_getTransactionReceipt", [txh])
            rec = by_tx_cache[txh]
        if not rec or ih(rec.get("status", "0x1")) != 1:
            continue
        li = ih(l["logIndex"])
        # race proxy: Chainlink AnswerUpdated earlier in the same block
        race = None
        if rs is not None:
            race = any(lg["topics"] and lg["topics"][0].lower() == T_ANSWER and ih(lg["logIndex"]) < li
                       for r in rs for lg in r["logs"])
        kind = LIQ_TOPICS[l["topics"][0].lower()]
        emitter = l["address"].lower()
        market = l["topics"][1].lower() if kind == "morpho_blue" else emitter
        frm, to = rec["from"].lower(), (rec.get("to") or "").lower()
        bot = frm if to == emitter else to
        w = words(l["data"])
        token, amount, usd_direct = None, 0, None
        if kind == "aave_style":
            token, amount = addr_from_topic(l["topics"][2]), (w[0] if w else 0)
        elif kind == "compound_v3":
            usd_direct = w[1] / 1e8 if len(w) >= 2 else None
        else:
            amount = (w[2] if len(w) >= 3 else 0) if kind == "compound_v2" else (w[0] if w else 0)
            for lg in rec["logs"]:
                if lg["topics"] and lg["topics"][0].lower() == T_TRANSFER:
                    xw = words(lg["data"])
                    if xw and xw[0] == amount and amount > 0:
                        token = lg["address"].lower()
                        break
        if token:
            want_tokens.add(token)
        gas_native = ih(rec.get("gasUsed", "0x0")) * ih(rec.get("effectiveGasPrice", "0x0")) / 1e18
        prio_gwei = max(ih(rec.get("effectiveGasPrice", "0x0")) - basefee.get(b, 0), 0) / 1e9
        rows.append(dict(chain=name, block=b, tx=txh, txi=ih(rec.get("transactionIndex", "0x0")), kind=kind,
                         market=market, emitter=emitter, eoa=frm, bot=bot, token=token, amount=amount,
                         usd=usd_direct, gas_native=gas_native, prio_gwei=prio_gwei, race=race))

    say(f"pricing {len(want_tokens)} tokens...")
    for t in want_tokens:
        tok.info(t)
    tok.price_batch(sorted(want_tokens))
    for r in rows:
        if r["usd"] is None and r["token"]:
            r["usd"], r["sym"] = tok.usd(r["token"], r["amount"], eth_px, btc_px)
        else:
            r.setdefault("sym", "USD(event)" if r["usd"] is not None else "?")
        r["gas_usd"] = r["gas_native"] * native_px if native_px else None
    say(f"done ({rpc.calls} RPC calls)")
    return rows


# ======================================================================== report
def aggregate(rows, a):
    by = defaultdict(list)
    for r in rows:
        by[(r["chain"], r["kind"], r["market"])].append(r)
    out = []
    for (chain, kind, market), es in by.items():
        bots = defaultdict(int)
        for e in es:
            bots[e["bot"]] += 1
        known = [e["usd"] for e in es if e["usd"] is not None]
        med = statistics.median(known) if known else None
        pool = sum(known) * a.bonus_pct / 100 * 30 / a.days
        races = [e["race"] for e in es if e["race"] is not None]
        gas = [e["gas_usd"] for e in es if e["gas_usd"] is not None]
        out.append(dict(
            chain=chain, kind=kind, market=market, liquidations=len(es), per_day=round(len(es) / a.days, 2),
            bots=len(bots), top_bot_share=round(max(bots.values()) / len(es), 3),
            size_known_share=round(len(known) / len(es), 2),
            median_repaid_usd=None if med is None else round(med, 2),
            pool_usd_30d=round(pool, 2), per_bot_usd_30d=round(pool / len(bots), 2),
            median_gas_usd=None if not gas else round(statistics.median(gas), 4),
            median_priority_gwei=round(statistics.median(e["prio_gwei"] for e in es), 4),
            race_share=None if not races else round(sum(races) / len(races), 3),
            median_tx_index=statistics.median(e["txi"] for e in es),
            dust=bool(med is not None and med < a.dust_usd),
            tokens=",".join(sorted({e.get("sym") or "?" for e in es}))[:60],
        ))
    out.sort(key=lambda m: -m["per_bot_usd_30d"])
    return out


def report(out, rows, a, chains_done):
    print("\n" + "=" * 110)
    print(f"PER CHAIN (last {a.days} days, bonus {a.bonus_pct}% ASSUMED)")
    print(f"{'chain':10} {'liqs':>6} {'/day':>6} {'markets':>7} {'bots':>5} {'pool $/30d':>12} {'best market $/bot':>18}")
    for c in chains_done:
        ms = [m for m in out if m["chain"] == c]
        n = sum(m["liquidations"] for m in ms)
        bots = len({r["bot"] for r in rows if r["chain"] == c})
        pool = sum(m["pool_usd_30d"] for m in ms)
        best = max([m["per_bot_usd_30d"] for m in ms if not m["dust"]] or [0])
        print(f"{c:10} {n:6d} {n / a.days:6.1f} {len(ms):7d} {bots:5d} {pool:12,.0f} {best:18,.0f}")

    hdr = (f"{'$/bot/30d':>10} {'chain':9} {'kind':12} {'market':14} {'liqs':>5} {'/day':>5} {'bots':>4} {'top%':>5} "
           f"{'med $':>9} {'pool $/30d':>11} {'gas $':>7} {'race%':>5} {'tokens'}")
    good = [m for m in out if not m["dust"] and m["size_known_share"] >= 0.5]
    print("\nTOP MARKETS ACROSS ALL CHAINS: money per competitor (dust and unknown-size removed)")
    print(hdr)
    for m in good[:30]:
        med = "-" if m["median_repaid_usd"] is None else f"{m['median_repaid_usd']:,.0f}"
        gas = "-" if m["median_gas_usd"] is None else f"{m['median_gas_usd']:.3f}"
        race = "-" if m["race_share"] is None else f"{m['race_share'] * 100:.0f}%"
        print(f"{m['per_bot_usd_30d']:10,.0f} {m['chain']:9} {m['kind']:12} {m['market'][:14]:14} {m['liquidations']:5d} "
              f"{m['per_day']:5.1f} {m['bots']:4d} {m['top_bot_share'] * 100:4.0f}% {med:>9} {m['pool_usd_30d']:11,.0f} "
              f"{gas:>7} {race:>5} {m['tokens']}")
    print(f"""
$/bot/30d = market bonus pool ÷ bots (higher = more money per competitor)  pool = repaid USD × {a.bonus_pct}% [ASSUMED]
med $ = median repaid [ESTIMATED: current prices]  gas $ [OBSERVED × current native price]  race% [ESTIMATED proxy]
Compound V3: absorb pays no bonus itself (profit = discounted collateral purchase afterwards).
saved: multi_liq_markets.csv, multi_liq_txs.csv""")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--chains", default=DEFAULT_CHAINS, help=f"comma list from: {','.join(CHAINS)}")
    ap.add_argument("--days", type=int, default=30)
    ap.add_argument("--key", default=os.environ.get("ALCHEMY_KEY"), help="Alchemy API key (or env ALCHEMY_KEY)")
    ap.add_argument("--rpc", action="append", default=[], help="override: chain=https://url (repeatable)")
    ap.add_argument("--rps", type=float, default=15, help="requests per second per chain")
    ap.add_argument("--workers", type=int, default=6)
    ap.add_argument("--chunk", type=int, default=2000, help="starting eth_getLogs block window")
    ap.add_argument("--bonus-pct", type=float, default=5.0)
    ap.add_argument("--dust-usd", type=float, default=100)
    ap.add_argument("--envio-token", default=os.environ.get("ENVIO_API_TOKEN"),
                    help="free HyperSync token (envio.dev/app/api-tokens); strongly recommended on Alchemy free tier")
    ap.add_argument("--eth-usd", type=float, help="fallback if CoinGecko is unreachable")
    ap.add_argument("--btc-usd", type=float, help="fallback if CoinGecko is unreachable")
    a = ap.parse_args()

    overrides = dict(x.split("=", 1) for x in a.rpc)
    chains = [c.strip() for c in a.chains.split(",") if c.strip()]
    bad = [c for c in chains if c not in CHAINS]
    if bad:
        sys.exit(f"unknown chains {bad}; choose from {list(CHAINS)}")
    if not a.key and not all(c in overrides for c in chains):
        sys.exit("set ALCHEMY_KEY (export ALCHEMY_KEY=...) or pass --rpc chain=url for every chain")

    px = simple_prices([CHAINS[c][2] for c in chains] + ["ethereum", "bitcoin"])
    if a.eth_usd:
        px.setdefault("ethereum", a.eth_usd)
    if a.btc_usd:
        px.setdefault("bitcoin", a.btc_usd)
    eth_px, btc_px = px.get("ethereum"), px.get("bitcoin")
    print("native prices:", px)

    all_rows, done, price_cache = [], [], {}
    for c in chains:
        url = overrides.get(c) or rpc_url(c, a.key)
        print(f"\n== {c} ==")
        try:
            rows = scan_chain(c, url, a, px, eth_px, btc_px, price_cache)
            all_rows += rows
            done.append(c)
        except Exception as e:
            print(f"  [{c}] SKIPPED: {str(e)[:200]}")
            print(f"  (chain not enabled in your Alchemy app? enable it in the Alchemy dashboard, or pass --rpc {c}=URL)")

    if not all_rows:
        sys.exit("\nno liquidations collected")
    with open("multi_liq_txs.csv", "w", newline="") as f:
        cols = ["chain", "block", "tx", "txi", "kind", "market", "emitter", "eoa", "bot", "token", "sym", "usd",
                "gas_usd", "prio_gwei", "race"]
        w = csv.DictWriter(f, fieldnames=cols, extrasaction="ignore")
        w.writeheader()
        w.writerows(all_rows)
    out = aggregate(all_rows, a)
    with open("multi_liq_markets.csv", "w", newline="") as f:
        w = csv.DictWriter(f, fieldnames=list(out[0].keys()))
        w.writeheader()
        w.writerows(out)
    report(out, all_rows, a, done)


if __name__ == "__main__":
    main()
