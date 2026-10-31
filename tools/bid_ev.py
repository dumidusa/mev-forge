#!/usr/bin/env python3
"""
X1 - EV-OPTIMAL BID: which priority fee per gas maximises our expected NET in the races we were in time for?

A validity race is a first-price sealed-bid auction: the parked tx with the highest fee per gas is promoted first,
the losers pay nothing. So for a bid b (wei per gas) on a race with value v (our NET before the bid) and winner fee
p (the fee per gas the real winner paid, OBSERVED):
      win  if b >= p   (a tie counts as a win: ASSUMED, the tie order is unknown -> docs/BASE_ORDERING.md)
      gain = v - cost(b)  when won ·  0 when lost (waiting plan)  ·  -revert gas when lost (normal tx)
Every bid POLICY (share of NET, fixed per-gas bid, the current rule) is scored on the SAME races; the best share is
fitted on one half of the races (by block) and scored on the other half (no fitting on the scored data).

  input   newest results/10-detect-live/detect_*_races.csv (our plans) + *_winner_fees.csv (`make research-races`)
  output  results/38-bid-ev/report.txt + policies.csv

Labels: winner fees OBSERVED (receipts) · our v ESTIMATED (dry-run plan NET at that block) · gas per liquidation
        ASSUMED (--gas, fork 575-709k) · ETH price ASSUMED (--eth-usd) · rivals do not react to our bid (static: the
        real game is dynamic -> re-fit weekly, X2 measures the win curve live)
Caveat: runs before 2026-10-29 PR #51 used 1.9M gas per TX for the tip, so their our_tip_wei is ~3x too low; this
        tool recomputes every bid from v with --gas, it does not reuse our_tip_wei.
Run:    python3 tools/bid_ev.py [--gas 600000] [--eth-usd 2300]      (offline, no keys)
"""
import argparse
import csv
import glob
import math
import os
import sys

KEEP = ("in-time", "in-time-waiting")
SHARES_BPS = [25, 50, 100, 200, 300, 500, 750, 1000, 1500, 2000, 3000, 5000]
CURRENT = dict(share=300, floor=20_000_000, cap=6_000_000_000)  # W5.2 rule: 3 % of NET, 0.02 .. 6 gwei
OUT = []


def say(s=""):
    print(s)
    OUT.append(s)


def cost_cents(bid_wei, gas, eth_usd):
    """Tip cost of a bid per gas, in cents, rounded up (never under-count). Pure: tested."""
    return math.ceil(bid_wei * gas / 1e18 * eth_usd * 100)


def tip_for_share(v_cents, share_bps, gas, eth_usd, floor_wei, cap_wei):
    """The bid.Rule formula: share of v spread over the gas, clamped to [floor, cap] (cap 0 = none). Pure: tested."""
    if v_cents <= 0 or gas <= 0 or eth_usd <= 0:
        return 0
    wei_per_cent = 1e18 / (eth_usd * 100)
    tip = math.floor(v_cents * share_bps / 10_000 * wei_per_cent / gas)
    tip = max(tip, floor_wei)
    if cap_wei:
        tip = min(tip, cap_wei)
    return int(tip)


def load(races_path, fees_path, run_gas, eth_usd):
    """-> races: dicts with v (cents, NET before the run's bid), p (winner fee wei/gas), waiting, base (wei), block.
    Only PUBLIC in-time races with a known winner fee. Pure given the files: tested via races()."""
    fees = {}
    with open(fees_path) as fh:
        for r in csv.DictReader(fh):
            fees[r["tx"]] = r
    with open(races_path) as fh:
        rows = list(csv.DictReader(fh))
    return races(rows, fees, run_gas, eth_usd)


def races(rows, fees, run_gas, eth_usd):
    out = []
    for r in rows:
        f = fees.get(r.get("tx"))
        if r.get("race") not in KEEP or not f or f.get("cls") != "PUBLIC" or f.get("prio_wei") in ("", None):
            continue
        try:
            n, t = int(r.get("our_net_cents") or 0), int(r.get("our_tip_wei") or 0)
        except ValueError:
            continue
        v = n + cost_cents(t, run_gas, eth_usd)  # undo the run's own bid: what the plan made before tipping
        if v <= 0:
            continue
        out.append(dict(block=int(r.get("block") or 0), v=v, p=int(f["prio_wei"]), waiting=r.get("race") == "in-time-waiting",
                        base=int(f.get("base_fee_wei") or 0), tx=r["tx"]))
    return out


def score(rs, bid_of, gas, eth_usd, revert_gas):
    """Total NET (cents) and wins of a policy bid_of(race) -> wei per gas. Pure: tested."""
    total, wins = 0, 0
    for r in rs:
        b = bid_of(r)
        if b >= r["p"]:
            total += r["v"] - cost_cents(b, gas, eth_usd)
            wins += 1
        elif not r["waiting"]:  # a normal tx that loses is included after the winner and reverts: gas paid
            total -= math.ceil(revert_gas * (r["base"] + b) / 1e18 * eth_usd * 100)
    return total, wins


def share_policy(share, gas, eth_usd, floor_wei, cap_wei):
    return lambda r: tip_for_share(r["v"], share, gas, eth_usd, floor_wei, cap_wei)


