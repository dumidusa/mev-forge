#!/usr/bin/env python3
"""
Liquidation survey for ARBITRUM (Google BigQuery: goog_blockchain_arbitrum_one_us).

Ranks lending markets by MONEY PER COMPETITOR, so tiny "dust" markets with
one lonely bot do not look attractive.

Per liquidation:
  OBSERVED   market, winning bot, gas cost, position in block
  OBSERVED   amount repaid (decoded from the event / matching token Transfer)
  ESTIMATED  USD value (current token prices applied to the period)
  ESTIMATED  "race": a Chainlink price update earlier in the same block
  ASSUMED    liquidation bonus % (default 5%, real value differs per market)

Arbitrum has no block builders / bribes: ordering is first-come-first-served
(plus the Timeboost express lane), so competition = number of bots + speed.

Events: Aave-style LiquidationCall (Aave V3 + forks), Compound V2 LiquidateBorrow
(+ forks), Compound V3 AbsorbCollateral, Morpho Blue Liquidate.
Not covered: Dolomite, Silo, GMX-style perps, other event formats.

Run:  python3 tools/liq_survey_arb.py --project <your-project> --days 30
"""
import argparse
import csv
import json
import statistics
import sys
import urllib.request
from collections import defaultdict

try:
    from google.cloud import bigquery
except ImportError:
    sys.exit("missing library: run  pip3 install --upgrade google-cloud-bigquery")

DS = "bigquery-public-data.goog_blockchain_arbitrum_one_us"

LIQ_TOPICS = {
    "0xe413a321e8681d831f4dbccbca790d2952b56f977908e45be37335533e005286": "aave_style",
    "0x298637f684da70674f26509b10f07ec2fbc77a335ab1e7d6215a4b2484d8bb52": "compound_v2",
    "0x9850ab1af75177e4a9201c65a2cf7976d5d28e40ef63494b44366f86b2f9412e": "compound_v3",
    "0xa4946ede45d0c6f06a0f5ce92c9ad3b4751452d2fe0e25010783bcab57a67e41": "morpho_blue",
}
T_ANSWER = "0x0559884fd3a460db3073b7fc896cc77986f16e378210ded43186175bf646fc5f"  # Chainlink AnswerUpdated
T_TRANSFER = "0xddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef"  # ERC-20 Transfer

KNOWN = {
    "0x794a61358d6845594f94dc1db02a252b5b4814ad": "Aave V3",
    "0xf4b1486dd74d07706052a33d31d7c0aafd0659e1": "Radiant V2",
    "0x9c4ec768c28520b50860ea7a15bd7213a9ff58bf": "Compound V3 USDC",
    "0xa5edbdd9646f8dff606d7448e414884c7d905dca": "Compound V3 USDC.e",
    "0x6f7d514bbd4aff3bcd1140b7344b32f063dee486": "Compound V3 WETH",
    "0x6c247b1f6182318877311737bac0844baa518f5e": "Morpho Blue",
}

# token -> (symbol, decimals, price key)
TOKENS = {
    "0xaf88d065e77c8cc2239327c5edb3a432268e5831": ("USDC", 6, "usd"),
    "0xff970a61a04b1ca14834a43f5de4533ebddb5cc8": ("USDC.e", 6, "usd"),
    "0xfd086bc7cd5c481dcc9c85ebe478a1c0b69fcbb9": ("USDT", 6, "usd"),
    "0xda10009cbd5d07dd0cecc66161fc93d7c9000da1": ("DAI", 18, "usd"),
    "0x82af49447d8a07e3bd95bd0d56f35241523fbab1": ("WETH", 18, "eth"),
    "0x5979d7b546e38e414f7e9822514be443a4800529": ("wstETH", 18, "wsteth"),
    "0x2f2a2543b76a4166549f7aab2e75bef0aefc5b0f": ("WBTC", 8, "btc"),
    "0x912ce59144191c1204e64559fe8253a0e49e6548": ("ARB", 18, "arb"),
}
GECKO = {"eth": "ethereum", "btc": "bitcoin", "arb": "arbitrum", "wsteth": "wrapped-steth"}


