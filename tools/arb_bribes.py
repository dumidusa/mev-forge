#!/usr/bin/env python3
"""
What do REAL arbitrage bots pay the block builder?  (replaces the 0% builder ASSUMPTION of `mevsim scan`)

Input: the arbitrage txs that really happened on chain, already found by `mevsim scan`
       (table scan_hist_arbs in your SQLite db: tx hash, observed gross profit, gas, fees).

For each tx, from Google BigQuery (bigquery-public-data.crypto_ethereum):
  OBSERVED  priority fee paid      = gasUsed x (effectiveGasPrice - baseFee)
  OBSERVED  coinbase transfer      = ETH sent to the block's fee recipient inside the tx (traces)
  OBSERVED  gross profit           = cycle output - input (from scan_hist_arbs, WETH-start cycles)

  profit before builder = gross - gasUsed x baseFee          (base fee is burned, not paid to anyone)
  builder share         = (priority fee + coinbase) / profit before builder

Then every opportunity of the scan (the same 1305 "economic opportunities") is re-priced with the share
that REAL bots of the same profit size paid -> realistic total, split by size and by visibility
(public = visible at block start; backrun_only = needs the tx before inclusion, i.e. mempool access).

Two scenarios, because the few big observed arbs paid ~0% (likely integrated/private flow, not open):
  OBSERVED     each size pays what real winners of that size paid
  COMPETITIVE  sizes above 0.1 ETH pay the share of the most competitive measured size instead

Setup: pip install google-cloud-bigquery ; gcloud auth application-default login
Run:   python3 tools/arb_bribes.py --db data/mev.db --project <gcp-project>
       python3 tools/arb_bribes.py --db data/mev.db --from-csv arb_bribes.csv   # reuse, no BigQuery
Output: arb_bribes_report.txt, arb_bribes.csv, arb_realistic.csv
"""
import argparse
import csv
import os
import sqlite3
import statistics
import sys
from collections import defaultdict

WETH = "0xc02aaa39b223fe8d0a0e5c4f27ead9083c756cc2"
DS = "bigquery-public-data.crypto_ethereum"
BUCKETS = [(0, 0.01), (0.01, 0.1), (0.1, 1), (1, 10), (10, float("inf"))]  # ETH, profit before builder


# ======================================================================== input
def latest_run(con):
    r = con.execute("SELECT run_id, start_block, end_block FROM scan_runs ORDER BY created_at DESC LIMIT 1").fetchone()
    if not r:
        sys.exit("no scan run in this db: run `mevsim scan` first")
    return r


def load_arbs(con, run_id):
    """One row per tx: WETH-start cycles summed (a tx may hold several sub-cycles)."""
    rows = con.execute(
        "SELECT tx_hash, block_number, start_token, observed_gross, gas_used, effective_gas_price, base_fee "
        "FROM scan_hist_arbs WHERE run_id = ?", (run_id,)).fetchall()
    txs, skipped = {}, 0
    for h, blk, start, gross, gas, eff, base in rows:
        if (start or "").lower() != WETH:
            skipped += 1
            continue
        t = txs.setdefault(h.lower(), dict(tx=h.lower(), block=blk, gross_wei=0, gas=gas, eff=eff, base=base))
        t["gross_wei"] += int(gross)
    return list(txs.values()), skipped


# ======================================================================== BigQuery
def sql():
    return f"""
WITH b AS (
  SELECT number, miner, CAST(base_fee_per_gas AS STRING) AS base_fee
  FROM `{DS}.blocks`
  WHERE timestamp BETWEEN @t0 AND @t1 AND number BETWEEN @b0 AND @b1
),
tx AS (
  SELECT `hash`, block_number, to_address, from_address, receipt_gas_used,
         CAST(receipt_effective_gas_price AS STRING) AS eff, receipt_status
  FROM `{DS}.transactions`
  WHERE block_timestamp BETWEEN @t0 AND @t1 AND `hash` IN UNNEST(@hashes)
),
cb AS (
  SELECT tr.transaction_hash, SUM(tr.value) AS paid
  FROM `{DS}.traces` tr JOIN b ON b.number = tr.block_number
  WHERE tr.block_timestamp BETWEEN @t0 AND @t1 AND tr.transaction_hash IN UNNEST(@hashes)
    AND tr.to_address = b.miner AND tr.value > 0 AND tr.status = 1
  GROUP BY tr.transaction_hash
)
SELECT tx.`hash` AS tx, tx.to_address AS bot, tx.from_address AS eoa, tx.receipt_gas_used AS gas, tx.eff,
       b.base_fee, CAST(COALESCE(cb.paid, 0) AS STRING) AS coinbase_wei
FROM tx JOIN b ON b.number = tx.block_number LEFT JOIN cb ON cb.transaction_hash = tx.`hash`
WHERE tx.receipt_status = 1"""


