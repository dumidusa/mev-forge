#!/usr/bin/env python3
"""
MEV-Share dry run -> "the real pie" (track #3, 2026-11-26): NET of the WOULD SEND rows whose user tx LANDED.

  input   results/75-mevshare-dry/mevshare_dry_<block>.csv (liqbot mevshare-dry), optional raw-*.jsonl.gz (same folder)
  output  results/75-mevshare-dry/landed_report.txt

Why: a backrun only pays if the user's tx lands in our target block. The dry run's NET sum counts every WOULD SEND,
also hints that never landed. This script splits them:

  landed       the hint's swap log (pool + topic + exact data) was found in a block within --land-blocks
               (OBSERVED; a LOWER bound: if another tx moved the pool before the user's tx, the data differs
               and the row shows as "not landed" although it landed)
  not landed   upper-bound part ("maybe"): never seen, OR seen with other numbers
  per 30 d     ESTIMATED = landed NET sum x 30 / window days, at win shares 100 / 30 / 10 % (ASSUMED shares)

Raw hints (optional): how many would-send hints carry the user's tx hash (txs[].hash) -> could be matched exactly
(OBSERVED 2026-11-23: only 18 % of visible V2/V3 swap hints do).
--recheck (needs the raw hints + an RPC with receipts): every would-send row marked "not landed" is looked for again
in blocks head+1 .. head+land-blocks by pool + topic + the SAME INPUT (or output) amount: a user's exact-input swap
keeps its input when the pool moved before it, only the output changes -> "landed (amount match)" (OBSERVED).
Run:  python3 tools/mevshare_landed.py [--dir results/75-mevshare-dry] [--csv FILE] [--recheck --rpc URL]
"""
import argparse
import csv
import glob
import gzip
import json
import os
import statistics
import sys
from datetime import datetime


def f(x, d=0.0):
    try:
        return float(x)
    except (TypeError, ValueError):
        return d


def pct(xs, q):
    xs = sorted(xs)
    return xs[min(len(xs) - 1, int(q * (len(xs) - 1) + 0.5))] if xs else 0.0


def ts(s):
    """Go RFC3339Nano ("2026-11-23T10:15:02.109860505Z"): seconds are enough for a window length"""
    try:
        return datetime.strptime(s[:19], "%Y-%m-%dT%H:%M:%S")
    except (TypeError, ValueError):
        return None


def window_days(rows):
    t = [x for x in (ts(r.get("recv_utc", "")) for r in rows) if x]
    if len(t) < 2:
        return 0.0
    return (max(t) - min(t)).total_seconds() / 86400


def summarize(rows, days):
    """rows: all CSV rows. Returns a dict of the numbers the report prints (pure: tested)."""
    send = [r for r in rows if r.get("would_send") == "true"]
    landed = [r for r in send if r.get("landed") == "true"]
    other = [r for r in send if r.get("landed") != "true"]

    def block(rs):
        net = [f(r["net_usd"]) for r in rs]
        top = max(net) if net else 0.0
        s = sum(net)
        return dict(n=len(rs), hints=len({r["hint_hash"] for r in rs}), sum=s, p50=pct(net, 0.5), p90=pct(net, 0.9),
                    max=top, top_share=(top / s if s > 0 else 0.0))

    out = dict(days=days, all=block(send), landed=block(landed), not_landed=block(other))
    # landed rows: did someone take it (next tx touched the pair), and was the real gap there?
    out["landed_rival"] = sum(1 for r in landed if r.get("backrun_next_tx") == "true")
    ratios = [f(r["real_gross_usd"]) / f(r["gross_usd"]) for r in landed
              if f(r.get("real_gross_usd"), -1) >= 0 and f(r["gross_usd"]) > 0]
    out["ratio_p50"] = pct(ratios, 0.5) if ratios else None
    out["ratio_n"] = len(ratios)
    out["landed_unverified"] = sum(1 for r in landed if r.get("unverified") == "true")
    per = {}
    for r in landed:
        per[r["pair"]] = per.get(r["pair"], 0.0) + f(r["net_usd"])
    out["landed_by_pair"] = sorted(per.items(), key=lambda kv: -kv[1])
    k = 30 / days if days > 0 else 0.0
    out["per30"] = {s: out["landed"]["sum"] * k * s for s in (1.0, 0.3, 0.1)}
    out["per30_upper"] = {s: out["all"]["sum"] * k * s for s in (1.0, 0.3, 0.1)}
    return out


