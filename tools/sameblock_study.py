#!/usr/bin/env python3
"""
R5 / risk 1 - THE SAME-BLOCK RACE on Base Morpho: how are liquidations won, and which part of the
money can each detection method even compete for?

Input: study 02 per-liquidation CSV (tools/base_morpho_deep.py -> deep_liqs.csv). No network.

  class (per liquidation, vs the latest Chainlink update of its market's feeds)
    SAME-NEXT    same block, <= 3 txs after the update   -> the winner was WAITING (pre-sent tx / validity tx)
    SAME-LATER   same block, > 3 txs after               -> a Flashblocks-reactive bot could have had time
    NEXT-BLOCK   1 block after                           -> block-level detection races here
    LATER        2+ blocks after                         -> block-level detection competes well
    NO-UPDATE    no update linked (interest / position change, or feed not tracked)

  "can compete for" (GROSS pie, NOT our share):
    block-level (today's liqbot detect)   LATER + NO-UPDATE (+ NEXT-BLOCK contested)
    + Flashblocks reaction                + SAME-LATER
    + validity tx (Base Cobalt, 2026-09-30) + SAME-NEXT (a priority-fee auction among waiting txs)

Labels: classes, counts, tx gaps OBSERVED (study 02) · bonus $ GROSS, EXACT in loan units, USD ESTIMATED
        (study 02 prices) · gas $ OBSERVED (winner's tx) · "before/after Cobalt" split ASSUMED at 2026-09-30.

Run:    python3 tools/sameblock_study.py                       # finds results/02-base-morpho-deep/deep_liqs.csv
        python3 tools/sameblock_study.py --liqs path/to/deep_liqs.csv
Output: results/11-same-block/sameblock_report.txt
"""
import argparse
import csv
import datetime as dt
import os
import statistics
import sys
from collections import defaultdict

DEFAULT_INPUTS = ["results/02-base-morpho-deep/deep_liqs.csv", "deep_liqs.csv"]
COBALT = "2026-09-30"   # Base Mainnet activation of validity transactions (docs.base.org upgrades/cobalt)
CLASSES = ["SAME-NEXT", "SAME-LATER", "NEXT-BLOCK", "LATER", "NO-UPDATE"]
NEXT_TX_GAP = 3


def num(x, cast=float):
    try:
        return cast(x)
    except (TypeError, ValueError):
        return None


def classify(row):
    """One deep_liqs.csv row -> class name."""
    d = num(row.get("oracle_delay_blocks"), int)
    if d is None:
        return "NO-UPDATE"
    if str(row.get("same_block")) in ("True", "true", "1"):
        g = num(row.get("gap_txs"), int)
        return "SAME-NEXT" if g is not None and g <= NEXT_TX_GAP else "SAME-LATER"
    return "NEXT-BLOCK" if d <= 1 else "LATER"


def pct(xs, p):
    if not xs:
        return None
    s = sorted(xs)
    return s[min(len(s) - 1, int(round(p / 100 * (len(s) - 1))))]


def load(path):
    rows = []
    with open(path) as fh:
        for r in csv.DictReader(fh):
            ts = num(r.get("ts"), int)
            b = num(r.get("bonus_usd"))
            if ts is None or b is None:
                continue
            r["_ts"], r["_bonus"], r["_gas"] = ts, b, num(r.get("gas_usd")) or 0.0
            r["_day"] = dt.datetime.fromtimestamp(ts, dt.timezone.utc).strftime("%Y-%m-%d")
            r["_month"] = r["_day"][:7]
            r["_class"] = classify(r)
            rows.append(r)
    return rows


def summarize(rows, days):
    """Per class: count, GROSS $, $ per 30 d, median / p10 / p90 bonus, winners' gas share of the bonus."""
    out = {}
    tot = sum(r["_bonus"] for r in rows) or 1.0
    for c in CLASSES:
        rs = [r for r in rows if r["_class"] == c]
        bs = [r["_bonus"] for r in rs]
        share = [r["_gas"] / r["_bonus"] for r in rs if r["_bonus"] > 0]
        out[c] = dict(n=len(rs), usd=sum(bs), per30=sum(bs) / max(days, 1e-9) * 30, share=sum(bs) / tot,
                      med=pct(bs, 50), p10=pct(bs, 10), p90=pct(bs, 90),
                      gas_med=pct(share, 50), gas_p90=pct(share, 90))
    return out


def reachable(s):
    """GROSS $/30d each method can compete for (upper bounds of the contestable pie)."""
    block = s["LATER"]["per30"] + s["NO-UPDATE"]["per30"]
    return [("block-level (liqbot detect today)", block, s["NEXT-BLOCK"]["per30"]),
            ("+ Flashblocks reaction", block + s["NEXT-BLOCK"]["per30"] + s["SAME-LATER"]["per30"], 0.0),
            ("+ validity tx (all of it)", sum(v["per30"] for v in s.values()), 0.0)]