def fetch_payments(project, txs, start_block, end_block, max_gb, yes):
    try:
        from google.cloud import bigquery
    except ImportError:
        sys.exit("missing library: pip install google-cloud-bigquery")
    client = bigquery.Client(project=project)
    bounds = list(client.query(
        f"SELECT MIN(timestamp) t0, MAX(timestamp) t1 FROM `{DS}.blocks` WHERE number BETWEEN {start_block} AND {end_block}"
    ).result())[0]
    params = [bigquery.ScalarQueryParameter("t0", "TIMESTAMP", bounds.t0),
              bigquery.ScalarQueryParameter("t1", "TIMESTAMP", bounds.t1),
              bigquery.ScalarQueryParameter("b0", "INT64", start_block),
              bigquery.ScalarQueryParameter("b1", "INT64", end_block),
              bigquery.ArrayQueryParameter("hashes", "STRING", [t["tx"] for t in txs])]
    q = sql()
    dry = client.query(q, job_config=bigquery.QueryJobConfig(query_parameters=params, dry_run=True,
                                                             use_query_cache=False))
    gb = dry.total_bytes_processed / 1e9
    print(f"dry run: {gb:.1f} GB will be scanned (free tier: 1000 GB / month)")
    if gb > max_gb:
        sys.exit(f"aborting: above --max-gb {max_gb}")
    if not yes and input("run it? [y/N] ").strip().lower() != "y":
        sys.exit("cancelled")
    rows = client.query(q, job_config=bigquery.QueryJobConfig(query_parameters=params)).result()
    return {r.tx.lower(): dict(bot=(r.bot or "").lower(), eoa=(r.eoa or "").lower(), gas=r.gas, eff=r.eff,
                               base_fee=r.base_fee, coinbase_wei=r.coinbase_wei) for r in rows}


# ======================================================================== analysis (pure)
def to_int(s):
    try:
        return int(s) if s not in (None, "") else 0
    except (TypeError, ValueError):
        return int(float(s))


def measure(t, pay):
    """Adds pre-builder profit, priority, coinbase and share (all ETH) to tx t. None if unusable."""
    gas = to_int(pay.get("gas", t["gas"]))
    eff = to_int(pay.get("eff", t["eff"]))
    base = to_int(pay.get("base_fee", t["base"]))
    gross = t["gross_wei"] / 1e18
    base_cost = gas * base / 1e18
    prio = gas * max(eff - base, 0) / 1e18
    cb = to_int(pay.get("coinbase_wei")) / 1e18
    pre = gross - base_cost
    out = dict(t, bot=pay.get("bot", ""), gross_eth=gross, base_cost_eth=base_cost, priority_eth=prio,
               coinbase_eth=cb, paid_eth=prio + cb, pre_builder_eth=pre, kept_eth=pre - prio - cb,
               share=(prio + cb) / pre if pre > 0 else None)
    return out


def summarize(rows):
    ok = [r for r in rows if r["share"] is not None]
    pre = sum(r["pre_builder_eth"] for r in ok)
    paid = sum(r["paid_eth"] for r in ok)
    res = dict(n=len(ok), excluded=len(rows) - len(ok), pre=pre, paid=paid,
               weighted=paid / pre if pre > 0 else None,
               median=statistics.median(r["share"] for r in ok) if ok else None,
               coinbase_txs=sum(1 for r in ok if r["coinbase_eth"] > 0),
               coinbase_eth=sum(r["coinbase_eth"] for r in ok), priority_eth=sum(r["priority_eth"] for r in ok))
    res["buckets"] = []
    for lo, hi in BUCKETS:
        b = [r for r in ok if lo <= r["pre_builder_eth"] < hi]
        bp, bpaid = sum(r["pre_builder_eth"] for r in b), sum(r["paid_eth"] for r in b)
        res["buckets"].append(dict(lo=lo, hi=hi, n=len(b), pre=bp, paid=bpaid,
                                   weighted=bpaid / bp if bp > 0 else None,
                                   median=statistics.median(r["share"] for r in b) if b else None))
    bots = defaultdict(lambda: [0, 0.0, 0.0])
    for r in ok:
        x = bots[r["bot"]]
        x[0] += 1
        x[1] += r["pre_builder_eth"]
        x[2] += r["paid_eth"]
    res["bots"] = sorted(bots.items(), key=lambda kv: -kv[1][1])
    return res