def best_share(rs, gas, eth_usd, floor_wei, cap_wei, revert_gas):
    best = None
    for s in SHARES_BPS:
        t, w = score(rs, share_policy(s, gas, eth_usd, floor_wei, cap_wei), gas, eth_usd, revert_gas)
        if best is None or t > best[1]:
            best = (s, t, w)
    return best


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    xs = sorted(glob.glob("results/10-detect-live/detect_*_races.csv"), key=os.path.getmtime)
    ap.add_argument("--races", default=xs[-1] if xs else None)
    ap.add_argument("--gas", type=int, default=600_000, help="gas per liquidation for the bid (ASSUMED, fork 575-709k)")
    ap.add_argument("--run-gas", type=int, default=1_914_143,
                    help="gas the RUN used for its tip (2026-10-29 run: winners' median per tx before PR #51)")
    ap.add_argument("--eth-usd", type=float, default=2_300, help="ETH price for tip costs (ASSUMED)")
    ap.add_argument("--revert-gas", type=int, default=150_000, help="gas a losing NORMAL tx burns when it reverts (ASSUMED)")
    ap.add_argument("--out-dir", default="results/38-bid-ev")
    a = ap.parse_args()
    if not a.races or not os.path.exists(a.races):
        sys.exit("no races.csv: run `liqbot detect -modules m1` first")
    fees = a.races.replace("_races.csv", "_winner_fees.csv")
    if not os.path.exists(fees):
        sys.exit(f"no {fees}: run `make research-races` first (it saves the winners' fees)")
    rs = load(a.races, fees, a.run_gas, a.eth_usd)
    rs.sort(key=lambda r: r["block"])
    if not rs:
        sys.exit("no PUBLIC in-time race with a known winner fee")
    g, e, rg = a.gas, a.eth_usd, a.revert_gas
    hind = sum(max(r["v"] - cost_cents(r["p"], g, e), 0) for r in rs)
    say(f"X1 EV-OPTIMAL BID - {len(rs)} PUBLIC in-time races ({sum(r['waiting'] for r in rs)} waiting) from {a.races}")
    say(f"gas {g:,} per liquidation (ASSUMED) · ETH ${e:,.0f} (ASSUMED) · losing normal tx burns {rg:,} gas (ASSUMED)")
    say(f"value of these races before any bid: ${sum(r['v'] for r in rs) / 100:,.0f} (ESTIMATED dry-run NET)")
    say(f"hindsight upper bound (bid exactly the winner's fee each time): ${hind / 100:,.0f}\n")
    say("policy                                  wins    win %     our NET    of upper bound")
    rows_out = []

    def line(name, f):
        t, w = score(rs, f, g, e, rg)
        say(f"{name:38s} {w:5d}   {100 * w / len(rs):5.1f} %  {'$' + format(t / 100, ',.0f'):>10s}   {100 * t / max(hind, 1):5.1f} %")
        rows_out.append(dict(policy=name, wins=w, races=len(rs), net_cents=t))
        return t

    cur = line("CURRENT 3 % of NET, 0.02-6 gwei", share_policy(CURRENT["share"], g, e, CURRENT["floor"], CURRENT["cap"]))
    for cap, cname in ((CURRENT["cap"], "cap 6"), (20_000_000_000, "cap 20")):
        for s in SHARES_BPS:
            line(f"share {s / 100:g} % ({cname} gwei)", share_policy(s, g, e, CURRENT["floor"], cap))
    ps = sorted(r["p"] for r in rs)
    for q in (0.5, 0.75, 0.9, 0.95):
        b = ps[min(len(ps) - 1, int(q * len(ps)))]
        line(f"fixed {b / 1e9:.4f} gwei (winners' p{int(q * 100)})", lambda r, b=b: b)

    # out of sample: fit the share on one half (by block), score it on the other half, both ways
    say("\nOUT OF SAMPLE (fit the best share on one half of the races, score it on the other half)")
    half = len(rs) // 2
    for fit, test, name in ((rs[:half], rs[half:], "fit 1st half -> score 2nd"), (rs[half:], rs[:half], "fit 2nd half -> score 1st")):
        if not fit or not test:
            continue
        s, _, _ = best_share(fit, g, e, CURRENT["floor"], 20_000_000_000, rg)
        t_best, w_best = score(test, share_policy(s, g, e, CURRENT["floor"], 20_000_000_000), g, e, rg)
        t_cur, w_cur = score(test, share_policy(CURRENT["share"], g, e, CURRENT["floor"], CURRENT["cap"]), g, e, rg)
        say(f"  {name}: best share {s / 100:g} % -> ${t_best / 100:,.0f} ({w_best} wins) vs current ${t_cur / 100:,.0f} ({w_cur} wins)")
    top = sorted((r["v"] for r in rs), reverse=True)[:10]
    if sum(r["v"] for r in rs) and sum(top) / sum(r["v"] for r in rs) > 0.5:
        say(f"⚠ concentration: the top 10 races = {100 * sum(top) / sum(r['v'] for r in rs):.0f} % of the value")
    say("\nREAD")
    say("  the best share beats CURRENT out of sample -> set bid_waiting_share_bps to it (docs/TUNING.md), cap 6 -> 20 if")
    say("  the cap rows win more; CURRENT already near the upper bound -> keep it; one run = one market regime only")
    say("  (re-fit on the W5.7 week; X2 measures the real win curve in W6)")
    os.makedirs(a.out_dir, exist_ok=True)
    with open(os.path.join(a.out_dir, "report.txt"), "w") as fh:
        fh.write("\n".join(OUT) + "\n")
    with open(os.path.join(a.out_dir, "policies.csv"), "w", newline="") as fh:
        w = csv.DictWriter(fh, fieldnames=list(rows_out[0]))
        w.writeheader()
        w.writerows(rows_out)
    print(f"\nsaved {a.out_dir}/report.txt + policies.csv")
    return cur


if __name__ == "__main__":
    main()