# ---------------------------------------------------------------- prices
def prices(args):
    p = {"usd": 1.0}
    try:
        url = "https://api.coingecko.com/api/v3/simple/price?vs_currencies=usd&ids=" + ",".join(GECKO.values())
        with urllib.request.urlopen(url, timeout=10) as r:
            data = json.load(r)
        for k, gid in GECKO.items():
            p[k] = float(data[gid]["usd"])
        print("prices (CoinGecko, now):", {k: round(v, 2) for k, v in p.items()})
    except Exception as e:  # offline / rate limited
        print(f"price fetch failed ({e}); using --eth-usd/--btc-usd/--arb-usd")
    for k, v in (("eth", args.eth_usd), ("btc", args.btc_usd), ("arb", args.arb_usd)):
        if v:
            p[k] = v
    p.setdefault("wsteth", p.get("eth", 0) * 1.2)
    missing = [k for k in ("eth", "btc", "arb") if k not in p]
    if missing:
        sys.exit(f"need prices for {missing}: pass e.g. --eth-usd 2500 --btc-usd 60000 --arb-usd 0.5")
    return p


# ---------------------------------------------------------------- schema helpers
class Cols:
    """Builds SQL that works with whatever exact column names/types the dataset uses."""

    def __init__(self, client, table):
        self.table = f"{DS}.{table}"
        self.f = {x.name: x for x in client.get_table(self.table).schema}

    def has(self, *names):
        return next((n for n in names if n in self.f), None)

    def num(self, *names):  # numeric column -> STRING expression
        n = self.has(*names)
        if n is None:
            return None
        fld = self.f[n]
        if fld.field_type == "RECORD":
            subs = [s.name for s in fld.fields]
            sub = next((s for s in ("string_value", "bignumeric_value") if s in subs), subs[0])
            return f"CAST({n}.{sub} AS STRING)"
        return f"CAST({n} AS STRING)"

    def need(self, *names):
        n = self.has(*names)
        if n is None:
            sys.exit(f"{self.table}: none of {names} found. Columns: {sorted(self.f)}\n"
                     "-> send this message to Claude")
        return n


def build_sql(client, days):
    lg = Cols(client, "logs")
    rc = Cols(client, "receipts")
    tx = Cols(client, "transactions")
    win = f"TIMESTAMP_SUB(CURRENT_TIMESTAMP(), INTERVAL {days} DAY)"

    for c in ("transaction_hash", "log_index", "address", "topics", "data", "block_number", "block_timestamp"):
        lg.need(c)
    txi = lg.has("transaction_index")
    # sender / bot / gas: receipts first, transactions as fallback
    src = rc if rc.has("from_address") and rc.has("to_address") else tx
    g = rc if rc.has("gas_used", "receipt_gas_used") else tx
    gas_used = g.num("gas_used", "receipt_gas_used")
    eff = g.num("effective_gas_price", "receipt_effective_gas_price", "gas_price")
    status = g.has("status", "receipt_status") or "NULL"
    if not (gas_used and eff):
        sys.exit(f"gas columns not found. receipts: {sorted(rc.f)} transactions: {sorted(tx.f)}")

    liq_list = ", ".join(f"'{t}'" for t in LIQ_TOPICS)
    return f"""
WITH lg AS (
  SELECT block_number, block_timestamp, transaction_hash, {txi or 'NULL'} AS txi, log_index,
         LOWER(address) AS address, LOWER(topics[SAFE_OFFSET(0)]) AS t0,
         LOWER(topics[SAFE_OFFSET(1)]) AS t1, LOWER(topics[SAFE_OFFSET(2)]) AS t2, data
  FROM `{lg.table}`
  WHERE block_timestamp >= {win}
    AND LOWER(topics[SAFE_OFFSET(0)]) IN ({liq_list}, '{T_ANSWER}', '{T_TRANSFER}')
),
liq AS (SELECT * FROM lg WHERE t0 IN ({liq_list})),
orc AS (
  SELECT block_number, MIN(log_index) AS first_oracle_log FROM lg
  WHERE t0 = '{T_ANSWER}' AND block_number IN (SELECT block_number FROM liq) GROUP BY block_number
),
xfer AS (
  SELECT transaction_hash, address AS token, data AS amount_hex FROM lg
  WHERE t0 = '{T_TRANSFER}' AND transaction_hash IN (SELECT transaction_hash FROM liq)
),
who AS (
  SELECT transaction_hash, LOWER(from_address) AS eoa, LOWER(to_address) AS bot
  FROM `{src.table}` WHERE block_timestamp >= {win} AND transaction_hash IN (SELECT transaction_hash FROM liq)
),
gas AS (
  SELECT transaction_hash, {gas_used} AS gas_used, {eff} AS eff_price, {status} AS status
  FROM `{g.table}`
  WHERE block_timestamp >= {win} AND transaction_hash IN (SELECT transaction_hash FROM liq)
)
SELECT l.block_number, UNIX_SECONDS(l.block_timestamp) AS ts, l.transaction_hash, l.txi, l.log_index,
       l.address AS emitter, l.t0, l.t1, l.t2, l.data, w.eoa, w.bot, g.gas_used, g.eff_price, g.status,
       (o.first_oracle_log IS NOT NULL AND o.first_oracle_log < l.log_index) AS after_oracle,
       ARRAY(SELECT AS STRUCT token, amount_hex FROM xfer x WHERE x.transaction_hash = l.transaction_hash) AS xfers
FROM liq l
LEFT JOIN who w ON w.transaction_hash = l.transaction_hash
LEFT JOIN gas g ON g.transaction_hash = l.transaction_hash
LEFT JOIN orc o ON o.block_number = l.block_number
ORDER BY l.block_number, l.log_index"""


