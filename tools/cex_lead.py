#!/usr/bin/env python3
"""
O2 STEP 1 - CEX LEAD: how many seconds BEFORE a Chainlink price update on Base had Binance already moved?

Why (docs/IDEAS.md O2): Chainlink follows exchange prices. If Binance shows the move N seconds before the feed
updates, the bot knows N seconds early WHICH waiting plans will trigger -> those get the few validity lanes and a
fresh price first. Our Flashblocks lead is ~0.4 s (OBSERVED, W5.1c); a CEX lead of several seconds is a new edge.

  updates   every AnswerUpdated on Base in the window (Alchemy eth_getLogs), feed name from description()
  feeds     "X / USD" feeds whose X trades on Binance as XUSDT (USDT ~ USD: ASSUMED; the method uses CEX MOVES,
            not levels, so the basis cancels)
  CEX       Binance spot 1 s klines (public, no account): api.binance.com, fallback data-api.binance.vision
  lead      for an update that moved the price by m (|m| >= --min-move, so heartbeats are skipped): the first second
            after the previous update where Binance had already moved >= --frac x m in the same direction,
            measured from Binance at the previous update -> lead = update time - that second
            (no such second = "no lead": CEX did not move first)
  output    results/37-cex-lead/report.txt + updates.csv

Labels: update times = block timestamps (OBSERVED, Base blocks 2 s) · Binance 1 s close (OBSERVED) -> lead resolution
        ~2 s · USDT = USD (ASSUMED, cancels) · what the lead is worth for lanes = later replay (O2 step 2)
Run:    python3 tools/cex_lead.py --sample        (1 h, 3 feeds: check it works first)
        python3 tools/cex_lead.py                 (the 8 h detect window of 2026-10-29)   needs ALCHEMY_KEY or BASE_RPC
"""
import argparse
import csv
import datetime as dt
import json
import os
import statistics
import sys
import time
import urllib.error
import urllib.request
from collections import defaultdict

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liq_survey_multi as m  # noqa: E402

T_ANSWER = "0x0559884fd3a460db3073b7fc896cc77986f16e378210ded43186175bf646fc5f"  # AnswerUpdated(int256,uint256,uint256), keccak checked
SEL_DESCRIPTION = "0x7284e416"  # description(), keccak checked
SEL_DECIMALS = "0x313ce567"     # decimals(), keccak checked
BINANCE = ["https://api.binance.com", "https://data-api.binance.vision"]
ALIAS = {"CBBTC": "BTC", "WBTC": "BTC", "WETH": "ETH", "CBXRP": "XRP", "CBDOGE": "DOGE", "CBLTC": "LTC", "CBADA": "ADA"}
OUT = []


def say(s=""):
    print(s)
    OUT.append(s)


