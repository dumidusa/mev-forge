#!/usr/bin/env python3
"""
Strategy sprint 1, step 2 - ONE report: where can the liquidation module (M1) earn, and the cheap niches.

  input    Stage 1 liqs.csv files (verified prices only) + results/25-strategies/svr_multi.csv (svr_multi.py)
  per chain x protocol
           GROSS $/30d (all bots, EXACT bonus) · SVR share (OBSERVED on the biggest txs) · PUBLIC GROSS
           est. NET for us = PUBLIC GROSS x capture x keep x (1 - bribe)
             capture = average share of bots #2-#10 (ESTIMATED, the Stage 1 "est. you" rule)
             keep    = 0.80 NET / GROSS after the DEX sale (OBSERVED in W3.5 on Base cbXRP; ASSUMED elsewhere)
             bribe   = share of the PUBLIC winners' bonus paid to the builder (priority fee + coinbase transfers,
                       OBSERVED on the biggest txs by svr_multi.py; '?' = not measured -> 0, too high)
           bots, leader share, p10 / median / p90 per liquidation, best month share (concentration flag > 50 %)
           verdict (CLAUDE.md §6): >= $2k focus · $500-2k add-on · < $500 park
  niches   R15 long-tail: venues with >= $500/30d GROSS and <= 3 bots
           R17 cross-chain borrowers: same borrower liquidated on >= 2 chains
           R18 dust: liquidations with GROSS < $5 (one batched tx could take many)
  output   results/25-strategies/strategy_report.txt + strategy_rows.csv

Period per chain = first to last liquidation in the data (ASSUMED; a quiet start/end makes $/30d a bit high).
Run:   python3 tools/strategy_report.py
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

KEEP = 0.80          # NET / GROSS after the DEX sale: W3.5 fork replay, 32 real liquidations (OBSERVED on Base)
DUST_USD = 5.0       # below this a single liquidation rarely pays its own tx (ASSUMED)
FOCUS, ADDON = 2000.0, 500.0   # CLAUDE.md §6


def month(ts):
    return dt.datetime.fromtimestamp(ts, dt.timezone.utc).strftime("%Y-%m") if ts else "unknown"


def pct(v, p):
    if not v:
        return 0.0
    v = sorted(v)
    i = min(len(v) - 1, max(0, int(round(p / 100 * (len(v) - 1)))))
    return v[i]


def read_classes(path):
    """svr_multi.csv rows (one per classified tx); [] if missing."""
    if not os.path.exists(path):
        return []
    rows = []
    with open(path) as fh:
        for r in csv.DictReader(fh):
            r["bonus_usd"] = sm.num(r.get("bonus_usd"))
            rows.append(r)
    return rows


def load_svr(path):
    """{(chain, protocol): (OEV-auction share, bribe share or None)} of the sampled $; missing = unknown (flagged)."""
    return {(s["chain"], s["protocol"]): (s["svr_share"], s.get("bribe_share")) for s in sm.summarize(read_classes(path), [])}


def pull_winners(classes, rows):
    """I4: per (chain, protocol) the PULL_SELF txs (winner pushed a Pyth price in its own tx): $, txs, distinct
    winning bots, leader share - who already races on pull oracles (OBSERVED on the sampled biggest txs)."""
    bot_of = {(r["chain"], r["tx"].lower()): r.get("bot", "") for r in rows}
    agg = defaultdict(lambda: defaultdict(float))
    for c in classes:
        if c.get("cls") == "PULL_SELF":
            agg[(c["chain"], c["protocol"])][bot_of.get((c["chain"], c["tx"].lower()), "?")] += c["bonus_usd"]
    out = []
    for k, by in agg.items():
        tot = sum(by.values())
        out.append(dict(chain=k[0], protocol=k[1], usd=round(tot), bots=len(by),
                        leader=round(max(by.values()) / tot, 3) if tot > 0 else 0.0))
    return sorted(out, key=lambda r: -r["usd"])


def verdict(net):
    return "FOCUS" if net >= FOCUS else "add-on" if net >= ADDON else "park"


def chain_days(rows):
    span = defaultdict(lambda: [None, None])
    for r in rows:
        s = span[r["chain"]]
        s[0] = r["ts"] if s[0] is None else min(s[0], r["ts"])
        s[1] = r["ts"] if s[1] is None else max(s[1], r["ts"])
    return {c: max((b - a) / 86400, 1.0) for c, (a, b) in span.items()}


def rows_by_market(rows, svr, days):
    groups = defaultdict(list)
    for r in rows:
        groups[(r["chain"], r.get("protocol", ""))].append(r)
    out = []
    for (chain, proto), es in groups.items():
        scale = 30 / days[chain]
        by_bot, months = defaultdict(float), defaultdict(float)
        for e in es:
            by_bot[e.get("bot", "")] += e["bonus_usd"]
            months[month(e["ts"])] += e["bonus_usd"]
        ranked = sorted(by_bot.values(), reverse=True)
        total = sum(ranked)
        rest = ranked[1:10]
        capture = (sum(rest) / len(rest) / total) if rest and total > 0 else 0.0
        share, bribe = svr.get((chain, proto), (None, None))
        public = total * scale * (1 - (share or 0.0))
        net = public * capture * KEEP * (1 - (bribe or 0.0))
        b = [e["bonus_usd"] for e in es]
        out.append(dict(chain=chain, protocol=proto, liqs=len(es), gross_30d=round(total * scale),
                        svr_share=share, public_30d=round(public), bribe_share=bribe, bots=len(by_bot),
                        leader=round(ranked[0] / total, 3) if total > 0 else 0.0, capture=round(capture, 4),
                        net_us_30d=round(net), p10=round(pct(b, 10), 2), median=round(statistics.median(b), 2) if b else 0,
                        p90=round(pct(b, 90), 2), best_month_share=round(max(months.values()) / total, 3) if total > 0 else 0.0,
                        verdict=verdict(net)))
    return sorted(out, key=lambda r: -r["net_us_30d"])


def long_tail(rows, days, min_usd=500.0, max_bots=3):
    groups = defaultdict(list)
    for r in rows:
        groups[(r["chain"], r.get("protocol", ""), r.get("venue", ""))].append(r)
    out = []
    for (c, p, v), es in groups.items():
        g = sum(e["bonus_usd"] for e in es) * 30 / days[c]
        bots = len({e.get("bot", "") for e in es})
        if g >= min_usd and bots <= max_bots:
            out.append(dict(chain=c, protocol=p, venue=v, gross_30d=round(g), bots=bots, liqs=len(es)))
    return sorted(out, key=lambda r: -r["gross_30d"])


def cross_chain(rows):
    """Borrowers liquidated on >= 2 chains: (number, their GROSS $, median hours between the first liq on
    one chain and the next liq on another)."""
    by = defaultdict(list)
    for r in rows:
        b = r.get("borrower", "").lower()
        if b and b != "0x" + "0" * 40:
            by[b].append(r)
    multi, usd, gaps = 0, 0.0, []
    for b, es in by.items():
        if len({e["chain"] for e in es}) < 2:
            continue
        multi += 1
        usd += sum(e["bonus_usd"] for e in es)
        es = sorted(es, key=lambda e: e["ts"])
        for x, y in zip(es, es[1:]):
            if x["chain"] != y["chain"]:
                gaps.append((y["ts"] - x["ts"]) / 3600)
    return multi, round(usd), round(statistics.median(gaps), 1) if gaps else None


def dust(rows, days):
    out = defaultdict(lambda: [0, 0.0])
    for r in rows:
        if 0 < r["bonus_usd"] < DUST_USD:
            o = out[r["chain"]]
            o[0] += 1
            o[1] += r["bonus_usd"]
    return {c: (round(n * 30 / days[c]), round(u * 30 / days[c])) for c, (n, u) in out.items()}


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--liqs", default=sm.DEFAULT_GLOB)
    ap.add_argument("--svr", default=os.path.join(sm.OUT_DIR, "svr_multi.csv"))
    ap.add_argument("--out-dir", default=sm.OUT_DIR)
    a = ap.parse_args()
    paths = glob.glob(a.liqs, recursive=True)
    if not paths:
        sys.exit(f"no Stage 1 files at {a.liqs}")
    rows = sm.load_liqs(paths)
    svr = load_svr(a.svr)
    days = chain_days(rows)
    mk = rows_by_market(rows, svr, days)
    L = ["STRATEGY SPRINT 1 - liquidation module (M1) per chain x protocol, $ per 30 days",
         f"GROSS = all bots (EXACT bonus) · OEV = auction share: Chainlink SVR + Atlas (RedStone Atom) + API3 (OBSERVED on the biggest txs) · PUBLIC = GROSS - OEV",
         f"NET us = PUBLIC x capture (avg share of bots #2-#10, ESTIMATED) x {KEEP:.2f} kept after the DEX sale (W3.5, ASSUMED off Base)"
         " x (1 - bribe to the builder, OBSERVED)",
         "",
         f"{'chain':10} {'protocol':8} {'liqs':>6} {'GROSS':>9} {'OEV':>5} {'PUBLIC':>9} {'bribe':>6} {'bots':>5} {'leader':>6} "
         f"{'capture':>8} {'NET us':>8} {'p10':>8} {'median':>8} {'p90':>9} {'1 month':>7}  verdict"]
    for r in mk:
        s = "  ?" if r["svr_share"] is None else f"{100 * r['svr_share']:3.0f}%"
        br = "?" if r["bribe_share"] is None else f"{100 * r['bribe_share']:.0f}%"
        flag = " ⚠" if r["best_month_share"] > 0.5 else ""
        L.append(f"{r['chain']:10} {r['protocol']:8} {r['liqs']:6d} {r['gross_30d']:9,d} {s:>5} {r['public_30d']:9,d} {br:>6} "
                 f"{r['bots']:5d} {100 * r['leader']:5.0f}% {100 * r['capture']:7.1f}% {r['net_us_30d']:8,d} "
                 f"{r['p10']:8,.2f} {r['median']:8,.2f} {r['p90']:9,.2f} {100 * r['best_month_share']:6.0f}%{flag}  {r['verdict']}")
    tot = defaultdict(int)
    for r in mk:
        tot[r["chain"]] += r["net_us_30d"]
    L += ["", "NET us per chain (all protocols) and M1 total:"]
    for c, v in sorted(tot.items(), key=lambda x: -x[1]):
        L.append(f"  {c:10} {v:9,d}  {verdict(v)}")
    m1 = sum(tot.values())
    L.append(f"  {'M1 total':10} {m1:9,d}  {'>= $10k: YES' if m1 >= 10000 else '>= $10k: NO'}")
    top = max(tot.values()) if tot else 0
    if m1 > 0 and top / m1 > 0.5:
        L.append(f"  ⚠ concentration: one chain = {100 * top / m1:.0f}% of M1 (RULE 2a: > 80 % = add the next chain)")
    pw = pull_winners(read_classes(a.svr), rows)
    L += ["", "I4 PULL-ORACLE RACES (winner pushed a Pyth price inside its own liquidation tx; sampled biggest txs, OBSERVED):"]
    L += [f"  {r['chain']:10} {r['protocol']:8} ${r['usd']:>9,} sampled  {r['bots']:3d} winning bots  leader {100 * r['leader']:3.0f}%"
          for r in pw] or ["  none seen"]
    L += ["  (the full OEV / PULL split per market is in svr_multi.txt)"]
    L += ["", "NICHES",
          "R15 long-tail venues (>= $500/30d GROSS, <= 3 bots):"]
    lt = long_tail(rows, days)
    L += [f"  {r['chain']:10} {r['protocol']:8} {r['venue'][:42]:42} {r['gross_30d']:8,d} GROSS  {r['bots']} bots  {r['liqs']} liqs"
          for r in lt[:15]] or ["  none"]
    n, usd, gap = cross_chain(rows)
    L.append(f"R17 cross-chain borrowers: {n} borrowers liquidated on >= 2 chains, ${usd:,} GROSS together, "
             f"median {gap} h between liqs on different chains" if n else "R17 cross-chain borrowers: none")
    L.append(f"R18 dust (< ${DUST_USD:.0f} each), per 30 days:")
    L += [f"  {c:10} {k:7,d} liqs  ${u:,} GROSS" for c, (k, u) in sorted(dust(rows, days).items(), key=lambda x: -x[1][1])] or ["  none"]
    if not svr:
        L.append("\n⚠ no svr_multi.csv: SVR share unknown ('?') -> PUBLIC = GROSS (too high). Run tools/svr_multi.py first.")
    os.makedirs(a.out_dir, exist_ok=True)
    with open(os.path.join(a.out_dir, "strategy_report.txt"), "w") as fh:
        fh.write("\n".join(L) + "\n")
    with open(os.path.join(a.out_dir, "strategy_rows.csv"), "w", newline="") as fh:
        w = csv.DictWriter(fh, fieldnames=list(mk[0].keys()) if mk else ["chain"])
        w.writeheader()
        w.writerows(mk)
    print("\n".join(L))
    print(f"\nsaved {a.out_dir}/strategy_report.txt + strategy_rows.csv")


if __name__ == "__main__":
    main()