def regime_check(rows, liqs_path, say):
    """Same-block share fell to 0 in some months: real change or a data gap? Uses deep_oracle.csv (same
    folder): oracle updates per month (a gap = artifact), switch date, and where the winners sit in the
    block (top of the next block = updates landing at the END of their block)."""
    ora_path = os.path.join(os.path.dirname(liqs_path) or ".", "deep_oracle.csv")
    say("\n== Regime check: did the same-block race really stop, or is it a data gap?")
    same_days = sorted(r["_day"] for r in rows if r["_class"].startswith("SAME"))
    if same_days:
        later = [r for r in rows if r["_day"] > same_days[-1]]
        say(f"   last same-block win: {same_days[-1]} · liquidations after it: {len(later)} "
            f"({money(sum(r['_bonus'] for r in later))} GROSS) - all won 1+ blocks after the update  [OBSERVED]")
    ups = []
    if os.path.exists(ora_path):
        with open(ora_path) as fh:
            for u in csv.DictReader(fh):
                ts, b, ti = num(u.get("ts"), int), num(u.get("block"), int), num(u.get("txi"), int)
                if ts and b is not None:
                    ups.append((b, ti, dt.datetime.fromtimestamp(ts, dt.timezone.utc).strftime("%Y-%m"), u.get("agg", "")))
        per_m = defaultdict(int)
        for _, _, mth, _ in ups:
            per_m[mth] += 1
        say("   oracle updates per month in deep_oracle.csv (a month near 0 = DATA GAP, not a real change):")
        say("   " + "  ".join(f"{k} {v}" for k, v in sorted(per_m.items())))
    else:
        say(f"   ({ora_path} not found: cannot check for an oracle data gap)")
    # where do winners sit? per period: liquidation tx index, and the update's tx index in its block
    upd_txi = defaultdict(list)
    for b, ti, _, _ in ups:
        if ti is not None:
            upd_txi[b].append(ti)
    cut = same_days[-1] if same_days else "9999"
    for label, sel in (("while same-block existed", [r for r in rows if r["_day"] <= cut]),
                       ("after the last same-block win", [r for r in rows if r["_day"] > cut])):
        nb = [r for r in sel if r["_class"] == "NEXT-BLOCK"]
        if not nb:
            say(f"   {label}: no NEXT-BLOCK liquidations")
            continue
        liq_txi = [num(r.get("txi"), int) for r in nb]
        liq_txi = [x for x in liq_txi if x is not None]
        u_txi = [max(upd_txi[num(r["block"], int) - 1]) for r in nb
                 if num(r.get("block"), int) is not None and upd_txi.get(num(r["block"], int) - 1)]
        say(f"   {label}: NEXT-BLOCK winners at tx index p10 {pct(liq_txi, 10)} median {pct(liq_txi, 50)} p90 {pct(liq_txi, 90)} "
            f"· the update in the block before at tx index median {pct(u_txi, 50)} p90 {pct(u_txi, 90)}  [OBSERVED]")
    say("   READ: update index LOW + winners at a LOW index of the next block -> race = 'top of the next block'.")
    say("         update index NOT at the end + winners MID/LATE in the next block -> nobody races the update at all")
    say("         (the spot right after it is empty: a validity tx would take it uncontested) - check the numbers above.")


