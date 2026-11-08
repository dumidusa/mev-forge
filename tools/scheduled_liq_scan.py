#!/usr/bin/env python3
"""
R12 scheduled liquidations: a governance cut of a liquidation threshold (Aave + forks) or collateral factor
(Compound V2 + forks) makes positions liquidatable at a block that is KNOWN AHEAD when the change waits in a
timelock. A bot that watches the queue can pre-build every liquidation for that block (no oracle race).

Steps (every chain that has Aave / Compound V2 rows in the Stage 1 files):
  1. cuts      CollateralConfigurationChanged(asset idx, ltv, lt, bonus)      emitter = (Lending)PoolConfigurator
               NewCollateralFactor(cToken, old, new)                         emitter = Comptroller
               Aave: old LT = Pool.getConfiguration(asset) bits 16-31 at block-1 (archive eth_call); cut = new < old
  2. lead      in the SAME tx: Aave governance v3 PayloadExecuted(id) -> PayloadQueued(id) earlier = lead time
               Compound-style Timelock ExecuteTransaction(txHash idx, ...) -> QueueTransaction(txHash) = lead time
               none = DIRECT (multisig / risk steward: not known ahead from the chain)
  3. effect    Stage 1 liquidations of that collateral in that deployment in the next --hours (default 24) vs the
               same deployment+collateral's normal rate (all its liqs / covered days) = LIFT
               first-block share: liqs in the cut's own block + the next 5 blocks (who was ready)
Labels: cuts, lead, winners OBSERVED · bonus EXACT per liq (Stage 1) · lift + $/30d ESTIMATED
Needs: ENVIO_API_TOKEN (topic-only logs) or a per-chain RPC that allows topic-only getLogs; archive RPC
       (<CHAIN>_RPC_URL or ALCHEMY_KEY) for getConfiguration at block-1.
Run:  python3 tools/scheduled_liq_scan.py            Out: results/15-scheduled/ report.txt cuts.csv
"""
import argparse
import csv
import glob
import os
import statistics
import sys
from collections import Counter, defaultdict

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import hs_topics as hs  # noqa: E402
import liq_survey_multi as m  # noqa: E402
import svr_multi as sm  # noqa: E402

# keccak-verified in test_scheduled_liq_scan.py
T_AAVE_CFG = "0x637febbda9275aea2e85c0ff690444c8d87eb2e8339bbede9715abcc89cb0995"   # CollateralConfigurationChanged(address,uint256,uint256,uint256)
T_COMP_CF = "0x70483e6592cd5182d45ac970e05bc62cdcc90e9d8ef2c2dbe686cf383bcd7fc5"    # NewCollateralFactor(address,uint256,uint256)
T_PAYLOAD_EXEC = "0xda6084bb0aa902a7f6da10ba185d4aa129414651c90772417eff02a52112af2a"  # PayloadExecuted(uint40)
T_PAYLOAD_QUEUE = "0x1c4585f98a2bf1a1dca30917ba110f1b978343c7cce2c703495e5e47d5164456"  # PayloadQueued(uint40)
T_TL_EXEC = "0xa560e3198060a2f10670c1ec5b403077ea6ae93ca8de1c32b451dc1a943cd6e7"   # ExecuteTransaction(bytes32,address,uint256,string,bytes,uint256)
T_TL_QUEUE = "0x76e2796dc3a81d57b0e8504b647febcbeeb5f4af818e164f11eef8131a6a763f"  # QueueTransaction(bytes32,address,uint256,string,bytes,uint256)
SEL_PROVIDER = "0x0542975c"        # Pool.ADDRESSES_PROVIDER()
SEL_CONFIGURATOR = "0x631adfca"    # PoolAddressesProvider.getPoolConfigurator()
SEL_GET_CONFIG = "0xc44b11f7"      # Pool.getConfiguration(address)
SEL_UNDERLYING = "0x6f307dc3"      # CToken.underlying()
SEL_COMPTROLLER = "0x5fe3b567"     # CToken.comptroller()
FIRST_BLOCKS = 5


