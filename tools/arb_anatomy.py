#!/usr/bin/env python3
"""
M3.1d  arb anatomy: WHERE is Base's arbitrage money? (public RPC, no keys)

m3-detect (results/46) sees two-pool gaps on Uniswap V3 / Slipstream / Aerodrome V2 worth ~$66/day for all bots, vs
R9's ~$14.8k/day GROSS. This tool takes every REAL arb of the last N blocks and splits its $ by shape:

  eth_getBlockReceipts (every log of every tx, one call per block) ──► swaps per tx (12 DEX event kinds, l2_arb_scan)
      ──► pool tokens (multicall token0/1, V4 PositionManager) ──► detect_arb (same rule as R9: >= 2 pools, no token
      negative, profit in the token paid first) ──► per arb:
            shape    2-pool (same pair) · triangle (3 pools, 3 tokens) · multi (more)
            venues   which DEX kinds (v2 forks, aero, v3/CL, pcs, v4, balancer, curve, ...)
            m3-visible  2-pool AND only v3/aero legs (what m3-detect searches today)
            trigger  NEXT = first tx touching its pools after another tx did · LATER · NONE (nothing before it in the block)
            cost     gas + L1 fee + tip (= gas x (price - base fee)), from the receipt (OBSERVED)

Labels: swaps, gas, tips, bots OBSERVED · USD = DefiLlama price NOW (ESTIMATED; tokens without a DefiLlama price are
left out = the CLAUDE.md rule) · per day = the window scaled (ESTIMATED).
Run: python3 tools/arb_anatomy.py --blocks 300 [--end B] [--chain arbitrum]   Out: results/47-arb-anatomy/ report pairs arbs tokens
     python3 tools/arb_anatomy.py --merge DIR [DIR ...]   which pairs repeat across samples (offline)
Also: per PAIR table + UNCONTESTED pairs (winners tip < 5 %) + an m3-detect --tokens line; V4 pools also from
PoolManager Initialize logs (public nodes: 50k-block windows back from the end, no archive); receipts cached.
"""
import argparse
import csv
import glob
import os
import statistics
import sys
import time
from collections import Counter, defaultdict

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import l2_arb_scan as la  # noqa: E402
import liq_survey_multi as m  # noqa: E402

WETH = la.WRAPPED_NATIVE["base"]
M3_KINDS = {"v3", "aero"}  # what m3-detect watches (v3 topic = Uni V3 + Slipstream; also Algebra forks: approx.)


def hx(v):
    return int(v, 16) if isinstance(v, str) else int(v or 0)


def to_log(raw):
    """receipt log -> the dict shape l2_arb_scan decodes"""
    t = raw.get("topics") or []
    return {"address": (raw.get("address") or "").lower(), "data": raw.get("data") or "0x",
            "log_index": hx(raw.get("logIndex")),
            **{f"topic{i}": (t[i].lower() if i < len(t) else None) for i in range(4)}}


def tx_swaps(logs):
    """[(log_index, pool_key, kind, legs)] of one tx"""
    out = []
    for lg in logs:
        if (lg.get("topic0") or "") not in la.SWAPS:
            continue
        sa = la.swap_amounts(lg)
        if sa:
            out.append((lg["log_index"], la.pool_key(lg), sa[0], sa[1]))
    return out


def shape(arb, pools):
    """2-pool (same pair) · triangle (3 pools over 3 tokens) · multi"""
    ps = list(dict.fromkeys(arb["pools"]))
    if len(ps) == 2:
        a, b = (frozenset(t for t in la.ptoks(pools[p]) if t) if p in pools else None for p in ps)
        return "2-pool" if a is not None and a == b and len(a) == 2 else "multi"
    if len(ps) == 3 and len(arb["tokens"]) == 3:
        return "triangle"
    return "multi"


def trigger(tx_index, arb_pools, touches):
    """touches: pool -> sorted tx indexes of the block that swapped on it.
    NONE = no other tx touched its pools earlier in the block (a stale gap / a block-level or CEX-driven arb)
    NEXT = the arb is the tx right after (index + 1) the last earlier swap on its pools (R9 BACKRUN-NEXT)
    LATER = further down the block (other txs landed in between)"""
    before = [t for p in arb_pools for t in touches.get(p, []) if t < tx_index]
    if not before:
        return "NONE"
    return "NEXT" if tx_index == max(before) + 1 else "LATER"