# ======================================================================== re-pricing the scan
def load_opps(con, run_id):
    """The scan's economic opportunities: kind='valid' groups -> their candidate (same set as the report)."""
    q = ("SELECT g.group_id, c.net_pre_builder, c.gas_used, c.priority_fee, c.eth_usd, e.class "
         "FROM scan_groups g JOIN scan_candidates c ON c.run_id = g.run_id AND c.cand_id = g.cand_id "
         "LEFT JOIN scan_episodes e ON e.run_id = g.run_id AND e.episode_id = g.best_episode "
         "WHERE g.run_id = ? AND g.kind = 'valid'")
    out = []
    for gid, pre, gas, prio, ethusd, cls in con.execute(q, (run_id,)):
        if pre in (None, ""):
            continue
        # the scan's pre-builder profit already paid an ESTIMATED priority fee: add it back, because the
        # measured share is relative to (gross - base-fee gas) and already includes the priority fee
        pre_base = (to_int(pre) + (gas or 0) * to_int(prio)) / 1e18
        out.append(dict(group=gid, pre_base_eth=pre_base, eth_usd=rat_float(ethusd), cls=cls or "?"))
    return out


def rat_float(x):
    if x in (None, ""):
        return None
    if "/" in str(x):
        a, b = str(x).split("/")
        return int(a) / int(b)
    return float(x)


def bucket_shares(summary, mode):
    """Share per BUCKETS entry. OBSERVED: measured (empty bucket -> nearest measured).
    COMPETITIVE: buckets >= 0.1 ETH use the highest measured share of the sizes below 0.1 ETH."""
    measured = [b["weighted"] for b in summary["buckets"]]
    filled = list(measured)
    for i, v in enumerate(filled):
        if v is None:
            near = [measured[j] for j in sorted(range(len(measured)), key=lambda j: abs(j - i)) if measured[j] is not None]
            filled[i] = near[0] if near else 0.0
    if mode == "competitive":
        small = [filled[i] for i, (lo, hi) in enumerate(BUCKETS) if hi <= 0.1]
        top = max(small) if small else 0.0
        filled = [filled[i] if hi <= 0.1 else max(filled[i], top) for i, (lo, hi) in enumerate(BUCKETS)]
    return filled


def reprice(opps, shares):
    rows = []
    for o in opps:
        i = next(k for k, (lo, hi) in enumerate(BUCKETS) if o["pre_base_eth"] < hi)
        net = max(o["pre_base_eth"] * (1 - shares[i]), 0.0)
        rows.append(dict(o, bucket=i, share=shares[i], net_eth=net))
    return rows


def realistic_report(opps, summary, days, say):
    say("\n" + "=" * 92)
    say(f"REALISTIC SCAN RESULT  ({len(opps)} economic opportunities, {days:.2f} days)")
    say("=" * 92)
    eth_usd = statistics.median([o["eth_usd"] for o in opps if o["eth_usd"]] or [0]) or None
    results = {}
    for mode in ("observed", "competitive"):
        sh = bucket_shares(summary, mode)
        rows = reprice(opps, sh)
        results[mode] = rows
        tot = sum(r["net_eth"] for r in rows)
        say(f"\n{mode.upper()} builder shares: " + "  ".join(
            f"{fmt_bucket(lo, hi)} {100 * v:.0f}%" for (lo, hi), v in zip(BUCKETS, sh)))
        say(f"   {'size (before builder)':>22} {'opps':>5} {'before builder':>15} {'after builder':>14}")
        for i, (lo, hi) in enumerate(BUCKETS):
            b = [r for r in rows if r["bucket"] == i]
            say(f"   {fmt_bucket(lo, hi):>22} {len(b):5d} {sum(r['pre_base_eth'] for r in b):12.3f} ETH "
                f"{sum(r['net_eth'] for r in b):11.3f} ETH")
        for cls in sorted({r["cls"] for r in rows}):
            c = [r for r in rows if r["cls"] == cls]
            say(f"   {'class ' + cls:>22} {len(c):5d} {sum(r['pre_base_eth'] for r in c):12.3f} ETH "
                f"{sum(r['net_eth'] for r in c):11.3f} ETH")
        say(f"   {'TOTAL':>22} {len(rows):5d} {sum(r['pre_base_eth'] for r in rows):12.3f} ETH {tot:11.3f} ETH")
        if eth_usd and days > 0:
            day = tot / days * eth_usd
            say(f"   = ${day:,.0f}/day for ALL bots together   -> you at 10% capture: ${day * 0.1:,.0f}/day "
                f"(${day * 0.1 * 30:,.0f}/month)   [ETH ${eth_usd:,.0f}, median of the scan]")
    say("""
OBSERVED     = each opportunity pays what real winners of the same size paid. The few big observed arbs
               paid ~0%, so big opportunities stay big here: an UPPER bound for a newcomer.
COMPETITIVE  = sizes >= 0.1 ETH pay at least the most competitive small-size share: what a new bot
               should plan with, since it has no private flow or builder deal.
backrun_only = needs mempool access; on Ethereum most order flow is private now -> hard to get.
10% capture  = ASSUMED share of these opportunities a new bot wins.""")
    return results


