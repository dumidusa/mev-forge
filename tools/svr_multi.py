#!/usr/bin/env python3
"""
Strategy sprint 1, step 1 (M1) - per chain: how much liquidation money is won through a Chainlink SVR
OEV auction (the winner writes the price inside its own liquidation tx) vs the PUBLIC race?

R2b (svr_check.py) answered this for Base Morpho only: 88 % of $ in Oct = SVR. This does the same for
every chain and protocol in the Stage 1 data (Aave + forks, Compound V2/V3, Morpho, Euler, Fluid).

  input    every results/04-stage1-lending/*/liqs.csv already on disk (verified prices only, CLAUDE.md §6);
           _superseded/ only for chains found nowhere else (Optimism)
  sample   per chain the --top biggest liquidations by GROSS bonus (one receipt per tx)
  rule     SVR if a SecondaryRoundIdUpdated log comes before the first liquidation log in the tx (OBSERVED)
           Only Chainlink SVR is detected; other OEV designs (API3, RedStone) count as PUBLIC (flagged in the report)
  output   results/25-strategies/svr_multi.csv (chain, protocol, pair, tx, bonus_usd, cls) + svr_multi.txt

Needs: ALCHEMY_KEY (receipts; RPC_<CHAIN> env overrides a chain's URL).
Run:   python3 tools/svr_multi.py --top 150
"""
import argparse
import csv
import glob
import os
import sys
from collections import defaultdict

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liq_survey_multi as m  # noqa: E402
import liq_stage1 as s1  # noqa: E402
import svr_check as svr  # noqa: E402

LIQ_TOPICS = {s1.T_AAVE, s1.T_COMPV2, s1.T_MORPHO, s1.T_BUY, s1.T_EULER, s1.T_FLUID}
DEFAULT_GLOB = "results/04-stage1-lending/*/liqs.csv"
OUT_DIR = "results/25-strategies"


def num(v, default=0.0):
    try:
        return float(v)
    except (TypeError, ValueError):
        return default


def load_liqs(paths):
    """All verified Stage 1 rows, one per (chain, tx, borrower, block). A chain found in a normal folder is
    not taken from _superseded/ (older numbers)."""
    normal = [p for p in paths if "_superseded" not in p]
    old = [p for p in paths if "_superseded" in p]
    rows, seen, chains_normal = [], set(), set()
    for group, is_old in ((normal, False), (old, True)):
        for p in sorted(group):
            with open(p) as fh:
                for r in csv.DictReader(fh):
                    c = r.get("chain", "")
                    if is_old and c in chains_normal:
                        continue
                    if str(r.get("verified", "True")).lower() != "true" or not r.get("tx"):
                        continue
                    k = (c, r["tx"].lower(), r.get("borrower", "").lower(), r.get("block"))
                    if k in seen:
                        continue
                    seen.add(k)
                    r["bonus_usd"] = num(r.get("bonus_usd"))
                    r["ts"] = int(num(r.get("ts")))
                    rows.append(r)
                    if not is_old:
                        chains_normal.add(c)
    return rows


def classify(receipt):
    """'SVR' if a SecondaryRoundIdUpdated log comes before the first liquidation log (any protocol)."""
    first_liq, svr_seen = None, False
    for lg in sorted(receipt.get("logs", []), key=lambda l: m.ih(l["logIndex"])):
        t0 = lg["topics"][0].lower() if lg.get("topics") else ""
        if t0 in LIQ_TOPICS and first_liq is None:
            first_liq = m.ih(lg["logIndex"])
        if t0 == svr.TOPIC_SECONDARY and first_liq is None:
            svr_seen = True
    return "SVR" if svr_seen else "PUBLIC"


def sample(rows, top):
    """Per chain: the `top` biggest txs by GROSS bonus (a tx's bonus = sum of its liquidations)."""
    by = defaultdict(lambda: defaultdict(float))
    meta = {}
    for r in rows:
        k = (r["chain"], r["tx"].lower())
        by[r["chain"]][k] += r["bonus_usd"]
        meta.setdefault(k, (r.get("protocol", ""), r.get("pair", "")))
    out = []
    for chain, txs in by.items():
        for k, b in sorted(txs.items(), key=lambda x: -x[1])[:top]:
            out.append(dict(chain=chain, tx=k[1], protocol=meta[k][0], pair=meta[k][1], bonus_usd=round(b, 2)))
    return out


