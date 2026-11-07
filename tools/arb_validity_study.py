#!/usr/bin/env python3
"""
R9 - BASE DEX ARB WITH VALIDITY TXS: would a bot that WAITS inside the sequencer (Cobalt, 2026-09-30) win real
Base arbitrage, now that a losing attempt costs $0 instead of spam gas?

Study 06 (tools/l2_arb_scan.py, 1 day) said "not now": gas = 29 % of gross, bots win by spamming. A validity tx
waits on a storage predicate and is promoted right after the tx that makes it true: no spam, no gas when it loses.
That only works for an arb created by ONE swap we can describe as a pool-state threshold (a BACKRUN).

  input   arbs.csv of study 06 (newest results/06-l2-arbitrage/base_*/arbs.csv; `make research-arb` refreshes it)
  per arb (the N most profitable): the block's swap logs (1 call) + the arb's receipt (1 call) + base fee (cached)
  class   BACKRUN-NEXT   the arb is the tx right after the last other swap on its pools (what a validity tx does)
          BACKRUN-LATER  same block, later than right after
          NO-TRIGGER     no other swap on its pools earlier in the block (a stale pool: watch + fee, not a backrun)
  output  results/12-arb-validity/report.txt + arbs_r9.csv

Labels: classes, positions, fees, gas OBSERVED (receipts, logs) · profit USD ESTIMATED (study 06 prices) ·
        month = 1 day x 30 (ESTIMATED) · "our share" = ASSUMED scenarios (losing validity txs leave no trace).
Run:    python3 tools/arb_validity_study.py --top 400            (needs ALCHEMY_KEY or BASE_RPC)
"""
import argparse
import csv
import glob
import os
import statistics
import sys
from collections import defaultdict

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import l2_arb_scan as l2  # noqa: E402
import liq_survey_multi as m  # noqa: E402

SWAP_TOPICS = [l2.T_V2_SWAP, l2.T_AERO_SWAP, l2.T_V3_SWAP, l2.T_PCS_SWAP, l2.T_V4_SWAP, l2.T_BAL2_SWAP, l2.T_BAL3_SWAP,
               l2.T_DODO_SWAP, l2.T_CRV_SWAP, l2.T_CRV2_SWAP, l2.T_CRVNG_SWAP, l2.T_MAV2_SWAP]
CLASSES = ["BACKRUN-NEXT", "BACKRUN-LATER", "NO-TRIGGER"]
OUT = []


def say(s=""):
    print(s)
    OUT.append(s)


def num(x, d=0.0):
    try:
        return float(x)
    except (TypeError, ValueError):
        return d


def pctl(xs, q):
    if not xs:
        return None
    xs = sorted(xs)
    return xs[min(len(xs) - 1, int(q / 100 * len(xs)))]


def rpc_log_to_l2(lg):
    """eth_getLogs shape -> the dict shape l2_arb_scan.pool_key reads (topic0/topic1/address)."""
    t = lg.get("topics") or []
    return dict(address=(lg.get("address") or "").lower(), topic0=(t[0] if t else "").lower(),
                topic1=(t[1] if len(t) > 1 else "").lower(), txi=m.ih(lg.get("transactionIndex") or 0),
                tx=(lg.get("transactionHash") or "").lower())


def find_trigger(arb_tx, arb_txi, pools, logs):
    """The last swap by ANOTHER tx on one of the arb's pools, earlier in the same block -> its tx index (None = no
    trigger in this block). logs: rpc_log_to_l2 dicts of the block. Pure: tested offline."""
    best = None
    for lg in logs:
        if lg["tx"] == arb_tx or lg["txi"] >= arb_txi or l2.pool_key(lg) not in pools:
            continue
        best = lg["txi"] if best is None else max(best, lg["txi"])
    return best


def classify(arb_txi, trigger_txi):
    if trigger_txi is None:
        return "NO-TRIGGER"
    return "BACKRUN-NEXT" if arb_txi == trigger_txi + 1 else "BACKRUN-LATER"