def money(x):
    return "-" if x is None else f"${x:,.0f}"


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--liqs", help="deep_liqs.csv from tools/base_morpho_deep.py")
    ap.add_argument("--cobalt", default=COBALT, help="split date (validity txs live on Base Mainnet)")
    ap.add_argument("--big-usd", type=float, default=1000.0, help="'big' liquidation threshold (study 02: $1k)")
    ap.add_argument("--out-dir", default="results/11-same-block")
    a = ap.parse_args()

    path = a.liqs or next((p for p in DEFAULT_INPUTS if os.path.exists(p)), None)
    if not path or not os.path.exists(path):
        print("deep_liqs.csv not found. Make it (needs ALCHEMY_KEY + ENVIO_API_TOKEN; the failed-attempt scan = R3):")
        print("  python3 tools/base_morpho_deep.py --start 2025-10-01 --end $(date +%F) --out-dir results/02-base-morpho-deep")
        return 2
    rows = load(path)
    if not rows:
        print(f"{path}: no usable rows")
        return 2
    os.makedirs(a.out_dir, exist_ok=True)
    lines = []
    say = lambda s="": (print(s), lines.append(s))

    t0, t1 = min(r["_ts"] for r in rows), max(r["_ts"] for r in rows)
    days = (t1 - t0) / 86400
    names = sorted({r.get("market", "?") for r in rows})
    say(f"SAME-BLOCK RACE - Base Morpho liquidations from {path}")
    say(f"{len(rows)} liquidations, {dt.datetime.fromtimestamp(t0, dt.timezone.utc):%Y-%m-%d} .. {dt.datetime.fromtimestamp(t1, dt.timezone.utc):%Y-%m-%d} "
        f"({days:.0f} days), {len(names)} markets. $ = GROSS bonus (USD ESTIMATED).")

    for label, sel in (("ALL liquidations", rows), (f"BIG (bonus >= ${a.big_usd:,.0f})", [r for r in rows if r["_bonus"] >= a.big_usd])):
        if not sel:
            continue
        span = max((max(r["_ts"] for r in sel) - min(r["_ts"] for r in sel)) / 86400, 1)
        s = summarize(sel, span)
        say(f"\n== {label}: how the winner won (OBSERVED classes)")
        say(f"{'class':12} {'liqs':>6} {'GROSS $':>12} {'$/30d':>10} {'share':>6} {'median':>9} {'p10':>8} {'p90':>9} {'gas/bonus med':>13} {'p90':>6}")
        for c in CLASSES:
            v = s[c]
            gm = "-" if v["gas_med"] is None else f"{100 * v['gas_med']:.1f}%"
            gp = "-" if v["gas_p90"] is None else f"{100 * v['gas_p90']:.1f}%"
            say(f"{c:12} {v['n']:6d} {money(v['usd']):>12} {money(v['per30']):>10} {100 * v['share']:5.0f}% "
                f"{money(v['med']):>9} {money(v['p10']):>8} {money(v['p90']):>9} {gm:>13} {gp:>6}")
        say("   can compete for (GROSS $/30d, the pie - not our share):")
        for name, val, contested in reachable(s):
            extra = f"  (+ {money(contested)} NEXT-BLOCK, contested)" if contested else ""
            say(f"     {name:36} {money(val)}{extra}")

    say("\n== Month by month (share of GROSS $ by class) - is the race changing?")
    say(f"{'month':8} {'liqs':>5} {'GROSS $':>11} " + " ".join(f"{c:>11}" for c in CLASSES) + "  top-month flag")
    by_m = defaultdict(list)
    for r in rows:
        by_m[r["_month"]].append(r)
    tot = sum(r["_bonus"] for r in rows) or 1
    for mth in sorted(by_m):
        rs = by_m[mth]
        u = sum(r["_bonus"] for r in rs) or 1
        cells = " ".join(f"{100 * sum(r['_bonus'] for r in rs if r['_class'] == c) / u:10.0f}%" for c in CLASSES)
        flag = "  <-- >50% of all $ (concentration)" if u / tot > 0.5 else ""
        say(f"{mth:8} {len(rs):5d} {money(u):>11} {cells}{flag}")

    pre = [r for r in rows if r["_day"] < a.cobalt]
    post = [r for r in rows if r["_day"] >= a.cobalt]
    say(f"\n== Before / after validity txs went live ({a.cobalt}, ASSUMED split date)")
    for label, sel in (("before", pre), ("after", post)):
        if not sel:
            say(f"{label:7} no liquidations")
            continue
        u = sum(r["_bonus"] for r in sel) or 1
        sn = sum(r["_bonus"] for r in sel if r["_class"] == "SAME-NEXT") / u
        sb = sum(r["_bonus"] for r in sel if r["_class"].startswith("SAME")) / u
        gaps = [num(r.get("gap_txs"), int) for r in sel if r["_class"].startswith("SAME")]
        gaps = [g for g in gaps if g is not None]
        say(f"{label:7} {len(sel):5d} liqs {money(u):>11}  same-block {100 * sb:4.0f}% of $ · next-tx {100 * sn:4.0f}% · "
            f"gap median {pct(gaps, 50)} p90 {pct(gaps, 90)}")
    if len(post) < 30:
        say("        (after-Cobalt sample is small: re-run base_morpho_deep.py monthly, R8)")

    regime_check(rows, path, say)

    say("\n== Who wins SAME-NEXT (waiting txs) - top 10 by GROSS $")
    by_bot = defaultdict(lambda: [0, 0.0, set()])
    for r in rows:
        if r["_class"] == "SAME-NEXT":
            b = by_bot[r.get("bot", "?")]
            b[0] += 1
            b[1] += r["_bonus"]
            b[2].add(r.get("eoa", ""))
    for bot, (n, u, eoas) in sorted(by_bot.items(), key=lambda x: -x[1][1])[:10]:
        say(f"  {bot[:12]}  {n:5d} liqs  {money(u):>10}  {len(eoas):4d} sender wallets")

    say("\nREAD")
    say("  SAME-NEXT share = money only a waiting tx can win (pre-sent spam before Cobalt, validity tx after).")
    say("  gas/bonus = what winners paid for gas as a share of the bonus (pre-Cobalt bids were small -> speed race).")
    say("  If 'after' shows SAME-NEXT rising and gas/bonus rising: validity-tx priority auction has started (R6).")
    rep = os.path.join(a.out_dir, "sameblock_report.txt")
    with open(rep, "w") as fh:
        fh.write("\n".join(lines) + "\n")
    print(f"\nsaved {rep}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
