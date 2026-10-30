#!/usr/bin/env python3
"""
NEWS DAYS - do scheduled US macro releases (FOMC, CPI, jobs report) bring more liquidation money?

Offline: reads the Stage 1 liquidation history already on disk + a calendar file. No RPC, no keys.

  input     results/04-stage1-lending/**/liqs.csv (verified rows only, svr_multi.load_liqs)
            config/us_macro_events.json (UTC times; 'covers' = where the list is complete)
  window    an event "owns" the W hours after its release (W = 6 and 24)
  measure   share of the time inside news windows vs share of the GROSS bonus $ inside them
            lift = ($ per news hour) / ($ per normal hour)   (1.0 = no difference)
  test      the same lift for 2,000 random shifts of the whole calendar (spacing kept) ->
            p = how often chance gives a lift this high (small p = the news effect is real)
  output    results/36-news-days/report.txt + days.csv (GROSS $ per UTC day, tagged)

Labels: bonus $ GROSS (Stage 1, EXACT oracle prices) · event times from secondary calendars (see the json)
        · lift + p ESTIMATED (few events: read p, not only the lift)
Run:    python3 tools/news_days.py           (make research-news)
"""
import argparse
import csv
import datetime as dt
import glob
import json
import os
import random
import statistics
import sys
from collections import defaultdict

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import svr_multi as sm  # noqa: E402

OUT = []


def say(s=""):
    print(s)
    OUT.append(s)


