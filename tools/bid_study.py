#!/usr/bin/env python3
"""
R6 - THE BID: what priority fee do Base Morpho liquidation winners pay, after Cobalt (2026-09-30)?
Replaces the 3 ASSUMED numbers of our bid rule (config/base_modules.json: share 10 %, floor 0.002, cap 1 gwei).

  input    deep_liqs.csv (tools/base_morpho_deep.py, last 60 days: research_all.sh full / research-deep)
  per tx   1 receipt: gasUsed, effectiveGasPrice, l1Fee, SVR class (svr_check.classify)
  output   results/35-bids/bid_report.txt + bids.csv

  what we learn (PUBLIC liquidations only: an SVR winner pays the Chainlink auction, not a priority fee)
    prio fee per gas     p10 / p50 / p90, before vs after Cobalt, by race class (sameblock_study)
    tip share of GROSS   tip $ / bonus $  -> what share winners give away (calibrates bid_share_bps)
    top bots             wins, median fee, wallets
    OUR RULE vs winner   would our tip per gas (config rule, our gas) beat the winner's? = an UPPER bound on
                         winning a fee-ordered race; losers' validity txs are never on chain (no gas), so the
                         real P(win) can only be lower

Labels: fees, gas, classes OBSERVED (receipts + study rows) · bonus $ GROSS, ESTIMATED USD (study prices) ·
        NET = GROSS x 0.82 (R1 keep, ESTIMATED) - gas · our gas 600k ASSUMED (W4.7 / batch lowers it)

Run:  python3 tools/bid_study.py                       (finds results/11-same-block/deep_recent/deep_liqs.csv)
      python3 tools/bid_study.py --liqs X.csv --top 400 --our-gas 400000
Needs ALCHEMY_KEY (or BASE_RPC) in the env.
"""
import argparse
import csv
import datetime as dt
import json
import os
import statistics
import sys
from collections import defaultdict

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liq_survey_multi as m  # noqa: E402
import sameblock_study as sb  # noqa: E402
import svr_check as sv  # noqa: E402

DEFAULT_IN = ["results/11-same-block/deep_recent/deep_liqs.csv", "results/02-base-morpho-deep/deep_liqs.csv"]
COBALT_TS = int(dt.datetime(2026, 9, 30, tzinfo=dt.timezone.utc).timestamp())
KEEP = 0.82   # R1: share of GROSS left after selling the collateral (ESTIMATED, results/07-stage2-net)
OUT = []


def say(s=""):
    print(s)
    OUT.append(s)


def num(x, d=0.0):
    try:
        return float(x)
    except (TypeError, ValueError):
        return d


def pctl(xs, q):
    if not xs:
        return None
    xs = sorted(xs)
    return xs[min(len(xs) - 1, int(q / 100 * len(xs)))]


def eth_px(gas_usd, gas_used, eff_wei, l1_fee_wei):
    """ETH price the study used for this row: its gas $ / the receipt's total fee in ETH (None = unknown)."""
    wei = gas_used * eff_wei + l1_fee_wei
    return gas_usd * 1e18 / wei if gas_usd > 0 and wei > 0 else None


def tip_usd(prio_gwei, gas_used, px):
    """Priority fee actually paid: per gas x gas used (the L1 fee and base fee are not part of the bid)."""
    return prio_gwei * 1e9 * gas_used / 1e18 * px


def our_tip_gwei(rule, net_usd, our_gas, px):
    """Our config rule (internal/bid): share of NET over our gas, clamped [floor, cap]; None = we would skip."""
    if net_usd <= 0 or our_gas <= 0 or not px:
        return None
    tip = rule["share_bps"] / 10_000 * net_usd / px * 1e18 / our_gas / 1e9
    tip = max(tip, rule["floor_gwei"])
    if rule["cap_gwei"] > 0:
        tip = min(tip, rule["cap_gwei"])
    cost = tip * 1e9 * our_gas / 1e18 * px
    return tip if cost < net_usd else None


def load_rule(path):
    with open(path) as fh:
        c = json.load(fh).get("m1", {})
    return dict(share_bps=c.get("bid_share_bps", 1000), floor_gwei=c.get("bid_floor_gwei", 0.002),
                cap_gwei=c.get("bid_cap_gwei", 1.0))


def dist(xs, fmt="{:.4f}"):
    if not xs:
        return "-"
    return " / ".join(fmt.format(v) for v in (pctl(xs, 10), statistics.median(xs), pctl(xs, 90)))


