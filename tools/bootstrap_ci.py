#!/usr/bin/env python3
"""
X7 - CONFIDENCE INTERVALS for "$ per month": how sure are our monthly numbers? (Discovery Report D11)

Our estimates are a sum over heavy-tailed days (top 2 days = 48 % of 99 days, OBSERVED) or one day x 30. A point
number hides that. This resamples whole BLOCKS of days with replacement (a moving-block bootstrap: crash clusters
stay together) and reports the 30-day total as median and 80 % / 95 % intervals.

  input   Stage 1 liqs.csv on disk (verified rows, svr_multi.load_liqs) - GROSS bonus per UTC day, $0 days kept
  method  block length --block days (3), 30 days per draw, --draws (5,000), fixed seed (reproducible)
  output  results/39-bootstrap-ci/report.txt + ci.csv   (per chain and the top markets)

Labels: daily $ EXACT (Stage 1 GROSS, all bots, not "us") · intervals ESTIMATED (assume the next month looks like
        a random mix of the past days; a new regime - e.g. more SVR - is not in the data)
Run:    python3 tools/bootstrap_ci.py            (offline, no keys)    make research-ci
"""
import argparse
import csv
import glob
import os
import random
import sys
from collections import defaultdict

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import svr_multi as sm  # noqa: E402

OUT = []


def say(s=""):
    print(s)
    OUT.append(s)


def daily(rows, key=lambda r: "all"):
    """{group: [$ per day]} over the WHOLE span of the data (days with nothing = 0). Pure: tested."""
    if not rows:
        return {}, 0
    d0 = min(r["ts"] for r in rows) // 86400
    n = max(r["ts"] for r in rows) // 86400 - d0 + 1
    out = defaultdict(lambda: [0.0] * n)
    for r in rows:
        out[key(r)][r["ts"] // 86400 - d0] += r["bonus_usd"] or 0.0
    return dict(out), n


def block_draw(days, horizon, block, rnd):
    """One bootstrap total of `horizon` days made of random blocks of `block` consecutive days (wrapping).
    Pure given rnd: tested."""
    n = len(days)
    total, got = 0.0, 0
    while got < horizon:
        start = rnd.randrange(n)
        for k in range(min(block, horizon - got)):
            total += days[(start + k) % n]
        got += min(block, horizon - got)
    return total


def quantile(xs, q):
    xs = sorted(xs)
    if not xs:
        return 0.0
    i = q * (len(xs) - 1)
    lo = int(i)
    hi = min(lo + 1, len(xs) - 1)
    return xs[lo] + (xs[hi] - xs[lo]) * (i - lo)


def interval(days, horizon=30, block=3, draws=5000, seed=7):
    """-> dict(point = mean x horizon, median, p10, p90, p2_5, p97_5, top_day_share). Pure: tested."""
    rnd = random.Random(seed)
    tot = [block_draw(days, horizon, block, rnd) for _ in range(draws)]
    s = sum(days)
    return dict(point=s / len(days) * horizon if days else 0.0, median=quantile(tot, .5), p10=quantile(tot, .1),
                p90=quantile(tot, .9), p2_5=quantile(tot, .025), p97_5=quantile(tot, .975),
                top_day_share=(max(days) / s) if s > 0 else 0.0)


def fmt(x):
    return f"${x:,.0f}"


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--liqs", default=sm.DEFAULT_GLOB)
    ap.add_argument("--block", type=int, default=3, help="days per block (keeps crash clusters together)")
    ap.add_argument("--draws", type=int, default=5000)
    ap.add_argument("--top-markets", type=int, default=8)
    ap.add_argument("--out-dir", default="results/39-bootstrap-ci")
    a = ap.parse_args()
    paths = glob.glob(a.liqs, recursive=True)
    if not paths:
        sys.exit(f"no liqs.csv under {a.liqs}: run Stage 1 first")
    rows = [r for r in sm.load_liqs(paths) if r["ts"] > 0]
    say(f"X7 BOOTSTRAP CI - {len(rows)} verified liquidations, {len(paths)} files · block {a.block} days · "
        f"{a.draws:,} draws · 30-day totals of GROSS bonus (all bots, EXACT per day; intervals ESTIMATED)")
    say("\ngroup                                   days   point (mean x30)    median     80 % interval            95 % interval        top day")
    out = []

    def show(name, days):
        if not days or sum(days) <= 0:
            return
        c = interval(days, 30, a.block, a.draws)
        say(f"{name:38s} {len(days):5d}   {fmt(c['point']):>14s}   {fmt(c['median']):>10s}   "
            f"{fmt(c['p10']):>9s} .. {fmt(c['p90']):<10s}   {fmt(c['p2_5']):>9s} .. {fmt(c['p97_5']):<10s} {100 * c['top_day_share']:5.1f} %")
        if c["median"] < 0.6 * c["point"]:
            say(f"{'':38s} ⚠ median far below the mean: a few big days carry the number")
        out.append(dict(group=name, days=len(days), **{k: round(v, 2) for k, v in c.items()}))

    by_chain, _ = daily(rows, key=lambda r: r["chain"])
    for ch in sorted(by_chain, key=lambda c: -sum(by_chain[c])):
        show(ch, by_chain[ch])
    by_market, _ = daily(rows, key=lambda r: f"{r['chain']} {r.get('protocol', '')} {r.get('pair', '')}")
    say("")
    for mk in sorted(by_market, key=lambda m: -sum(by_market[m]))[:a.top_markets]:
        show(mk[:38], by_market[mk])
    say("\nREAD")
    say("  decide on the LOWER end (p10), not the point: if p10 of a market is below the RULE 3 line ($500/month for us,")
    say("  i.e. far more for all bots) the market is not dependable; a wide interval = one crash made the number")
    say("  these are ALL-BOT GROSS totals: our share (X2) and SVR (R2b) still come off before anything is ours")
    os.makedirs(a.out_dir, exist_ok=True)
    with open(os.path.join(a.out_dir, "report.txt"), "w") as fh:
        fh.write("\n".join(OUT) + "\n")
    if out:
        with open(os.path.join(a.out_dir, "ci.csv"), "w", newline="") as fh:
            w = csv.DictWriter(fh, fieldnames=list(out[0]))
            w.writeheader()
            w.writerows(out)
    print(f"\nsaved {a.out_dir}/report.txt + ci.csv")


if __name__ == "__main__":
    main()
