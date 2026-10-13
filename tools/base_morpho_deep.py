#!/usr/bin/env python3
"""
Deep study of Morpho Blue liquidations on Base: HISTORY + HOW THE WINNERS WIN.

Answers, with data:
  1. Does the money repeat?        month-by-month liquidations, waves, bonus, winners
  2. What is a wave?               clusters of liquidations, oracle price move, who won it
  3. How do winners win?           delay after the oracle price update (blocks + seconds),
                                   same-block backrun share, tx position, priority fee,
                                   liquidations per tx, flash-loan use, wallets used
  4. What do they spend?           winning tx cost + failed attempts near each liquidation
  5. How fast must a new bot be?   for the BIG liquidations: delay distribution of winners

Accuracy:
  OBSERVED  every liquidation (Morpho Liquidate event), tx data, oracle price updates
  EXACT     bonus = seized collateral x Morpho oracle price AT THAT BLOCK - repaid
            (eth_call price() at the liquidation block, archive), in loan-token units
  ESTIMATED USD = loan units x loan-token price (stablecoin = $1, WETH = ETH now, else CoinGecko now)
  PROXY     failed attempts = reverted txs to known liquidator contracts in block-1..block+2

Needs: Python 3.8+, ALCHEMY_KEY (archive eth_call), ENVIO_API_TOKEN (HyperSync).
Run:   python3 tools/base_morpho_deep.py --start 2025-10-01 --end 2026-10-13
       add --no-attempts to skip the slow failed-attempt scan (fails/flash then show '-')
Output: deep_report.txt + deep_liqs.csv deep_waves.csv deep_bots.csv deep_months.csv deep_oracle.csv
"""
import argparse
import csv
import datetime as dt
import json
import os
import statistics
import sys
import time
import urllib.request
from bisect import bisect_left
from collections import defaultdict
from concurrent.futures import ThreadPoolExecutor

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liq_survey_multi as m  # noqa: E402

MORPHO = "0xbbbbbbbbbb9cc5e90e3b3af64bdaf62c37eeffcb"
T_LIQ = "0xa4946ede45d0c6f06a0f5ce92c9ad3b4751452d2fe0e25010783bcab57a67e41"
T_FLASH = "0xc76f1b4fe4396ac07a9fa55a415d4ca430e72651d37d3401f3bed7cb13fc4f12"
T_ANSWER = "0x0559884fd3a460db3073b7fc896cc77986f16e378210ded43186175bf646fc5f"
SEL = {"BASE_FEED_1": "0xf50a4718", "BASE_FEED_2": "0xdc53858c", "QUOTE_FEED_1": "0x56095e11",
       "QUOTE_FEED_2": "0xacfbd39e", "aggregator": "0x245a7bfc", "decimals": "0x313ce567",
       "description": "0x7284e416", "price": "0xa035b1fe", "params": "0x2c3c9157",
       "phaseId": "0x58303b10", "phaseAggregators": "0xc1597304"}
MARKETS = {
    "0xd4a903dc6d949519060c7707f9604fdc9772c046e05c2e3a8fce0bd7196e4109": "USDC/cbXRP",
    "0x8793cf302b8ffd655ab97bd1c695dbd967807e8367a65cb2f4edaf1380ba1bda": "USDC/WETH",
}
HS = os.environ.get("HYPERSYNC_URL_BASE") or "https://8453.hypersync.xyz/query"
_pace = m.RPC("unused", 3)
OUT = []
OUT_DIR = "."


def say(s=""):
    print(s, flush=True)
    OUT.append(s)


