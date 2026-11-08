#!/usr/bin/env python3
"""
Idea A (W2.5 new-market watcher) PROOF: do NEW Morpho markets on Base get liquidations early, with FEWER bots?

The watcher itself exists (detect: CreateMarket -> alert + its oracle tracked + positions checked). This study says
whether new markets deserve extra work (faster first-day checks, a bolder bid), CLAUDE.md money lever #4.

  Morpho Blue (one address: public eth_getLogs works, 50k-block windows back until the node refuses = no archive)
     CreateMarket(id, (loan, collateral, oracle, irm, lltv))      -> created when, params
     Liquidate(id, caller, borrower, repaid, repaidShares, seized, badDebt, badDebtShares)
     idToMarketParams(id) for markets older than the window
  per liquidation: market age · GROSS = seized x P(collateral) - repaid x P(loan) (DefiLlama price THAT day; a token
  without a price -> left out, CLAUDE.md §6) · winner = Liquidate.caller · SVR / PULL_SELF / PUBLIC from its receipt
  (svr_multi.classify, receipts fetched for new-market liqs + a sample of old ones)
  NEW = created inside the window · age buckets < 1 d · 1–7 d · 7–30 d · > 30 d

Labels: events, winners, classes OBSERVED · USD ESTIMATED (DefiLlama daily) · block time MEASURED from two real block
timestamps (Base = 2 s EXACT since Bedrock; HyperEVM 1 s small blocks + big blocks -> average, ESTIMATED to ~1 %).

Chains (2026-11-07): --chain reads the Morpho Blue address from config/<chain>.json (no address typed twice).
  base      public node default, 50k-block windows
  hyperevm  RPC from env HYPEREVM_RPC_URL / RPC_HYPEREVM, else Alchemy (ALCHEMY_KEY), else the public
            rpc.hyperliquid.xyz/evm (small getLogs limit -> the window halves itself down to 500 blocks).
            Oracles there are often RedStone PULL: the tx input is read so PULL_SELF is found (svr_multi.classify).
Run:  python3 tools/new_market_study.py --days 60                     Out: results/49-new-markets/ (base)
      python3 tools/new_market_study.py --chain hyperevm --days 60    Out: results/49-new-markets/hyperevm/
"""
import argparse
import csv
import os
import random
import statistics
import sys
import time
from collections import Counter, defaultdict

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import arb_anatomy as aa  # noqa: E402  (historical DefiLlama prices)
import l2_arb_scan as la  # noqa: E402
import hs_topics as hs  # noqa: E402
import liq_survey_multi as m  # noqa: E402
import svr_multi as sm  # noqa: E402

import json  # noqa: E402

MORPHO = "0xbbbbbbbbbb9cc5e90e3b3af64bdaf62c37eeffcb"            # config/base.json morpho_blue (default; --chain overrides)
PUBLIC_RPC = {"base": "https://base-rpc.publicnode.com", "hyperevm": "https://rpc.hyperliquid.xyz/evm"}
CONFIG_DIR = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "config")
MIN_WINDOW = 500   # below this a refused getLogs = the node has no older data (archive limit), not a range limit
T_CREATE = "0xac4b2400f169220b0c0afdde7a0b32e775ba727ea1cb30b35f935cdaab8683ac"  # CreateMarket(bytes32,(address,address,address,address,uint256))
T_LIQ = "0xa4946ede45d0c6f06a0f5ce92c9ad3b4751452d2fe0e25010783bcab57a67e41"     # Liquidate(bytes32,address,address,uint256,uint256,uint256,uint256,uint256)
SEL_PARAMS = "0x2c3c9157"                                          # idToMarketParams(bytes32)
BLOCK_S = 2
BUCKETS = ((86400, "< 1 day"), (7 * 86400, "1-7 days"), (30 * 86400, "7-30 days"), (float("inf"), "> 30 days"))


def words(data):
    d = (data or "0x")[2:]
    return [int(d[i:i + 64], 16) for i in range(0, len(d) - 63, 64)]


def addr(w):
    return "0x" + f"{w:064x}"[-40:]


def parse_create(lg):
    w = words(lg["data"])
    if len(w) < 5 or len(lg["topics"]) < 2:
        return None
    return dict(id=lg["topics"][1].lower(), loan=addr(w[0]), coll=addr(w[1]), oracle=addr(w[2]), irm=addr(w[3]),
                lltv=w[4] / 1e18, block=int(lg["blockNumber"], 16))


def parse_liq(lg):
    w = words(lg["data"])
    t = lg["topics"]
    if len(w) < 5 or len(t) < 4:
        return None
    return dict(id=t[1].lower(), caller=addr(int(t[2], 16)), borrower=addr(int(t[3], 16)), repaid=w[0], seized=w[2],
                bad_debt=w[3], block=int(lg["blockNumber"], 16), tx=lg["transactionHash"].lower())


