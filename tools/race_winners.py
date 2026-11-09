#!/usr/bin/env python3
"""
Race winners forensics (2026-11-09): WHO won the races our dry run was in time for, what they paid, how much gas.

The wave night (Oracle dry run, 2026-11-09, OBSERVED): 1,501 Morpho liquidations, our waiting plans were in time for
163; the bid audit said winners paid 15 gwei priority (p50 = p90) and our dry-run tip would have won 0 of 127.
Bidding is the #1 profit lever, so before W6: is "15 gwei" one bot or many? How much gas per liquidation (our
600,000 is ASSUMED)? Do they batch? What does a win at our 15.5 gwei floor really cost?

  input   newest results/10-detect-live/**/detect_*_races.csv (the dry run writes it: block, tx, waiting, our NET ...)
  per tx  eth_getTransactionReceipt + eth_getBlockByNumber (base fee) via any RPC (PUBLIC=1 / RPC_PUBLIC_ONLY=1 =
          publicnode: recent receipts are free; older ones may be refused -> that tx is skipped, counted)
  output  per winner contract: wins, share, priority p10/p50/p90, gas per liquidation p50, batch size p50 ·
          our floor vs their priority · tip cost of a win at our floor with THEIR gas -> report.txt + winners.csv

Labels: priority, gas, liquidations per tx OBSERVED (receipts) · USD = ETH price now (ESTIMATED) · cost of a win at
our floor = floor x their gas per liquidation (ESTIMATED: our contract's gas can differ)
Run:  python3 tools/race_winners.py [--races FILE] [--floor-gwei 15.5]      Out: results/54-race-winners/
"""
import argparse
import csv
import glob
import os
import statistics
import sys
from collections import Counter, defaultdict

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liq_survey_multi as m  # noqa: E402

MORPHO = "0xbbbbbbbbbb9cc5e90e3b3af64bdaf62c37eeffcb"
T_LIQUIDATE = "0xa4946ede45d0c6f06a0f5ce92c9ad3b4751452d2fe0e25010783bcab57a67e41"  # keccak-checked in the test + Go tests


def hx(v):
    return int(v, 16) if isinstance(v, str) and v.startswith("0x") else int(v or 0)


def pct(xs, q):
    xs = sorted(xs)
    return xs[min(len(xs) - 1, int(q * (len(xs) - 1) + 0.5))] if xs else None


def tx_facts(receipt, base_fee):
    """receipt + its block's base fee -> dict(winner=to, sender=from, gas, prio_gwei, liqs) or None"""
    if not receipt:
        return None
    liqs = sum(1 for lg in receipt.get("logs") or []
               if (lg.get("address") or "").lower() == MORPHO and (lg.get("topics") or [""])[0].lower() == T_LIQUIDATE)
    gas, eff = hx(receipt.get("gasUsed")), hx(receipt.get("effectiveGasPrice"))
    return dict(winner=(receipt.get("to") or "").lower(), sender=(receipt.get("from") or "").lower(), gas=gas,
                prio_gwei=max(eff - base_fee, 0) / 1e9, liqs=max(liqs, 1), status=hx(receipt.get("status")))


def summarize(rows, floor_gwei, eth_usd):
    """rows: one per race with tx facts (+ waiting, our_net_cents) -> (per winner stats, overall dict)"""
    by = defaultdict(list)
    for r in rows:
        by[r["winner"]].append(r)
    n = len(rows) or 1
    out = []
    for w, rs in sorted(by.items(), key=lambda kv: -len(kv[1])):
        gpl = [r["gas"] / r["liqs"] for r in rs]
        pr = [r["prio_gwei"] for r in rs]
        out.append(dict(winner=w, wins=len(rs), share=len(rs) / n, senders=len({r["sender"] for r in rs}),
                        prio_p10=pct(pr, .1), prio_p50=pct(pr, .5), prio_p90=pct(pr, .9),
                        gas_per_liq_p50=pct(gpl, .5), batch_p50=pct([r["liqs"] for r in rs], .5),
                        beat_by_floor=sum(1 for p in pr if floor_gwei > p) / len(rs)))
    gpl_all = [r["gas"] / r["liqs"] for r in rows]
    inti = [r for r in rows if r.get("waiting")]
    cost = (floor_gwei * 1e9 * pct(gpl_all, .5) / 1e18 * eth_usd) if gpl_all and eth_usd else None
    keep = [r["our_net_cents"] / 100 - cost for r in inti if cost is not None and r.get("our_net_cents") is not None]
    overall = dict(races=len(rows), in_time=len(inti), winners=len(by),
                   top_share=(max(len(v) for v in by.values()) / n) if by else 0.0,
                   gas_per_liq_p50=pct(gpl_all, .5), gas_per_liq_p90=pct(gpl_all, .9),
                   floor_beats=sum(1 for r in rows if floor_gwei > r["prio_gwei"]) / n if rows else 0.0,
                   win_cost_usd=cost, keep_p50=pct(keep, .5), keep_neg=sum(1 for k in keep if k <= 0))
    return out, overall