def fmt_bucket(lo, hi):
    return f"{lo:g}-{hi:g} ETH" if hi != float("inf") else f">={lo:g} ETH"


def load_measured_csv(path):
    rows = []
    with open(path) as f:
        for r in csv.DictReader(f):
            d = {k: (float(v) if k not in ("tx", "bot", "block") and v not in ("", None) else v) for k, v in r.items()}
            d["share"] = None if r.get("share") in ("", None) else float(r["share"])
            rows.append(d)
    return rows


def pct(x):
    return "-" if x is None else f"{100 * x:.1f}%"


def report(s, run, skipped, scan_pre_builder, say):
    say("=" * 92)
    say(f"REAL BUILDER PAYMENTS OF OBSERVED ARBITRAGE   run {run[0]}   blocks {run[1]}..{run[2]}")
    say("=" * 92)
    say(f"arbitrage txs measured: {s['n']}  (WETH-start cycles; {skipped} non-WETH sub-cycles and "
        f"{s['excluded']} txs with no profit before builder skipped)")
    say(f"profit before builder:  {s['pre']:.4f} ETH   paid to builder: {s['paid']:.4f} ETH "
        f"(priority {s['priority_eth']:.4f} + coinbase {s['coinbase_eth']:.4f})")
    say(f"txs using a coinbase transfer: {s['coinbase_txs']} of {s['n']}")
    say(f"\nBUILDER SHARE   profit-weighted {pct(s['weighted'])}   median tx {pct(s['median'])}   [OBSERVED]")
    say(f"\n{'profit before builder':>24} {'txs':>6} {'ETH':>11} {'weighted':>9} {'median':>8}")
    for b in s["buckets"]:
        rng = f"{b['lo']:g} - {b['hi']:g} ETH" if b["hi"] != float("inf") else f">= {b['lo']:g} ETH"
        say(f"{rng:>24} {b['n']:6d} {b['pre']:11.4f} {pct(b['weighted']):>9} {pct(b['median']):>8}")
    say("\nTOP BOTS (by profit before builder)")
    for bot, (n, pre, paid) in s["bots"][:10]:
        say(f"   {bot}  {n:5d} txs  {pre:10.4f} ETH  paid {pct(paid / pre if pre > 0 else None)}")
    if s["weighted"] is not None:
        bps = round(10_000 * s["weighted"])
        say(f"\nUSE IN THE SCANNER:  mevsim scan --db <db> --priority-gwei 0 --builder-share-bps {bps}")
        say("   (priority 0: the measured share already contains the priority fee, so it is not counted twice)")
        if scan_pre_builder:
            say(f"   quick estimate: {scan_pre_builder:.1f} ETH before builder x (1 - {pct(s['weighted'])}) "
                f"= {scan_pre_builder * (1 - s['weighted']):.1f} ETH over the scan range  [ESTIMATED; re-run for exact]")
    say("""
share     = (priority fee + coinbase transfer) / (gross - base-fee gas)       [OBSERVED]
weighted  = sum paid / sum profit (what matters for total profit)  median = typical single tx
Only arbitrage that really landed is measured: losing bids are not visible, and bots that won paid at
least this much -> a new bot competing for the same opportunities should expect to pay similar shares.""")