# ======================================================================== HyperSync
def hs(token, q):
    req = urllib.request.Request(HS, data=json.dumps(q).encode(),
                                 headers={**m.UA, "Authorization": f"Bearer {token}"})
    for attempt in range(10):
        with _pace.lock:
            w = _pace.last + _pace.gap - time.time()
            if w > 0:
                time.sleep(w)
            _pace.last = time.time()
        try:
            with urllib.request.urlopen(req, timeout=60) as r:
                return json.load(r)
        except urllib.error.HTTPError as e:
            if e.code in (401, 403):
                sys.exit("HyperSync auth failed: check ENVIO_API_TOKEN")
            body = ""
            try:
                body = e.read()[:300].decode(errors="ignore")
            except Exception:
                pass
            print(f"    HyperSync HTTP {e.code} (try {attempt + 1}/10) {body}", flush=True)
            if e.code == 400 or attempt == 9:
                raise
            ra = e.headers.get("Retry-After") if e.headers else None
            time.sleep(float(ra) if ra and ra.replace(".", "").isdigit() else min(2 ** attempt, 60))
        except Exception as e:
            print(f"    HyperSync error (try {attempt + 1}/10): {e}", flush=True)
            if attempt == 9:
                raise
            time.sleep(min(2 ** attempt, 60))


def hs_all(token, base_q, start, end, label=""):
    """Paginate a HyperSync query over [start, end]; yields response batches."""
    frm, t0, last = start, time.time(), 0.0
    while frm <= end:
        q = dict(base_q, from_block=frm, to_block=end + 1)
        res = hs(token, q)
        d = res.get("data") or []
        for bt in (d if isinstance(d, list) else [d]):
            yield bt
        nxt = res.get("next_block")
        if label and time.time() - last > 10:
            last = time.time()
            done = (min(nxt or end, end) - start) / max(end - start, 1)
            el = time.time() - t0
            eta = el / done - el if done > 0.01 else 0
            print(f"    {label}: block {min(nxt or end, end):,}  {100 * done:5.1f}%  "
                  f"elapsed {el / 60:.1f}m  left ~{eta / 60:.1f}m", flush=True)
        if nxt is None or nxt <= frm:
            break
        frm = nxt


# ======================================================================== chain reads
def call(rpc, to, data, block="latest"):
    try:
        return rpc.call("eth_call", [{"to": to, "data": data}, block])
    except Exception:
        return None


def utc(ts, f="%Y-%m"):
    return dt.datetime.fromtimestamp(ts, dt.timezone.utc).strftime(f)


def as_addr(raw):
    return ("0x" + raw[-40:]).lower() if raw and len(raw) >= 42 else None


def market_info(rpc, mid):
    w = m.words(call(rpc, MORPHO, SEL["params"] + mid[2:]))
    if len(w) < 5:
        sys.exit(f"market {mid}: idToMarketParams failed (wrong id or RPC problem)")
    info = dict(loan="0x" + f"{w[0]:064x}"[-40:], coll="0x" + f"{w[1]:064x}"[-40:],
                oracle="0x" + f"{w[2]:064x}"[-40:], lltv=w[4] / 1e18)
    info["lif"] = min(1.15, 1 / (0.3 * info["lltv"] + 0.7))
    feeds = []
    for name in ("BASE_FEED_1", "BASE_FEED_2", "QUOTE_FEED_1", "QUOTE_FEED_2"):
        proxy = as_addr(call(rpc, info["oracle"], SEL[name]))
        if not proxy or int(proxy, 16) == 0:
            continue
        agg = as_addr(call(rpc, proxy, SEL["aggregator"]))
        # Chainlink proxies change aggregator over time (phases): collect all of them
        aggs = {agg} if agg else set()
        ph = m.words(call(rpc, proxy, SEL["phaseId"]) or "0x")
        for i in range(1, (ph[0] if ph else 0) + 1):
            a2 = as_addr(call(rpc, proxy, SEL["phaseAggregators"] + f"{i:064x}"))
            if a2 and int(a2, 16):
                aggs.add(a2)
        aggs.add(proxy)  # some non-Chainlink feeds emit AnswerUpdated themselves
        dec = m.words(call(rpc, proxy, SEL["decimals"]) or "0x")
        desc_raw = call(rpc, proxy, SEL["description"])
        desc = ""
        if desc_raw and len(desc_raw) > 130:
            b = bytes.fromhex(desc_raw[2:])
            desc = b[64:64 + int.from_bytes(b[32:64], "big")].decode(errors="ignore")
        feeds.append(dict(role=name, proxy=proxy, aggregator=agg, sources=aggs, decimals=dec[0] if dec else 8, desc=desc))
    info["feeds"] = feeds
    return info