def gross_usd(liq, mk, px):
    """seized x P(coll) - repaid x P(loan); None if a price is missing"""
    pc, pl = px.get(mk["coll"]), px.get(mk["loan"])
    if not pc or not pl:
        return None
    return liq["seized"] / 10 ** pc[1] * pc[0] - liq["repaid"] / 10 ** pl[1] * pl[0]


def bucket(age_s):
    for lim, name in BUCKETS:
        if age_s < lim:
            return name
    return BUCKETS[-1][1]


def concentration(rows):
    """distinct winners, top winner share of GROSS, $ p50"""
    by = Counter()
    for r in rows:
        by[r["caller"]] += max(r["gross_usd"], 0)
    g = sum(by.values())
    return dict(n=len(rows), winners=len(by), top_share=(by.most_common(1)[0][1] / g) if g > 0 else 0.0, gross=g,
                p50=statistics.median(r["gross_usd"] for r in rows) if rows else 0.0)


def chain_config(chain):
    """config/<chain>.json -> (morpho address, chain id); exits if the chain has no Morpho Blue entry"""
    path = os.path.join(CONFIG_DIR, f"{chain}.json")
    try:
        with open(path) as f:
            cfg = json.load(f)
        return cfg["contracts"]["morpho_blue"]["address"].lower(), cfg.get("chain_id")
    except (OSError, KeyError, ValueError) as e:
        sys.exit(f"{path}: no contracts.morpho_blue.address ({e})")


def pick_rpc(chain, cli_rpc):
    """--rpc wins · then env <CHAIN>_RPC_URL / RPC_<CHAIN> / Alchemy key (liq_survey_multi.rpc_url) · then public"""
    if cli_rpc:
        return cli_rpc
    return m.rpc_url(chain, os.environ.get("ALCHEMY_KEY")) or PUBLIC_RPC.get(chain)


def block_seconds(rpc, head, span=100_000):
    """average seconds per block from two real timestamps (head and head-span); HyperEVM big blocks make it < 1 s"""
    lo = max(head - span, 1)
    t_hi = aa.hx(rpc.call("eth_getBlockByNumber", [hex(head), False])["timestamp"])
    t_lo = aa.hx(rpc.call("eth_getBlockByNumber", [hex(lo), False])["timestamp"])
    return (t_hi - t_lo) / max(head - lo, 1), t_hi


