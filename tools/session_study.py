#!/usr/bin/env python3
"""
SESSIONS - which hours of the day carry the liquidation money (Asia / London / New York, weekend)?
Offline: reads the Stage 1 liquidation history already on disk. No RPC, no keys.
  input     results/04-stage1-lending/**/liqs.csv (verified rows only, svr_multi.load_liqs)
  sessions  UTC: ASIA 00:00-07:00 · LONDON 07:00-13:30 · NEW YORK 13:30-21:00 (US stocks open 13:30) · LATE 21-24
            and WEEKEND (Sat + Sun UTC) vs WEEKDAY
  measure   share of time vs share of the GROSS bonus $ -> lift = $ share / time share (1.0 = like any hour)
            robust views (crash days dominate): (a) without the top 2 days, (b) per-day median share of each session
  output    results/45-sessions/report.txt + hours.csv (GROSS $ per UTC hour of day)
Labels: bonus $ GROSS (Stage 1, EXACT oracle prices) · lift ESTIMATED (few big days: read the robust views too)
Use:    ops only (no deploys / restarts in the money hours; compare runs from the same session) -
        the bot is always on, never "run only in NY hours"
Run:    python3 tools/session_study.py      (make research-sessions)
"""
import argparse
import csv
import datetime as dt
import glob
import os
import statistics
import sys
from collections import defaultdict

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import svr_multi as sm  # noqa: E402

OUT = []

# (name, start minute, end minute) of the UTC day
SESSIONS = [("ASIA", 0, 420), ("LONDON", 420, 810), ("NEW YORK", 810, 1260), ("LATE", 1260, 1440)]


def say(s=""):
    print(s)
    OUT.append(s)


def session_of(ts):
    """UTC session name of a unix time. Pure: tested."""
    t = dt.datetime.fromtimestamp(ts, dt.timezone.utc)
    m = t.hour * 60 + t.minute
    for name, a, b in SESSIONS:
        if a <= m < b:
            return name
    return SESSIONS[-1][0]


def is_weekend(ts):
    return dt.datetime.fromtimestamp(ts, dt.timezone.utc).weekday() >= 5


def day_of(ts):
    return dt.datetime.fromtimestamp(ts, dt.timezone.utc).strftime("%Y-%m-%d")


def shares(rows):
    """GROSS $ per session + per weekend flag, and the share of TIME each one covers. Pure: tested."""
    usd = defaultdict(float)
    wk = defaultdict(float)
    for r in rows:
        v = r["bonus_usd"] or 0.0
        usd[session_of(r["ts"])] += v
        wk["WEEKEND" if is_weekend(r["ts"]) else "WEEKDAY"] += v
    time_share = {n: (b - a) / 1440 for n, a, b in SESSIONS}
    time_share.update({"WEEKEND": 2 / 7, "WEEKDAY": 5 / 7})
    return usd, wk, time_share


def lifts(usd, time_share):
    """{name: ($ share, time share, lift)}. Pure: tested."""
    tot = sum(usd.values())
    out = {}
    for n, v in usd.items():
        s = v / tot if tot else 0.0
        t = time_share[n]
        out[n] = (s, t, s / t if t else 0.0)
    return out


def per_day_median(rows):
    """For each day with $: the share of its $ in each session; the median over days (crash days weigh 1). Tested."""
    by_day = defaultdict(lambda: defaultdict(float))
    for r in rows:
        by_day[day_of(r["ts"])][session_of(r["ts"])] += r["bonus_usd"] or 0.0
    out = {}
    for n, _, _ in SESSIONS:
        vals = [d[n] / sum(d.values()) for d in by_day.values() if sum(d.values()) > 0]
        out[n] = statistics.median(vals) if vals else 0.0
    return out, len(by_day)


def without_top_days(rows, k=2):
    by_day = defaultdict(float)
    for r in rows:
        by_day[day_of(r["ts"])] += r["bonus_usd"] or 0.0
    top = set(d for d, _ in sorted(by_day.items(), key=lambda kv: -kv[1])[:k])
    tot = sum(by_day.values()) or 1e-9
    return [r for r in rows if day_of(r["ts"]) not in top], sum(by_day[d] for d in top) / tot, sorted(top)


