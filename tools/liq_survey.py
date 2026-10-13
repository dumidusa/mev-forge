#!/usr/bin/env python3
"""
Liquidation competition survey v3 (Ethereum mainnet, Google BigQuery).

Goal: rank lending markets by how EASY they are to win.

For every successful liquidation in the last N days:
  OBSERVED   market, winning bot, gas, priority fee, tx position in block
  OBSERVED   direct ETH bribe to the block builder (traces: value sent to the
             block's fee recipient inside the same tx)
  ESTIMATED  "oracle backrun": a Chainlink price update happened EARLIER IN
             THE SAME BLOCK  -> bots were racing to react to that update.
             Low backrun share = liquidations happen later = slower market.

Per market it reports:
  liquidations, per day, distinct bots/wallets, share of the top bot,
  median TOTAL COST TO WIN (gas incl. priority + builder bribe, in ETH),
  share of liquidations that paid a builder bribe, oracle-backrun share,
  median position in block, and an EASE score (higher = easier).

Events covered (all forks using the same event are found automatically):
  aave_style   LiquidationCall   Aave V2/V3, Spark and forks
  compound_v2  LiquidateBorrow   Compound V2 and forks (per cToken)
  compound_v3  AbsorbCollateral  Compound III
  morpho_blue  Liquidate         Morpho Blue (per market id)
Not covered: protocols with other event formats (e.g. Euler, Fluid, Liquity).
Not computed: bribe as % of profit (needs token prices) -> total cost in ETH instead.

Setup: pip3 install --upgrade google-cloud-bigquery ; gcloud auth application-default login
Run:   python3 tools/liq_survey.py --project <your-project> --days 30
"""
import argparse
import csv
import statistics
import sys
from collections import defaultdict

try:
    from google.cloud import bigquery
except ImportError:
    sys.exit("missing library: run  pip3 install --upgrade google-cloud-bigquery")

LIQ_TOPICS = {
    "0xe413a321e8681d831f4dbccbca790d2952b56f977908e45be37335533e005286": "aave_style",
    "0x298637f684da70674f26509b10f07ec2fbc77a335ab1e7d6215a4b2484d8bb52": "compound_v2",
    "0x9850ab1af75177e4a9201c65a2cf7976d5d28e40ef63494b44366f86b2f9412e": "compound_v3",
    "0xa4946ede45d0c6f06a0f5ce92c9ad3b4751452d2fe0e25010783bcab57a67e41": "morpho_blue",
}
TOPIC_ANSWER_UPDATED = "0x0559884fd3a460db3073b7fc896cc77986f16e378210ded43186175bf646fc5f"  # Chainlink

KNOWN = {
    "0x87870bca3f3fd6335c3f4ce8392d69350b4fa4e2": "Aave V3 core",
    "0x7d2768de32b0b80b7a3454c06bdac94a69ddc7a9": "Aave V2",
    "0xc13e21b648a5ee794902342038ff3adab66be987": "Spark",
    "0xc3d688b66703497daa19211eedff47f25384cdc3": "Compound V3 USDC",
    "0xa17581a9e3356d9a858b789d68b4d866e593ae94": "Compound V3 WETH",
    "0xbbbbbbbbbb9cc5e90e3b3af64bdaf62c37eeffcb": "Morpho Blue",
}

DS = "bigquery-public-data.crypto_ethereum"


