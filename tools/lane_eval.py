#!/usr/bin/env python3
"""
X4 - LANE PRIORITY CHECK: which ranking gives the few validity lanes to the plans that really fire?

detect (with -modules m1) writes every handed waiting plan to *_waits.csv (block, key, gap, sigma). For each block
we rank that block's plans two ways, the same formulas as Go:
   closeness      NET x 10,000 / (10,000 + 200 x gap_bps)                     (liquidation.LanePriority, ASSUMED weights)
   first-passage  NET x 2 Phi(-d / (sigma sqrt T)), d = -ln(1 - gap)           (liquidation.FirstPassagePriority, X4)
and check the top k (k = lanes): was that position really liquidated within --window blocks (*_liquidations.csv)?

  score   hits@k and NET@k (the NET of the hit plans) per model, over all blocks with >= 2 plans
  output  results/41-lane-eval/report.txt

Labels: hits OBSERVED (real liquidations) · NET ESTIMATED (dry-run plan, *_decisions.csv) · a hit means the position
        was liquidated by SOMEONE in time, i.e. our parked tx would have been in that race (fee decides it, X1)
Run:    python3 tools/lane_eval.py [--k 1,2] [--window 10]    (offline, after a detect run)   make research-lanes
"""
import argparse
import csv
import glob
import math
import os
import sys
from collections import defaultdict

OUT = []


def say(s=""):
    print(s)
    OUT.append(s)


def closeness(net, gap):
    """= Go LanePriority (integer cents). Pure: tested."""
    if net <= 0:
        return 0
    bps = int(round(max(gap, 0) * 1e4))
    return net * 10_000 // (10_000 + 200 * bps)


def first_passage(net, gap, sigma, t=20.0):
    """= Go FirstPassagePriority, with the closeness fallback on the same scale. Pure: tested."""
    if net <= 0:
        return 0
    if sigma <= 0:
        return closeness(net, gap) * 1_000_000
    if gap <= 0:
        p = 1.0
    elif gap >= 1:
        p = 0.0
    else:
        p = math.erfc(-math.log(1 - gap) / (sigma * math.sqrt(t)) / math.sqrt(2))
    return int(round(net * p * 1e6))


def pos_of_plan(key):
    """'v:<market>:<user>:r<N>' -> '<market[:10]>:<user>' (the liquidations.csv key). Pure: tested."""
    p = key.split(":")
    return f"{p[1][:10]}:{p[2]}".lower() if len(p) >= 4 else ""


MODELS = ("closeness", "first-passage", "cex+closeness", "cex+first-passage")


def evaluate(plans, liq_blocks, ks, window, t):
    """plans: {block: [(pos, net, gap, sigma, eff_gap)]} (eff_gap = gap + Binance move, O2; = gap when unknown);
    liq_blocks: {pos: [blocks]} -> {(model, k): [hits, net_hit, picks]}. Pure: tested."""
    out = defaultdict(lambda: [0, 0, 0])
    fns = {"closeness": lambda x: closeness(x[1], x[2]), "first-passage": lambda x: first_passage(x[1], x[2], x[3], t),
           "cex+closeness": lambda x: closeness(x[1], x[4]), "cex+first-passage": lambda x: first_passage(x[1], x[4], x[3], t)}
    for b, ps in plans.items():
        if len(ps) < 2:
            continue
        for model, f in fns.items():
            ranked = sorted(ps, key=lambda x: (-f(x), x[0]))
            for k in ks:
                for pos, net, *_ in ranked[:k]:
                    hit = any(b < lb <= b + window for lb in liq_blocks.get(pos, ()))
                    o = out[(model, k)]
                    o[0] += hit
                    o[1] += net if hit else 0
                    o[2] += 1
    return dict(out)


def newest(pattern):
    xs = sorted(glob.glob(pattern), key=os.path.getmtime)
    return xs[-1] if xs else None


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--waits", default=newest("results/10-detect-live/detect_*_waits.csv"))
    ap.add_argument("--k", default="1,2")
    ap.add_argument("--window", type=int, default=10, help="blocks after the hand-off (10 = the 20 s validity bound)")
    ap.add_argument("--t", type=float, default=20.0, help="seconds in the first-passage formula")
    ap.add_argument("--out-dir", default="results/41-lane-eval")
    a = ap.parse_args()
    if not a.waits or not os.path.exists(a.waits):
        sys.exit("no *_waits.csv: run `liqbot detect -modules m1` with this version first")
    dec_path, liq_path = a.waits.replace("_waits.csv", "_decisions.csv"), a.waits.replace("_waits.csv", "_liquidations.csv")
    net = {}
    if os.path.exists(dec_path):
        with open(dec_path) as fh:
            for r in csv.DictReader(fh):
                if r.get("key", "").startswith("v:"):
                    try:
                        net[r["key"]] = int(r.get("net_cents") or 0)
                    except ValueError:
                        pass
    liq_blocks = defaultdict(list)
    if os.path.exists(liq_path):
        with open(liq_path) as fh:
            for r in csv.DictReader(fh):
                if r.get("proto") == "morpho":
                    liq_blocks[r["key"].lower()].append(int(r["block"]))
    plans = defaultdict(list)
    with open(a.waits) as fh:
        for r in csv.DictReader(fh):
            n = net.get(r["key"], 0)
            if n > 0:
                gap = float(r["gap"] or 0)
                eff = float(r.get("eff_gap") or gap)  # older files: no CEX columns -> eff = gap
                plans[int(r["block"])].append((pos_of_plan(r["key"]), n, gap, float(r["sigma"] or 0), eff))
    ks = [int(x) for x in a.k.split(",")]
    res = evaluate(plans, liq_blocks, ks, a.window, a.t)
    with_sigma = sum(1 for ps in plans.values() for x in ps if x[3] > 0)
    total = sum(len(ps) for ps in plans.values())
    say(f"X4 LANE CHECK - {a.waits}: {total} priced waiting plans in {len(plans)} blocks "
        f"({with_sigma} with a volatility estimate) · hit = liquidated within {a.window} blocks")
    say("model               lanes   picks   hits   hit %     NET of hits (ESTIMATED)")
    for k in ks:
        for model in MODELS:
            h, nh, p = res.get((model, k), [0, 0, 0])
            say(f"{model:19s} {k:5d}  {p:6d} {h:6d}  {100 * h / p if p else 0:5.1f} %   ${nh / 100:,.0f}")
    say("\nREAD  the model with the most NET of hits at k = your lane count wins: first-passage -> -m1-lane-model first-passage;")
    say("      cex+ models need a run with -cex binance (else they equal the plain ones) -> keep -cex binance on")
    os.makedirs(a.out_dir, exist_ok=True)
    with open(os.path.join(a.out_dir, "report.txt"), "w") as fh:
        fh.write("\n".join(OUT) + "\n")
    print(f"\nsaved {a.out_dir}/report.txt")


if __name__ == "__main__":
    main()
