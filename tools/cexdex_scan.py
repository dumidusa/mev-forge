#!/usr/bin/env python3
"""
M5 - CEX-DEX arbitrage on Base: how much do bots make trading the DEX against a CEX price? (MARKOUT method)

A CEX-DEX bot does ONE swap on the DEX and hedges on the CEX: its profit is not visible on-chain. The standard
way to measure it: value what the bot got from the pool at the CEX mid price of THAT second (markout).
  pools     the deepest WETH/USDC and cbBTC/USDC pools (Uniswap V3 + Aerodrome Slipstream), found on-chain via the
            factories 2026-10-22; token order read again at run time (token0()). Uniswap V4 pools are NOT
            included (one PoolManager, pool ids) -> the result is a LOWER bound
  swaps     HyperSync: every Swap of those pools, last --days, with the tx (from, to, index, gas, L1 fee)
  CEX       Binance spot 1-second klines (ETHUSDC, BTCUSDC) close price at the block second (USDC = $1, ASSUMED)
  markout   bot gets -amount0 / -amount1 (pool view: + = into the pool) -> value at the CEX price
            NET = markout - gas (incl. priority + L1 fee) - CEX taker fee --cex-fee-bps of the notional (ASSUMED 1)
  bot       a tx with ONE swap on these pools whose tx.to made >= --min-txs such swaps and is called by
            <= --max-senders EOAs (routers / aggregators serve thousands); everything else = "others"
Output: results/28-cexdex/report.txt: per bot NET $/30d, swaps, median markout, block position; bots vs others.

Needs: ENVIO_API_TOKEN, ALCHEMY_KEY, internet access to api.binance.com.
Run:   python3 tools/cexdex_scan.py --days 7
"""
import argparse
import json
import os
import statistics
import sys
import time
import urllib.request
from collections import defaultdict

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liq_survey_multi as m  # noqa: E402
import l2_arb_scan as l2  # noqa: E402
import svr_multi as sm  # noqa: E402
from liq_stage1 import HyperSync  # noqa: E402

WETH, USDC, CBBTC = "0x4200000000000000000000000000000000000006", "0x833589fcd6edb6e08f4c7c32d4f71b54bda02913", \
    "0xcbb7c0000ab88b473b1f5afd9ef808440eed33bf"
POOLS = [  # (name, pool) - getPool() on the Uniswap V3 / Slipstream factories, deepest by liquidity()
    ("uni3 WETH/USDC 0.30%", "0x6c561b446416e1a00e8e93e221854d6ea4171372"),
    ("slip WETH/USDC t100", "0xb2cc224c1c9fee385f8ad6a55b4d94e92359dc59"),
    ("uni3 WETH/USDC 0.05%", "0xd0b53d9277642d899df5c87a3966a349a798f224"),
    ("uni3 cbBTC/USDC 0.05%", "0xfbb6eed8e7aa03b138556eedaf5d271a5e1e43ef"),
    ("slip cbBTC/USDC t100", "0x4e962bb3889bf030368f56810a9c96b83cb3e778"),
]
SYMBOL = {WETH: "ETHUSDC", CBBTC: "BTCUSDC"}       # Binance spot pair per non-USDC token
DEC = {WETH: 18, USDC: 6, CBBTC: 8}
BINANCE = os.environ.get("BINANCE_API", "https://api.binance.com")
OUT_DIR = "results/28-cexdex"


def int256(w):
    return w - (1 << 256) if w >= 1 << 255 else w


def decode_v3_swap(data):
    """V3 / Slipstream Swap data: amount0, amount1 (int256, pool view), sqrtPriceX96, liquidity, tick."""
    w = m.words(data or "0x")
    return (int256(w[0]), int256(w[1])) if len(w) >= 2 else None


def markout(a0, a1, t0, t1, px):
    """USD value the swapper got at the CEX price: -(amounts into the pool). px: token -> USD."""
    return -a0 / 10 ** DEC[t0] * px[t0] - a1 / 10 ** DEC[t1] * px[t1]