def sql(days):
    win = f"TIMESTAMP_SUB(CURRENT_TIMESTAMP(), INTERVAL {days} DAY)"
    liq_list = ", ".join(f"'{t}'" for t in LIQ_TOPICS)
    return f"""
WITH lg AS (
  SELECT block_number, block_timestamp, transaction_hash, transaction_index, log_index, address,
         topics[SAFE_OFFSET(0)] AS topic0, topics[SAFE_OFFSET(1)] AS topic1
  FROM `{DS}.logs`
  WHERE block_timestamp >= {win}
    AND topics[SAFE_OFFSET(0)] IN ({liq_list}, '{TOPIC_ANSWER_UPDATED}')
),
liq AS (SELECT * FROM lg WHERE topic0 != '{TOPIC_ANSWER_UPDATED}'),
orc AS (
  SELECT block_number, MIN(log_index) AS first_oracle_log
  FROM lg WHERE topic0 = '{TOPIC_ANSWER_UPDATED}'
    AND block_number IN (SELECT block_number FROM liq)
  GROUP BY block_number
),
tx AS (
  SELECT `hash`, from_address, to_address, receipt_gas_used, receipt_effective_gas_price, receipt_status
  FROM `{DS}.transactions`
  WHERE block_timestamp >= {win} AND `hash` IN (SELECT transaction_hash FROM liq)
),
blk AS (
  SELECT number, base_fee_per_gas, miner
  FROM `{DS}.blocks`
  WHERE timestamp >= {win} AND number IN (SELECT block_number FROM liq)
),
bribe AS (
  SELECT tr.transaction_hash, SUM(tr.value) AS paid
  FROM `{DS}.traces` tr
  JOIN blk b ON b.number = tr.block_number
  WHERE tr.block_timestamp >= {win}
    AND tr.transaction_hash IN (SELECT transaction_hash FROM liq)
    AND tr.to_address = b.miner AND tr.value > 0 AND tr.status = 1
  GROUP BY tr.transaction_hash
)
SELECT l.block_number, UNIX_SECONDS(l.block_timestamp) AS ts, l.transaction_hash, l.transaction_index,
       l.log_index, l.address AS emitter, l.topic0, l.topic1,
       t.from_address AS eoa, t.to_address AS bot, t.receipt_gas_used AS gas_used,
       CAST(t.receipt_effective_gas_price AS STRING) AS eff_price,
       CAST(b.base_fee_per_gas AS STRING) AS base_fee,
       CAST(COALESCE(br.paid, 0) AS STRING) AS bribe_wei,
       (o.first_oracle_log IS NOT NULL AND o.first_oracle_log < l.log_index) AS after_oracle
FROM liq l
JOIN tx t ON t.`hash` = l.transaction_hash
JOIN blk b ON b.number = l.block_number
LEFT JOIN bribe br ON br.transaction_hash = l.transaction_hash
LEFT JOIN orc o ON o.block_number = l.block_number
WHERE t.receipt_status = 1
ORDER BY l.block_number, l.log_index"""


def to_int(s):
    try:
        return int(float(s)) if s not in (None, "") else 0
    except ValueError:
        return 0