def summarize(rows, days):
    """rows: dicts with cls, profit_usd, tip_usd, prio_gwei, bot. -> per class totals, fee stats, top bot share."""
    out = {}
    for c in CLASSES:
        rs = [r for r in rows if r["cls"] == c]
        prof = sum(r["profit_usd"] for r in rs)
        bots = defaultdict(float)
        for r in rs:
            bots[r["bot"]] += r["profit_usd"]
        top = max(bots.values()) / prof if prof > 0 and bots else 0.0
        out[c] = dict(n=len(rs), profit=prof, month=prof / days * 30 if days else 0.0,
                      prio=[r["prio_gwei"] for r in rs], tip_share=[r["tip_usd"] / r["profit_usd"] for r in rs if r["profit_usd"] > 0],
                      top_share=top, bots=len(bots))
    return out


def keep(s, share):
    """What a new validity bot keeps per 30 d at `share` of the BACKRUN classes, paying what the winners paid:
    each class's p50 tip / profit (OBSERVED fee game, not our 3 % plan). Pure: tested."""
    out = 0.0
    for c in ("BACKRUN-NEXT", "BACKRUN-LATER"):
        v = s[c]
        tip = statistics.median(v["tip_share"]) if v["tip_share"] else 0.0
        out += v["month"] * share * max(0.0, 1 - tip)
    return out


