#!/usr/bin/env python3
"""
MEV-Share backrun study (2026-11-22, plan track #3 step 2): is an Ethereum bundle bot worth building (>= $500/month
est. for us, CLAUDE.md section 6)?

  input   results/mevshare/raw-*.jsonl.gz (liqbot mevshare-listen, one raw SSE hint per line) + summary.json (hours)
  part A  census of the hints, offline (OBSERVED): kinds, swaps by DEX, swaps with VISIBLE amounts, tx fields,
          swaps on pools our Go math covers (Uniswap V2 internal/uniswapv2 + V3 internal/clmm)
  part B  on-chain sample of swap hints (OBSERVED, public RPC, no keys), per hint:
            eth_getTransactionReceipt(hint hash)  -> landed? block, index, sender, the user's real swap pools
            eth_getBlockByNumber(block, full txs)  -> tx right after = backrun? (its receipt swaps on a user pool)
                                                      refund = tx later in the block from the builder (fee recipient
                                                      or the last tx's sender) to the user's sender with value > 0
            payment to the builder = refund / refund_pct (MEV-Share default 90 % to the user: ASSUMED from the
            Flashbots docs) ; no refund seen -> the backrun's own priority fee x gas (lower bound)
  part C  extrapolation (ESTIMATED): mean payment per swap hint x swap hints per day x 30 = the pie searchers PAID;
          est. for us = pie x our win share x keep, keep = what a winner keeps per $ paid (k / (1-k) if it bids 1-k
          of its profit; k ASSUMED). Covered pools only (V2 + V3) for the "we can do it with our math" line.

Labels: census, landed, backrun, refund, searchers, payments in ETH = OBSERVED · USD = ETH price now (ESTIMATED) ·
refund_pct 90 % and keep k = ASSUMED · /30 d = ESTIMATED (sample mean x hint rate, heavy tail: see top-10 share)
Run:  python3 tools/mevshare_study.py [--in-dir results/mevshare] [--sample 400]   Out: results/66-mevshare/
"""
import argparse
import glob
import gzip
import json
import os
import random
import statistics
import sys
from collections import Counter, defaultdict

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

# same topics as cmd/liqbot/mevshare.go (keccak-checked in tools/test_mevshare_study.py and the Go tests)
SWAP_TOPICS = {
    "0xd78ad95fa46c994b6551d0da85fc275fe613ce37657fb8d5e3d130840159d822": "univ2",
    "0xc42079f94a6350d7e6235f29174924f928cc2ac818eb64fed8004e115fbcca67": "univ3",
    "0x40e9cecb9f5f1f1c5b9c97dec2917b7ee92e57ba5563708daca94dd84ad7112f": "univ4",
    "0x8b3e96f2b889fa771c53c981b40daf005f63f637f1869f707052d15a3dd97140": "curve",
    "0x2170c741c41531aec20e7c107c24eecfdd15e69c9bb0a8dd37b1840b9e0b207b": "balancer",
}
T_TRANSFER = "0xddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef"
NATIVE = "0xeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
COVERED = {"univ2", "univ3"}  # pool math we already have in Go


def hx(v):
    return int(v, 16) if isinstance(v, str) and v.startswith("0x") else int(v or 0)


def pct(xs, q):
    xs = sorted(xs)
    return xs[min(len(xs) - 1, int(q * (len(xs) - 1) + 0.5))] if xs else None


def visible(data):
    d = (data or "0x")[2:] if (data or "").startswith("0x") else (data or "")
    return d.strip("0") != ""


def pool_id(log):
    """V4 (PoolManager) and Balancer V2 (Vault) swaps come from ONE contract: the pool is topic 1 (pool id)"""
    a = (log.get("address") or "").lower()
    t = [x.lower() for x in (log.get("topics") or [])]
    if len(t) > 1 and SWAP_TOPICS.get(t[0]) in ("univ4", "balancer"):
        return t[1]
    return a


def classify(ev):
    """hint -> (kind, [(dex, pool, visible)])  kind = swap / transfer / other / empty (same rules as the Go listener)"""
    sw, transfer = [], False
    for lg in ev.get("logs") or []:
        t = [x.lower() for x in (lg.get("topics") or [])]
        if not t:
            continue
        if t[0] in SWAP_TOPICS:
            sw.append((SWAP_TOPICS[t[0]], pool_id(lg), visible(lg.get("data"))))
        elif t[0] == T_TRANSFER or (lg.get("address") or "").lower() == NATIVE:
            transfer = True
    if sw:
        return "swap", sw
    if transfer:
        return "transfer", []
    if not ev.get("logs") and not ev.get("txs"):
        return "empty", []
    return "other", []