def ease(m):
    """Higher = easier. Few bots, cheap to win, rarely an oracle race, enough volume."""
    bots_term = 1 / m["bots"]
    cost_term = 1 / (1 + m["median_cost_eth"] * 100)         # 0.01 ETH -> 0.5
    race_term = 1 - m["oracle_backrun_share"]
    volume_term = min(m["per_day"], 5) / 5                     # saturates at 5/day
    return round(100 * (0.35 * bots_term + 0.25 * cost_term + 0.2 * race_term + 0.2 * volume_term), 1)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--project", required=True, help="your GCP project id")
    ap.add_argument("--days", type=int, default=30)
    ap.add_argument("--max-gb", type=float, default=500)
    ap.add_argument("--yes", action="store_true")
    a = ap.parse_args()

    client = bigquery.Client(project=a.project)
    q = sql(a.days)
    dry = client.query(q, job_config=bigquery.QueryJobConfig(dry_run=True, use_query_cache=False))
    gb = dry.total_bytes_processed / 1e9
    print(f"dry run: {gb:.1f} GB will be scanned (free tier: 1000 GB / month)")
    if gb > a.max_gb:
        sys.exit(f"aborting: above --max-gb {a.max_gb} (try fewer --days)")
    if not a.yes and input("run it? [y/N] ").strip().lower() != "y":
        sys.exit("cancelled")

    print("running (a few minutes)...")
    rows = list(client.query(q).result())
    print(f"liquidation events: {len(rows)}")
    if not rows:
        sys.exit("no liquidations found in range")

    events = []
    with open("liq_txs.csv", "w", newline="") as f:
        w = csv.writer(f)
        w.writerow(["block", "ts", "tx", "tx_index", "log_index", "kind", "market", "emitter", "eoa", "bot",
                    "gas_used", "priority_gwei", "gas_cost_eth", "builder_bribe_eth", "total_cost_eth",
                    "after_oracle_update"])
        for r in rows:
            kind = LIQ_TOPICS[r.topic0]
            market = r.topic1 if kind == "morpho_blue" else r.emitter
            bot = r.eoa if (r.bot or "").lower() == (r.emitter or "").lower() else r.bot
            eff, base = to_int(r.eff_price), to_int(r.base_fee)
            prio = max(eff - base, 0) / 1e9
            gas_cost = (r.gas_used or 0) * eff / 1e18
            bribe = to_int(r.bribe_wei) / 1e18
            total = gas_cost + bribe
            events.append(dict(ts=r.ts, kind=kind, market=market, emitter=r.emitter, eoa=r.eoa, bot=bot,
                               prio=prio, total=total, bribe=bribe, txi=r.transaction_index,
                               oracle=bool(r.after_oracle)))
            w.writerow([r.block_number, r.ts, r.transaction_hash, r.transaction_index, r.log_index, kind, market,
                        r.emitter, r.eoa, bot, r.gas_used, f"{prio:.4f}", f"{gas_cost:.6f}", f"{bribe:.6f}",
                        f"{total:.6f}", int(bool(r.after_oracle))])

    by = defaultdict(list)
    for e in events:
        by[(e["kind"], e["market"])].append(e)
    out = []
    for (kind, market), evs in by.items():
        bots = defaultdict(int)
        for e in evs:
            bots[e["bot"]] += 1
        m = dict(
            kind=kind, market=market, label=KNOWN.get(evs[0]["emitter"], ""),
            liquidations=len(evs), per_day=round(len(evs) / a.days, 2),
            bots=len(bots), wallets=len({e["eoa"] for e in evs}),
            top_bot_share=round(max(bots.values()) / len(evs), 3),
            median_cost_eth=round(statistics.median(e["total"] for e in evs), 6),
            bribe_share=round(sum(1 for e in evs if e["bribe"] > 0) / len(evs), 3),
            median_priority_gwei=round(statistics.median(e["prio"] for e in evs), 3),
            oracle_backrun_share=round(sum(1 for e in evs if e["oracle"]) / len(evs), 3),
            median_tx_index=statistics.median(e["txi"] for e in evs),
        )
        m["ease"] = ease(m)
        out.append(m)
    out.sort(key=lambda m: -m["ease"])

    with open("liq_markets.csv", "w", newline="") as f:
        w = csv.DictWriter(f, fieldnames=list(out[0].keys()))
        w.writeheader()
        w.writerows(out)

    hdr = f"{'ease':>5} {'kind':12} {'market':14} {'label':16} {'liqs':>5} {'/day':>5} {'bots':>4} {'top%':>5} " \
          f"{'cost ETH':>9} {'bribe%':>6} {'race%':>6} {'txidx':>5}"
    for title, rows_ in (("EASIEST MARKETS (min 3 liquidations)", [m for m in out if m["liquidations"] >= 3][:25]),
                         ("BIGGEST MARKETS", sorted(out, key=lambda m: -m["liquidations"])[:10])):
        print("\n" + title)
        print(hdr)
        for m in rows_:
            print(f"{m['ease']:5.1f} {m['kind']:12} {m['market'][:14]:14} {m['label'][:16]:16} {m['liquidations']:5d} "
                  f"{m['per_day']:5.1f} {m['bots']:4d} {m['top_bot_share']*100:4.0f}% {m['median_cost_eth']:9.5f} "
                  f"{m['bribe_share']*100:5.0f}% {m['oracle_backrun_share']*100:5.0f}% {m['median_tx_index']:5.0f}")
    print("""
cost ETH = median total paid to win (gas incl. priority + direct builder bribe)   [OBSERVED]
bribe%   = liquidations that paid the builder directly                             [OBSERVED]
race%    = liquidations right after a Chainlink update in the same block           [ESTIMATED proxy]
txidx    = median position in block (0-2 = usually a bundle at the top)            [OBSERVED]
ease     = ranking score from the columns above (higher = easier)                  [heuristic]
saved: liq_txs.csv, liq_markets.csv""")


if __name__ == "__main__":
    main()
