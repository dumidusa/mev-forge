#!/usr/bin/env python3
"""
Race check (W6.1): which of the races we would have been IN TIME for were really winnable?

detect's races.csv says, per real liquidation, whether M1 had a plan before it (in-time / in-time-waiting / late /
dropped / no-plan). A liquidation whose price was written INSIDE the winner's tx (Chainlink SVR auction) was never
ours, even if our plan looked early. This reads each in-time / late race's winning tx receipt and splits:

  SVR     a SecondaryRoundIdUpdated log before the Morpho Liquidate (svr_check.classify, OBSERVED)
  PUBLIC  the price was public before -> our race

Output: count + our estimated NET per (race, SVR/PUBLIC) -> results/10-detect-live/<run>_race_split.txt
        + BID AUDIT (W6.1 / QA G4): for the PUBLIC in-time races, the winner's priority fee per gas
          (effectiveGasPrice - block base fee, OBSERVED) vs our dry-run tip (our_tip_wei): would our bid have won?
Run:    python3 tools/race_svr_split.py                  (newest races.csv; needs ALCHEMY_KEY or BASE_RPC)
"""
import argparse
import csv
import glob
import os
import sys
from collections import defaultdict

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liq_survey_multi as m  # noqa: E402
import svr_check as sv  # noqa: E402

KEEP = ("in-time", "in-time-waiting", "late")


def split(rows, cls_of):
    """rows: races.csv dicts; cls_of: tx -> SVR / PUBLIC / ? -> {(race, cls): [count, net_cents]}. Pure: tested."""
    out = defaultdict(lambda: [0, 0])
    for r in rows:
        if r.get("race") not in KEEP:
            continue
        k = (r["race"], cls_of.get(r["tx"], "?"))
        out[k][0] += 1
        try:
            out[k][1] += int(r.get("our_net_cents") or 0)
        except ValueError:
            pass
    return dict(out)


def bid_audit(rows, cls_of, prio_of):
    """PUBLIC in-time races with a known winner fee -> (known, beat, winners' prio list, our tip list).
    beat = our tip per gas >= the winner's (the highest fee per gas is promoted first; tie order unknown). Pure: tested."""
    known = beat = 0
    win, ours = [], []
    for r in rows:
        if r.get("race") not in ("in-time", "in-time-waiting") or cls_of.get(r["tx"]) != "PUBLIC":
            continue
        p = prio_of.get(r["tx"])
        try:
            tip = int(r.get("our_tip_wei") or 0)
        except ValueError:
            continue
        if p is None:
            continue
        known += 1
        beat += tip >= p
        win.append(p)
        ours.append(tip)
    return known, beat, win, ours


def pct(xs, q):
    xs = sorted(xs)
    return xs[min(len(xs) - 1, int(q * len(xs)))] if xs else 0


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    xs = sorted(glob.glob("results/10-detect-live/detect_*_races.csv"), key=os.path.getmtime)
    ap.add_argument("--races", default=xs[-1] if xs else None)
    ap.add_argument("--rps", type=float, default=10)
    a = ap.parse_args()
    if not a.races or not os.path.exists(a.races):
        sys.exit("no races.csv: run `liqbot detect -modules m1` first")
    key = os.environ.get("ALCHEMY_KEY")
    if not key and not os.environ.get("BASE_RPC"):
        sys.exit("need ALCHEMY_KEY or BASE_RPC")
    rpc = m.RPC(os.environ.get("BASE_RPC") or f"https://base-mainnet.g.alchemy.com/v2/{key}", a.rps)
    with open(a.races) as fh:
        rows = list(csv.DictReader(fh))
    txs = sorted({r["tx"] for r in rows if r.get("race") in KEEP})
    print(f"{len(txs)} winning txs to classify ({a.races})")
    cls_of, prio_of, base_of, block_base = {}, {}, {}, {}
    for i, tx in enumerate(txs):
        try:
            rc = rpc.call("eth_getTransactionReceipt", [tx])
            cls_of[tx], _ = sv.classify(rc)
            b = rc.get("blockNumber")
            if b and b not in base_of:  # one block read per block (a batch / same-block winners share it)
                base_of[b] = m.ih(rpc.call("eth_getBlockByNumber", [b, False]).get("baseFeePerGas") or 0)
            egp = m.ih(rc.get("effectiveGasPrice") or 0)
            if b and egp >= base_of.get(b, 0) > 0:
                prio_of[tx] = egp - base_of[b]
                block_base[tx] = base_of[b]
        except Exception as e:  # bounded retries inside m.RPC; one bad tx = '?'
            cls_of[tx] = "?"
            print(f"  {tx[:12]}: {e}")
        if (i + 1) % 50 == 0:
            print(f"  {i + 1}/{len(txs)}")
    fees = a.races.replace("_races.csv", "_winner_fees.csv")  # X1 (tools/bid_ev.py) reads this offline
    with open(fees, "w", newline="") as fh:
        w = csv.writer(fh)
        w.writerow(["tx", "cls", "prio_wei", "base_fee_wei"])
        for tx in txs:
            w.writerow([tx, cls_of.get(tx, "?"), prio_of.get(tx, ""), block_base.get(tx, "")])
    res = split(rows, cls_of)
    lines = [f"RACE SPLIT - {a.races} (class OBSERVED from the winner's receipt; NET = our dry-run plan, ESTIMATED)",
             f"{'race':16s} {'class':7s} {'count':>6s} {'our NET est':>12s}"]
    for (race, c), (n, net) in sorted(res.items()):
        lines.append(f"{race:16s} {c:7s} {n:6d} {'$' + format(net / 100, ',.0f'):>12s}")
    pub = sum(v[1] for (r, c), v in res.items() if c == "PUBLIC" and r != "late")
    lines.append(f"\nwinnable in time (PUBLIC, in-time + in-time-waiting): our NET est ${pub / 100:,.0f} in this run")
    lines.append("SVR rows were never ours: the price was written inside the winner's own tx (Chainlink auction)")
    known, beat, win, ours = bid_audit(rows, cls_of, prio_of)
    lines.append("\nBID AUDIT (PUBLIC in-time races; winner fee OBSERVED, our tip = dry-run bid rule 3 % NET / gas)")
    if known:
        g = lambda w: f"{w / 1e9:.4f}"  # noqa: E731
        lines.append(f"  our tip per gas >= the winner's in {beat} of {known} races ({100 * beat / known:.0f} %)")
        lines.append(f"  winners' prio per gas p10 / p50 / p90: {g(pct(win, .1))} / {g(pct(win, .5))} / {g(pct(win, .9))} gwei")
        lines.append(f"  ours                  p10 / p50 / p90: {g(pct(ours, .1))} / {g(pct(ours, .5))} / {g(pct(ours, .9))} gwei")
        lines.append("  READ: < 50 % -> raise the waiting-plan bid (a lost validity tx costs $0, a win keeps NET - tip)")
    else:
        lines.append("  no PUBLIC in-time race with a known winner fee")
    print("\n".join(lines))
    out = a.races.replace("_races.csv", "_race_split.txt")
    with open(out, "w") as fh:
        fh.write("\n".join(lines) + "\n")
    print(f"\nsaved {out} + {fees}")


if __name__ == "__main__":
    main()