def m3_visible(arb, sh, factory=None, ours=None):
    """what m3-detect searches: 2 pools of one pair, both on our venues (factory check when known)"""
    if sh != "2-pool" or not set(arb["kinds"]) <= M3_KINDS:
        return False
    if factory is None or ours is None:
        return True
    return all(factory.get(p) in ours for p in arb["pools"])


SEL_FACTORY = "0xc45a0155"  # factory()


def our_factories(rpc, cfg_path):
    """m3-detect's venues: Uniswap V3 + 3 Slipstream deployments (factory() of each quoter) + Aerodrome V2"""
    import json
    c = json.load(open(cfg_path))["contracts"]
    out = {c["aerodrome_pool_factory"]["address"].lower()}
    for q in ("univ3_quoter_v2", "slipstream_quoter", "slipstream_caps_quoter", "slipstream_g3_quoter"):
        r = rpc.call("eth_call", [{"to": c[q]["address"], "data": SEL_FACTORY}, "latest"])
        out.add(la.addr_word(int(r, 16)))
    return out


def factories(rpc, pool_addrs):
    out = {}
    ps = sorted(p for p in pool_addrs if p.startswith("0x") and len(p) == 42)
    for part in la.chunks(ps, 300):
        res = la.mc_decode(rpc.call("eth_call", [{"to": la.MULTICALL3, "data": la.mc_encode([(p, SEL_FACTORY) for p in part])}, "latest"]))
        for p, (ok, ret) in zip(part, res):
            if ok and len(ret) >= 32:
                out[p] = la.addr_word(int.from_bytes(ret[:32], "big"))
    return out


def share_table(rows, key, total):
    by = defaultdict(lambda: [0, 0.0, 0.0])
    for r in rows:
        k = key(r)
        by[k][0] += 1
        by[k][1] += r["gross_usd"]
        by[k][2] += r["net_usd"]
    out = []
    for k, (n, g, nt) in sorted(by.items(), key=lambda kv: -kv[1][1]):
        out.append(f"  {str(k):34s} {n:6d} arbs  GROSS ${g:10,.2f} ({100 * g / total if total else 0:5.1f} %)  NET ${nt:10,.2f}")
    return out


# chains: public RPC (receipts), wrapped native, V4 PoolManager (emits Initialize: checked at run time) + PositionManager.
# m3 view (factories) = Base only (config/base.json). Other chains: the same anatomy, no m3 column.
CHAINS = {
    "base": dict(rpc="https://base-rpc.publicnode.com", wrapped=la.WRAPPED_NATIVE["base"],
                 pool_manager="0x498581ff718922c3f8e6a244956af099b2652b2b", pm=la.V4_POSITION_MANAGER["base"]),
    "arbitrum": dict(rpc="https://arbitrum-one-rpc.publicnode.com", wrapped=la.WRAPPED_NATIVE["arbitrum"],
                     pool_manager="0x360e68faccca8ca495c1b759fd9eee466db9fb32", pm=la.V4_POSITION_MANAGER["arbitrum"]),
    "optimism": dict(rpc="https://optimism-rpc.publicnode.com", wrapped=la.WRAPPED_NATIVE["optimism"],
                     pool_manager="0x9a13f98cb987694c9f086b1f5eb990eea8264ec3", pm=la.V4_POSITION_MANAGER["optimism"]),
    "ethereum": dict(rpc="https://ethereum-rpc.publicnode.com", wrapped=la.WRAPPED_NATIVE["ethereum"],
                     pool_manager="0x000000000004444c5dc75cb358380d2e3de08a90", pm=la.V4_POSITION_MANAGER["ethereum"]),
    "unichain": dict(rpc="https://unichain-rpc.publicnode.com", wrapped="0x4200000000000000000000000000000000000006",
                     pool_manager="0x1f98400000000000000000000000000000000004", pm=la.V4_POSITION_MANAGER["unichain"]),
    "hyperevm": dict(rpc="https://rpc.hyperliquid.xyz/evm", wrapped="0x5555555555555555555555555555555555555555",
                     pool_manager=None, pm=None),
}
UNCONTESTED_TIP = 0.05   # all tips / all GROSS on a pair below this = winners do not bid for it (nobody races)