def scan(rpc, head, blocks, say, window=50_000, morpho=None, chain=None):
    """CreateMarket + Liquidate logs back from head, window by window, until `blocks` or the node refuses.
    A refused window is halved (provider range / result limit) down to MIN_WINDOW; refused there = no older data.
    2026-11-08: with ENVIO_API_TOKEN the whole window is ONE HyperSync query (the public HyperEVM RPC gave up
    after 0.1 day: "eth_getLogs: too many retries", OBSERVED)."""
    morpho = morpho or MORPHO
    if chain and os.environ.get("ENVIO_API_TOKEN"):
        lo = max(head - blocks + 1, 0)
        try:
            logs = hs.logs(chain, [T_CREATE, T_LIQ], lo, head, address=morpho, say=say)
            return [x for x in logs if (x.get("address") or "").lower() == morpho.lower()], lo
        except Exception as e:  # HyperSync down / chain not served: the RPC windows below
            say(f"  HyperSync failed ({str(e)[:80]}): eth_getLogs windows instead")
    logs, lo_done, hi, n = [], head + 1, head, 0
    while hi > head - blocks:
        lo = max(hi - window + 1, head - blocks + 1)
        try:
            logs += rpc.call("eth_getLogs", [{"address": morpho, "fromBlock": hex(lo), "toBlock": hex(hi),
                                              "topics": [[T_CREATE, T_LIQ]]}]) or []
        except Exception as e:
            if window > MIN_WINDOW:
                window = max(window // 2, MIN_WINDOW)
                continue
            say(f"  log scan stops at block {lo:,}: {str(e)[:90]}")
            break
        lo_done, hi, n = lo, lo - 1, n + 1
        if n % 20 == 0:
            say(f"  scanned back to block {lo:,} · {len(logs):,} logs · window {window:,}")
    return logs, lo_done


def market_params(rpc, ids, morpho=None):
    """idToMarketParams for markets created before the window (one multicall per 150)"""
    morpho, out = morpho or MORPHO, {}
    for part in la.chunks(sorted(ids), 150):
        calls = [(morpho, SEL_PARAMS + i[2:]) for i in part]
        res = la.mc_decode(rpc.call("eth_call", [{"to": la.MULTICALL3, "data": la.mc_encode(calls)}, "latest"]))
        for i, (ok, ret) in zip(part, res):
            if ok and len(ret) >= 160:
                w = [int.from_bytes(ret[k:k + 32], "big") for k in range(0, 160, 32)]
                out[i] = dict(id=i, loan=addr(w[0]), coll=addr(w[1]), oracle=addr(w[2]), irm=addr(w[3]), lltv=w[4] / 1e18,
                              block=None)
    return out


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--chain", default="base", help="config/<chain>.json must list contracts.morpho_blue")
    ap.add_argument("--rpc", default=None, help="default: env <CHAIN>_RPC_URL / Alchemy key / public node")
    ap.add_argument("--days", type=float, default=60)
    ap.add_argument("--rps", type=float, default=5)
    ap.add_argument("--window", type=int, default=50_000, help="first getLogs window (halves itself on refusal)")
    ap.add_argument("--old-sample", type=int, default=300, help="receipts checked for OLD-market liqs (SVR share)")
    ap.add_argument("--out-dir", default=None, help="default results/49-new-markets (base) or .../<chain>")
    a = ap.parse_args()
    chain = a.chain.lower()
    morpho, _ = chain_config(chain)
    url = pick_rpc(chain, a.rpc)
    if not url:
        sys.exit(f"no RPC for {chain}: set {chain.upper()}_RPC_URL or ALCHEMY_KEY, or pass --rpc")
    out_dir = a.out_dir or ("results/49-new-markets" if chain == "base" else f"results/49-new-markets/{chain}")
    rpc = m.RPC(url, a.rps)
    say = print
    head = aa.hx(rpc.call("eth_blockNumber", [])) - 2
    bs, head_ts = block_seconds(rpc, head)
    ts = lambda b: int(head_ts - (head - b) * bs)
    say(f"new-market study: Morpho Blue {morpho[:10]}… on {chain} via {m.provider_of(url)}, back {a.days:g} days "
        f"from block {head:,} · {bs:.3f} s/block (MEASURED)")
    logs, lo = scan(rpc, head, int(a.days * 86400 / bs), say, window=a.window, morpho=morpho, chain=chain)
    days = (head - lo + 1) * bs / 86400
    markets, liqs = {}, []
    for lg in logs:
        t0 = lg["topics"][0].lower()
        if t0 == T_CREATE:
            mk = parse_create(lg)
            if mk:
                markets[mk["id"]] = mk
        elif t0 == T_LIQ:
            q = parse_liq(lg)
            if q:
                liqs.append(q)
    old_ids = {q["id"] for q in liqs} - set(markets)
    markets.update(market_params(rpc, old_ids, morpho))
    say(f"  covered {days:.1f} days (blocks {lo:,}-{head:,}) · {sum(1 for x in markets.values() if x['block'])} markets created · "
        f"{len(liqs):,} liquidations ({len(old_ids)} older markets)")

    # prices per UTC day (DefiLlama historical), only tokens of liquidated markets
    by_day = defaultdict(set)
    for q in liqs:
        mk = markets.get(q["id"])
        if mk:
            by_day[ts(q["block"]) // 86400].update({mk["loan"], mk["coll"]})
    px_day = {}
    for i, (d, toks) in enumerate(sorted(by_day.items())):
        px_day[d] = aa.llama_hist(chain, toks, d * 86400 + 43200)
        if i % 10 == 9:
            say(f"  prices {i + 1}/{len(by_day)} days")

    rows, unpriced = [], 0
    for q in liqs:
        mk = markets.get(q["id"])
        if not mk:
            continue
        g = gross_usd(q, mk, px_day.get(ts(q["block"]) // 86400, {}))
        if g is None:
            unpriced += 1
            continue
        new = mk["block"] is not None
        age = ts(q["block"]) - ts(mk["block"]) if new else None
        px = px_day[ts(q["block"]) // 86400]
        rows.append(dict(q, new=new, age_days=round(age / 86400, 3) if new else "", bucket=bucket(age) if new else "old",
                         gross_usd=g, coll_sym=px[mk["coll"]][2], loan_sym=px[mk["loan"]][2], lltv=mk["lltv"],
                         oracle=mk["oracle"], cls=""))
    # how each was won: all new-market liqs + a sample of old ones (receipts)
    random.seed(7)
    old_rows = [r for r in rows if not r["new"]]
    todo = [r for r in rows if r["new"]] + random.sample(old_rows, min(a.old_sample, len(old_rows)))
    for i, r in enumerate(todo):
        try:
            rec = rpc.call("eth_getTransactionReceipt", [r["tx"]]) or {}
            inp = None
            if chain != "base":   # pull oracles (RedStone) sit in the calldata, not in the logs
                inp = (rpc.call("eth_getTransactionByHash", [r["tx"]]) or {}).get("input")
            r["cls"] = sm.classify(rec, tx_input=inp)
        except Exception:
            r["cls"] = "?"
        if i % 100 == 99:
            say(f"  receipts {i + 1}/{len(todo)}")

    new_rows = [r for r in rows if r["new"]]
    L = [f"NEW-MARKET STUDY · Morpho Blue {chain} · {days:.1f} days (blocks {lo:,}-{head:,}, "
         f"{time.strftime('%Y-%m-%d', time.gmtime(ts(lo)))} → {time.strftime('%Y-%m-%d', time.gmtime(head_ts))}) · OBSERVED unless marked",
         f"markets created in the window: {sum(1 for x in markets.values() if x['block'])} · liquidations {len(rows):,} priced "
         f"(+{unpriced} without a DefiLlama price, left out) · GROSS ${sum(r['gross_usd'] for r in rows):,.0f} (ESTIMATED USD)"]
    nm = {r["id"] for r in new_rows}
    L.append(f"new markets with >= 1 liquidation: {len(nm)} of {sum(1 for x in markets.values() if x['block'])}")
    L.append(f"\n{'':14s} {'liqs':>6s} {'GROSS':>11s} {'p50':>8s} {'winners':>8s} {'top bot':>8s} {'SVR':>6s} {'PUBLIC':>7s}")

    def line(name, rs):
        c = concentration(rs)
        k = [r for r in rs if r["cls"]]
        sv = sum(1 for r in k if r["cls"].startswith("SVR")) / len(k) if k else 0
        pu = sum(1 for r in k if r["cls"] in sm.OPEN) / len(k) if k else 0
        return (f"  {name:12s} {c['n']:6d} ${c['gross']:10,.0f} ${c['p50']:7.2f} {c['winners']:8d} {100 * c['top_share']:7.0f} % "
                f"{100 * sv:5.0f} % {100 * pu:6.0f} %")
    L.append(line("OLD markets", old_rows))
    L.append(line("NEW markets", new_rows))
    for _, b in BUCKETS:
        rs = [r for r in new_rows if r["bucket"] == b]
        if rs:
            L.append(line("  " + b, rs))
    tot = sum(max(r["gross_usd"], 0) for r in rows)
    ng = sum(max(r["gross_usd"], 0) for r in new_rows)
    L.append(f"\nNEW-market share of GROSS: {100 * ng / tot if tot else 0:.1f} % · per 30 days ≈ ${ng * 30 / max(days, 1e-9):,.0f} "
             f"all bots (ESTIMATED)")
    firsts = []
    for i in nm:
        mk = markets[i]
        f = min(r["block"] for r in new_rows if r["id"] == i)
        firsts.append((ts(f) - ts(mk["block"])) / 86400)
    if firsts:
        L.append(f"time from CreateMarket to the FIRST liquidation: p10 {sorted(firsts)[len(firsts) // 10]:.1f} d · "
                 f"p50 {statistics.median(firsts):.1f} d · max {max(firsts):.1f} d")
    L.append("\ntop NEW markets by GROSS")
    per = defaultdict(list)
    for r in new_rows:
        per[r["id"]].append(r)
    for i, rs in sorted(per.items(), key=lambda kv: -sum(r["gross_usd"] for r in kv[1]))[:12]:
        c = concentration(rs)
        mk = markets[i]
        cls = Counter(r["cls"] for r in rs).most_common(1)[0][0]
        L.append(f"  {rs[0]['coll_sym'][:10]:10s}/{rs[0]['loan_sym'][:6]:6s} LLTV {100 * mk['lltv']:4.1f} %  {c['n']:4d} liqs  "
                 f"${c['gross']:9,.0f}  {c['winners']} winners · top {100 * c['top_share']:.0f} %  {cls}  first after "
                 f"{min(float(r['age_days']) for r in rs):.1f} d  id {i[:12]}")
    if ng and tot and ng / tot > 0.5:
        L.append("⚠ concentration: new markets > 50 % of GROSS")
    say("\n".join(L))
    os.makedirs(out_dir, exist_ok=True)
    with open(os.path.join(out_dir, "report.txt"), "w") as f:
        f.write("\n".join(L) + "\n")
    with open(os.path.join(out_dir, "liqs.csv"), "w", newline="") as f:
        w = csv.DictWriter(f, fieldnames=list(rows[0].keys()) if rows else ["tx"])
        w.writeheader()
        w.writerows(rows)
    with open(os.path.join(out_dir, "markets.csv"), "w", newline="") as f:
        ms = list(markets.values())
        w = csv.DictWriter(f, fieldnames=list(ms[0].keys()) if ms else ["id"])
        w.writeheader()
        w.writerows(ms)
    say(f"out: {out_dir}/report.txt · liqs.csv · markets.csv")


if __name__ == "__main__":
    main()