# ======================================================================== collection
def collect_liqs(token, ids, start, end):
    q = {"logs": [{"address": [MORPHO], "topics": [[T_LIQ], list(ids)]}],
         "field_selection": {
             "log": ["block_number", "log_index", "transaction_hash", "topic0", "topic1", "topic2", "data"],
             "transaction": ["hash", "from", "to", "transaction_index", "gas_used", "effective_gas_price",
                             "l1_fee", "status"],
             "block": ["number", "timestamp", "base_fee_per_gas"]}}
    liqs, flash_tx, txs, blocks = [], set(), {}, {}
    for bt in hs_all(token, q, start, end, "liquidations"):
        for b in bt.get("blocks") or []:
            blocks[m.ih(b["number"])] = (m.ih(b.get("timestamp") or 0), m.ih(b.get("base_fee_per_gas") or 0))
        for t in bt.get("transactions") or []:
            txs[t["hash"].lower()] = t
        for lg in bt.get("logs") or []:
            w = m.words(lg.get("data") or "0x")
            liqs.append(dict(block=m.ih(lg["block_number"]), log=m.ih(lg["log_index"]),
                             tx=lg["transaction_hash"].lower(), market=lg["topic1"].lower(),
                             bot=m.addr_from_topic(lg["topic2"]), repaid=w[0] if w else 0,
                             seized=w[2] if len(w) > 2 else 0, bad_debt=w[3] if len(w) > 3 else 0))
    for l in liqs:
        t = txs.get(l["tx"], {})
        ts, bf = blocks.get(l["block"], (0, 0))
        eff = m.ih(t.get("effective_gas_price") or 0)
        l.update(ts=ts, eoa=(t.get("from") or "").lower(), txi=m.ih(t.get("transaction_index") or 0),
                 cost_wei=m.ih(t.get("gas_used") or 0) * eff + m.ih(t.get("l1_fee") or 0),
                 prio_gwei=max(eff - bf, 0) / 1e9, flash=None)  # filled by the attempts scan
    liqs.sort(key=lambda x: (x["block"], x["log"]))
    return liqs


def collect_oracle(token, aggregators, start, end):
    q = {"logs": [{"address": sorted(aggregators), "topics": [[T_ANSWER]]}],
         "field_selection": {"log": ["block_number", "log_index", "transaction_index", "address", "topic1"],
                             "block": ["number", "timestamp"]}}
    ups, ts = [], {}
    for bt in hs_all(token, q, start, end, "oracle"):
        for b in bt.get("blocks") or []:
            ts[m.ih(b["number"])] = m.ih(b.get("timestamp") or 0)
        for lg in bt.get("logs") or []:
            raw = int(lg["topic1"], 16)
            if raw >= 2 ** 255:
                raw -= 2 ** 256
            ups.append(dict(block=m.ih(lg["block_number"]), log=m.ih(lg["log_index"]),
                            agg=lg["address"].lower(), answer=raw, txi=m.ih(lg.get("transaction_index") or 0)))
    for u in ups:
        u["ts"] = ts.get(u["block"], 0)
    ups.sort(key=lambda u: (u["block"], u["log"]))
    return ups


def attempts(token, block, bots):
    q = {"from_block": block - 1, "to_block": block + 3, "transactions": [{"to": sorted(bots)}],
         "logs": [{"address": [MORPHO], "topics": [[T_FLASH]]}],
         "field_selection": {"transaction": ["hash", "to", "from", "status", "gas_used", "effective_gas_price",
                                             "l1_fee"], "log": ["transaction_hash", "topic0"]}}
    try:
        res = hs(token, q)
    except Exception:
        return block, None, set()
    rows, flash = [], set()
    d = res.get("data") or []
    for bt in (d if isinstance(d, list) else [d]):
        for lg in bt.get("logs") or []:
            if (lg.get("topic0") or "").lower() == T_FLASH:
                flash.add(lg["transaction_hash"].lower())
        for t in bt.get("transactions") or []:
            if (t.get("to") or "").lower() not in bots:
                continue
            rows.append(dict(tx=t["hash"].lower(), to=(t.get("to") or "").lower(),
                             ok=m.ih(t.get("status", 1)) == 1,
                             cost_wei=m.ih(t.get("gas_used") or 0) * m.ih(t.get("effective_gas_price") or 0)
                             + m.ih(t.get("l1_fee") or 0)))
    return block, rows, flash