def v4_by_initialize(rpc, ids, pools, pool_manager, end, say, window=50_000, max_windows=10):
    """V4 ids the PositionManager does not know -> currencies from PoolManager Initialize(id, c0, c1, ...) logs.
    Public nodes: address required (one address: fine), <= 50k blocks per call, no archive -> walk back from `end`
    window by window until the node refuses (= the NEW pools: the long tail we were missing)."""
    want = sorted({k for k in ids if k not in pools})
    if not want or not pool_manager:
        return
    found, hi, n = 0, end, 0
    while want and n < max_windows and hi > 0:
        lo = max(0, hi - window + 1)
        try:
            for part in la.chunks(want, 100):
                logs = rpc.call("eth_getLogs", [{"address": pool_manager, "fromBlock": hex(lo), "toBlock": hex(hi),
                                                 "topics": [la.T_V4_INIT, [k[3:] for k in part]]}])
                for lg in logs or []:
                    t = lg.get("topics") or []
                    if len(t) >= 4:
                        pools["v4:" + t[1].lower()] = (la.addr_topic(t[2]), la.addr_topic(t[3]), None)
                        found += 1
        except Exception as e:
            say(f"   v4 Initialize scan stops at block {lo:,} ({str(e)[:80]})")
            break
        want = [k for k in want if k not in pools]
        hi, n = lo - 1, n + 1
    say(f"   v4: +{found} pool ids from Initialize logs ({n} windows of {window:,} blocks back from {end:,}); {len(want)} still unknown")


def llama_hist(chain, tokens, ts):
    """DefiLlama price at unix time ts (historical endpoint): token -> (price, decimals, symbol)"""
    import json
    import urllib.request
    from liq_stage1 import LLAMA, LLAMA_CHAIN
    ch, out = LLAMA_CHAIN.get(chain, chain), {}
    keys = [f"{ch}:{t}" for t in sorted(tokens)]
    for i in range(0, len(keys), 60):
        url = f"{LLAMA}/prices/historical/{int(ts)}/{','.join(keys[i:i + 60])}?searchWidth=6h"
        for attempt in range(3):
            try:
                with urllib.request.urlopen(urllib.request.Request(url, headers=m.UA), timeout=30) as r:
                    data = json.load(r).get("coins", {})
                break
            except Exception:
                data = {}
                time.sleep(2 * (attempt + 1))
        for k, v in data.items():
            if v.get("price") is not None and v.get("decimals") is not None:
                out[k.split(":", 1)[1].lower()] = (float(v["price"]), int(v["decimals"]), v.get("symbol") or "?")
    return out


def pair_key(r):
    return r["token_addrs"]


def pair_table(rows, total, scale):
    """per token set: arbs, GROSS, NET, tip share p50, top bot share, bots, uncontested (idea 1) — sorted by GROSS"""
    by = defaultdict(list)
    for r in rows:
        by[pair_key(r)].append(r)
    out = []
    for k, rs in by.items():
        g = sum(r["gross_usd"] for r in rs)
        bots = Counter()
        for r in rs:
            bots[r["bot"]] += r["gross_usd"]
        # $-weighted (all tips / all GROSS): a median over many ~$0 arbs paying ~0 tip hides a fee war on the big ones
        tip = sum(r["tip_usd"] for r in rs) / g if g > 0 else 0.0
        out.append(dict(pair=k, symbols=rs[0]["tokens"], arbs=len(rs), gross_usd=g, net_usd=sum(r["net_usd"] for r in rs),
                        gross_day=g * scale, share=g / total if total else 0, tip_share=tip,
                        top_bot_share=(bots.most_common(1)[0][1] / g) if g > 0 else 0, bots=len(bots),
                        uncontested=tip < UNCONTESTED_TIP and len(rs) >= 2,
                        shapes="+".join(sorted({r["shape"] for r in rs})), kinds="+".join(sorted({r["kinds"] for r in rs}))[:40]))
    return sorted(out, key=lambda x: -x["gross_usd"])