# ---------------------------------------------------------------- decoding
def words(hexdata):
    h = (hexdata or "")[2:] if (hexdata or "").startswith("0x") else (hexdata or "")
    return [int(h[i:i + 64], 16) for i in range(0, len(h) - 63, 64)]


def addr(topic):
    return "0x" + topic[-40:] if topic else None


def toint(s):
    try:
        return int(float(s)) if s not in (None, "") else 0
    except (TypeError, ValueError):
        return 0


def repaid_usd(kind, r, px):
    """Returns (usd or None, token symbol or '?')."""
    w = words(r.data)
    if kind == "compound_v3":  # AbsorbCollateral: usdValue (8 decimals) is in the event itself
        return (w[1] / 1e8, "USD(event)") if len(w) >= 2 else (None, "?")
    if kind == "aave_style":
        token, amount = addr(r.t2), (w[0] if w else 0)
    else:
        if kind == "compound_v2":  # data: liquidator, borrower, repayAmount, cTokenCollateral, seizeTokens
            amount = w[2] if len(w) >= 3 else 0
        else:                       # morpho: repaidAssets, repaidShares, seizedAssets, ...
            amount = w[0] if w else 0
        token = None
        for x in (r.xfers or []):  # the repay Transfer has exactly the repaid amount
            xw = words(x["amount_hex"])
            if xw and xw[0] == amount and amount > 0:
                token = x["token"]
                break
    meta = TOKENS.get(token or "")
    if not meta or amount <= 0:
        return None, (meta[0] if meta else "?")
    sym, dec, key = meta
    return amount / 10 ** dec * px[key], sym