def summarize(sampled, rows):
    """Per (chain, protocol): sampled $, SVR $, share of all its $ that the sample covers."""
    tot = defaultdict(float)
    for r in rows:
        tot[(r["chain"], r.get("protocol", ""))] += r["bonus_usd"]
    agg = defaultdict(lambda: dict(n=0, usd=0.0, svr_usd=0.0, svr_n=0))
    for s in sampled:
        if s.get("cls") not in ("SVR", "PUBLIC"):
            continue
        a = agg[(s["chain"], s["protocol"])]
        a["n"] += 1
        a["usd"] += s["bonus_usd"]
        if s["cls"] == "SVR":
            a["svr_n"] += 1
            a["svr_usd"] += s["bonus_usd"]
    out = []
    for k, a in agg.items():
        out.append(dict(chain=k[0], protocol=k[1], sampled=a["n"], sampled_usd=round(a["usd"], 2),
                        svr_share=round(a["svr_usd"] / a["usd"], 3) if a["usd"] > 0 else 0.0,
                        coverage=round(a["usd"] / tot[k], 3) if tot[k] > 0 else 0.0))
    return sorted(out, key=lambda x: -x["sampled_usd"])


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--liqs", default=DEFAULT_GLOB, help="glob of Stage 1 liqs.csv files")
    ap.add_argument("--top", type=int, default=150, help="biggest txs per chain to classify")
    ap.add_argument("--out-dir", default=OUT_DIR)
    ap.add_argument("--rps", type=float, default=10)
    a = ap.parse_args()
    key = os.environ.get("ALCHEMY_KEY")
    if not key:
        sys.exit("need ALCHEMY_KEY")
    paths = glob.glob(a.liqs)
    if not paths:
        sys.exit(f"no Stage 1 files at {a.liqs} (run tools/liq_stage1.py first)")
    rows = load_liqs(paths)
    picked = sample(rows, a.top)
    print(f"{len(paths)} Stage 1 files, {len(rows)} verified liquidations, {len(picked)} txs to classify")
    rpcs, dead = {}, set()
    for i, s in enumerate(picked):
        c = s["chain"]
        if c in dead or c not in m.CHAINS:
            s["cls"] = "NO_RPC"
            continue
        if c not in rpcs:
            rpcs[c] = m.RPC(os.environ.get(f"RPC_{c.upper()}") or f"https://{m.CHAINS[c][0]}.g.alchemy.com/v2/{key}", a.rps)
        try:
            rc = rpcs[c].call("eth_getTransactionReceipt", [s["tx"]])
            s["cls"] = classify(rc) if rc else "NO_RECEIPT"
        except Exception as e:  # one chain's RPC down must not stop the others
            print(f"  {c}: receipts unavailable ({str(e)[:80]}) - chain skipped")
            dead.add(c)
            s["cls"] = "NO_RPC"
        if (i + 1) % 100 == 0:
            print(f"  {i + 1} / {len(picked)}")
    os.makedirs(a.out_dir, exist_ok=True)
    with open(os.path.join(a.out_dir, "svr_multi.csv"), "w", newline="") as fh:
        w = csv.DictWriter(fh, fieldnames=["chain", "protocol", "pair", "tx", "bonus_usd", "cls"])
        w.writeheader()
        w.writerows(picked)
    lines = ["SVR / OEV share of liquidation GROSS $ per chain x protocol (OBSERVED on the biggest txs; only Chainlink SVR detected)",
             f"{'chain':10} {'protocol':8} {'txs':>5} {'sampled $':>12} {'SVR share':>10} {'coverage':>9}"]
    for r in summarize(picked, rows):
        lines.append(f"{r['chain']:10} {r['protocol']:8} {r['sampled']:5d} {r['sampled_usd']:12,.0f} "
                     f"{100 * r['svr_share']:9.0f}% {100 * r['coverage']:8.0f}%")
    lines.append("coverage = sampled $ / all of that chain x protocol's $ (the rest = smaller liquidations, assumed same share)")
    with open(os.path.join(a.out_dir, "svr_multi.txt"), "w") as fh:
        fh.write("\n".join(lines) + "\n")
    print("\n".join(lines))
    print(f"saved {a.out_dir}/svr_multi.csv + svr_multi.txt")


if __name__ == "__main__":
    main()