def census(events):
    """events: iterable of parsed hints -> dict of counters + the swap hints (hash, swaps) for the sample"""
    c = dict(events=0, kinds=Counter(), swaps=Counter(), visible=Counter(), tx_fields=0, hints_visible=0,
             hints_covered=0, pools=Counter(), raw={})
    swap_hints, seen = [], set()
    for ev in events:
        h = (ev.get("hash") or "").lower()
        if h in seen:  # the stream can repeat a hint (one per block it is pending in)
            c["kinds"]["repeat"] += 1
            continue
        seen.add(h)
        c["events"] += 1
        kind, sw = classify(ev)
        c["kinds"][kind] += 1
        if ev.get("txs"):
            c["tx_fields"] += 1
        for dex, pool, vis in sw:
            c["swaps"][dex] += 1
            c["visible"][dex] += vis
            c["pools"][(dex, pool)] += 1
        if sw:
            c["hints_visible"] += any(v for _, _, v in sw)
            c["hints_covered"] += all(d in COVERED for d, _, _ in sw)
            swap_hints.append((h, sw))
            c["raw"][h] = (ev.get("_t"), [lg for lg in ev.get("logs") or []
                                          if (lg.get("topics") or [""])[0].lower() in SWAP_TOPICS and visible(lg.get("data"))])
    return c, swap_hints


def read_raw(in_dir, say):
    files = sorted(glob.glob(os.path.join(in_dir, "raw-*.jsonl.gz")))
    bad = 0
    for f in files:
        try:
            with gzip.open(f, "rt") as fh:
                for line in fh:
                    try:
                        yield json.loads(line)
                    except ValueError:
                        bad += 1
        except (OSError, EOFError) as e:  # a file still being written by the listener ends without a gzip trailer
            say(f"  {os.path.basename(f)}: read stopped early ({e}); the lines before are used")
    if bad:
        say(f"  {bad} lines were not JSON (skipped)")


def swap_pools(receipt):
    """the user's REAL swaps after landing: {pool: dex}"""
    out = {}
    for lg in receipt.get("logs") or []:
        t = (lg.get("topics") or [""])[0].lower()
        if t in SWAP_TOPICS:
            out[pool_id(lg)] = SWAP_TOPICS[t]
    return out


def analyse_block(block, user_idx, user_from, user_pools, next_receipt, refund_pct, user_to=""):
    """one landed hint in its block -> dict(backrun, searcher, refund_wei, prio_wei, pay_wei, pay_src, builder)
    backrun = the next tx swaps on a user pool AND on >= 2 pools (an arb) AND calls another contract than the user
    (smoke test 2026-11-22: two users in a row through the same Uniswap router looked like a backrun)"""
    txs = block.get("transactions") or []
    base = hx(block.get("baseFeePerGas"))
    builders = {(block.get("miner") or "").lower()}
    if txs:
        builders.add((txs[-1].get("from") or "").lower())
    builders.discard("")
    out = dict(backrun=False, searcher="", refund_wei=0, prio_wei=0, pay_wei=0, pay_src="none",
               builder=(block.get("miner") or "").lower())
    np_ = swap_pools(next_receipt) if next_receipt else {}
    if (np_.keys() & user_pools.keys() and len(np_) >= 2
            and (next_receipt.get("to") or "").lower() != (user_to or "").lower()):
        out["backrun"] = True
        out["searcher"] = (next_receipt.get("to") or "").lower()
        out["prio_wei"] = max(hx(next_receipt.get("effectiveGasPrice")) - base, 0) * hx(next_receipt.get("gasUsed"))
    uf = user_from.lower()
    for tx in txs[user_idx + 1:]:
        if (tx.get("from") or "").lower() in builders and (tx.get("to") or "").lower() == uf and hx(tx.get("value")) > 0:
            out["refund_wei"] += hx(tx.get("value"))
    if out["refund_wei"] > 0:
        out["pay_wei"], out["pay_src"] = out["refund_wei"] * 100 // refund_pct, "refund"
    elif out["backrun"]:
        out["pay_wei"], out["pay_src"] = out["prio_wei"], "prio"
    return out


