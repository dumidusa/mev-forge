#!/usr/bin/env python3
"""
X2 - RANDOMIZED BID EXPERIMENT: measured win rate per bid level (Discovery Report D12).

With `bid_waiting_levels_bps` set in the modules config, every waiting plan bids one level, fixed per borrower:
      arm = FNV-1a(lowercase 0x borrower address) mod len(levels)        (same function as Go liquidation.ArmOf)
Assignment by hash = like a coin flip that does not depend on how good the plan is, so differences between arms are
caused by the bid (randomized experiment), not by which positions happened to get which bid.

  races   newest results/10-detect-live/detect_*_races.csv (every real liquidation we were in time for)
  wins    live: the race's winning tx is one of OURS (data/pnl_<chain>.csv, status landed)
          dry-run: "would win" = our tip per gas >= the winner's (needs *_winner_fees.csv from make research-races)
  output  results/40-bid-experiment/report.txt: per arm races, wins, win rate with a 95 % Wilson interval,
          NET won (live) -> which level keeps the most NET per race

Labels: wins OBSERVED (live) or ESTIMATED (dry-run) · intervals = binomial (Wilson 95 %) · small n = wide: read them
Run:    python3 tools/bid_experiment.py [--levels 100,300,600,1000]     (offline, no keys)   make research-bidx
"""
import argparse
import csv
import glob
import json
import math
import os
import sys
from collections import defaultdict

OUT = []


def say(s=""):
    print(s)
    OUT.append(s)


def fnv1a(s):
    """FNV-1a 32 bit (offset 2166136261, prime 16777619). Pure: tested against the Go numbers."""
    h = 2166136261
    for c in s.encode():
        h ^= c
        h = (h * 16777619) & 0xFFFFFFFF
    return h


def arm_of(user, n):
    return 0 if n <= 1 else fnv1a(user.lower()) % n


def wilson(wins, n, z=1.96):
    """95 % Wilson score interval of a win rate. Pure: tested."""
    if n == 0:
        return 0.0, 0.0
    p = wins / n
    d = 1 + z * z / n
    c = (p + z * z / (2 * n)) / d
    h = z * math.sqrt(p * (1 - p) / n + z * z / (4 * n * n)) / d
    return max(0.0, c - h), min(1.0, c + h)


def user_of_race(key):
    """races.csv key = '<market 10 chars>:<0x user>' -> user."""
    return key.rsplit(":", 1)[-1].lower()


def user_of_plan(key):
    """plan / ledger key 'v:<market>:<user>:r<N>' -> user ('' if not a waiting plan)."""
    p = key.split(":")
    return p[2].lower() if len(p) >= 4 and p[0] == "v" else ""


def tally(rows, levels, ours, fees):
    """Per arm: [races, wins]. live wins: tx in `ours`; else dry-run wins from fees (our tip >= winner fee).
    SVR races are dropped when fees know them. Pure: tested."""
    out = defaultdict(lambda: [0, 0])
    for r in rows:
        if r.get("race") != "in-time-waiting":
            continue
        f = fees.get(r.get("tx"), {})
        if f.get("cls") == "SVR":
            continue
        a = arm_of(user_of_race(r.get("key", "")), len(levels))
        if ours:
            won = r.get("tx", "").lower() in ours
        else:
            if f.get("prio_wei") in (None, ""):
                continue
            won = int(r.get("our_tip_wei") or 0) >= int(f["prio_wei"])
        out[a][0] += 1
        out[a][1] += won
    return dict(out)


def levels_from(path):
    try:
        with open(path) as fh:
            return [int(x) for x in json.load(fh).get("m1", {}).get("bid_waiting_levels_bps", [])]
    except (OSError, ValueError):
        return []


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    xs = sorted(glob.glob("results/10-detect-live/detect_*_races.csv"), key=os.path.getmtime)
    ap.add_argument("--races", default=xs[-1] if xs else None)
    ap.add_argument("--levels", help="comma list of bps (default: bid_waiting_levels_bps of --modules-config)")
    ap.add_argument("--modules-config", default="config/base_modules_w6.json")
    ap.add_argument("--ledger", default="data/pnl_base.csv")
    ap.add_argument("--out-dir", default="results/40-bid-experiment")
    a = ap.parse_args()
    levels = [int(x) for x in a.levels.split(",")] if a.levels else levels_from(a.modules_config)
    if len(levels) < 2:
        sys.exit("no experiment: set bid_waiting_levels_bps (2..8 levels) in the modules config or pass --levels")
    if not a.races or not os.path.exists(a.races):
        sys.exit("no races.csv yet")
    with open(a.races) as fh:
        rows = list(csv.DictReader(fh))
    fees = {}
    fp = a.races.replace("_races.csv", "_winner_fees.csv")
    if os.path.exists(fp):
        with open(fp) as fh:
            fees = {r["tx"]: r for r in csv.DictReader(fh)}
    ours, net = set(), defaultdict(int)
    if os.path.exists(a.ledger):
        with open(a.ledger) as fh:
            for r in csv.DictReader(fh):
                if r.get("status") == "landed":
                    ours.add(r["hash"].lower())
                u = user_of_plan(r.get("key", ""))
                if u:
                    net[arm_of(u, len(levels))] += int(r.get("net_cents") or 0)
    mode = "LIVE (wins = our landed txs)" if ours else "DRY-RUN (wins = our tip >= the winner's fee, ESTIMATED)"
    t = tally(rows, levels, ours, fees)
    say(f"X2 BID EXPERIMENT - {mode} · levels {levels} bps · {a.races}")
    say("arm  level    races   wins   win rate   95 % interval     NET won    NET / race")
    for i, lv in enumerate(levels):
        n, w = t.get(i, [0, 0])
        lo, hi = wilson(w, n)
        nr = net.get(i, 0)
        say(f"{i:3d}  {lv / 100:5g} %  {n:6d} {w:6d}   {100 * w / n if n else 0:6.1f} %   {100 * lo:5.1f} .. {100 * hi:5.1f} %"
            f"   {'$' + format(nr / 100, ',.0f'):>9s}   {'$' + format(nr / 100 / n, ',.2f') if n else '-':>9s}")
    say("\nREAD  the best level = most NET per race (not the most wins); intervals that overlap = no proven difference yet")
    say("      keep the level list fixed until each arm has >= 30 races; then set bid_waiting_share_bps to the best level")
    os.makedirs(a.out_dir, exist_ok=True)
    with open(os.path.join(a.out_dir, "report.txt"), "w") as fh:
        fh.write("\n".join(OUT) + "\n")
    print(f"\nsaved {a.out_dir}/report.txt")


if __name__ == "__main__":
    main()