def words(data):
    d = (data or "0x")[2:]
    return [int(d[i:i + 64], 16) for i in range(0, len(d) - 63, 64)]


def addr(w):
    return "0x" + f"{w:064x}"[-40:]


def topic_addr(t):
    return ("0x" + t[-40:]).lower()


def lt_from_config(word):
    """Aave ReserveConfigurationMap: bits 16-31 = liquidation threshold in bps"""
    return (word >> 16) & 0xFFFF


def decode_cut(lg):
    """config log -> dict (kind, emitter, asset, new) or None; Compound has `old` in the event"""
    t, w = lg.get("topics") or [], words(lg.get("data"))
    t0 = t[0].lower() if t else ""
    base = dict(emitter=(lg.get("address") or "").lower(), block=int(lg["blockNumber"], 16),
                tx=lg["transactionHash"].lower())
    if t0 == T_AAVE_CFG and len(t) >= 2 and len(w) >= 3:
        return dict(base, kind="aave", asset=topic_addr(t[1]), new=w[1] / 1e4, old=None)
    if t0 == T_COMP_CF and len(w) >= 3:
        return dict(base, kind="compv2", asset=addr(w[0]), old=w[1] / 1e18, new=w[2] / 1e18)
    return None


def governance_of(receipt):
    """('aave_gov', controller, payloadId) | ('timelock', timelock, txHash) | ('direct', None, None)"""
    for lg in receipt.get("logs", []):
        t = lg.get("topics") or []
        t0 = t[0].lower() if t else ""
        if t0 == T_PAYLOAD_EXEC:
            pid = int(t[1], 16) if len(t) > 1 else (words(lg["data"]) or [None])[0]
            return "aave_gov", lg["address"].lower(), pid
        if t0 == T_TL_EXEC and len(t) > 1:
            return "timelock", lg["address"].lower(), t[1].lower()
    return "direct", None, None


def queue_match(lg, kind, key):
    """does a PayloadQueued / QueueTransaction log belong to this execution?"""
    t = lg.get("topics") or []
    if kind == "aave_gov" and t and t[0].lower() == T_PAYLOAD_QUEUE:
        pid = int(t[1], 16) if len(t) > 1 else (words(lg["data"]) or [None])[0]
        return pid == key
    if kind == "timelock" and len(t) > 1 and t[0].lower() == T_TL_QUEUE:
        return t[1].lower() == key
    return False


def effect(cut, liqs, normal_per_day, hours):
    """liquidations of the cut's (deployment, collateral) in [cut ts, cut ts + hours]"""
    t0, t1 = cut["ts"], cut["ts"] + hours * 3600
    win = [r for r in liqs if t0 <= r["ts"] <= t1]
    first = [r for r in win if int(r["block"]) <= cut["block"] + FIRST_BLOCKS]
    usd = sum(r["bonus_usd"] for r in win)
    expected = normal_per_day * hours / 24
    bots = Counter(r.get("bot", "").lower() for r in win)
    return dict(liqs_after=len(win), bonus_after=round(usd, 2), expected_liqs=round(expected, 2),
                lift=round(len(win) / expected, 2) if expected > 0 else (float("inf") if win else 0.0),
                first_blocks=len(first), winners=len(bots),
                top_bot_share=round(bots.most_common(1)[0][1] / len(win), 3) if win else None)


def call(rpc, to, data, block="latest"):
    try:
        return rpc.call("eth_call", [{"to": to, "data": data}, block], retries=3)
    except Exception:
        return None


def word0(hexdata):
    h = (hexdata or "0x")[2:]
    return int(h[:64], 16) if len(h) >= 64 else None