def raw_tx_hashes(folder, hints):
    """hint hash -> True if its raw event lists txs[].hash (the user's own tx hash: exact landing match possible)."""
    seen = {}
    for p in sorted(glob.glob(os.path.join(folder, "raw-*.jsonl.gz"))):
        try:
            with gzip.open(p, "rt") as fh:
                for line in fh:
                    try:
                        e = json.loads(line)
                    except ValueError:
                        continue
                    h = (e.get("hash") or "").lower()
                    if h in hints:
                        seen[h] = any((t or {}).get("hash") for t in (e.get("txs") or []))
        except (OSError, EOFError):
            continue  # a file still being written (gzip not closed) can end early
    return seen


V2_SWAP = "0xd78ad95fa46c994b6551d0da85fc275fe613ce37657fb8d5e3d130840159d822"
V3_SWAP = "0xc42079f94a6350d7e6235f29174924f928cc2ac818eb64fed8004e115fbcca67"


def words(data):
    d = (data or "0x")[2:]
    return [int(d[i:i + 64], 16) for i in range(0, len(d) - 63, 64)]


def amounts_match(topic, hint_data, got_data):
    """same swap with a moved pool: V3 (amount0, amount1, ...) one fixed side equal · V2 (in0, in1, out0, out1) the ins
    equal (exact input) or the outs equal (exact output). Pure: tested."""
    h, g = words(hint_data), words(got_data)
    if topic == V3_SWAP and len(h) >= 2 and len(g) >= 2:
        return (h[0] == g[0] and h[0] != 0) or (h[1] == g[1] and h[1] != 0)
    if topic == V2_SWAP and len(h) >= 4 and len(g) >= 4:
        ins = (h[0], h[1]) == (g[0], g[1]) and (h[0] or h[1])
        outs = (h[2], h[3]) == (g[2], g[3]) and (h[2] or h[3])
        return bool(ins or outs)
    return False


def raw_logs(folder, hints):
    """hint hash -> its visible V2/V3 swap logs [(pool, topic, data)] from the raw files"""
    out = {}
    for p in sorted(glob.glob(os.path.join(folder, "raw-*.jsonl.gz"))):
        try:
            with gzip.open(p, "rt") as fh:
                for line in fh:
                    try:
                        e = json.loads(line)
                    except ValueError:
                        continue
                    h = (e.get("hash") or "").lower()
                    if h not in hints:
                        continue
                    for lg in e.get("logs") or []:
                        t = ((lg.get("topics") or [""])[0] or "").lower()
                        if t in (V2_SWAP, V3_SWAP) and (lg.get("data") or "0x")[2:].strip("0"):
                            out.setdefault(h, []).append(((lg.get("address") or "").lower(), t, lg["data"]))
        except (OSError, EOFError):
            continue
    return out


def rpc_call(url, method, params, tries=4):
    import time
    import urllib.request
    body = json.dumps({"jsonrpc": "2.0", "id": 1, "method": method, "params": params}).encode()
    for i in range(tries):  # bounded: 429 / timeouts back off 1, 2, 4 s
        try:
            req = urllib.request.Request(url, body, {"Content-Type": "application/json"})
            with urllib.request.urlopen(req, timeout=30) as r:
                j = json.loads(r.read())
            if "result" in j:
                return j["result"]
        except Exception:  # noqa: BLE001 - any network error: retry, then give up on this block
            pass
        time.sleep(2 ** i)
    return None