def analyse(rows, rule, our_gas):
    """rows: enriched dicts (cls, svr, prio_gwei, gas_used, px, bonus_usd, gas_usd, ts, bot, eoa). Pure: tests use it."""
    out = {}
    for era, keep in (("before Cobalt", lambda r: r["ts"] < COBALT_TS), ("after Cobalt", lambda r: r["ts"] >= COBALT_TS)):
        rs = [r for r in rows if keep(r)]
        pub = [r for r in rs if r["svr"] == "PUBLIC" and r["px"]]
        e = dict(n=len(rs), svr=sum(1 for r in rs if r["svr"] == "SVR"), public=len(pub),
                 gross=sum(r["bonus_usd"] for r in rs), gross_pub=sum(r["bonus_usd"] for r in pub))
        e["prio"] = [r["prio_gwei"] for r in pub]
        e["share"] = [tip_usd(r["prio_gwei"], r["gas_used"], r["px"]) / r["bonus_usd"] for r in pub if r["bonus_usd"] > 0]
        by_cls = defaultdict(list)
        for r in pub:
            by_cls[r["cls"]].append(r)
        e["by_cls"] = {c: dict(n=len(v), usd=sum(x["bonus_usd"] for x in v), prio=[x["prio_gwei"] for x in v])
                       for c, v in by_cls.items()}
        bots = defaultdict(list)
        for r in pub:
            bots[r["bot"]].append(r)
        e["bots"] = sorted(((b, len(v), sum(x["bonus_usd"] for x in v), statistics.median(x["prio_gwei"] for x in v),
                             len({x["eoa"] for x in v})) for b, v in bots.items()), key=lambda t: -t[2])
        beat, skip, total_usd, beat_usd = 0, 0, 0.0, 0.0
        for r in pub:
            gas_cost = r["gas_usd"] - tip_usd(r["prio_gwei"], r["gas_used"], r["px"])
            ours_cost = max(gas_cost, 0) * our_gas / max(r["gas_used"], 1)   # same base fee + L1, our gas
            net = r["bonus_usd"] * KEEP - ours_cost
            t = our_tip_gwei(rule, net, our_gas, r["px"])
            total_usd += r["bonus_usd"]
            if t is None:
                skip += 1
            elif t > r["prio_gwei"]:
                beat += 1
                beat_usd += r["bonus_usd"]
        e["ours"] = dict(beat=beat, skip=skip, n=len(pub), beat_usd=beat_usd, usd=total_usd)
        out[era] = e
    return out


# candidate bid rules for the sweep (share of NET, floor, cap): the current config first
SWEEP = [(1000, 0.002, 1.0), (300, 0.02, 6.0), (100, 0.02, 6.0), (500, 0.02, 10.0), (300, 0.02, 1.0), (200, 0.02, 20.0)]