def newest(pattern):
    xs = sorted(glob.glob(pattern), key=os.path.getmtime)
    return xs[-1] if xs else None


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--arbs", default=newest("results/06-l2-arbitrage/base_*/arbs.csv"))
    ap.add_argument("--top", type=int, default=400, help="most profitable arbs (2-3 calls each)")
    ap.add_argument("--days", type=float, default=1, help="days the arbs.csv covers (study 06 default: 1)")
    ap.add_argument("--rps", type=float, default=10)
    ap.add_argument("--out-dir", default="results/12-arb-validity")
    a = ap.parse_args()
    if not a.arbs or not os.path.exists(a.arbs):
        sys.exit("no arbs.csv: run `make research-arb` (refreshes study 06 for Base, 1 day) first")
    key = os.environ.get("ALCHEMY_KEY")
    if not m.rpc_url("base", key):  # any provider (BASE_RPC_URL, RPC_PUBLIC_ONLY=1 = publicnode, Alchemy)
        sys.exit("need an RPC for base: BASE_RPC_URL, RPC_PUBLIC_ONLY=1 or ALCHEMY_KEY")
    rpc = m.RPC(m.rpc_url("base", key), a.rps)
    eth_usd = m.simple_prices(["ethereum"]).get("ethereum") or 0
    with open(a.arbs) as fh:
        allrows = [r for r in csv.DictReader(fh) if r.get("tx")]
    total = sum(num(r.get("profit_usd")) for r in allrows)
    allrows.sort(key=lambda r: -num(r.get("profit_usd")))
    sample = allrows[:a.top]
    covered = sum(num(r.get("profit_usd")) for r in sample)
    say(f"R9 ARB x VALIDITY - Base, {len(sample)} most profitable of {len(allrows)} arbs in {a.arbs} "
        f"({100 * covered / max(total, 1e-9):.0f}% of the gross profit ${total:,.0f}; ETH ${eth_usd:,.0f})")
    blocks, base_fee, rows, failed = {}, {}, [], 0
    for i, r in enumerate(sample):
        b = int(num(r.get("block")))
        try:
            if b not in blocks:
                lg = rpc.call("eth_getLogs", [{"fromBlock": hex(b), "toBlock": hex(b), "topics": [SWAP_TOPICS]}])
                blocks[b] = [rpc_log_to_l2(x) for x in lg]
                hdr = rpc.call("eth_getBlockByNumber", [hex(b), False])
                base_fee[b] = m.ih(hdr.get("baseFeePerGas") or 0)
            rc = rpc.call("eth_getTransactionReceipt", [r["tx"]])
        except Exception as e:  # bounded: m.RPC retries 429 / 5xx; one bad arb is skipped
            failed += 1
            if failed <= 3:
                print(f"  {r['tx'][:12]}: {e}")
            continue
        if (i + 1) % 100 == 0:
            print(f"  {i + 1}/{len(sample)} arbs")
        txi = int(num(r.get("txi")))
        pools = set((r.get("pools") or "").split())
        trig = find_trigger(r["tx"].lower(), txi, pools, blocks[b])
        gu, eff = m.ih(rc.get("gasUsed") or 0), m.ih(rc.get("effectiveGasPrice") or 0)
        prio = max(eff - base_fee[b], 0) / 1e9
        rows.append(dict(tx=r["tx"], block=b, txi=txi, trigger_txi=trig, cls=classify(txi, trig), bot=r.get("bot", ""),
                         profit_usd=num(r.get("profit_usd")), cost_usd=num(r.get("cost_usd")), prio_gwei=prio,
                         gas_used=gu, tip_usd=prio * 1e9 * gu / 1e18 * eth_usd))
    if failed:
        say(f"({failed} arbs skipped: RPC errors)")
    s = summarize(rows, a.days)
    tot = sum(v["profit"] for v in s.values()) or 1e-9
    say("\nclass            arbs   GROSS profit $   share   per 30 d (x30)   prio gwei p10/p50/p90      tip/profit p50   top bot")
    for c in CLASSES:
        v = s[c]
        pr = "-" if not v["prio"] else f"{pctl(v['prio'], 10):.4f}/{statistics.median(v['prio']):.4f}/{pctl(v['prio'], 90):.4f}"
        ts = "-" if not v["tip_share"] else f"{100 * statistics.median(v['tip_share']):.1f}%"
        say(f"{c:15s} {v['n']:5d}   {v['profit']:>12,.0f}   {100 * v['profit'] / tot:5.1f}%   {v['month']:>12,.0f}   "
            f"{pr:>26s}   {ts:>9s}   {100 * v['top_share']:4.0f}% of {v['bots']}")
        if v["top_share"] > 0.5:
            say(f"   ⚠ concentration: one bot has {100 * v['top_share']:.0f}% of {c}")
    back = s["BACKRUN-NEXT"]["month"] + s["BACKRUN-LATER"]["month"]
    say(f"\nvalidity-able (a backrun of ONE trigger swap) ≈ ${back:,.0f} GROSS per 30 d in this sample (ESTIMATED)")
    say("what a NEW validity bot could keep (ASSUMED share; it must pay what the winners paid = each class's p50")
    say("tip/profit, OBSERVED above; a loss costs $0):")
    for share in (0.02, 0.05, 0.10):
        say(f"   {100 * share:4.0f}% share  ->  ${keep(s, share):,.0f} / 30 d")
    say(f"⚠ x30 of ONE day ({a.arbs}): a crash / volatile day makes the month far too high -> compare with a calm day")
    say("\nREAD")
    say("  BACKRUN-NEXT dominating = winners already sit right after the trigger (validity txs or very fast bots):")
    say("    the game is the fee per gas, like M1 after Cobalt (R6)")
    say("  NO-TRIGGER = stale pools: a block-level bot (no validity) can take these with a watcher + fee")
    say("  the predicate for an arb must be ONE pool-state threshold; multi-pool arbs that need two moves are not covered")
    os.makedirs(a.out_dir, exist_ok=True)
    with open(os.path.join(a.out_dir, "report.txt"), "w") as fh:
        fh.write("\n".join(OUT) + "\n")
    if rows:
        with open(os.path.join(a.out_dir, "arbs_r9.csv"), "w", newline="") as fh:
            w = csv.DictWriter(fh, fieldnames=list(rows[0]))
            w.writeheader()
            w.writerows(rows)
    print(f"\nsaved {a.out_dir}/report.txt + arbs_r9.csv")


if __name__ == "__main__":
    main()