def report(per, ov, floor_gwei, skipped, say):
    L = [f"RACE WINNERS · {ov['races']} races with a known winner tx ({skipped} receipts unavailable) · "
         f"in time for us: {ov['in_time']} · OBSERVED unless marked"]
    g50 = "-" if ov["gas_per_liq_p50"] is None else f"{ov['gas_per_liq_p50']:,.0f}"
    g90 = "-" if ov["gas_per_liq_p90"] is None else f"{ov['gas_per_liq_p90']:,.0f}"
    L.append(f"winners {ov['winners']} · top one {100 * ov['top_share']:.0f} % · gas per liquidation p50 {g50} p90 {g90} "
             f"(our ASSUMED 600,000) · our floor {floor_gwei} gwei beats the winner's priority in {100 * ov['floor_beats']:.0f} %")
    if ov["win_cost_usd"] is not None:
        kp = "-" if ov["keep_p50"] is None else f"${ov['keep_p50']:,.2f}"
        L.append(f"a win at our floor with their gas ≈ ${ov['win_cost_usd']:,.2f} tip (ESTIMATED) · our in-time races "
                 f"would keep p50 {kp} after it · {ov['keep_neg']} would not pay it (the bot skips those)")
    L.append(f"{'winner contract':44s} {'wins':>5s} {'share':>6s} {'EOAs':>5s} {'prio p10':>9s} {'p50':>7s} {'p90':>7s} "
             f"{'gas/liq':>8s} {'batch':>6s} {'floor beats':>11s}")
    f = lambda x, d=2: "-" if x is None else f"{x:.{d}f}"  # noqa: E731
    for p in per[:12]:
        L.append(f"{p['winner']:44s} {p['wins']:5d} {100 * p['share']:5.0f}% {p['senders']:5d} {f(p['prio_p10']):>9s} "
                 f"{f(p['prio_p50']):>7s} {f(p['prio_p90']):>7s} {f(p['gas_per_liq_p50'], 0):>8s} {f(p['batch_p50'], 0):>6s} "
                 f"{100 * p['beat_by_floor']:10.0f}%")
    L.append("READ: one winner with a flat priority = a fixed-bid bot (beat it by a hair) · many EOAs on one contract = "
             "lanes (they park many txs) · gas/liq far below 600,000 -> lower our ASSUMED gas after our first real win")
    say("\n".join(L))
    return L


def newest(pattern):
    xs = sorted(glob.glob(pattern, recursive=True), key=os.path.getmtime)
    return xs[-1] if xs else None


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--races", default=newest("results/10-detect-live/**/detect_*_races.csv"))
    ap.add_argument("--floor-gwei", type=float, default=15.5)
    ap.add_argument("--max-txs", type=int, default=600, help="receipts to read (2 calls each)")
    ap.add_argument("--rps", type=float, default=8)
    ap.add_argument("--out-dir", default="results/54-race-winners")
    a = ap.parse_args()
    if not a.races or not os.path.exists(a.races):
        sys.exit("no races.csv: the detect dry run writes results/10-detect-live/<dir>/detect_*_races.csv")
    url = m.rpc_url("base", os.environ.get("ALCHEMY_KEY"))
    if not url:
        sys.exit("no RPC for base: RPC_PUBLIC_ONLY=1 (publicnode), BASE_RPC_URL or ALCHEMY_KEY")
    rpc = m.RPC(url, a.rps)
    with open(a.races) as fh:
        races = [r for r in csv.DictReader(fh) if (r.get("tx") or "").startswith("0x")]
    print(f"{len(races):,} races with a winner tx in {a.races} · reading up to {a.max_txs} receipts via {m.provider_of(url)}")
    seen, base_fee, rows, skipped = {}, {}, [], 0
    for i, r in enumerate(races[: a.max_txs]):
        tx = r["tx"].lower()
        if tx not in seen:
            try:
                rc = rpc.call("eth_getTransactionReceipt", [tx])
                b = rc["blockNumber"] if rc else None
                if b and b not in base_fee:
                    base_fee[b] = hx((rpc.call("eth_getBlockByNumber", [b, False]) or {}).get("baseFeePerGas"))
                seen[tx] = tx_facts(rc, base_fee.get(b, 0)) if rc else None
            except Exception as e:  # an old receipt a public node refuses: skip that tx, count it
                seen[tx] = None
                if skipped < 3:
                    print(f"  {tx[:12]}…: {str(e)[:70]}")
        facts = seen[tx]
        if not facts or facts["status"] != 1:
            skipped += 1
            continue
        nc = r.get("our_net_cents")
        rows.append(dict(facts, waiting=(r.get("waiting") or "").lower() == "true",
                         our_net_cents=int(nc) if (nc or "").lstrip("-").isdigit() else None))
        if (i + 1) % 100 == 0:
            print(f"  {i + 1}/{min(len(races), a.max_txs)}")
    eth_usd = m.simple_prices(["ethereum"]).get("ethereum") or 0
    per, ov = summarize(rows, a.floor_gwei, eth_usd)
    os.makedirs(a.out_dir, exist_ok=True)
    L = report(per, ov, a.floor_gwei, skipped, print)
    with open(os.path.join(a.out_dir, "report.txt"), "w") as fh:
        fh.write("\n".join(L) + "\n")
    if per:
        with open(os.path.join(a.out_dir, "winners.csv"), "w", newline="") as fh:
            w = csv.DictWriter(fh, fieldnames=list(per[0]))
            w.writeheader()
            w.writerows(per)
    print(f"out: {a.out_dir}/report.txt · winners.csv")


if __name__ == "__main__":
    main()