def sweep(rows, our_gas, rules=SWEEP):
    """After Cobalt, PUBLIC only: for each rule -> (rule, n, beat, beat_usd, usd, median tip as share of NET when we
    out-bid). Pure: tested offline."""
    pub = [r for r in rows if r["ts"] >= COBALT_TS and r["svr"] == "PUBLIC" and r["px"]]
    out = []
    for share, floor, cap in rules:
        rule = dict(share_bps=share, floor_gwei=floor, cap_gwei=cap)
        beat, beat_usd, usd, costs = 0, 0.0, 0.0, []
        for r in pub:
            gas_cost = max(r["gas_usd"] - tip_usd(r["prio_gwei"], r["gas_used"], r["px"]), 0) * our_gas / max(r["gas_used"], 1)
            net = r["bonus_usd"] * KEEP - gas_cost
            t = our_tip_gwei(rule, net, our_gas, r["px"])
            usd += r["bonus_usd"]
            if t is not None and t > r["prio_gwei"]:
                beat += 1
                beat_usd += r["bonus_usd"]
                costs.append(t * 1e9 * our_gas / 1e18 * r["px"] / net)
        out.append((rule, len(pub), beat, beat_usd, usd, statistics.median(costs) if costs else None))
    return out


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--liqs", default=next((p for p in DEFAULT_IN if os.path.exists(p)), DEFAULT_IN[0]))
    ap.add_argument("--top", type=int, default=400, help="biggest liquidations by GROSS bonus (1 receipt each)")
    ap.add_argument("--our-gas", type=int, default=600_000, help="our gas per liquidation (ASSUMED; W4.7 batch lowers it)")
    ap.add_argument("--rule", default="config/base_modules.json", help="our bid rule (m1 bid_* fields)")
    ap.add_argument("--rps", type=float, default=10)
    ap.add_argument("--out-dir", default="results/35-bids")
    a = ap.parse_args()
    if not os.path.exists(a.liqs):
        sys.exit(f"no {a.liqs}: run `make research` (full) or tools/base_morpho_deep.py --start <60 days ago> first")
    key = os.environ.get("ALCHEMY_KEY")
    if not key and not os.environ.get("BASE_RPC"):
        sys.exit("need ALCHEMY_KEY or BASE_RPC")
    rpc = m.RPC(os.environ.get("BASE_RPC") or f"https://base-mainnet.g.alchemy.com/v2/{key}", a.rps)
    rule = load_rule(a.rule)
    with open(a.liqs) as fh:
        raw = [r for r in csv.DictReader(fh) if r.get("tx")]
    raw.sort(key=lambda r: -num(r.get("bonus_usd")))
    raw = raw[:a.top]
    say(f"R6 BID STUDY - Base Morpho, {len(raw)} biggest liquidations of {a.liqs} (fees OBSERVED, $ GROSS ESTIMATED)")
    say(f"our rule ({a.rule}): share {rule['share_bps'] / 100:.0f}% of NET, floor {rule['floor_gwei']} gwei, "
        f"cap {rule['cap_gwei']} gwei, our gas {a.our_gas:,} (ASSUMED) · NET = GROSS x {KEEP} (R1) - gas")
    rows, failed = [], 0
    for i, r in enumerate(raw):
        try:
            rc = rpc.call("eth_getTransactionReceipt", [r["tx"]])
        except Exception as e:  # bounded: m.RPC retries 429 / 5xx; one bad tx is skipped, not fatal
            failed += 1
            if failed <= 3:
                print(f"  receipt {r['tx'][:12]}: {e}")
            continue
        if (i + 1) % 100 == 0:
            print(f"  {i + 1}/{len(raw)} receipts")
        gu, eff, l1 = m.ih(rc.get("gasUsed") or 0), m.ih(rc.get("effectiveGasPrice") or 0), m.ih(rc.get("l1Fee") or 0)
        cls_svr, _ = sv.classify(rc)
        rows.append(dict(tx=r["tx"], market=r.get("market", ""), ts=int(num(r.get("ts"))), cls=sb.classify(r), svr=cls_svr,
                         prio_gwei=num(r.get("prio_gwei")), gas_used=gu, px=eth_px(num(r.get("gas_usd")), gu, eff, l1),
                         bonus_usd=num(r.get("bonus_usd")), gas_usd=num(r.get("gas_usd")), bot=r.get("bot", ""), eoa=r.get("eoa", "")))
    if failed:
        say(f"({failed} receipts failed and were skipped)")
    res = analyse(rows, rule, a.our_gas)
    for era, e in res.items():
        say(f"\n== {era}: {e['n']} liquidations, GROSS ${e['gross']:,.0f} · SVR {e['svr']} (auction, not a fee race) · "
            f"PUBLIC {e['public']} (${e['gross_pub']:,.0f})")
        if not e["public"]:
            continue
        say(f"   priority fee per gas (gwei)   p10 / p50 / p90 = {dist(e['prio'])}")
        say(f"   tip as share of GROSS bonus   p10 / p50 / p90 = {dist([100 * x for x in e['share']], '{:.2f}%')}")
        say("   by race class (sameblock_study):   n    GROSS $        prio p10 / p50 / p90 gwei")
        for c in sb.CLASSES:
            v = e["by_cls"].get(c)
            if v:
                say(f"     {c:11s} {v['n']:5d} {v['usd']:>12,.0f}   {dist(v['prio'])}")
        say("   top bots (PUBLIC):  wins   GROSS $       median prio gwei  wallets")
        top_usd = sum(b[2] for b in e["bots"])
        for b, n, usd, med, w in e["bots"][:8]:
            say(f"     {b[:12]}…  {n:5d} {usd:>12,.0f}   {med:10.4f}      {w:4d}")
        if e["bots"] and top_usd > 0 and e["bots"][0][2] / top_usd > 0.5:
            say(f"   ⚠ concentration: the top bot has {100 * e['bots'][0][2] / top_usd:.0f}% of the PUBLIC GROSS $")
        o = e["ours"]
        say(f"   OUR RULE would out-bid the winner in {o['beat']} of {o['n']} ({100 * o['beat'] / max(o['n'], 1):.0f}%), "
            f"${o['beat_usd']:,.0f} of ${o['usd']:,.0f} GROSS; skipped (NET < bid) {o['skip']}  [UPPER bound on P(win)]")
    say("\n== bid rule sweep (after Cobalt, PUBLIC): which rule out-bids the winner how often, at what cost")
    say("   share  floor   cap gwei   out-bid        GROSS $ covered     our tip / NET (median, when we out-bid)")
    for rule, n, beat, beat_usd, usd, cost in sweep(rows, a.our_gas):
        say(f"   {rule['share_bps'] / 100:4.0f}%  {rule['floor_gwei']:5.3f}  {rule['cap_gwei']:5.1f}      {beat:3d}/{n:<3d} ({100 * beat / max(n, 1):3.0f}%)"
            f"  ${beat_usd:>9,.0f} of ${usd:,.0f}   {'-' if cost is None else f'{100 * cost:.2f}%'}")
    say("\nREAD")
    say("  prio p50 after Cobalt = the going price per gas for a PUBLIC liquidation; our floor/cap must bracket it")
    say("  tip share p50 = what winners give away; if far below our 10 %, we over-pay: lower bid_share_bps")
    say("  out-bid % is an upper bound: losing validity txs never land (no trace), and the same-block order also")
    say("  depends on WHEN a tx was parked; the real share comes only from our own W5.7 / W6 runs")
    os.makedirs(a.out_dir, exist_ok=True)
    with open(os.path.join(a.out_dir, "bid_report.txt"), "w") as fh:
        fh.write("\n".join(OUT) + "\n")
    with open(os.path.join(a.out_dir, "bids.csv"), "w", newline="") as fh:
        w = csv.DictWriter(fh, fieldnames=list(rows[0].keys()) if rows else ["tx"])
        w.writeheader()
        w.writerows(rows)
    print(f"\nsaved {a.out_dir}/bid_report.txt + bids.csv")


if __name__ == "__main__":
    main()