class Klines:
    """Binance 1 s close prices, fetched in 1000-second pages, cached in memory (and on disk)."""

    def __init__(self, cache_dir, fetch=None):
        self.cache, self.dir, self.fetch = {}, cache_dir, fetch or self._http

    def _http(self, symbol, start_ms):
        url = f"{BINANCE}/api/v3/klines?symbol={symbol}&interval=1s&startTime={start_ms}&limit=1000"
        for attempt in range(4):
            try:
                with urllib.request.urlopen(urllib.request.Request(url, headers=m.UA), timeout=30) as r:
                    return json.load(r)
            except Exception:
                time.sleep(2 * (attempt + 1))
        return []

    def price(self, symbol, ts):
        page = ts - ts % 1000
        key = (symbol, page)
        if key not in self.cache:
            path = os.path.join(self.dir, f"{symbol}_{page}.json") if self.dir else None
            rows = None
            if path and os.path.exists(path):
                with open(path) as fh:
                    rows = json.load(fh)
            if rows is None:
                rows = self.fetch(symbol, page * 1000)
                if path and rows:
                    os.makedirs(self.dir, exist_ok=True)
                    with open(path, "w") as fh:
                        json.dump(rows, fh)
            self.cache[key] = {int(k[0]) // 1000: float(k[4]) for k in rows or []}
        return self.cache[key].get(ts)


def classify(swaps, min_txs, max_senders):
    """swaps: dicts with tx, to, from. -> set of bot contracts (tx.to): >= min_txs single-swap txs, <= max_senders EOAs."""
    n, senders = defaultdict(int), defaultdict(set)
    for s in swaps:
        n[s["to"]] += 1
        senders[s["to"]].add(s["from"])
    return {b for b in n if n[b] >= min_txs and len(senders[b]) <= max_senders and b}


def pct(v, p):
    if not v:
        return 0.0
    v = sorted(v)
    return v[min(len(v) - 1, max(0, int(round(p / 100 * (len(v) - 1)))))]


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--days", type=float, default=7)
    ap.add_argument("--min-txs", type=int, default=20)
    ap.add_argument("--max-senders", type=int, default=20, help="CEX-DEX bots use several EOAs in parallel (ASSUMED)")
    ap.add_argument("--cex-fee-bps", type=float, default=1.0)
    ap.add_argument("--rps", type=float, default=10)
    ap.add_argument("--key", default=os.environ.get("ALCHEMY_KEY"))
    ap.add_argument("--envio-token", default=os.environ.get("ENVIO_API_TOKEN"))
    ap.add_argument("--out-dir", default=OUT_DIR)
    a = ap.parse_args()
    if not a.key or not a.envio_token:
        sys.exit("need ALCHEMY_KEY and ENVIO_API_TOKEN")
    L = []

    def say(s=""):
        print(s, flush=True)
        L.append(s)

    rpc = m.RPC(os.environ.get("RPC_BASE") or f"https://base-mainnet.g.alchemy.com/v2/{a.key}", a.rps)
    pools = {}
    for name, p in POOLS:
        try:
            t0 = "0x" + rpc.call("eth_call", [{"to": p, "data": l2.SEL_TOKEN0}, "latest"])[-40:]
            t1 = "0x" + rpc.call("eth_call", [{"to": p, "data": l2.SEL_TOKEN1}, "latest"])[-40:]
        except Exception as e:
            say(f"   pool {name} check failed ({str(e)[:50]}) -> skipped")
            continue
        if {t0, t1} - set(DEC):
            say(f"   pool {name} has unexpected tokens {t0} {t1} -> skipped")
            continue
        pools[p] = (name, t0, t1)
        say(f"   pool {name:22} {p} token0 {t0[:10]} token1 {t1[:10]}")
    latest = m.ih(rpc.call("eth_blockNumber", []))
    now = m.ih(rpc.call("eth_getBlockByNumber", [m.hx(latest), False])["timestamp"])
    start = m.block_at(rpc, now - int(a.days * 86400), 0, latest)
    say(f"M5 CEX-DEX markout, Base, blocks {start:,} .. {latest:,} ({a.days:g} days)")
    q = {"logs": [{"address": sorted(pools), "topics": [[l2.T_V3_SWAP]]}],
         "field_selection": {"log": ["block_number", "log_index", "transaction_hash", "address", "data"],
                             "transaction": ["hash", "from", "to", "transaction_index", "gas_used", "effective_gas_price",
                                             "l1_fee", "status"],
                             "block": ["number", "timestamp"]}}
    txs, logs, ts = {}, defaultdict(list), {}
    for bt in HyperSync("base", a.envio_token).all(q, start, latest, "pool swaps", min_span=50):
        for b in bt.get("blocks") or []:
            ts[m.ih(b["number"])] = m.ih(b.get("timestamp") or 0)
        for t in bt.get("transactions") or []:
            txs[t["hash"].lower()] = t
        for lg in bt.get("logs") or []:
            logs[lg["transaction_hash"].lower()].append(lg)
    single = []
    for h, ls in logs.items():
        t = txs.get(h, {})
        if len(ls) != 1 or m.ih(t.get("status", 1)) != 1:
            continue                       # multi-pool txs = cyclic arbs / routes (l2_arb_scan's job)
        lg = ls[0]
        amt = decode_v3_swap(lg.get("data"))
        if not amt:
            continue
        name, t0, t1 = pools[lg["address"].lower()]
        single.append(dict(tx=h, to=(t.get("to") or "").lower(), **{"from": (t.get("from") or "").lower()},
                           pool=name, t0=t0, t1=t1, a0=amt[0], a1=amt[1], ts=ts.get(m.ih(lg["block_number"]), 0),
                           txi=m.ih(t.get("transaction_index") or 0),
                           gas_wei=m.ih(t.get("gas_used") or 0) * m.ih(t.get("effective_gas_price") or 0) + m.ih(t.get("l1_fee") or 0)))
    bots = classify(single, a.min_txs, a.max_senders)
    say(f"{len(logs):,} swap txs, {len(single):,} single-swap, {len(bots)} bot contracts "
        f"(>= {a.min_txs} txs, <= {a.max_senders} EOAs)")
    kl = Klines(os.path.join(a.out_dir, "_klines"))
    nat = sm.native_prices({"ethereum"}).get("ethereum") or 0.0
    rows, missing = [], 0
    say(f"pricing {len(single):,} swaps with Binance 1 s prices (~1 request per 1,000 s of time, cached on disk)")
    for i, s in enumerate(single):
        if i and i % 20000 == 0:
            say(f"   {i:,} / {len(single):,} swaps priced")
        px = {USDC: 1.0}
        for tok in (s["t0"], s["t1"]):
            if tok != USDC:
                px[tok] = kl.price(SYMBOL[tok], s["ts"])
        if None in px.values():
            missing += 1
            continue
        mk = markout(s["a0"], s["a1"], s["t0"], s["t1"], px)
        notional = abs(s["a0"] if s["t0"] == USDC else s["a1"]) / 1e6
        net = mk - s["gas_wei"] / 1e18 * nat - a.cex_fee_bps / 1e4 * notional
        rows.append(dict(s, markout=mk, net=net, notional=notional, bot=s["to"] in bots))
    if missing:
        say(f"⚠ {missing:,} swaps without a CEX price (Binance unreachable or no 1 s kline) - left out")
    days = a.days
    for label, sel in (("BOTS", True), ("others (users, routers)", False)):
        rs = [r for r in rows if r["bot"] == sel]
        if not rs:
            say(f"{label}: none")
            continue
        net = [r["net"] for r in rs]
        say(f"{label}: {len(rs):,} swaps · NET $/30d {sum(net) * 30 / days:,.0f} · markout $/30d {sum(r['markout'] for r in rs) * 30 / days:,.0f} "
            f"· volume $/30d {sum(r['notional'] for r in rs) * 30 / days:,.0f} · per swap p10 ${pct(net, 10):,.2f} "
            f"median ${statistics.median(net):,.2f} p90 ${pct(net, 90):,.2f} · tx index median {statistics.median(r['txi'] for r in rs):.0f}")
    by = defaultdict(list)
    for r in rows:
        if r["bot"]:
            by[r["to"]].append(r)
    tot = sum(r["net"] for r in rows if r["bot"])
    say("\ntop bots (NET $/30d after gas and the CEX fee):")
    for b, rs in sorted(by.items(), key=lambda kv: -sum(r["net"] for r in kv[1]))[:10]:
        n = sum(r["net"] for r in rs)
        say(f"  {b} {len(rs):6,d} swaps  ${n * 30 / days:10,.0f}/30d  share {100 * n / tot if tot > 0 else 0:5.1f}%  "
            f"median ${statistics.median(r['net'] for r in rs):,.2f}  tx index {statistics.median(r['txi'] for r in rs):.0f}")
    say("\nmarkout = what the swap got, valued at the Binance 1 s close of the block second [OBSERVED amounts, CEX price ESTIMATED]")
    say("lower bound: Uniswap V4 pools and other pairs are not included; bots that also hedge on Coinbase look the same")
    os.makedirs(a.out_dir, exist_ok=True)
    with open(os.path.join(a.out_dir, "report.txt"), "w") as fh:
        fh.write("\n".join(L) + "\n")
    say(f"saved {a.out_dir}/report.txt")


if __name__ == "__main__":
    main()