def recheck(rows, folder, url, land_blocks):
    """not-landed would-send rows -> True when found by amount match in head+1 .. head+land_blocks (needs raw hints)"""
    todo = [r for r in rows if r.get("would_send") == "true" and r.get("landed") != "true"]
    logs = raw_logs(folder, {r["hint_hash"].lower() for r in todo})
    cache, found, missing_raw, failed = {}, {}, 0, 0
    for i, r in enumerate(todo):
        hl = logs.get(r["hint_hash"].lower())
        if not hl:
            missing_raw += 1
            continue
        head = int(f(r.get("head_block")))
        for b in range(head + 1, head + 1 + land_blocks):
            if b not in cache:
                rs = rpc_call(url, "eth_getBlockReceipts", [hex(b)])
                if rs is None:
                    failed += 1
                cache[b] = [((lg.get("address") or "").lower(), ((lg.get("topics") or [""])[0] or "").lower(), lg.get("data"))
                            for rc in (rs or []) for lg in rc.get("logs") or []]
            if any(a == pool and t == topic and amounts_match(topic, data, d) for pool, topic, data in hl for a, t, d in cache[b]):
                found[r["hint_hash"].lower() + r["pair"]] = b
                break
        if (i + 1) % 20 == 0:
            print(f"  recheck {i + 1} / {len(todo)} rows ({len(cache)} blocks read)", flush=True)
    return found, missing_raw, failed


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--dir", default="results/75-mevshare-dry")
    ap.add_argument("--csv", default="", help="default: the newest mevshare_dry_*.csv in --dir")
    ap.add_argument("--target", type=float, default=100, help="$ / month est. for us to call it worth it")
    ap.add_argument("--recheck", action="store_true", help="look again for not-landed would-sends by amount match (RPC)")
    ap.add_argument("--rpc", default=os.environ.get("ETH_RPC_URL", "https://ethereum-rpc.publicnode.com"))
    ap.add_argument("--land-blocks", type=int, default=3)
    a = ap.parse_args()
    path = a.csv or max(glob.glob(os.path.join(a.dir, "mevshare_dry_*.csv")), key=os.path.getmtime, default="")
    if not path:
        sys.exit(f"no mevshare_dry_*.csv in {a.dir}")
    with open(path) as fh:
        rows = list(csv.DictReader(fh))
    days = window_days(rows)
    lines = []
    say = lines.append
    if a.recheck:
        print("recheck: not-landed would-sends by pool + topic + amount (RPC: receipts of the next blocks) ...", flush=True)
        found, missing_raw, failed = recheck(rows, os.path.dirname(path) or ".", a.rpc, a.land_blocks)
        more = 0
        for r in rows:
            if r.get("would_send") == "true" and r.get("landed") != "true" and r["hint_hash"].lower() + r["pair"] in found:
                r["landed"], r["landed_by"] = "true", "amount"
                more += 1
        say(f"recheck (OBSERVED): {more} more would-send rows landed by amount match · no raw hint {missing_raw} · "
            f"failed block reads {failed}" + (" ⚠️ some blocks unread: landed is still a lower bound" if failed else ""))
    s = summarize(rows, days)
    say(f"file {path} · {len(rows)} rows · window {days * 24:.1f} h (OBSERVED unless marked)")
    for name, key in (("WOULD SEND (all)", "all"), ("  user tx LANDED", "landed"), ("  not landed / not matched", "not_landed")):
        b = s[key]
        say(f"{name:28s} rows {b['n']:4d} (hints {b['hints']:4d}) · NET sum ${b['sum']:8.2f} · p50 ${b['p50']:.2f} p90 ${b['p90']:.2f} "
            f"max ${b['max']:.2f} (top row {b['top_share']:.0%} of the sum)")
    if s["landed"]["top_share"] > 0.5:
        say("  ⚠️ concentration: one landed row is more than half of the landed NET")
    say(f"landed rows: next tx touched the pair (rival backrun) {s['landed_rival']} / {s['landed']['n']} · "
        f"real gap / predicted p50 {s['ratio_p50'] if s['ratio_p50'] is None else round(s['ratio_p50'], 2)} (n {s['ratio_n']}) · "
        f"unverified-token rows {s['landed_unverified']}")
    for pair, v in s["landed_by_pair"][:6]:
        say(f"  landed NET by pair  {pair:22s} ${v:8.2f}")
    say("per 30 d, ESTIMATED (window sum x 30 / days; win share ASSUMED):")
    for sh in (1.0, 0.3, 0.1):
        say(f"  win {sh:4.0%}: LANDED only ${s['per30'][sh]:8.0f}   ·   all would-sends (upper bound) ${s['per30_upper'][sh]:8.0f}")
    v = s["per30"][0.3]
    say(f"verdict at a 30 % win share (ASSUMED), landed only: ${v:.0f}/month vs target ${a.target:.0f} -> "
        f"{'✅ above' if v >= a.target else '❌ below'}")
    hints = {r["hint_hash"].lower() for r in rows if r.get("would_send") == "true"}
    raw = raw_tx_hashes(os.path.dirname(path) or ".", hints)
    if raw:
        n = sum(1 for v in raw.values() if v)
        say(f"raw hints found for {len(raw)} / {len(hints)} would-send hints · with the user's tx hash (exact match possible) {n}")
    else:
        say("raw hints: none found next to the CSV (landing match stays log-based = lower bound)")
    text = "\n".join(lines)
    print(text)
    out = os.path.join(os.path.dirname(path) or ".", "landed_report.txt")
    with open(out, "w") as fh:
        fh.write(text + "\n")
    print("saved", out)


if __name__ == "__main__":
    main()