def parse_utc(s):
    return int(dt.datetime.strptime(s, "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=dt.timezone.utc).timestamp())


def decode_string(hexdata):
    """ABI string return -> str ('' if not a string). Pure: tested."""
    try:
        b = bytes.fromhex(hexdata[2:] if hexdata.startswith("0x") else hexdata)
        n = int.from_bytes(b[32:64], "big")
        return b[64:64 + n].decode("utf-8", "ignore")
    except (ValueError, IndexError):
        return ""


def binance_symbol(desc):
    """'XRP / USD' -> 'XRPUSDT'; None for non-USD quotes, ratios, indices. Pure: tested."""
    parts = [p.strip() for p in desc.split("/")]
    if len(parts) != 2 or parts[1].upper() != "USD":
        return None
    base = parts[0].upper().replace(" ", "")
    if not base.isalnum():
        return None
    return ALIAS.get(base, base) + "USDT"


def int256(topic):
    v = int(topic, 16)
    return v - 2 ** 256 if v >= 2 ** 255 else v


def lead_seconds(cex, t_prev, t_new, move, frac):
    """cex: {second: price} (forward-filled). Start of the LAST unbroken run of seconds up to t_new in which the CEX move
    since t_prev (same direction as `move`) is >= frac x |move| -> t_new - that start. A touch that fell back does not
    count. None if CEX was not there at t_new (it did not move first). Pure: tested."""
    base = cex.get(t_prev)
    if not base or move == 0:
        return None
    need, sign = frac * abs(move), (1 if move > 0 else -1)
    ok = lambda t: cex.get(t) is not None and sign * (cex[t] / base - 1) >= need  # noqa: E731
    if not ok(t_new):
        return None
    t = t_new
    while t - 1 > t_prev and ok(t - 1):
        t -= 1
    return t_new - t


def ffill(points, t0, t1):
    """[(second, close)] -> {second: close} for every second in [t0, t1], carrying the last close. Pure: tested."""
    pts = dict(points)
    out, last = {}, None
    for t in range(t0, t1 + 1):
        last = pts.get(t, last)
        if last is not None:
            out[t] = last
    return out


def pctl(xs, q):
    xs = sorted(xs)
    return xs[min(len(xs) - 1, int(q / 100 * len(xs)))] if xs else None


def http_json(url, timeout=20):
    req = urllib.request.Request(url, headers={"User-Agent": "mev-forge-research"})
    with urllib.request.urlopen(req, timeout=timeout) as r:
        return json.load(r)


def klines(sym, t0, t1, rps=5):
    """Binance 1 s klines [t0, t1] -> [(second, close)]; [] if the symbol does not exist. Bounded retries."""
    out, start, gap = [], t0 * 1000, 1.0 / rps
    while start <= t1 * 1000:
        q = f"/api/v3/klines?symbol={sym}&interval=1s&startTime={start}&endTime={t1 * 1000}&limit=1000"
        rows, err = None, None
        for attempt in range(6):
            base = BINANCE[attempt % len(BINANCE)]
            try:
                rows = http_json(base + q)
                break
            except urllib.error.HTTPError as e:
                if e.code == 400:  # invalid symbol
                    return []
                err = e
                time.sleep(min(2 ** attempt, 30) if e.code in (418, 429) or e.code >= 500 else 1)
            except Exception as e:  # network hiccup / blocked host -> next endpoint
                err = e
                time.sleep(1)
        if rows is None:
            raise RuntimeError(f"Binance {sym}: {err}")
        if not rows:
            break
        out += [(int(r[0]) // 1000, float(r[4])) for r in rows]
        start = int(rows[-1][0]) + 1000
        time.sleep(gap)
    return out


def answer_logs(rpc, start, end, say_):
    logs, frm, size = [], start, 500
    while frm <= end:
        to = min(frm + size - 1, end)
        try:
            res = rpc.call("eth_getLogs", [{"fromBlock": m.hx(frm), "toBlock": m.hx(to), "topics": [T_ANSWER]}])
        except m.RPCError:
            if size <= 10:
                raise
            size //= 2
            continue
        logs += res
        frm = to + 1
        if len(res) < 500:
            size = min(size * 2, 2000)
        say_(f"  logs {100 * (frm - start) / max(end - start, 1):5.1f}%  {len(logs)} updates")
    return logs


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--start", default="2026-10-29T18:05:00Z")
    ap.add_argument("--end", default="2026-10-30T02:05:00Z")
    ap.add_argument("--sample", action="store_true", help="first hour, 3 busiest feeds (a quick check first)")
    ap.add_argument("--max-feeds", type=int, default=15)
    ap.add_argument("--min-move", type=float, default=0.001, help="skip updates that moved < this (heartbeats)")
    ap.add_argument("--frac", type=float, default=0.8, help="CEX must already show this share of the update's move")
    ap.add_argument("--rps", type=float, default=10)
    ap.add_argument("--out-dir", default="results/37-cex-lead")
    a = ap.parse_args()
    key = os.environ.get("ALCHEMY_KEY")
    if not key and not os.environ.get("BASE_RPC"):
        sys.exit("need ALCHEMY_KEY or BASE_RPC")
    rpc = m.RPC(os.environ.get("BASE_RPC") or f"https://base-mainnet.g.alchemy.com/v2/{key}", a.rps)
    t0, t1 = parse_utc(a.start), parse_utc(a.end)
    if a.sample:
        t1, a.max_feeds = min(t1, t0 + 3600), 3
    latest = m.ih(rpc.call("eth_blockNumber", []))
    now = m.ih(rpc.call("eth_getBlockByNumber", [m.hx(latest), False])["timestamp"])
    if t0 >= now:
        sys.exit("window starts in the future")
    est = lambda ts: max(0, latest - (now - ts) // 2)  # noqa: E731  Base: 2 s blocks
    b0 = m.block_at(rpc, t0, max(0, est(t0) - 3000), min(latest, est(t0) + 3000))
    b1 = m.block_at(rpc, min(t1, now), b0, min(latest, est(min(t1, now)) + 3000))
    print(f"blocks {b0:,} .. {b1:,}")
    logs = answer_logs(rpc, b0, b1, lambda s: None)

    ups = defaultdict(list)
    for lg in logs:
        t = lg.get("topics") or []
        if len(t) < 3:
            continue
        ups[lg["address"].lower()].append((m.ih(lg["data"][:66]), int256(t[1]), m.ih(lg["blockNumber"])))
    feeds = []
    for agg, us in sorted(ups.items(), key=lambda kv: -len(kv[1])):
        try:
            desc = decode_string(rpc.call("eth_call", [{"to": agg, "data": SEL_DESCRIPTION}, "latest"]))
        except Exception:  # not a standard aggregator
            continue
        sym = binance_symbol(desc)
        if sym:
            feeds.append((agg, desc, sym, sorted(us)))
            if len(feeds) >= 3 * a.max_feeds:  # enough candidates: no description() call for the long tail
                break
    say(f"CEX LEAD - Base {a.start} .. {dt.datetime.fromtimestamp(t1, dt.timezone.utc):%Y-%m-%dT%H:%M:%SZ}"
        f"{' (SAMPLE)' if a.sample else ''}: {len(logs)} AnswerUpdated from {len(ups)} aggregators, "
        f"{len(feeds)} 'X / USD' feeds")

    rows, by_feed, skipped = [], {}, []
    for agg, desc, sym, us in feeds:
        if len(by_feed) >= a.max_feeds:
            break
        pts = klines(sym, t0 - 5, t1)
        if not pts:
            skipped.append(f"{desc} ({sym}: no Binance 1 s data)")
            continue
        cex = ffill(pts, t0 - 5, t1)
        leads, n_dev = [], 0
        for (tp, ap_, _), (tn, an, bn) in zip(us, us[1:]):
            if ap_ == 0:
                continue
            move = an / ap_ - 1
            if abs(move) < a.min_move:
                continue
            n_dev += 1
            ld = lead_seconds(cex, tp, tn, move, a.frac)
            leads.append(ld)
            rows.append(dict(feed=desc, aggregator=agg, block=bn, ts=tn, move_pct=round(100 * move, 4),
                             lead_s="" if ld is None else ld))
        by_feed[desc + " " + agg[:8]] = (n_dev, leads)

    say(f"\nlead = seconds Binance showed >= {a.frac:.0%} of the move BEFORE the feed updated (moves >= {100 * a.min_move:.2f} %)")
    say("feed                         updates   CEX first   lead p10 / p50 / p90 (s)   no lead")
    allv, alln = [], 0
    for name, (n, leads) in by_feed.items():
        got = [x for x in leads if x is not None and x >= 1]
        allv += got
        alln += n
        if n == 0:
            continue
        p = "-" if not got else f"{pctl(got, 10):>4d} / {statistics.median(got):>5.0f} / {pctl(got, 90):>4d}"
        say(f"{name:28s} {n:7d}   {100 * len(got) / n:7.0f} %   {p:>22s}   {n - len(got):6d}")
    if alln:
        p = "-" if not allv else f"p10 {pctl(allv, 10)} s · p50 {statistics.median(allv):.0f} s · p90 {pctl(allv, 90)} s"
        say(f"\nALL: {alln} price-moving updates · Binance first (>= 1 s) in {100 * len(allv) / alln:.0f} % · {p}")
    for s in skipped:
        say(f"  skipped: {s}")
    say("\nREAD")
    say("  Binance first in most updates, p50 lead >> 2 s -> O2 is real: rank validity lanes by CEX distance (step 2 replay)")
    say("  lead ~ 0-2 s or 'no lead' common -> Chainlink is as fast as Binance here; Flashblocks (0.4 s) is the edge we have")
    say("  compare: our Flashblocks lead p50 0.4 s (OBSERVED, 2026-10-29 detect run)")
    os.makedirs(a.out_dir, exist_ok=True)
    with open(os.path.join(a.out_dir, "report.txt"), "w") as fh:
        fh.write("\n".join(OUT) + "\n")
    if rows:
        with open(os.path.join(a.out_dir, "updates.csv"), "w", newline="") as fh:
            w = csv.DictWriter(fh, fieldnames=list(rows[0]))
            w.writeheader()
            w.writerows(rows)
    print(f"\nsaved {a.out_dir}/report.txt + updates.csv   (RPC calls {rpc.calls})")


if __name__ == "__main__":
    main()
