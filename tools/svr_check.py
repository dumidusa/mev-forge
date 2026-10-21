#!/usr/bin/env python3
"""
R2b - how much of the Base Morpho liquidation money is won through Chainlink SVR (OEV auction)?

Finding 2026-10-21 (tools/w4_inspect_tx.py): big cbXRP winners' txs START with SecondaryRoundIdUpdated from the
XRP/USD aggregator = a Chainlink SVR DualAggregator: the auction winner writes the price AND liquidates in one tx.
R2 (market_oracle_check.py) only looked at AnswerUpdated txs, so it missed this path.

  input    deep_liqs.csv (tools/base_morpho_deep.py)
  per tx   receipt -> SVR if a SecondaryRoundIdUpdated log comes before the Morpho Liquidate log (OBSERVED)
  output   share of GROSS $ by class, month and market; which aggregators -> results/23-svr/svr_report.txt

Run:  python3 tools/svr_check.py --top 300       (300 biggest liquidations by bonus; 1 receipt per tx)
      python3 tools/svr_check.py --liqs results/04-stage1-lending/base/liqs.csv --top 600   (ALL Base markets, Stage 1)
"""
import argparse
import csv
import datetime as dt
import os
import sys
from collections import Counter, defaultdict

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liq_survey_multi as m  # noqa: E402

# keccak-verified (pycryptodome, 2026-10-21; pinned in test_svr_check.py)
TOPIC_SECONDARY = "0x8d530b9ddc4b318d28fdd4c3a21fcfecece54c1a72a824f262985b99afef009b"   # SecondaryRoundIdUpdated(uint32)
TOPIC_LIQUIDATE = "0xa4946ede45d0c6f06a0f5ce92c9ad3b4751452d2fe0e25010783bcab57a67e41"
MORPHO = "0xbbbbbbbbbb9cc5e90e3b3af64bdaf62c37eeffcb"
DEFAULT_IN = ["results/11-same-block/deep_recent/deep_liqs.csv", "results/02-base-morpho-deep/deep_liqs.csv"]
OUT = []


def say(s=""):
    print(s)
    OUT.append(s)


def classify(receipt):
    """'SVR' if a SecondaryRoundIdUpdated log comes before the first Morpho Liquidate in the tx, else 'PUBLIC'.
    Also returns the aggregators that emitted it."""
    aggs, first_liq = [], None
    for lg in sorted(receipt.get("logs", []), key=lambda l: m.ih(l["logIndex"])):
        t0 = lg["topics"][0].lower() if lg["topics"] else ""
        if t0 == TOPIC_LIQUIDATE and lg["address"].lower() == MORPHO and first_liq is None:
            first_liq = m.ih(lg["logIndex"])
        if t0 == TOPIC_SECONDARY and (first_liq is None):
            aggs.append(lg["address"].lower())
    return ("SVR" if aggs else "PUBLIC"), aggs


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--liqs", default=next((p for p in DEFAULT_IN if os.path.exists(p)), DEFAULT_IN[0]))
    ap.add_argument("--top", type=int, default=300, help="biggest liquidations by GROSS bonus")
    ap.add_argument("--out-dir", default="results/23-svr")
    ap.add_argument("--rps", type=float, default=10)
    a = ap.parse_args()
    key = os.environ.get("ALCHEMY_KEY")
    if not key and not os.environ.get("BASE_RPC"):
        sys.exit("need ALCHEMY_KEY or BASE_RPC")
    rpc = m.RPC(os.environ.get("BASE_RPC") or f"https://base-mainnet.g.alchemy.com/v2/{key}", a.rps)
    with open(a.liqs) as fh:
        rows = [r for r in csv.DictReader(fh) if r.get("tx") and r.get("chain", "base") == "base"
                # CLAUDE.md rule: no number whose oracle price does not match DefiLlama (Stage 1 "verified");
                # run 2026-10-21 counted mETH/mUSD $2.39M + MAMO/AERO without it -> wrong "non-SVR pie"
                and str(r.get("verified", "true")).lower() == "true"]
    rows.sort(key=lambda r: -float(r.get("bonus_usd") or 0))
    rows = rows[:a.top]
    cls_of, agg_of = {}, {}
    for i, tx in enumerate(dict.fromkeys(r["tx"] for r in rows)):
        cls_of[tx], agg_of[tx] = classify(rpc.call("eth_getTransactionReceipt", [tx]))
        if (i + 1) % 50 == 0:
            print(f"  {i + 1} txs checked")
    tot, by_cls, by_month, by_mkt, aggs = 0.0, defaultdict(float), defaultdict(lambda: defaultdict(float)), \
        defaultdict(lambda: defaultdict(float)), Counter()
    for r in rows:
        usd, c = float(r.get("bonus_usd") or 0), cls_of[r["tx"]]
        month = dt.datetime.fromtimestamp(int(float(r["ts"])), dt.timezone.utc).strftime("%Y-%m") if r.get("ts") else "?"
        tot += usd
        by_cls[c] += usd
        by_month[month][c] += usd
        by_mkt[r.get("market") or r.get("pair") or "?"][c] += usd   # deep_liqs: market · Stage 1 liqs.csv: pair
        for g in agg_of[r["tx"]]:
            aggs[g] += 1
    say(f"SVR CHECK - Base Morpho, {len(rows)} biggest liquidations from {a.liqs} (GROSS bonus USD, OBSERVED class)")
    say(f"total GROSS ${tot:,.0f}")
    for c in ("SVR", "PUBLIC"):
        say(f"   {c:7s} ${by_cls[c]:>12,.0f}  {100 * by_cls[c] / max(tot, 1e-9):5.1f}%")
    say("\nby month (share SVR):")
    for mth in sorted(by_month):
        v = by_month[mth]
        t = v["SVR"] + v["PUBLIC"]
        say(f"   {mth}  ${t:>12,.0f}  SVR {100 * v['SVR'] / max(t, 1e-9):5.1f}%")
    say("\nby market (share SVR):")
    for mk, v in sorted(by_mkt.items(), key=lambda kv: -(kv[1]["SVR"] + kv[1]["PUBLIC"])):
        t = v["SVR"] + v["PUBLIC"]
        say(f"   {mk:20s} ${t:>12,.0f}  SVR {100 * v['SVR'] / max(t, 1e-9):5.1f}%")
    say("\naggregators that sent the SVR price (liquidations):")
    for g, n in aggs.most_common():
        say(f"   {g}  {n}")
    say("\nREAD: SVR = the price was written inside the winner's own tx (Chainlink OEV auction): a speed / validity-tx bot")
    say("      cannot take these; only the auction winner can. PUBLIC = the price was public before -> our race.")
    os.makedirs(a.out_dir, exist_ok=True)
    path = os.path.join(a.out_dir, "svr_report.txt")
    with open(path, "w") as fh:
        fh.write("\n".join(OUT) + "\n")
    print(f"saved {path} ({rpc.calls} RPC calls)")


if __name__ == "__main__":
    main()