def parse_utc(s):
    return int(dt.datetime.strptime(s, "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=dt.timezone.utc).timestamp())


def load_calendar(path):
    with open(path) as fh:
        d = json.load(fh)
    lo, hi = (parse_utc(x) for x in d["covers"])
    return lo, hi, [(e["type"], parse_utc(e["utc"])) for e in d["events"]]


def hourly(rows, lo_h, hi_h):
    """GROSS $ per hour index in [lo_h, hi_h). Pure: tested."""
    usd = [0.0] * (hi_h - lo_h)
    for r in rows:
        h = r["ts"] // 3600
        if lo_h <= h < hi_h:
            usd[h - lo_h] += r["bonus_usd"] or 0.0
    return usd


def news_hours(event_hours, w, n):
    """Hour offsets 0..n-1 inside [e, e+w) of any event (offsets already relative to the start). Pure: tested."""
    s = set()
    for e in event_hours:
        for k in range(e, e + w):
            if 0 <= k < n:
                s.add(k)
    return s


def lift(usd, hrs):
    """(news $ / news hours) / (other $ / other hours); None if one side is empty or has $0. Pure: tested."""
    n = len(usd)
    if not hrs or len(hrs) == n:
        return None
    news = sum(usd[k] for k in hrs)
    rest = sum(usd) - news
    if rest <= 0:
        return None
    return (news / len(hrs)) / (rest / (n - len(hrs)))


def top_event_share(usd, event_hours, w):
    """Biggest single event window's $ / all news $ (0 if no news $). Pure: tested."""
    per = [sum(usd[k] for k in news_hours([e], w, len(usd))) for e in event_hours]
    tot = sum(usd[k] for k in news_hours(event_hours, w, len(usd)))
    return max(per) / tot if per and tot > 0 else 0.0


def day_series(rows, t0, t1):
    """GROSS $ per UTC day from t0's day to (t1-1)'s day, $0 days included -> (list, first day number). Pure: tested."""
    d0 = t0 // 86400
    usd = [0.0] * ((t1 - 1) // 86400 - d0 + 1)
    for r in rows:
        k = r["ts"] // 86400 - d0
        if 0 <= k < len(usd):
            usd[k] += r["bonus_usd"] or 0.0
    return usd, d0


def news_day_idx(event_ts, d0, n):
    """Day offsets a release touches: its UTC day + the day its 24 h window ends in. Pure: tested."""
    s = set()
    for ts in event_ts:
        for d in (ts // 86400, (ts + 23 * 3600) // 86400):
            if 0 <= d - d0 < n:
                s.add(d - d0)
    return s


def median_test(usd, idx):
    """median $ of release days / median $ of other days, and p = share of ALL circular day-shifts of the calendar
    (spacing kept) with a ratio >= observed. Exact enumeration, no randomness. -> (ratio, p, med_news, med_rest)."""
    n = len(usd)

    def meds(ix):
        a = [usd[k] for k in ix]
        b = [usd[k] for k in range(n) if k not in ix]
        if not a or not b:
            return None
        return statistics.median(a), statistics.median(b)

    m = meds(idx)
    if m is None or m[1] <= 0:
        return None, None, None, None
    obs = m[0] / m[1]
    hit = done = 0
    for sh in range(1, n):
        mm = meds({(k + sh) % n for k in idx})
        if mm is None or mm[1] <= 0:
            continue
        done += 1
        hit += mm[0] / mm[1] >= obs
    return obs, (hit / done if done else None), m[0], m[1]


def perm_p(usd, event_hours, w, observed, iters=2000, seed=7):
    """Share of random circular shifts of the whole calendar with a lift >= observed. Pure (seeded): tested."""
    n = len(usd)
    if observed is None or n == 0:
        return None
    rnd, hit, done = random.Random(seed), 0, 0
    for _ in range(iters):
        off = rnd.randrange(n)
        lf = lift(usd, news_hours([(e + off) % n for e in event_hours], w, n))
        if lf is None:
            continue
        done += 1
        hit += lf >= observed
    return hit / done if done else None


def day_of(ts):
    return dt.datetime.fromtimestamp(ts, dt.timezone.utc).strftime("%Y-%m-%d")


def analyse(name, rows, lo, hi, events):
    if not rows:
        say(f"\n== {name}: no liquidations")
        return None
    t0, t1 = max(lo, min(r["ts"] for r in rows)), min(hi, max(r["ts"] for r in rows) + 1)
    lo_h, hi_h = t0 // 3600, (t1 + 3599) // 3600
    usd = hourly(rows, lo_h, hi_h)
    n, total = len(usd), sum(usd)
    evs = [(t, (ts // 3600) - lo_h) for t, ts in events if t0 <= ts < t1]
    say(f"\n== {name}: {day_of(t0)} .. {day_of(t1 - 1)} ({n / 24:.0f} days), GROSS ${total:,.0f}, "
        f"{len(evs)} events in range ({', '.join(f'{k} {v}' for k, v in sorted(_count(evs).items()))})")
    if not evs or total <= 0:
        say("   nothing to compare (no events or $0 in the range)")
        return None
    say("   window   kind   events   time share   $ share   lift (x)   p (chance)")
    res = {}
    for w in (6, 24):
        for kind in ["ALL"] + sorted({t for t, _ in evs}):
            eh = [h for t, h in evs if kind in ("ALL", t)]
            hrs = news_hours(eh, w, n)
            lf = lift(usd, hrs)
            p = perm_p(usd, eh, w, lf)
            share = sum(usd[k] for k in hrs) / total
            res[(w, kind)] = (lf, p)
            say(f"   {w:>4d} h   {kind:5s}  {len(eh):5d}   {100 * len(hrs) / n:9.1f}%   {100 * share:6.1f}%   "
                f"{'-' if lf is None else f'{lf:8.2f}'}   {'-' if p is None else f'{p:8.2f}'}")
            top = top_event_share(usd, eh, w)
            if lf and lf > 1 and len(eh) > 1 and top > 0.5:
                say(f"            ⚠ one event = {100 * top:.0f}% of this news $ (one big day, not a pattern yet)")
    days, d0 = day_series(rows, t0, t1)
    idx = news_day_idx([ts for _, ts in events if t0 <= ts < t1], d0, len(days))
    ratio, p, med_news, med_rest = median_test(days, idx)
    if ratio is not None:
        say(f"   per-day median: release days ${med_news:,.0f} ({len(idx)} d) vs other days ${med_rest:,.0f} "
            f"({len(days) - len(idx)} d) = {ratio:.2f}x · p {p:.2f} (all {len(days) - 1} day-shifts of the calendar)")
    return dict(usd=usd, lo_h=lo_h, evs=evs, res=res, median=(ratio, p))


def _count(evs):
    c = defaultdict(int)
    for t, _ in evs:
        c[t] += 1
    return c


def daily(rows, events, lo, hi):
    """GROSS $ per UTC day in the calendar range + the events whose 24 h window touches that day. Pure: tested."""
    usd, tags = defaultdict(float), defaultdict(set)
    for r in rows:
        if lo <= r["ts"] <= hi:
            usd[day_of(r["ts"])] += r["bonus_usd"] or 0.0
    for t, ts in events:
        for k in (0, 23 * 3600):  # release day + the day the 24 h window ends in
            tags[day_of(ts + k)].add(t)
    return usd, tags


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--liqs", default=sm.DEFAULT_GLOB, help="Stage 1 liqs.csv glob")
    ap.add_argument("--calendar", default="config/us_macro_events.json")
    ap.add_argument("--out-dir", default="results/36-news-days")
    a = ap.parse_args()
    paths = glob.glob(a.liqs, recursive=True)
    if not paths:
        sys.exit(f"no liqs.csv under {a.liqs}: run Stage 1 first (make research-quick)")
    rows = sm.load_liqs(paths)
    lo, hi, events = load_calendar(a.calendar)
    inside = [r for r in rows if lo <= r["ts"] <= hi]
    say(f"NEWS DAYS - {len(rows)} verified liquidations in {len(paths)} files; {len(inside)} inside the calendar "
        f"({day_of(lo)} .. {day_of(hi)}); {len(events)} events (FOMC / CPI / NFP)")
    say("GROSS bonus $ (Stage 1) · lift 1.0 = news hours are like any other hour · p < 0.05 = unlikely by chance")
    if not inside:
        say("\nno liquidations inside the calendar: refresh Stage 1 (FORCE=1 make research-quick) or extend the json")
    by_chain = defaultdict(list)
    for r in inside:
        by_chain[r["chain"]].append(r)
    analyse("ALL CHAINS", inside, lo, hi, events)
    for c in sorted(by_chain, key=lambda c: -sum(r["bonus_usd"] or 0 for r in by_chain[c]))[:3]:
        analyse(c, by_chain[c], lo, hi, events)

    usd, tags = daily(inside, events, lo, hi)
    tot = sum(usd.values()) or 1e-9
    say("\nTOP 10 DAYS (all chains, GROSS)        news?")
    top = sorted(usd.items(), key=lambda kv: -kv[1])[:10]
    for d, v in top:
        say(f"   {d}   ${v:>11,.0f}  {100 * v / tot:5.1f}%   {' + '.join(sorted(tags.get(d, ()))) or '-'}")
    if top and top[0][1] / tot > 0.5:
        say(f"   ⚠ concentration: one day = {100 * top[0][1] / tot:.0f}% of all $ (one crash, not a pattern)")
    say("\nREAD")
    say("  lift > 1 with p < 0.05  -> news windows really carry more $: worth higher caps / ops focus on those days")
    say("  lift ~ 1 or p > 0.2     -> no proof: crashes come from other things (unscheduled news, crypto events)")
    say("  per-day median p < 0.05 -> a TYPICAL release day is busier (small $, steady), even if the crash days are not")
    say("  the bot is always on anyway: this only decides ops (no deploys) and caps, never 'run only on news days'")

    os.makedirs(a.out_dir, exist_ok=True)
    with open(os.path.join(a.out_dir, "report.txt"), "w") as fh:
        fh.write("\n".join(OUT) + "\n")
    with open(os.path.join(a.out_dir, "days.csv"), "w", newline="") as fh:
        w = csv.writer(fh)
        w.writerow(["day", "gross_usd", "events"])
        for d in sorted(usd):
            w.writerow([d, f"{usd[d]:.2f}", " ".join(sorted(tags.get(d, ())))])
    print(f"\nsaved {a.out_dir}/report.txt + days.csv")


if __name__ == "__main__":
    main()
