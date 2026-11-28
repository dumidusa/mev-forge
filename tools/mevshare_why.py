#!/usr/bin/env python3
"""
MEV-Share live: why were the would-sends NOT sent, and are the big ones real? (track #3, 2026-11-28)

  input   results/75-mevshare-dry/mevshare_dry_<block>.csv (newest; liqbot mevshare-dry -live)
  output  stdout + results/75-mevshare-dry/why_report.txt

  A  top would-sends by NET, each with sanity flags (all from the CSV, OBSERVED):
       gap %      = profit / input (same token): a real 2-pool backrun on Ethereum is ~0.01-1 %; > 3 % = suspect
                    (fee-on-transfer / rebasing token, a pool our maths does not model, a stale pool state)
       implied ETH price = size_usd / (input in WETH) for WETH cycles: far from DefiLlama = a price/decimals bug
       landed & real gap seen in the real block replay & NO rival took it -> money nobody took = likely not executable
  B  every would-send whose user tx LANDED: why it was not sent (the bot's refusal reason, or sent)
  C  refusal reasons over all would-sends
Run:  python3 tools/mevshare_why.py [--dir results/75-mevshare-dry] [--csv FILE] [--eth-usd 1694] [--top 15]
"""
import argparse
import csv
import glob
import os
from collections import Counter


def f(x, d=0.0):
    try:
        return float(x)
    except (TypeError, ValueError):
        return d


def flags(r, eth_usd):
    """sanity flags for one would-send row (pure: tested)"""
    out = []
    inp, prof = f(r.get("in_raw")), f(r.get("profit_raw"))
    gap = prof / inp if inp > 0 else 0.0
    if gap > 0.03:
        out.append(f"gap {gap:.1%} (> 3 %: suspect)")
    pair = r.get("pair", "")
    if "WETH" in pair.split("/") and inp > 0 and eth_usd > 0:
        implied = f(r.get("size_usd")) / (inp / 1e18)
        if not (0.5 * eth_usd <= implied <= 2 * eth_usd):
            out.append(f"implied ETH ${implied:,.0f} vs ${eth_usd:,.0f} (cycle not in WETH, or a price bug)")
    if r.get("unverified") == "true":
        out.append("unverified token")
    if r.get("landed") == "true" and f(r.get("real_gross_usd"), -1) > 0 and r.get("backrun_next_tx") != "true" and f(r.get("net_usd")) > 20:
        out.append("real-block gap > $20 that NO rival took -> likely not executable")
    return out, gap


def why_not_sent(r):
    if r.get("sent") == "true":
        return "SENT" + (f" (relay error: {r['send_err'][:40]})" if r.get("send_err") else "")
    return r.get("not_sent_why") or "(no reason recorded: not a -live run, or NET < min-net)"


def report(rows, eth_usd, top):
    ws = [r for r in rows if r.get("would_send") == "true"]
    lines = []
    say = lines.append
    say(f"would-sends {len(ws)} · NET sum ${sum(f(r['net_usd']) for r in ws):,.2f} (OBSERVED from the CSV; $ = our model, ESTIMATED)")
    say("")
    say(f"A  top {top} by NET (flags = why a number may not be real money)")
    for r in sorted(ws, key=lambda r: -f(r["net_usd"]))[:top]:
        fl, gap = flags(r, eth_usd)
        say(f"  ${f(r['net_usd']):9.2f} NET · {r['pair']:18s} {r.get('buy','')} -> {r.get('sell','')} · size ${f(r['size_usd']):,.0f} "
            f"gap {gap:.2%} · landed {r.get('landed')} real ${f(r.get('real_gross_usd'), -1):.2f} rival {r.get('backrun_next_tx')} · "
            f"{why_not_sent(r)}")
        for x in fl:
            say(f"      ⚠️ {x}")
    landed = [r for r in ws if r.get("landed") == "true"]
    say("")
    say(f"B  the {len(landed)} would-sends whose user tx LANDED: why each was (not) sent")
    for r in sorted(landed, key=lambda r: r.get("recv_utc", "")):
        fl, gap = flags(r, eth_usd)
        pre, prof = f(r.get("pre_profit_raw"), -1), f(r.get("profit_raw"))
        pre_s = f" · pre-hint gap {pre / prof:.0%} of it" if pre >= 0 and prof > 0 else ""
        say(f"  {r.get('recv_utc','')[:19]} {r['pair']:18s} NET ${f(r['net_usd']):8.2f} · real gap ${f(r.get('real_gross_usd'), -1):.2f} · "
            f"lag {r.get('lag_blocks','?')}{pre_s} · {why_not_sent(r)}" + (f" · ⚠️ {'; '.join(fl)}" if fl else ""))
    say("")
    say("C  why would-sends were not sent (all)")
    for k, n in Counter(why_not_sent(r) for r in ws).most_common():
        say(f"  {n:4d}  {k}")
    return "\n".join(lines)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--dir", default="results/75-mevshare-dry")
    ap.add_argument("--csv", default="")
    ap.add_argument("--eth-usd", type=float, default=0, help="ETH price for the implied-price check (0 = from the CSV rows)")
    ap.add_argument("--top", type=int, default=15)
    a = ap.parse_args()
    path = a.csv or max(glob.glob(os.path.join(a.dir, "mevshare_dry_*.csv")), key=os.path.getmtime, default="")
    if not path:
        raise SystemExit(f"no mevshare_dry_*.csv in {a.dir}")
    with open(path) as fh:
        rows = list(csv.DictReader(fh))
    eth = a.eth_usd
    if eth <= 0:  # the bot's own ETH price: gas_usd / (gas x base fee) is unknown here -> median of WETH-cycle rows
        imp = sorted(f(r["size_usd"]) / (f(r["in_raw"]) / 1e18) for r in rows
                     if r.get("pair", "").endswith("/WETH") or r.get("pair", "").startswith("WETH/") if f(r.get("in_raw")) > 0
                     and f(r.get("size_usd")) > 0)
        eth = imp[len(imp) // 2] if imp else 0
    text = f"file {path} · ETH ${eth:,.0f} for the price check\n" + report(rows, eth, a.top)
    print(text)
    out = os.path.join(os.path.dirname(path) or ".", "why_report.txt")
    with open(out, "w") as fh:
        fh.write(text + "\n")
    print("saved", out)


if __name__ == "__main__":
    main()