# ---------------------------------------------------------------- main
def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--project", required=True)
    ap.add_argument("--days", type=int, default=30)
    ap.add_argument("--bonus-pct", type=float, default=5.0, help="ASSUMED liquidation bonus %%")
    ap.add_argument("--dust-usd", type=float, default=100, help="median repaid below this = dust market")
    ap.add_argument("--max-gb", type=float, default=600)
    ap.add_argument("--eth-usd", type=float)
    ap.add_argument("--btc-usd", type=float)
    ap.add_argument("--arb-usd", type=float)
    ap.add_argument("--yes", action="store_true")
    a = ap.parse_args()

    px = prices(a)
    client = bigquery.Client(project=a.project)
    q = build_sql(client, a.days)
    dry = client.query(q, job_config=bigquery.QueryJobConfig(dry_run=True, use_query_cache=False))
    gb = dry.total_bytes_processed / 1e9
    print(f"dry run: {gb:.1f} GB will be scanned (free tier: 1000 GB / month)")
    if gb > a.max_gb:
        sys.exit(f"aborting: above --max-gb {a.max_gb} (try --days 14)")
    if not a.yes and input("run it? [y/N] ").strip().lower() != "y":
        sys.exit("cancelled")
    print("running (a few minutes)...")
    rows = list(client.query(q).result())
    print(f"liquidation events: {len(rows)}")
    if not rows:
        sys.exit("no liquidations found")

    ev = []
    with open("arb_liq_txs.csv", "w", newline="") as f:
        w = csv.writer(f)
        w.writerow(["block", "ts", "tx", "kind", "market", "emitter", "eoa", "bot", "repaid_usd", "token",
                    "gas_cost_usd", "after_oracle_update", "status"])
        for r in rows:
            if r.status not in (None, 1, "1", True):
                continue
            kind = LIQ_TOPICS[r.t0]
            market = r.t1 if kind == "morpho_blue" else r.emitter
            bot = r.eoa if (r.bot or "") == (r.emitter or "") else r.bot
            usd, sym = repaid_usd(kind, r, px)
            gas_usd = toint(r.gas_used) * toint(r.eff_price) / 1e18 * px["eth"]
            ev.append(dict(ts=r.ts, kind=kind, market=market, emitter=r.emitter, bot=bot, eoa=r.eoa,
                           usd=usd, gas=gas_usd, oracle=bool(r.after_oracle)))
            w.writerow([r.block_number, r.ts, r.transaction_hash, kind, market, r.emitter, r.eoa, bot,
                        "" if usd is None else f"{usd:.2f}", sym, f"{gas_usd:.4f}", int(bool(r.after_oracle)), r.status])

    by = defaultdict(list)
    for e in ev:
        by[(e["kind"], e["market"])].append(e)
    out = []
    for (kind, market), es in by.items():
        bots = defaultdict(int)
        for e in es:
            bots[e["bot"]] += 1
        known = [e["usd"] for e in es if e["usd"] is not None]
        total = sum(known)
        bonus = total * a.bonus_pct / 100
        med = statistics.median(known) if known else None
        out.append(dict(
            kind=kind, market=market, label=KNOWN.get(es[0]["emitter"], ""),
            liquidations=len(es), per_day=round(len(es) / a.days, 2),
            bots=len(bots), top_bot_share=round(max(bots.values()) / len(es), 3),
            size_known_share=round(len(known) / len(es), 2),
            median_repaid_usd=None if med is None else round(med, 2),
            total_repaid_usd=round(total, 2),
            est_bonus_usd_30d=round(bonus * 30 / a.days, 2),
            bonus_per_bot_usd_30d=round(bonus * 30 / a.days / len(bots), 2),
            median_gas_usd=round(statistics.median(e["gas"] for e in es), 4),
            race_share=round(sum(1 for e in es if e["oracle"]) / len(es), 3),
            dust=bool(med is not None and med < a.dust_usd),
        ))
    out.sort(key=lambda m: -m["bonus_per_bot_usd_30d"])
    with open("arb_liq_markets.csv", "w", newline="") as f:
        wr = csv.DictWriter(f, fieldnames=list(out[0].keys()))
        wr.writeheader()
        wr.writerows(out)

    total_bonus = sum(m["est_bonus_usd_30d"] for m in out)
    print(f"\nwhole Arbitrum (covered protocols): {len(ev)} liquidations, "
          f"est. bonus pool ${total_bonus:,.0f} / 30 days at {a.bonus_pct}% (before gas & competition)")
    hdr = (f"{'$/bot/30d':>10} {'kind':12} {'market':14} {'label':18} {'liqs':>5} {'/day':>5} {'bots':>4} "
           f"{'top%':>5} {'med $':>9} {'pool $/30d':>11} {'gas $':>6} {'race%':>5} {'size%':>5} note")
    for title, sel in (("MONEY PER COMPETITOR (best first, dust removed)", [m for m in out if not m["dust"]][:25]),
                       ("BIGGEST MARKETS", sorted(out, key=lambda m: -m["liquidations"])[:10])):
        print("\n" + title)
        print(hdr)
        for m in sel:
            med = "-" if m["median_repaid_usd"] is None else f"{m['median_repaid_usd']:,.0f}"
            note = "DUST" if m["dust"] else ("size?" if m["size_known_share"] < 0.5 else "")
            print(f"{m['bonus_per_bot_usd_30d']:10,.0f} {m['kind']:12} {m['market'][:14]:14} {m['label'][:18]:18} "
                  f"{m['liquidations']:5d} {m['per_day']:5.1f} {m['bots']:4d} {m['top_bot_share']*100:4.0f}% "
                  f"{med:>9} {m['est_bonus_usd_30d']:11,.0f} {m['median_gas_usd']:6.3f} "
                  f"{m['race_share']*100:4.0f}% {m['size_known_share']*100:4.0f}% {note}")
    print(f"""
$/bot/30d  = est. bonus pool of the market ÷ number of bots (higher = more money per competitor)
pool $/30d = repaid USD × {a.bonus_pct}% bonus [ASSUMED %; real bonus differs per market]
med $      = median repaid per liquidation [ESTIMATED: current prices]   size% = share with known USD size
race%      = right after a Chainlink update in the same block [ESTIMATED]   gas $ [OBSERVED]
Compound V3: absorb itself pays no bonus; profit comes from buying the collateral at a discount afterwards.
saved: arb_liq_txs.csv, arb_liq_markets.csv""")


if __name__ == "__main__":
    main()