def block_ts(rpc, block, rows):
    """timestamp of a block: the header (RPC), else interpolated between the nearest Stage 1 rows (block, ts).
    2026-11-08: publicnode refuses OLD headers ("Archive requests require a personal token", OBSERVED: Base was
    skipped). Interpolation error = seconds; the effect window is 24 h."""
    try:
        if rpc is not None:
            blk = rpc.call("eth_getBlockByNumber", [hex(block), False])
            if blk:
                return int(blk["timestamp"], 16)
    except Exception:
        pass
    pts = sorted({(int(r["block"]), int(r["ts"])) for r in rows if r.get("block") and r.get("ts")})
    if not pts:
        return 0
    lo = max((p for p in pts if p[0] <= block), default=pts[0])
    hi = min((p for p in pts if p[0] >= block), default=pts[-1])
    if hi[0] == lo[0]:
        return lo[1]
    return int(lo[1] + (hi[1] - lo[1]) * (block - lo[0]) / (hi[0] - lo[0]))


def tx_logs(chain, rpc, c, say):
    """the cut tx's logs as a receipt dict: eth_getTransactionReceipt, else HyperSync logs of that block with the
    governance topics, kept for that tx (old receipts are refused by public nodes too)"""
    try:
        if rpc is not None:
            rec = rpc.call("eth_getTransactionReceipt", [c["tx"]])
            if rec:
                return rec
    except Exception:
        pass
    if not os.environ.get("ENVIO_API_TOKEN"):
        return {}
    try:
        lg = hs.logs(chain, [T_PAYLOAD_EXEC, T_TL_EXEC], c["block"], c["block"], say=say)
    except Exception:
        return {}
    return {"logs": [x for x in lg if (x.get("transactionHash") or "").lower() == c["tx"]]}


def scan_chain(chain, rows, a, say):
    url = m.rpc_url(chain, a.key)
    rpc = m.RPC(url, a.rps) if url else None
    if rpc is None and not os.environ.get("ENVIO_API_TOKEN"):
        say(f"  [{chain}] no RPC and no ENVIO_API_TOKEN: skipped")
        return []
    start, end = min(int(r["block"]) for r in rows), max(int(r["block"]) for r in rows)
    # deployments seen in Stage 1 -> the config emitter that governs them
    emitter_to_dep = {}
    venues = {(r["protocol"], r["venue"].lower()) for r in rows}
    for proto, v in sorted(venues):
        if rpc is None:
            break
        if proto == "aave":
            prov = word0(call(rpc, v, SEL_PROVIDER))
            conf = word0(call(rpc, addr(prov), SEL_CONFIGURATOR)) if prov else None
            if conf:
                emitter_to_dep[addr(conf)] = v
        elif proto == "compv2":
            c = word0(call(rpc, v, SEL_COMPTROLLER))
            if c:
                emitter_to_dep[addr(c)] = addr(c)      # a compv2 deployment = its comptroller
    # 2026-11-08: the OLD threshold of an Aave cut = the previous CollateralConfigurationChanged of the same asset
    # (HyperSync from block 0 is cheap). Archive eth_call at block-1 only when no earlier event exists: free
    # public nodes refuse old-block reads (publicnode Ethereum: "Archive requests require a personal token",
    # OBSERVED), and dRPC is kept for the live bot.
    hist_from = 0 if os.environ.get("ENVIO_API_TOKEN") else start
    raw = hs.logs(chain, [T_AAVE_CFG, T_COMP_CF], hist_from, end, rpc=rpc, say=say)
    raw.sort(key=lambda lg: (int(lg["blockNumber"], 16), int(lg.get("logIndex") or "0x0", 16)))
    cuts, last_lt, from_logs, archive = [], {}, 0, 0
    for lg in raw:
        c = decode_cut(lg)
        if not c:
            continue
        if c["kind"] == "aave":
            key = (c["emitter"], c["asset"])
            c["old"] = last_lt.get(key)
            last_lt[key] = c["new"]
        if c["block"] < start or c["emitter"] not in emitter_to_dep:
            continue                                   # history only / a configurator with no Stage 1 liqs
        c["deployment"] = emitter_to_dep[c["emitter"]]
        if c["kind"] == "aave":
            if c["old"] is not None:
                from_logs += 1
            elif rpc is not None:
                archive += 1
                prev = word0(call(rpc, c["deployment"], SEL_GET_CONFIG + c["asset"][2:].rjust(64, "0"), hex(c["block"] - 1)))
                c["old"] = lt_from_config(prev) / 1e4 if prev is not None else None
        if c["old"] is not None and c["new"] < c["old"]:
            cuts.append(c)
    say(f"  [{chain}] {len(raw):,} config events · {len(cuts)} threshold CUTS on {len(set(emitter_to_dep.values()))} deployments"
        f" · old threshold from the previous event {from_logs}, by archive call {archive}")
    if not cuts:
        return []
    # liquidations per (deployment, collateral); compv2 rows: deployment = comptroller of the borrowed cToken
    comp_of = {}
    for proto, v in venues:
        if proto == "compv2" and rpc:
            comp_of[v] = addr(word0(call(rpc, v, SEL_COMPTROLLER)) or 0)
    under = {}
    by = defaultdict(list)
    for r in rows:
        dep = r["venue"].lower() if r["protocol"] == "aave" else comp_of.get(r["venue"].lower(), "")
        by[(dep, (r.get("tok_c") or "").lower())].append(r)
    days = max((max(r["ts"] for r in rows) - min(r["ts"] for r in rows)) / 86400, 1.0)
    out = []
    for c in cuts:
        c["ts"] = block_ts(rpc, c["block"], rows)
        coll = c["asset"]
        if c["kind"] == "compv2":                      # the event names the cToken; Stage 1 stores the underlying
            if coll not in under:
                u = call(rpc, coll, SEL_UNDERLYING) if rpc else None
                under[coll] = addr(word0(u)) if u and word0(u) is not None else "native"
            coll = under[coll]
        liqs = by.get((c["deployment"], coll), [])
        c.update(effect(c, liqs, len(liqs) / days, a.hours))
        # known ahead? governance logs in the execution tx, then the queue log
        kind, ctl, key = governance_of(tx_logs(chain, rpc, c, say))
        c.update(gov=kind, lead_h=None)
        if kind != "direct":
            back = max(c["block"] - int(a.queue_days * 86400 / max(a.block_s.get(chain, 2), 0.2)), 0)
            q = hs.logs(chain, [T_PAYLOAD_QUEUE if kind == "aave_gov" else T_TL_QUEUE], back, c["block"],
                        address=ctl, rpc=rpc, say=say)
            hit = [lg for lg in q if queue_match(lg, kind, key)]
            if hit:
                qb = rpc.call("eth_getBlockByNumber", [hit[-1]["blockNumber"], False]) if rpc else None
                c["lead_h"] = round((c["ts"] - int(qb["timestamp"], 16)) / 3600, 1) if qb else None
        c["chain"] = chain
        out.append(c)
    return out