def block_at(ms, ref_bn, ref_ts):
    """Ethereum block number around unix time ms (12 s slots; missed slots make it a little early: we scan ahead)"""
    return ref_bn - int((ref_ts - ms / 1000) // 12)


def find_landed(rpc, t_ms, logs, ref, ahead=6):
    """the hint hash is NOT the landed tx hash (OBSERVED 2026-11-22: receipt null). Find the user's swap instead:
    same pool + same topics + same (visible) data, in the blocks from the receive time on -> its tx hash or None"""
    if not t_ms or not logs:
        return None
    bn = block_at(t_ms, *ref)
    lg = logs[0]
    got = rpc.call("eth_getLogs", [{"address": lg["address"], "topics": [lg["topics"][0]],
                                     "fromBlock": hex(bn - 1), "toBlock": hex(bn + ahead)}]) or []
    want = ([x.lower() for x in lg["topics"]], (lg.get("data") or "").lower())
    for g in got:
        if ([x.lower() for x in g.get("topics") or []], (g.get("data") or "").lower()) == want:
            return g["transactionHash"]
    return None


def sample_onchain(rpc, hints, say, refund_pct, raw=None):
    """hints: [(hash, swaps)] -> rows (one per hint); raw: hash -> (receive ms, visible swap logs) for content match"""
    blocks, rows = {}, []
    raw = raw or {}
    ref = None
    if any(t for t, _ in raw.values()):
        b = rpc.call("eth_getBlockByNumber", ["latest", False])
        ref = (hx(b["number"]), hx(b["timestamp"]))
    for i, (h, sw) in enumerate(hints):
        row = dict(hash=h, dex=",".join(sorted({d for d, _, _ in sw})), covered=all(d in COVERED for d, _, _ in sw),
                   visible=any(v for _, _, v in sw), landed=False, failed=False)
        try:
            rc = rpc.call("eth_getTransactionReceipt", [h])
        except Exception as e:  # noqa: BLE001  refused / pruned: counted, not fatal
            row["error"] = str(e)[:80]
            rows.append(row)
            continue
        if not rc and ref and h in raw:
            try:
                th = find_landed(rpc, raw[h][0], raw[h][1], ref)
                if th:
                    row["landed_tx"] = th
                    rc = rpc.call("eth_getTransactionReceipt", [th])
            except Exception as e:  # noqa: BLE001
                row["error"] = str(e)[:80]
        if not rc:
            rows.append(row)
            continue
        row.update(landed=True, failed=hx(rc.get("status")) == 0, block=hx(rc["blockNumber"]),
                   idx=hx(rc["transactionIndex"]), user=(rc.get("from") or "").lower())
        bn = row["block"]
        try:
            if bn not in blocks:
                blocks[bn] = rpc.call("eth_getBlockByNumber", [hex(bn), True])
            blk = blocks[bn]
            txs = blk.get("transactions") or []
            nxt = None
            if row["idx"] + 1 < len(txs):
                nxt = rpc.call("eth_getTransactionReceipt", [txs[row["idx"] + 1]["hash"]])
            row.update(analyse_block(blk, row["idx"], row["user"], swap_pools(rc), nxt, refund_pct, rc.get("to") or ""))
            row["ts"] = hx(blk.get("timestamp"))
        except Exception as e:  # noqa: BLE001
            row["error"] = str(e)[:80]
        rows.append(row)
        if (i + 1) % 50 == 0:
            say(f"  {i + 1}/{len(hints)} hints checked ({sum(r['landed'] for r in rows)} landed, "
                f"{sum(r.get('backrun', False) for r in rows)} backrun)")
    return rows


def summarize(rows, swaps_per_day, covered_share, eth_usd, shares, keeps):
    """sample rows -> overall dict (incl. the est.-for-us grid). Pure: tested."""
    n = len(rows) or 1
    landed = [r for r in rows if r.get("landed")]
    br = [r for r in landed if r.get("backrun")]
    paid = [r for r in landed if r.get("pay_wei", 0) > 0]
    pay_usd = [r["pay_wei"] / 1e18 * eth_usd for r in paid]
    tot = sum(pay_usd)
    by_s = defaultdict(float)
    cnt_s = Counter()
    for r in br:
        by_s[r["searcher"]] += r.get("pay_wei", 0) / 1e18 * eth_usd
        cnt_s[r["searcher"]] += 1
    top = sorted(by_s.items(), key=lambda kv: -kv[1])
    mean_all = tot / n  # per SAMPLED swap hint (not landed ones: hints that never land earn $0)
    cov = [r for r in rows if r.get("covered")]
    mean_cov = sum(r["pay_wei"] / 1e18 * eth_usd for r in cov if r.get("pay_wei", 0) > 0) / (len(cov) or 1)
    pie30 = mean_all * swaps_per_day * 30
    pie30_cov = mean_cov * swaps_per_day * covered_share * 30
    grid = {(s, k): pie30_cov * s * (k / (1 - k)) for s in shares for k in keeps}
    ten = sum(sorted(pay_usd, reverse=True)[:10])
    return dict(sampled=len(rows), landed=len(landed), errors=sum(1 for r in rows if r.get("error")),
                error_example=next((r["error"] for r in rows if r.get("error")), ""), failed=sum(r.get("failed", False) for r in landed),
                backrun=len(br), refund_seen=sum(1 for r in landed if r.get("refund_wei", 0) > 0),
                pay_src=Counter(r.get("pay_src") for r in paid), searchers=len(by_s),
                top1_share=(top[0][1] / tot) if top and tot else 0.0,
                top3_share=(sum(v for _, v in top[:3]) / tot) if top and tot else 0.0,
                top_searchers=[(s, v, cnt_s[s]) for s, v in top[:5]],
                pay_p50=pct(pay_usd, .5), pay_p90=pct(pay_usd, .9), pay_total=tot, top10_share=(ten / tot) if tot else 0,
                mean_per_hint=mean_all, mean_per_cov_hint=mean_cov, pie30=pie30, pie30_cov=pie30_cov, grid=grid,
                builders=Counter(r.get("builder") for r in landed))


def report(c, hours, ov, a, eth_usd, say):
    ev = c["events"] or 1
    sw_total = sum(c["swaps"].values())
    swap_hints = c["kinds"]["swap"]
    per_day = swap_hints / hours * 24 if hours else 0
    say(f"MEV-Share backrun study · {hours:.1f} h of hints · ETH ${eth_usd:,.0f} (ESTIMATED, now)")
    say("")
    say("A. CENSUS (OBSERVED, all hints)")
    say(f"  hints {c['events']:,} ({c['events'] / hours * 24 if hours else 0:,.0f}/day) · repeats skipped "
        f"{c['kinds'].get('repeat', 0):,} · with tx fields {c['tx_fields'] / ev:.1%}")
    for k in ("swap", "transfer", "other", "empty"):
        say(f"  {k:9s} {c['kinds'].get(k, 0):8,}  {c['kinds'].get(k, 0) / ev:6.1%}")
    say(f"  swap hints/day {per_day:,.0f} · with VISIBLE amounts {c['hints_visible'] / (swap_hints or 1):.1%} · "
        f"all swaps on V2/V3 (our math) {c['hints_covered'] / (swap_hints or 1):.1%}")
    say(f"  {'DEX':9s} {'swaps':>8s} {'share':>6s} {'visible':>8s}")
    for d, n in c["swaps"].most_common():
        say(f"  {d:9s} {n:8,} {n / (sw_total or 1):6.1%} {c['visible'][d] / n:8.1%}")
    say("  top pools (hints): " + " · ".join(f"{d} {p[:10]}… {n}" for (d, p), n in c["pools"].most_common(8)))
    if not ov:
        return
    say("")
    say(f"B. ON-CHAIN SAMPLE (OBSERVED, {ov['sampled']} random swap hints, public RPC)")
    s = ov["sampled"] or 1
    say(f"  landed {ov['landed']} ({ov['landed'] / s:.0%}) · reverted {ov['failed']} · backrun right after "
        f"{ov['backrun']} ({ov['backrun'] / (ov['landed'] or 1):.0%} of landed) · refund tx seen {ov['refund_seen']}")
    if ov.get("errors"):
        say(f"  ⚠️ RPC lookups FAILED for {ov['errors']} of {ov['sampled']} hints (e.g. {ov['error_example']!r}) -> NOT 'not landed':"
            " re-run with ETHEREUM_RPC_URL set to an RPC with history (the free keyless one keeps ~100 blocks)")
        if ov["errors"] > ov["sampled"] / 2:
            say("  ⚠️ more than half failed: sections B and C below are NOT valid")
    say(f"  payment to builder per paid hint (USD): p50 {fmt(ov['pay_p50'])} · p90 {fmt(ov['pay_p90'])} · "
        f"sum {fmt(ov['pay_total'])} · top 10 = {ov['top10_share']:.0%} of the $ · source {dict(ov['pay_src'])}")
    say(f"  searchers {ov['searchers']} · top 1 {ov['top1_share']:.0%} · top 3 {ov['top3_share']:.0%} of the $")
    for sr, v, n in ov["top_searchers"]:
        say(f"    {sr}  {fmt(v)}  {n} backruns")
    say("  builders (fee recipient): " + " · ".join(f"{b[:10]}… {n}" for b, n in ov["builders"].most_common(5)))
    say("")
    say("C. PER MONTH (ESTIMATED = sample mean x swap hints/day x 30; heavy tail -> treat as +-50 %)")
    say(f"  searchers PAID (all DEX)        {fmt(ov['pie30'])} /30d   (mean {fmt(ov['mean_per_hint'], 3)} per swap hint)")
    say(f"  searchers PAID (V2/V3 only)     {fmt(ov['pie30_cov'])} /30d")
    say(f"  user refunds = {a.refund_pct}% of that (ASSUMED default) -> builders keep the rest")
    say("  est. for us (V2/V3 only) = paid x our win share x k/(1-k), k = profit a winner keeps (ASSUMED)")
    keeps = sorted({k for _, k in ov["grid"]})
    say("    share \\ keep " + "".join(f"{k:>10.0%}" for k in keeps))
    for sh in sorted({x for x, _ in ov["grid"]}):
        say(f"    {sh:>11.0%}  " + "".join(f"{fmt(ov['grid'][(sh, k)]):>10s}" for k in keeps))
    mid = ov["grid"].get((0.05, 0.10))
    if mid is not None:
        say("")
        verdict = "BUILD (>= $500/month)" if mid >= 500 else "NO BUILD (< $500/month)"
        say(f"  middle case (5 % share, keep 10 %): {fmt(mid)} /month est. for us -> {verdict}  (CLAUDE.md section 6)")


def fmt(v, d=0):
    return "n/a" if v is None else f"${v:,.{d}f}"


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--in-dir", default="results/mevshare")
    ap.add_argument("--out-dir", default="results/66-mevshare")
    ap.add_argument("--sample", type=int, default=400, help="swap hints to check on-chain (0 = census only)")
    ap.add_argument("--rps", type=float, default=4)
    ap.add_argument("--refund-pct", type=int, default=90, help="user refund %% of the searcher payment (ASSUMED)")
    ap.add_argument("--seed", type=int, default=1)
    ap.add_argument("--eth-usd", type=float, default=0, help="ETH price (0 = DefiLlama now)")
    a = ap.parse_args()
    os.makedirs(a.out_dir, exist_ok=True)
    lines = []

    def say(s=""):
        print(s, flush=True)
        lines.append(s)

    c, hints = census(read_raw(a.in_dir, say))
    if not c["events"]:
        sys.exit(f"no hints in {a.in_dir}/raw-*.jsonl.gz (run liqbot mevshare-listen first)")
    hours = 0.0
    try:
        with open(os.path.join(a.in_dir, "summary.json")) as fh:
            hours = float(json.load(fh).get("hours") or 0)
    except (OSError, ValueError):
        pass
    ov, eth_usd = None, 0.0
    if a.sample > 0:
        import liq_survey_multi as m
        eth_usd = a.eth_usd or m.simple_prices(["ethereum"]).get("ethereum") or 0
        if not eth_usd:
            sys.exit("no ETH price (DefiLlama unreachable): pass --eth-usd")
        url = os.environ.get("ETHEREUM_RPC_URL") or m.PUBLIC_RPC["ethereum"]
        rpc = m.RPC(url, a.rps)
        stamped = sum(1 for t, _ in c["raw"].values() if t)
        if not stamped:
            say("⚠️ no hint has a receive time (_t): this listener build is older than 2026-11-22 → landed will be 0."
                " Restart mevshare-listen with the new build and let it collect a few hours.")
        else:  # only stamped hints with a visible swap can be matched on-chain
            hints = [x for x in hints if (c["raw"].get(x[0]) or (None, None))[0] and c["raw"][x[0]][1]]
        pick = random.Random(a.seed).sample(hints, min(a.sample, len(hints)))
        say(f"checking {len(pick)} of {len(hints):,} swap hints on-chain via {m.provider_of(url)} …")
        rows = sample_onchain(rpc, pick, say, a.refund_pct, c["raw"])
        if not hours:  # no summary.json: the landed blocks' time span (rough)
            ts = [r["ts"] for r in rows if r.get("ts")]
            hours = (max(ts) - min(ts)) / 3600 if len(ts) > 1 else 0
        swaps_day = c["kinds"]["swap"] / hours * 24 if hours else 0
        cov_share = c["hints_covered"] / (c["kinds"]["swap"] or 1)
        ov = summarize(rows, swaps_day, cov_share, eth_usd, (0.01, 0.05, 0.10), (0.05, 0.10, 0.20))
        with open(os.path.join(a.out_dir, "sample.jsonl"), "w") as fh:
            for r in rows:
                fh.write(json.dumps(r) + "\n")
        say("")
    report(c, hours, ov, a, eth_usd, say)
    with open(os.path.join(a.out_dir, "report.txt"), "w") as fh:
        fh.write("\n".join(lines) + "\n")
    print(f"\nwrote {a.out_dir}/report.txt" + (" + sample.jsonl" if ov else ""))


if __name__ == "__main__":
    main()