def hours(rows):
    usd = [0.0] * 24
    n = [0] * 24
    for r in rows:
        h = dt.datetime.fromtimestamp(r["ts"], dt.timezone.utc).hour
        usd[h] += r["bonus_usd"] or 0.0
        n[h] += 1
    return usd, n


def table(title, rows):
    usd, wk, ts = shares(rows)
    say(f"\n{title}: {len(rows)} liquidations · GROSS ${sum(usd.values()):,.0f}")
    say(f"   {'session (UTC)':<16} {'$ share':>8} {'time':>6} {'lift':>6}")
    for n, _, _ in SESSIONS:
        s, t, l = lifts(usd, ts).get(n, (0.0, ts[n], 0.0))
        say(f"   {n:<16} {100 * s:7.1f}% {100 * t:5.1f}% {l:6.2f}")
    for n in ("WEEKDAY", "WEEKEND"):
        s, t, l = lifts(wk, ts).get(n, (0.0, ts[n], 0.0))
        say(f"   {n:<16} {100 * s:7.1f}% {100 * t:5.1f}% {l:6.2f}")


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--liqs", default=sm.DEFAULT_GLOB, help="Stage 1 liqs.csv glob")
    ap.add_argument("--out-dir", default="results/45-sessions")
    a = ap.parse_args()
    paths = glob.glob(a.liqs, recursive=True)
    if not paths:
        sys.exit(f"no liqs.csv under {a.liqs}: run Stage 1 first (make research-quick)")
    rows = [r for r in sm.load_liqs(paths) if r["ts"] > 0]
    if not rows:
        sys.exit("no verified liquidations with a timestamp")
    say(f"SESSIONS - {len(rows)} verified liquidations in {len(paths)} files ({day_of(min(r['ts'] for r in rows))} .. "
        f"{day_of(max(r['ts'] for r in rows))})")
    say("GROSS bonus $ (Stage 1) · lift 1.0 = like any other hour · > 1 = more money than its share of time")
    table("ALL CHAINS", rows)
    rest, top_share, top_days = without_top_days(rows)
    table(f"WITHOUT THE TOP 2 DAYS ({', '.join(top_days)} = {100 * top_share:.0f}% of $)", rest)
    med, ndays = per_day_median(rows)
    say(f"\nPER-DAY MEDIAN share of a day's $ ({ndays} days; each day weighs 1, so one crash cannot decide it)")
    for n, a0, b0 in SESSIONS:
        say(f"   {n:<16} {100 * med[n]:7.1f}%   (time share {100 * (b0 - a0) / 1440:4.1f}%)")
    by_chain = defaultdict(list)
    for r in rows:
        by_chain[r["chain"]].append(r)
    for c in sorted(by_chain, key=lambda c: -sum(r["bonus_usd"] or 0 for r in by_chain[c]))[:3]:
        table(c, by_chain[c])
    usd, n = hours(rows)
    tot = sum(usd) or 1e-9
    say("\nHOUR OF DAY (UTC, all chains)")
    for h in range(24):
        bar = "█" * int(round(60 * usd[h] / tot))
        say(f"   {h:02d}:00  {100 * usd[h] / tot:5.1f}%  {n[h]:>5}  {bar}")
    say("\nREAD")
    say("  NY lift > 1 in ALL views          -> NY hours really carry more $: never deploy / restart then; compare runs")
    say("                                       from the same session")
    say("  lift > 1 only with the top days   -> a few crashes happened in those hours (no pattern yet)")
    say("  ~1 everywhere                     -> money is spread over the day: uptime matters, not the clock")
    os.makedirs(a.out_dir, exist_ok=True)
    with open(os.path.join(a.out_dir, "report.txt"), "w") as fh:
        fh.write("\n".join(OUT) + "\n")
    with open(os.path.join(a.out_dir, "hours.csv"), "w", newline="") as fh:
        w = csv.writer(fh)
        w.writerow(["hour_utc", "gross_usd", "liqs", "share"])
        for h in range(24):
            w.writerow([h, f"{usd[h]:.2f}", n[h], f"{usd[h] / tot:.4f}"])
    say(f"\nsaved {a.out_dir}/report.txt + hours.csv")


if __name__ == "__main__":
    main()