def safe_name(sym):
    n = "".join(c for c in sym.lower() if c.isalnum())[:12]
    return n or "t"


def tokens_line(pairs, prices, wrapped, top=12):
    """idea 2: an m3-detect --tokens list (name=0xaddr) from the best 2-pool pairs, + weth / usdc names"""
    seen, out = set(), ["weth", "usdc"]
    for p in pairs:
        if "2-pool" not in p["shapes"]:
            continue
        for t in p["pair"].split("/"):
            if t in seen or t == wrapped:
                continue
            seen.add(t)
            sym = prices.get(t, (0, 0, t[:8]))[2]
            if sym.upper() == "USDC":
                continue
            out.append(f"{safe_name(sym)}={t}")
        if len(out) >= top:
            break
    return ",".join(out)


def collect(rpc, start, end, say, cache, workers=8):
    """receipts of [start, end] -> (txs, touches per block, base fee per block, first / last timestamp). Cached on disk
    (a 900-block window = ~8 min of downloads): the same window re-runs offline."""
    import gzip
    import pickle
    if cache and os.path.exists(cache):
        with gzip.open(cache, "rb") as f:
            say(f"  cache: {cache}")
            return pickle.load(f)
    txs, touches_by_block, base_fee, ts = {}, {}, {}, {}
    t0 = time.time()

    def fetch(b):
        return rpc.call("eth_getBlockByNumber", [hex(b), False]), rpc.call("eth_getBlockReceipts", [hex(b)]) or []

    # 2026-11-08: one block at a time = ~1.15 s per block on publicnode (two ~0.35 s calls in a row, OBSERVED):
    # 18,000 blocks (1 h of Base at 200 ms) took ~5.8 h. Blocks are now fetched by `workers` threads (the RPC
    # rate limit is shared and thread-safe) and processed in block order, so the output is the same.
    from concurrent.futures import ThreadPoolExecutor
    pool = ThreadPoolExecutor(max_workers=max(1, workers))
    blocks = list(range(start, end + 1))
    results = pool.map(fetch, blocks)
    for b, (hdr, rcs) in zip(blocks, results):
        base_fee[b] = hx(hdr.get("baseFeePerGas"))
        ts[b] = hx(hdr.get("timestamp"))
        touches = defaultdict(list)
        for rc in rcs:
            logs = [to_log(x) for x in rc.get("logs") or []]
            sw = tx_swaps(logs)
            ti = hx(rc.get("transactionIndex"))
            for x in sw:
                touches[x[1]].append(ti)
            if len({x[1] for x in sw}) >= 2 and hx(rc.get("status")) == 1:
                txs[rc["transactionHash"].lower()] = dict(block=b, tx_index=ti, swaps=sw, frm=(rc.get("from") or "").lower(),
                                                          to=(rc.get("to") or "").lower(), gas=hx(rc.get("gasUsed")),
                                                          price=hx(rc.get("effectiveGasPrice")), l1=hx(rc.get("l1Fee")))
        touches_by_block[b] = {k: sorted(v) for k, v in touches.items()}
        if (b - start + 1) % 50 == 0:
            say(f"  {b - start + 1}/{end - start + 1} blocks · {len(txs):,} multi-pool txs · {time.time() - t0:.0f} s")
    out = (txs, touches_by_block, base_fee, (ts[start], ts[end]))
    if cache:
        os.makedirs(os.path.dirname(cache), exist_ok=True)
        with gzip.open(cache + ".tmp", "wb") as f:
            pickle.dump(out, f)
        os.replace(cache + ".tmp", cache)
    return out