OUT_DIR = "."


def main():
    global OUT_DIR
    ap = argparse.ArgumentParser()
    ap.add_argument("--db", default="data/mev.db", help="SQLite db with a `mevsim scan` run")
    ap.add_argument("--run", help="scan run id (default: latest)")
    ap.add_argument("--project", help="your GCP project id (BigQuery); not needed with --from-csv")
    ap.add_argument("--from-csv", help="reuse a previous arb_bribes.csv instead of querying BigQuery")
    ap.add_argument("--max-gb", type=float, default=900)
    ap.add_argument("--scan-pre-builder-eth", type=float, default=888.872034,
                    help="total net with 0%% builder from the scan report (for the quick estimate)")
    ap.add_argument("--yes", action="store_true")
    ap.add_argument("--out-dir", default=os.path.join("results", "01-eth-v2-arbitrage"), help="where results are written")
    a = ap.parse_args()
    OUT_DIR = a.out_dir
    os.makedirs(OUT_DIR, exist_ok=True)
    if not os.path.exists(a.db):
        sys.exit(f"{a.db} not found: pass --db /path/to/mev.db (the db your `mevsim scan` used)")
    con = sqlite3.connect(a.db)
    run = latest_run(con) if not a.run else con.execute(
        "SELECT run_id, start_block, end_block FROM scan_runs WHERE run_id = ?", (a.run,)).fetchone()
    if not run:
        sys.exit(f"run {a.run} not found")
    txs, skipped = load_arbs(con, run[0])
    print(f"run {run[0]}: {len(txs)} WETH-start arbitrage txs")
    if not txs:
        sys.exit("no observed arbitrage txs in this run")
    if a.from_csv:
        rows = load_measured_csv(a.from_csv)
        print(f"reusing {len(rows)} measured txs from {a.from_csv} (no BigQuery)")
    else:
        if not a.project:
            sys.exit("need --project (BigQuery) or --from-csv arb_bribes.csv")
        pays = fetch_payments(a.project, txs, run[1], run[2], a.max_gb, a.yes)
        print(f"BigQuery returned {len(pays)} of {len(txs)} txs")
        rows = [measure(t, pays[t["tx"]]) for t in txs if t["tx"] in pays]
    s = summarize(rows)
    out = []

    def say(x=""):
        print(x)
        out.append(x)

    report(s, run, skipped, a.scan_pre_builder_eth, say)
    opps = load_opps(con, run[0])
    days = (run[2] - run[1] + 1) * 12 / 86400  # 12 s slots [ESTIMATED: ignores missed slots]
    if opps:
        res = realistic_report(opps, s, days, say)
        with open(os.path.join(OUT_DIR, "arb_realistic.csv"), "w", newline="") as f:
            w = csv.writer(f)
            w.writerow(["group", "class", "pre_builder_eth", "share_observed", "net_observed_eth",
                        "share_competitive", "net_competitive_eth"])
            for ro, rc in zip(res["observed"], res["competitive"]):
                w.writerow([ro["group"], ro["cls"], ro["pre_base_eth"], ro["share"], ro["net_eth"], rc["share"], rc["net_eth"]])
    else:
        say("\n(no opportunities found in scan_groups/scan_candidates for this run: realistic re-pricing skipped)")
    if a.from_csv:
        with open(os.path.join(OUT_DIR, "arb_bribes_report.txt"), "w") as f:
            f.write("\n".join(out) + "\n")
        print(f"\nsaved in {OUT_DIR}/: arb_bribes_report.txt arb_realistic.csv")
        return
    cols = ["tx", "block", "bot", "gross_eth", "base_cost_eth", "pre_builder_eth", "priority_eth", "coinbase_eth",
            "paid_eth", "kept_eth", "share"]
    with open(os.path.join(OUT_DIR, "arb_bribes.csv"), "w", newline="") as f:
        w = csv.DictWriter(f, fieldnames=cols, extrasaction="ignore")
        w.writeheader()
        w.writerows(rows)
    with open(os.path.join(OUT_DIR, "arb_bribes_report.txt"), "w") as f:
        f.write("\n".join(out) + "\n")
    print(f"\nsaved in {OUT_DIR}/: arb_bribes_report.txt arb_bribes.csv arb_realistic.csv")


if __name__ == "__main__":
    main()