# ======================================================================== analysis
def pct(xs, p):
    if not xs:
        return None
    xs = sorted(xs)
    return xs[min(len(xs) - 1, int(p / 100 * len(xs)))]


def fmt_s(x):
    return "-" if x is None else (f"{x:.0f}s" if x < 120 else f"{x / 60:.1f}m")


def flash_share(ls):
    """Share of liquidations that used a Morpho flash loan (None = not checked)."""
    known = [l for l in ls if l.get("flash") is not None]
    return sum(1 for l in known if l["flash"]) / len(known) if known else None


def loan_price(sym, token, tok, eth_px):
    """USD price of the loan token. Stablecoins = 1, WETH = ETH price, else CoinGecko."""
    s = (sym or "").upper()
    if s in m.STABLE:
        return 1.0
    if s in m.ETHLIKE:
        return eth_px
    tok.price_batch([token])
    return tok.px.get((tok.platform, token))


def analyse(name, info, liqs, ups, att, eth_px, wave_gap, big_usd, days):
    say("\n" + "=" * 100)
    say(f"{name}   LLTV {info['lltv'] * 100:.1f}%   incentive {100 * (info['lif'] - 1):.2f}%   oracle {info['oracle']}")
    for f in info["feeds"]:
        say(f"   feed {f['role']:12} {f['desc'] or '?':14} proxy {f['proxy']}  aggregator {f['aggregator']}")
    if not liqs:
        say("   no liquidations in range")
        return {}
    srcs = {a for f in info["feeds"] for a in f["sources"]}
    ups = [u for u in ups if u["agg"] in srcs]
    if not ups:
        say("   WARNING: no oracle update events found for this market's feeds -> delay columns empty")
    keys = [(u["block"], u["log"]) for u in ups]

    # --- per liquidation: delay after the latest oracle update before it
    for l in liqs:
        i = bisect_left(keys, (l["block"], l["log"])) - 1
        if i >= 0:
            u = ups[i]
            l["oracle_delay_blocks"] = l["block"] - u["block"]
            l["oracle_delay_s"] = l["ts"] - u["ts"] if (l["ts"] and u["ts"]) else None
            l["same_block"] = u["block"] == l["block"]
            l["gap_txs"] = l["txi"] - u["txi"] if l["same_block"] else None
        else:
            l["oracle_delay_blocks"] = l["oracle_delay_s"] = None
            l["same_block"] = False
            l["gap_txs"] = None
        l["gas_usd"] = l["cost_wei"] / 1e18 * eth_px

    # --- waves
    waves, cur = [], []
    for l in liqs:
        if cur and l["block"] - cur[-1]["block"] > wave_gap:
            waves.append(cur)
            cur = []
        cur.append(l)
    if cur:
        waves.append(cur)
    bf = [f for f in info["feeds"] if f["role"].startswith("BASE")]
    base_aggs = bf[0]["sources"] if bf else set()
    base_ups = [u for u in ups if u["agg"] in base_aggs]
    base_keys = [(u["block"], u["log"]) for u in base_ups]

    def price_at(block):
        i = bisect_left(base_keys, (block, 10 ** 9)) - 1
        return base_ups[i]["answer"] if i >= 0 else None

    wave_rows = []
    for wv in waves:
        p0 = price_at(wv[0]["block"] - 1)
        lows = [u["answer"] for u in base_ups if wv[0]["block"] - 300 <= u["block"] <= wv[-1]["block"]]
        move = (min(lows) / p0 - 1) * 100 if (p0 and lows) else None
        by = defaultdict(float)
        for l in wv:
            by[l["bot"]] += l["bonus_usd"]
        top = max(by.items(), key=lambda x: x[1]) if by else ("", 0)
        wave_rows.append(dict(start=utc(wv[0]["ts"], "%Y-%m-%d %H:%M"),
                              minutes=(wv[-1]["ts"] - wv[0]["ts"]) / 60, liqs=len(wv),
                              bonus=sum(l["bonus_usd"] for l in wv), bots=len(by), move=move,
                              top_bot=top[0], top_share=top[1] / max(sum(by.values()), 1e-9)))

    # --- months
    months = defaultdict(list)
    for l in liqs:
        months[utc(l["ts"])].append(l)
    say("\nMONTH BY MONTH  (bonus = exact, from Morpho oracle price at each liquidation block)")
    say(f"{'month':8} {'liqs':>6} {'waves':>6} {'bonus $':>11} {'bots':>5} {'leader %':>9} {'#2-#10 $':>10} {'big liqs':>9} leader")
    month_rows = []
    for k in sorted(months):
        ls = months[k]
        by = defaultdict(float)
        for l in ls:
            by[l["bot"]] += l["bonus_usd"]
        ranked = sorted(by.items(), key=lambda x: -x[1])
        total = sum(by.values())
        nw = sum(1 for wv in waves if utc(wv[0]["ts"]) == k)
        big = sum(1 for l in ls if l["bonus_usd"] >= big_usd)
        mid = sum(v for _, v in ranked[1:10])
        say(f"{k:8} {len(ls):6d} {nw:6d} {total:11,.0f} {len(by):5d} {100 * ranked[0][1] / max(total, 1e-9):8.0f}% "
            f"{mid:10,.0f} {big:9d} {ranked[0][0][:10]}…")
        month_rows.append(dict(month=k, liqs=len(ls), waves=nw, bonus=round(total, 2), bots=len(by),
                               leader=ranked[0][0], leader_share=round(ranked[0][1] / max(total, 1e-9), 3),
                               rank2_10_usd=round(mid, 2), big_liqs=big))

    say("\nBIGGEST WAVES")
    say(f"{'start (UTC)':16} {'min':>6} {'liqs':>5} {'bonus $':>10} {'price move':>10} {'bots':>5} {'top bot share':>13}")
    for w in sorted(wave_rows, key=lambda x: -x["bonus"])[:15]:
        mv = "-" if w["move"] is None else f"{w['move']:+.1f}%"
        say(f"{w['start']:16} {w['minutes']:6.1f} {w['liqs']:5d} {w['bonus']:10,.0f} {mv:>10} {w['bots']:5d} "
            f"{100 * w['top_share']:12.0f}%")

    # --- bots
    # attempts are "scanned" only if at least one block came back; with
    # --no-attempts (or every query failing) fails are UNKNOWN, not zero
    scanned = any(rows is not None for rows in att.values())
    fails = defaultdict(lambda: [0, 0.0])
    win_tx = {l["tx"] for l in liqs}
    for b, rows in att.items():
        for r in rows or []:
            if not r["ok"] and r["tx"] not in win_tx:
                fails[r["to"]][0] += 1
                fails[r["to"]][1] += r["cost_wei"] / 1e18 * eth_px
    bots = defaultdict(list)
    for l in liqs:
        bots[l["bot"]].append(l)
    bot_rows = []
    for b, ls in bots.items():
        d_s = [l["oracle_delay_s"] for l in ls if l["oracle_delay_s"] is not None]
        gaps = [l["gap_txs"] for l in ls if l["gap_txs"] is not None]
        tx_count = len({l["tx"] for l in ls})
        bot_rows.append(dict(
            bot=b, wins=len(ls), bonus=sum(l["bonus_usd"] for l in ls),
            months=len({utc(l["ts"]) for l in ls}),
            big_wins=sum(1 for l in ls if l["bonus_usd"] >= big_usd),
            med_delay_s=statistics.median(d_s) if d_s else None,
            same_block=sum(1 for l in ls if l["same_block"]) / len(ls),
            gap_after_oracle=statistics.median(gaps) if gaps else None,
            med_txi=statistics.median(l["txi"] for l in ls),
            med_prio=statistics.median(l["prio_gwei"] for l in ls),
            liqs_per_tx=len(ls) / max(tx_count, 1),
            flash=flash_share(ls),
            wallets=len({l["eoa"] for l in ls}), gas=sum(l["gas_usd"] for l in ls),
            fails=fails[b][0] if scanned else None, fail_cost=fails[b][1] if scanned else 0.0))
    bot_rows.sort(key=lambda x: -x["bonus"])
    say("\nHOW THE WINNERS WIN  (delay = time after the latest oracle price update; same-blk = backrun of the update)")
    if not scanned:
        say("   (failed-attempt scan skipped: fails/flash = '-', spent $ = winning tx gas only)")
    say(f"{'bot':12} {'wins':>5} {'big':>4} {'bonus $':>10} {'mon':>3} {'delay':>6} {'same-blk':>8} "
        f"{'txidx':>5} {'+txs':>4} {'prio gwei':>9} {'liq/tx':>6} {'flash':>5} {'wallets':>7} {'fails':>6} {'spent $':>8}")
    for r in bot_rows[:20]:
        gap = "-" if r["gap_after_oracle"] is None else "%.0f" % r["gap_after_oracle"]
        fl = "-" if r["flash"] is None else "%.0f%%" % (100 * r["flash"])
        fa = "-" if r["fails"] is None else str(r["fails"])
        say(f"{r['bot'][:12]} {r['wins']:5d} {r['big_wins']:4d} {r['bonus']:10,.0f} {r['months']:3d} "
            f"{fmt_s(r['med_delay_s']):>6} {100 * r['same_block']:7.0f}% {r['med_txi']:5.0f} {gap:>4} {r['med_prio']:9.4f} "
            f"{r['liqs_per_tx']:6.1f} {fl:>5} {r['wallets']:7d} {fa:>6} "
            f"{r['gas'] + r['fail_cost']:8,.0f}")

    # --- speed race for big liquidations
    big = [l for l in liqs if l["bonus_usd"] >= big_usd and l["oracle_delay_s"] is not None]
    say(f"\nSPEED RACE: liquidations with bonus >= ${big_usd:,.0f}  ({len(big)} of {len(liqs)}, "
        f"{100 * sum(l['bonus_usd'] for l in big) / max(sum(l['bonus_usd'] for l in liqs), 1e-9):.0f}% of all bonus)")
    if big:
        ds = [l["oracle_delay_s"] for l in big]
        say(f"   winner delay after oracle update:  p10 {fmt_s(pct(ds, 10))}  median {fmt_s(pct(ds, 50))}  "
            f"p90 {fmt_s(pct(ds, 90))}   same block: {100 * sum(1 for l in big if l['same_block']) / len(big):.0f}%")
        for lim in (2, 10, 60, 600):
            n = sum(1 for d in ds if d <= lim)
            say(f"   won within {lim:>4}s of the update: {100 * n / len(ds):5.1f}%")
        rivals = []
        for l in big:
            rows = att.get(l["block"])
            if rows is not None:
                rivals.append(len({r["to"] for r in rows if not r["ok"] and r["tx"] not in win_tx}))
        if rivals:
            say(f"   rival bot contracts with a failed tx near each big liquidation: median {statistics.median(rivals):.0f}, "
                f"p90 {pct(rivals, 90)}   [PROXY]")

    total = sum(l["bonus_usd"] for l in liqs)
    days = max(days, 1)
    say(f"\nTOTAL {name}: {len(liqs)} liquidations, bonus ${total:,.0f} over {days:.0f} days "
        f"(${total / days * 30:,.0f} per 30 days on average)")
    return dict(waves=wave_rows, months=month_rows, bots=bot_rows)