def merge(dirs, say):
    """idea 2b: which pairs show up in several samples (a real niche) vs once (noise)"""
    seen = defaultdict(dict)
    names = []
    for d in dirs:
        for path in sorted(glob.glob(os.path.join(d, "pairs_*.csv"))):
            name = os.path.basename(os.path.dirname(path)) + "/" + os.path.basename(path)[6:-4]
            names.append(name)
            with open(path) as f:
                for r in csv.DictReader(f):
                    seen[r["pair"]][name] = r
    L = [f"MERGE of {len(names)} samples: {', '.join(names)}",
         f"{'pair':40s} {'in':>3s} {'GROSS/day per sample, order above (ESTIMATED)':40s} tip share · uncontested"]
    rows = []
    for k, per in seen.items():
        g = [float(per[n]["gross_day"]) if n in per else 0.0 for n in names]
        rows.append((len(per), sum(g), k, per, g))
    for n_in, gsum, k, per, g in sorted(rows, key=lambda x: (-x[0], -x[1]))[:30]:
        any_r = next(iter(per.values()))
        unc = sum(1 for r in per.values() if r["uncontested"] == "True")
        tips = "/".join(f"{100 * float(r['tip_share']):.0f}%" for r in per.values())
        L.append(f"{any_r['symbols'][:40]:40s} {n_in:3d} {' '.join(f'${x:7,.0f}' for x in g):40s} {tips} · {unc} of {n_in}")
    say("\n".join(L))
    return L


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--chain", default="base", choices=sorted(CHAINS))
    ap.add_argument("--rpc", default="", help="default: the chain's public RPC (publicnode)")
    ap.add_argument("--blocks", type=int, default=300, help="last N blocks (Base: 2 s each; 300 = 10 min)")
    ap.add_argument("--end", type=int, default=0, help="last block (default: head - 2)")
    ap.add_argument("--rps", type=float, default=12, help="calls per second (shared by all workers)")
    ap.add_argument("--workers", type=int, default=8, help="blocks fetched at the same time")
    ap.add_argument("--out-dir", default="results/47-arb-anatomy")
    ap.add_argument("--config", default="config/base.json", help="Base: m3-detect's venues (quoters -> factories)")
    ap.add_argument("--merge", nargs="*", help="only merge the pairs_*.csv of these output dirs (no network)")
    a = ap.parse_args()
    if a.merge is not None:
        merge(a.merge or [a.out_dir], print)
        return
    ch = CHAINS[a.chain]
    wrapped = ch["wrapped"]
    rpc = m.RPC(a.rpc or ch["rpc"], a.rps)
    end = a.end or hx(rpc.call("eth_blockNumber", [])) - 2
    start = end - a.blocks + 1
    say = print
    say(f"arb anatomy: {a.chain} blocks {start:,}-{end:,} ({a.blocks} blocks) via {a.rpc or ch['rpc']}")
    cache = os.path.join(a.out_dir, "_cache", f"{a.chain}_{start}_{end}.pkl.gz")
    txs, touches_by_block, base_fee, (ts0, ts1) = collect(rpc, start, end, say, cache, a.workers)
    secs = max(ts1 - ts0, 1) * a.blocks / max(a.blocks - 1, 1)   # measured, not an assumed block time
    scale = 86400 / secs

    # pool tokens: multicall token0/1 (+ Curve / Maverick), V4 via the PositionManager, then Initialize logs
    pools, info = {}, {"kind": {}, "maxidx": {}}
    for t in txs.values():
        for _, k, kind, legs in t["swaps"]:
            info["kind"][k] = kind
            for ref, _ in legs:
                if isinstance(ref, int):
                    info["maxidx"][k] = max(info["maxidx"].get(k, 0), ref)
    keys = sorted(info["kind"])
    la.resolve_by_call(rpc, keys, pools, 400, say, info)
    v4 = [k for k in keys if k.startswith("v4:")]
    if ch["pm"]:
        la.resolve_v4_by_call(rpc, v4, pools, ch["pm"], 50, say)
    v4_by_initialize(rpc, v4, pools, ch["pool_manager"], end, say)

    arbs, unknown = [], 0
    for h, t in txs.items():
        try:
            arb = la.detect_arb(t["swaps"], pools, la.ZERO, wrapped)
        except KeyError:
            unknown += 1
            continue
        if arb:
            arbs.append((h, t, arb))
    toks = {tok for _, _, arb in arbs for tok in arb["tokens"]} | {wrapped}
    hist = time.time() - ts1 > 3600
    prices = llama_hist(a.chain, toks, (ts0 + ts1) / 2) if hist else la.llama_prices(a.chain, toks, "ethereum")[0]
    native = prices.get(wrapped, (0, 18, "WETH"))[0]
    fac, ours = {}, None
    if a.chain == "base":
        ours = our_factories(rpc, a.config)
        fac = factories(rpc, {p for _, _, arb in arbs for p in arb["pools"]})
    say(f"  {len(txs):,} successful multi-pool txs · {len(arbs):,} arbs · {unknown} with unknown pools (left out) · "
        f"native ${native:,.0f} (DefiLlama {'at the window' if hist else 'now'})")

    rows, unpriced = [], 0
    for h, t, arb in arbs:
        g, priced = 0.0, True
        for tok, amt in arb["profit"].items():
            p = prices.get(tok)
            if not p:
                priced = False
                continue
            g += amt / 10 ** p[1] * p[0]
        if not priced and g == 0:
            unpriced += 1
            continue
        gas_wei = t["gas"] * t["price"] + t["l1"]
        tip_wei = t["gas"] * max(t["price"] - base_fee[t["block"]], 0)
        sh = shape(arb, pools)
        ta = sorted(arb["tokens"])
        rows.append(dict(block=t["block"], tx_index=t["tx_index"], tx=h, bot=t["to"], sender=t["frm"],
                         hops=len(arb["pools"]), pools=len(set(arb["pools"])), shape=sh, kinds="+".join(arb["kinds"]),
                         m3=m3_visible(arb, sh, fac, ours) if ours else "",
                         trigger=trigger(t["tx_index"], set(arb["pools"]), touches_by_block[t["block"]]),
                         tokens="/".join(prices[x][2] if x in prices else x[:8] for x in ta), token_addrs="/".join(ta),
                         gross_usd=g, cost_usd=gas_wei / 1e18 * native, tip_usd=tip_wei / 1e18 * native,
                         net_usd=g - gas_wei / 1e18 * native))
    total = sum(r["gross_usd"] for r in rows)
    net = sum(r["net_usd"] for r in rows)
    L = [f"ARB ANATOMY · {a.chain} blocks {start:,}-{end:,} ({a.blocks} blocks = {secs / 60:.0f} min, "
         f"{time.strftime('%Y-%m-%d %H:%M', time.gmtime(ts0))}–{time.strftime('%H:%M', time.gmtime(ts1))} UTC) · OBSERVED unless marked",
         f"arbs {len(rows):,} priced (+{unpriced} with no DefiLlama price, left out · {unknown} txs with unknown pools left out) · "
         f"GROSS ${total:,.2f} · cost ${sum(r['cost_usd'] for r in rows):,.2f} (tip ${sum(r['tip_usd'] for r in rows):,.2f}) · NET ${net:,.2f}",
         f"USD: DefiLlama price {'at the window (historical)' if hist else 'now'} (ESTIMATED)"]
    if a.chain == "ethereum":
        L.append("⚠ ethereum: bots pay builders mostly by a direct ETH transfer (study 01: 58-82 %), not priority fee"
                 " -> tip and NET here are too HIGH-NET / LOW-tip; use GROSS only")
    if rows:
        gs = sorted(r["gross_usd"] for r in rows)
        top1 = gs[-1]
        L.append(f"per day (ESTIMATED, x{scale:.0f}): GROSS ${total * scale:,.0f} · NET ${net * scale:,.0f} · "
                 f"without the biggest arb (${top1:,.2f}): GROSS ${(total - top1) * scale:,.0f}")
        L.append(f"GROSS per arb p50 ${statistics.median(gs):.3f} · p90 ${gs[int(0.9 * (len(gs) - 1))]:.2f} · max ${top1:.2f} · "
                 f"top 10 = {100 * sum(gs[-10:]) / total if total else 0:.0f} % of GROSS")
        tipshare = [r["tip_usd"] / r["gross_usd"] for r in rows if r["gross_usd"] > 0.05]
        if tipshare:
            L.append(f"tip / GROSS (arbs > $0.05): p50 {100 * statistics.median(tipshare):.0f} %")
    splits = [("by SHAPE", lambda r: r["shape"]), ("by DEX kinds in the arb", lambda r: r["kinds"]),
              ("by TRIGGER", lambda r: r["trigger"]), ("by hops (swaps in the tx)", lambda r: min(r["hops"], 6)),
              ("by BOT (tx to)", lambda r: r["bot"])]
    if ours:
        splits.insert(1, ("by m3-detect can see it (2-pool, our venues by factory)", lambda r: r["m3"]))
    for title, key in splits:
        L.append(f"\n{title}")
        L += share_table(rows, key, total)[:10]
    pairs = pair_table(rows, total, scale)
    unc = [p for p in pairs if p["uncontested"]]
    L.append(f"\nby PAIR / token set (idea 2) · tip = all tips / all GROSS · top bot share · bots · ★ = uncontested ($-weighted tip < {100 * UNCONTESTED_TIP:.0f} % of GROSS, 2+ arbs)")
    for p in pairs[:15]:
        L.append(f"  {'★' if p['uncontested'] else ' '} {p['symbols'][:34]:34s} {p['arbs']:5d} arbs  GROSS ${p['gross_usd']:8,.2f} "
                 f"({100 * p['share']:4.1f} %) ≈ ${p['gross_day']:7,.0f}/day  tip {100 * p['tip_share']:3.0f} %  top bot {100 * p['top_bot_share']:3.0f} %  "
                 f"{p['bots']} bots  {p['shapes']}")
    ug = sum(p["gross_usd"] for p in unc)
    L.append(f"\nUNCONTESTED (idea 1): {len(unc)} token sets · GROSS ${ug:,.2f} = {100 * ug / total if total else 0:.1f} % of GROSS "
             f"≈ ${ug * scale:,.0f}/day all bots (ESTIMATED)")
    for p in unc[:8]:
        L.append(f"  ★ {p['symbols'][:40]:40s} {p['arbs']:4d} arbs ≈ ${p['gross_day']:6,.0f}/day  tip {100 * p['tip_share']:.0f} %  "
                 f"top bot {100 * p['top_bot_share']:.0f} %  {p['kinds']}")
    tl = tokens_line(pairs, prices, wrapped)
    if a.chain == "base":
        L.append(f"\nm3-detect --tokens (idea 2, best 2-pool pairs; * = not DefiLlama-checked in m3-detect itself):\n  {tl}")
    L.append("\ntop 15 arbs")
    for r in sorted(rows, key=lambda r: -r["gross_usd"])[:15]:
        L.append(f"  ${r['gross_usd']:8.2f} tip ${r['tip_usd']:6.2f}  {r['shape']:8s} {r['hops']} hops {r['kinds']:16s} {r['trigger']:5s} "
                 f"{r['tokens'][:40]:40s} {r['tx']}")
    if total and rows and max(r["gross_usd"] for r in rows) >= total / 2:
        L.append("⚠ concentration: one arb >= 50 % of GROSS")
    say("\n".join(L))
    os.makedirs(a.out_dir, exist_ok=True)
    with open(os.path.join(a.out_dir, f"report_{start}.txt"), "w") as f:
        f.write("\n".join(L) + "\n")
    for name, data in ((f"arbs_{start}.csv", rows), (f"pairs_{start}.csv", pairs)):
        with open(os.path.join(a.out_dir, name), "w", newline="") as f:
            w = csv.DictWriter(f, fieldnames=list(data[0].keys()) if data else ["tx"])
            w.writeheader()
            w.writerows(data)
    with open(os.path.join(a.out_dir, f"tokens_{start}.txt"), "w") as f:
        f.write(tl + "\n")
    say(f"out: {a.out_dir}/report_{start}.txt · arbs_{start}.csv · pairs_{start}.csv · tokens_{start}.txt")


if __name__ == "__main__":
    main()
