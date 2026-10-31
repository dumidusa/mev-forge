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
Run: python3 tools/arb_anatomy.py --blocks 300      Out: results/47-arb-anatomy/  report.txt arbs.csv
"""
import argparse
import csv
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


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--rpc", default="https://base-rpc.publicnode.com")
    ap.add_argument("--blocks", type=int, default=300, help="last N blocks (Base: 2 s each; 300 = 10 min)")
    ap.add_argument("--end", type=int, default=0, help="last block (default: head - 2)")
    ap.add_argument("--rps", type=float, default=6)
    ap.add_argument("--out-dir", default="results/47-arb-anatomy")
    ap.add_argument("--config", default="config/base.json", help="m3-detect's venues (quoters -> factories)")
    a = ap.parse_args()
    rpc = m.RPC(a.rpc, a.rps)
    end = a.end or hx(rpc.call("eth_blockNumber", [])) - 2
    start = end - a.blocks + 1
    say = print
    say(f"arb anatomy: Base blocks {start:,}-{end:,} ({a.blocks} blocks) via {a.rpc}")

    txs = {}                                  # hash -> dict
    touches_by_block = {}
    base_fee = {}
    t0 = time.time()
    for b in range(start, end + 1):
        hdr = rpc.call("eth_getBlockByNumber", [hex(b), False])
        base_fee[b] = hx(hdr.get("baseFeePerGas"))
        ts = hx(hdr.get("timestamp"))
        touches = defaultdict(list)
        for rc in rpc.call("eth_getBlockReceipts", [hex(b)]) or []:
            logs = [to_log(x) for x in rc.get("logs") or []]
            sw = tx_swaps(logs)
            ti = hx(rc.get("transactionIndex"))
            for s in sw:
                touches[s[1]].append(ti)
            if len({s[1] for s in sw}) >= 2 and hx(rc.get("status")) == 1:
                txs[rc["transactionHash"].lower()] = dict(block=b, ts=ts, tx_index=ti, swaps=sw,
                                                          frm=(rc.get("from") or "").lower(), to=(rc.get("to") or "").lower(),
                                                          gas=hx(rc.get("gasUsed")), price=hx(rc.get("effectiveGasPrice")),
                                                          l1=hx(rc.get("l1Fee")))
        touches_by_block[b] = {k: sorted(v) for k, v in touches.items()}
        if (b - start + 1) % 50 == 0:
            say(f"  {b - start + 1}/{a.blocks} blocks · {len(txs):,} multi-pool txs · {time.time() - t0:.0f} s")

    # pool tokens
    pools, info = {}, {"kind": {}, "maxidx": {}}
    for t in txs.values():
        for _, k, kind, legs in t["swaps"]:
            info["kind"][k] = kind
            for ref, _ in legs:
                if isinstance(ref, int):
                    info["maxidx"][k] = max(info["maxidx"].get(k, 0), ref)
    keys = sorted(info["kind"])
    la.resolve_by_call(rpc, keys, pools, 400, say, info)
    la.resolve_v4_by_call(rpc, [k for k in keys if k.startswith("v4:")], pools, la.V4_POSITION_MANAGER["base"], 50, say)

    arbs = []
    unknown = 0
    for h, t in txs.items():
        try:
            arb = la.detect_arb(t["swaps"], pools, la.ZERO, WETH)
        except KeyError:
            unknown += 1
            continue
        if arb:
            arbs.append((h, t, arb))
    toks = {tok for _, _, arb in arbs for tok in arb["tokens"]} | {WETH}
    ours = our_factories(rpc, a.config)
    fac = factories(rpc, {p for _, _, arb in arbs for p in arb["pools"]})
    prices, _ = la.llama_prices("base", toks, "ethereum")
    eth = prices.get(WETH, (0, 18, "WETH"))[0]
    say(f"  {len(txs):,} successful multi-pool txs · {len(arbs):,} arbs · {unknown} with unknown pools · ETH ${eth:,.0f} (DefiLlama now)")

    rows, unpriced = [], 0
    for h, t, arb in arbs:
        g = 0.0
        priced = True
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
        syms = sorted({prices[x][2] if x in prices else x[:8] for x in arb["tokens"]})
        rows.append(dict(block=t["block"], tx_index=t["tx_index"], tx=h, bot=t["to"], sender=t["frm"],
                         hops=len(arb["pools"]), pools=len(set(arb["pools"])), shape=sh, kinds="+".join(arb["kinds"]),
                         m3=m3_visible(arb, sh, fac, ours), trigger=trigger(t["tx_index"], set(arb["pools"]), touches_by_block[t["block"]]),
                         tokens="/".join(syms), gross_usd=g, cost_usd=gas_wei / 1e18 * eth, tip_usd=tip_wei / 1e18 * eth,
                         net_usd=g - gas_wei / 1e18 * eth))
    total = sum(r["gross_usd"] for r in rows)
    day = 86400 / (2 * a.blocks)
    L = []
    L.append(f"ARB ANATOMY · Base blocks {start:,}-{end:,} ({a.blocks} blocks ≈ {a.blocks * 2 / 60:.0f} min) · OBSERVED unless marked")
    L.append(f"arbs {len(rows):,} priced (+{unpriced} with no DefiLlama price, left out) · GROSS ${total:,.2f} · "
             f"cost ${sum(r['cost_usd'] for r in rows):,.2f} (tip ${sum(r['tip_usd'] for r in rows):,.2f}) · "
             f"NET ${sum(r['net_usd'] for r in rows):,.2f}")
    L.append(f"per day (ESTIMATED, x{day:.0f}): GROSS ${total * day:,.0f} · NET ${sum(r['net_usd'] for r in rows) * day:,.0f}")
    if rows:
        gs = sorted(r["gross_usd"] for r in rows)
        L.append(f"GROSS per arb p50 ${statistics.median(gs):.3f} · p90 ${gs[int(0.9 * (len(gs) - 1))]:.2f} · max ${gs[-1]:.2f} · "
                 f"top 10 = {100 * sum(gs[-10:]) / total if total else 0:.0f} % of GROSS")
        tipshare = [r["tip_usd"] / r["gross_usd"] for r in rows if r["gross_usd"] > 0.05]
        if tipshare:
            L.append(f"tip / GROSS (arbs > $0.05): p50 {100 * statistics.median(tipshare):.0f} %")
    for title, key in (("by SHAPE", lambda r: r["shape"]), ("by m3-detect can see it (2-pool, v3/aero only)", lambda r: r["m3"]),
                       ("by DEX kinds in the arb", lambda r: r["kinds"]), ("by TRIGGER", lambda r: r["trigger"]),
                       ("by hops (swaps in the tx)", lambda r: min(r["hops"], 6)), ("by BOT (tx to)", lambda r: r["bot"])):
        L.append(f"\n{title}")
        L += share_table(rows, key, total)[:10]
    L.append("\ntop 15 arbs")
    for r in sorted(rows, key=lambda r: -r["gross_usd"])[:15]:
        L.append(f"  ${r['gross_usd']:8.2f} tip ${r['tip_usd']:6.2f}  {r['shape']:8s} {r['hops']} hops {r['kinds']:16s} {r['trigger']:5s} "
                 f"{r['tokens'][:40]:40s} {r['tx']}")
    big = [r for r in rows if r["gross_usd"] >= total / 2] if total else []
    if big:
        L.append(f"⚠ concentration: one arb = {100 * big[0]['gross_usd'] / total:.0f} % of GROSS")
    say("\n".join(L))
    os.makedirs(a.out_dir, exist_ok=True)
    with open(os.path.join(a.out_dir, f"report_{start}.txt"), "w") as f:
        f.write("\n".join(L) + "\n")
    with open(os.path.join(a.out_dir, f"arbs_{start}.csv"), "w", newline="") as f:
        w = csv.DictWriter(f, fieldnames=list(rows[0].keys()) if rows else ["tx"])
        w.writeheader()
        w.writerows(rows)
    say(f"out: {a.out_dir}/report_{start}.txt + arbs_{start}.csv")


if __name__ == "__main__":
    main()