def mid_of(infos, info):
    return next(k for k, v in infos.items() if v is info)


# ======================================================================== main
def main():
    global OUT_DIR
    ap = argparse.ArgumentParser()
    ap.add_argument("--start", default=(dt.date.today() - dt.timedelta(days=365)).isoformat())
    ap.add_argument("--end", default=(dt.date.today() + dt.timedelta(days=1)).isoformat())
    ap.add_argument("--markets", default=",".join(MARKETS))
    ap.add_argument("--wave-gap", type=int, default=150, help="blocks without liquidation that end a wave (2s blocks)")
    ap.add_argument("--big-usd", type=float, default=1000, help="bonus size that counts as a BIG liquidation")
    ap.add_argument("--no-attempts", action="store_true", help="skip the failed-attempt scan (faster)")
    ap.add_argument("--key", default=os.environ.get("ALCHEMY_KEY"))
    ap.add_argument("--envio-token", default=os.environ.get("ENVIO_API_TOKEN"))
    ap.add_argument("--eth-usd", type=float)
    ap.add_argument("--out-dir", default=os.path.join("results", "02-base-morpho-deep"), help="where results are written")
    a = ap.parse_args()
    OUT_DIR = a.out_dir
    os.makedirs(OUT_DIR, exist_ok=True)
    if not a.key or not a.envio_token:
        sys.exit("need ALCHEMY_KEY and ENVIO_API_TOKEN")
    ids = [x.strip().lower() for x in a.markets.split(",") if x.strip()]
    rpc = m.RPC(os.environ.get("BASE_RPC") or f"https://base-mainnet.g.alchemy.com/v2/{a.key}", 10)

    latest = m.ih(rpc.call("eth_blockNumber", []))
    now = m.ih(rpc.call("eth_getBlockByNumber", [m.hx(latest), False])["timestamp"])
    t0 = int(dt.datetime.fromisoformat(a.start).replace(tzinfo=dt.timezone.utc).timestamp())
    t1 = min(int(dt.datetime.fromisoformat(a.end).replace(tzinfo=dt.timezone.utc).timestamp()), now)
    start = m.block_at(rpc, t0, 0, latest)
    end = m.block_at(rpc, t1, start, latest)
    say(f"Base {a.start} .. {a.end}: blocks {start:,} .. {end:,}")

    eth_px = m.simple_prices(["ethereum"]).get("ethereum") or a.eth_usd
    if not eth_px:
        sys.exit("no ETH price: pass --eth-usd")

    infos = {}
    for mid in ids:
        infos[mid] = market_info(rpc, mid)
    tok = m.Tokens(rpc, "base", None, {})
    for i in infos.values():
        i["loan_sym"], i["loan_dec"] = tok.info(i["loan"])
        i["coll_sym"], i["coll_dec"] = tok.info(i["coll"])
        if i["loan_dec"] is None:
            sys.exit(f"{i['loan']}: decimals() failed, cannot value liquidations")
        i["loan_px"] = loan_price(i["loan_sym"], i["loan"], tok, eth_px)
        if i["loan_px"] is None:
            sys.exit(f"no USD price for loan token {i['loan_sym']} ({i['loan']}); "
                     "only stablecoin / WETH / CoinGecko-listed loan tokens are supported")
        say(f"  {MARKETS.get(mid_of(infos, i), '?')}: loan {i['loan_sym']} (${i['loan_px']:,.2f}) coll {i['coll_sym']} "
            f"feeds {[f['desc'] or f['role'] for f in i['feeds']]}")

    say("reading liquidations (HyperSync)...")
    liqs = collect_liqs(a.envio_token, ids, start, end)
    say(f"  {len(liqs)} liquidations")
    aggs = {a for i in infos.values() for f in i["feeds"] for a in f["sources"]}
    say(f"reading oracle updates of {len(aggs)} price feeds...")
    ups = collect_oracle(a.envio_token, aggs, start - 50_000, end)
    say(f"  {len(ups)} oracle updates")
    if liqs and ups and ups[0]["block"] > liqs[0]["block"]:
        say("  NOTE: first oracle update is after the first liquidation -> early delays unknown")

    # exact bonus: Morpho oracle price at each liquidation block (archive eth_call)
    pblocks = sorted({(l["market"], l["block"]) for l in liqs})
    say(f"reading Morpho oracle price at {len(pblocks)} blocks (archive)...")
    price = {}

    def getp(k):
        mk, b = k
        r = call(rpc, infos[mk]["oracle"], SEL["price"], m.hx(b))
        return k, (m.words(r)[0] if r and r != "0x" else None)

    with ThreadPoolExecutor(max_workers=4) as ex:
        for n, (k, v) in enumerate(ex.map(getp, pblocks)):
            price[k] = v
            if n and n % 200 == 0:
                say(f"  {n}/{len(pblocks)}")
    missing = 0
    for l in liqs:
        i = infos[l["market"]]
        p = price.get((l["market"], l["block"]))
        if p is None:
            missing += 1
            l["bonus_usd"] = 0.0
            continue
        # Morpho oracle: price of 1 collateral unit in loan units, scaled 1e36
        seized_in_loan = l["seized"] * p // 10 ** 36
        unit = 10 ** i["loan_dec"]
        l["repaid_usd"] = l["repaid"] / unit * i["loan_px"]
        l["bonus_usd"] = (seized_in_loan - l["repaid"]) / unit * i["loan_px"]
    if missing:
        say(f"  WARNING: price unavailable at {missing} liquidations (counted as $0)")

    att, flash_tx = {}, set()
    if not a.no_attempts:
        bots = {l["bot"] for l in liqs} - {MORPHO}
        blocks = sorted({l["block"] for l in liqs})
        say(f"scanning failed attempts around {len(blocks)} blocks (≈{len(blocks) / 3 / 60:.0f} min)...")
        with ThreadPoolExecutor(max_workers=2) as ex:
            for n, (b, rows, fl) in enumerate(ex.map(lambda b: attempts(a.envio_token, b, bots), blocks)):
                att[b] = rows
                flash_tx |= fl
                if n and n % 300 == 0:
                    say(f"  {n}/{len(blocks)}")

    if not a.no_attempts:
        for l in liqs:
            l["flash"] = l["tx"] in flash_tx if att.get(l["block"]) is not None else None
    results = {}
    for mid in ids:
        i = infos[mid]
        name = MARKETS.get(mid, f"{i['loan_sym']}/{i['coll_sym']}")
        ml = [l for l in liqs if l["market"] == mid]
        mb = {l["block"] for l in ml}
        results[mid] = analyse(name, i, ml, ups, {b: att.get(b) for b in mb}, eth_px, a.wave_gap, a.big_usd,
                               (t1 - t0) / 86400)

    # CSVs
    with open(os.path.join(OUT_DIR, "deep_liqs.csv"), "w", newline="") as fh:
        cols = ["market", "block", "ts", "tx", "txi", "bot", "eoa", "repaid", "seized", "bonus_usd", "gas_usd",
                "prio_gwei", "flash", "oracle_delay_blocks", "oracle_delay_s", "same_block", "gap_txs"]
        w = csv.DictWriter(fh, fieldnames=cols, extrasaction="ignore")
        w.writeheader()
        w.writerows(liqs)
    for key, fname in (("waves", "deep_waves.csv"), ("bots", "deep_bots.csv"), ("months", "deep_months.csv")):
        rows = [dict(r, market=MARKETS.get(mid, mid)) for mid, res in results.items() for r in res.get(key, [])]
        if rows:
            with open(os.path.join(OUT_DIR, fname), "w", newline="") as fh:
                w = csv.DictWriter(fh, fieldnames=list(rows[0].keys()))
                w.writeheader()
                w.writerows(rows)
    with open(os.path.join(OUT_DIR, "deep_oracle.csv"), "w", newline="") as fh:
        w = csv.DictWriter(fh, fieldnames=["block", "log", "txi", "ts", "agg", "answer"])
        w.writeheader()
        w.writerows(ups)
    with open(os.path.join(OUT_DIR, "deep_report.txt"), "w") as fh:
        fh.write("\n".join(OUT) + "\n")
    say(f"\nsaved in {OUT_DIR}/: deep_report.txt deep_liqs.csv deep_waves.csv deep_bots.csv deep_months.csv deep_oracle.csv")


if __name__ == "__main__":
    main()