def report(cuts, days_total, hours):
    L = [f"R12 SCHEDULED LIQUIDATIONS · threshold cuts (Aave LT / Compound CF) · window {hours} h after each cut",
         "cuts, governance, winners OBSERVED · bonus EXACT (Stage 1) · lift, $/30d ESTIMATED"]
    if not cuts:
        return L + ["\nno threshold cuts on any deployment with Stage 1 liquidations → topic closed (re-check in R8)"]
    gov = [c for c in cuts if c["gov"] != "direct"]
    L.append(f"\ncuts {len(cuts)} · via timelock/governance {len(gov)} · direct {len(cuts) - len(gov)}")
    leads = [c["lead_h"] for c in gov if c["lead_h"] is not None]
    if leads:
        L.append(f"lead time queue → execute: p50 {statistics.median(leads):.0f} h · min {min(leads):.0f} h (known that early)")
    L.append(f"\n  {'chain':9s} {'kind':6s} {'asset':12s} {'old':>5s} {'new':>5s} {'gov':9s} {'lead h':>6s} {'liqs':>5s} "
             f"{'exp':>5s} {'lift':>5s} {'1st5b':>5s} {'bonus $':>9s} {'win':>4s} {'top':>5s}")
    for c in sorted(cuts, key=lambda c: -c["bonus_after"]):
        lead = "-" if c["lead_h"] is None else f"{c['lead_h']:.0f}"
        top = "-" if c["top_bot_share"] is None else f"{100 * c['top_bot_share']:.0f}%"
        lift = "inf" if c["lift"] == float("inf") else f"{c['lift']:.1f}"
        L.append(f"  {c['chain']:9s} {c['kind']:6s} {c['asset'][:12]:12s} {100 * c['old']:4.0f}% {100 * c['new']:4.0f}% "
                 f"{c['gov']:9s} {lead:>6s} {c['liqs_after']:5d} {c['expected_liqs']:5.1f} {lift:>5s} {c['first_blocks']:5d} "
                 f"${c['bonus_after']:8,.0f} {c['winners']:4d} {top:>5s}")
    known = sum(c["bonus_after"] for c in gov)
    L.append(f"\nbonus right after KNOWN-AHEAD cuts: ${known:,.0f} in {days_total:.0f} d ≈ ${known * 30 / days_total:,.0f}/30d "
             f"all bots (GROSS, ESTIMATED; includes the normal rate - see exp)")
    big = max((c["bonus_after"] for c in cuts), default=0)
    if known and big / max(known, 1e-9) > 0.5:
        L.append("⚠ concentration: one cut > 50 % of the known-ahead total")
    L.append("decision: ≥ $2k/30d for us = build a queue watcher (W2.7 extension) · else no extra work")
    return L


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--glob", default=sm.DEFAULT_GLOB)
    ap.add_argument("--chains", default="", help="comma list (default: every chain with aave/compv2 rows)")
    ap.add_argument("--key", default=os.environ.get("ALCHEMY_KEY"))
    ap.add_argument("--rps", type=float, default=8)
    ap.add_argument("--hours", type=float, default=24)
    ap.add_argument("--queue-days", type=float, default=14, help="how far back to look for the queue log")
    ap.add_argument("--out-dir", default="results/15-scheduled")
    a = ap.parse_args()
    a.block_s = {"ethereum": 12, "base": 0.2,  # Base: 200 ms blocks (OBSERVED 2026-11-07)
                  "arbitrum": 0.25, "optimism": 2, "polygon": 2, "bsc": 0.75,
                 "avalanche": 2, "hyperevm": 1, "monad": 0.4}   # ASSUMED, only sizes the queue look-back
    files = sorted(glob.glob(a.glob, recursive=True))
    rows = [r for r in sm.load_liqs(files) if r.get("protocol") in ("aave", "compv2")] if files else []
    if not rows:
        sys.exit(f"no Aave / Compound V2 rows in {a.glob} (run liq_stage1.py first)")
    want = {c.strip() for c in a.chains.split(",") if c.strip()}
    by_chain = defaultdict(list)
    for r in rows:
        if not want or r["chain"] in want:
            by_chain[r["chain"]].append(r)
    print(f"R12: {sum(map(len, by_chain.values())):,} aave/compv2 liquidations on {len(by_chain)} chains")
    cuts, span = [], 0.0
    for chain, rs in sorted(by_chain.items()):
        span = max(span, (max(r["ts"] for r in rs) - min(r["ts"] for r in rs)) / 86400)
        try:
            cuts += scan_chain(chain, rs, a, print)
        except Exception as e:
            print(f"  [{chain}] SKIPPED: {str(e)[:160]}")
    L = report(cuts, max(span, 1.0), a.hours)
    print("\n".join(L))
    os.makedirs(a.out_dir, exist_ok=True)
    with open(os.path.join(a.out_dir, "report.txt"), "w") as f:
        f.write("\n".join(L) + "\n")
    cols = ["chain", "kind", "deployment", "emitter", "asset", "old", "new", "block", "ts", "tx", "gov", "lead_h",
            "liqs_after", "expected_liqs", "lift", "first_blocks", "bonus_after", "winners", "top_bot_share"]
    with open(os.path.join(a.out_dir, "cuts.csv"), "w", newline="") as f:
        w = csv.DictWriter(f, fieldnames=cols, extrasaction="ignore")
        w.writeheader()
        w.writerows(cuts)
    print(f"out: {a.out_dir}/report.txt · cuts.csv")


if __name__ == "__main__":
    main()
