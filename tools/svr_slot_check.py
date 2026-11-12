#!/usr/bin/env python3
"""
W6.6 step 1 - prove WHERE an SVR DualAggregator keeps latestSecondaryRoundId, on every SVR feed on Base, before
a validity predicate may watch it (CLAUDE.md §10: never trust a slot unproven).

H1b (results/57-svr-public) read it on BTC/USD only: storage slot 13 (s_hotVars), bits 80..111. Here, per aggregator:

  1 its last SecondaryRoundIdUpdated(uint32 r) log in the window -> block B
  2 slot 13 at B:   bits 80..111 must == r            (the tx wrote it)
  3 slot 13 at B-1: bits 80..111 must != r            (it changed in that block, not earlier)

PASS on every aggregator = W6.6 may build its predicate on (slot 13, mask bits 80..111). Read-only, public RPC.
Run:  python3 tools/svr_slot_check.py [--blocks 30000]     (out: results/60-svr-slot/)
"""
import argparse
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liq_survey_multi as m  # noqa: E402

T_SECONDARY = "0x8d530b9ddc4b318d28fdd4c3a21fcfecece54c1a72a824f262985b99afef009b"  # SecondaryRoundIdUpdated(uint32), keccak-checked in the test
SLOT = 13
SHIFT, BITS = 80, 32
OUT = "results/60-svr-slot"


def field(word_hex):
    """bits 80..111 of a 32-byte storage word (hex string) -> int"""
    return (int(word_hex, 16) >> SHIFT) & ((1 << BITS) - 1)


def default_addrs():
    """SVR aggregators known so far: the config list + every address in the H1b report (non-aggregators are harmless)"""
    import json
    import re
    out = []
    root = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..")
    try:
        out += json.load(open(os.path.join(root, "config", "base_svr_feeds.json")))
    except OSError:
        pass
    try:
        out += re.findall(r"0x[0-9a-fA-F]{40}", open(os.path.join(root, "results", "57-svr-public", "report.txt")).read())
    except OSError:
        pass
    return out


def last_updates(logs):
    """aggregator -> (block, round) of its LAST SecondaryRoundIdUpdated in the logs"""
    out = {}
    for lg in logs:
        if not lg.get("topics") or lg["topics"][0].lower() != T_SECONDARY:
            continue
        a, b = lg["address"].lower(), m.ih(lg["blockNumber"])
        r = int(lg["topics"][1], 16) if len(lg["topics"]) > 1 else int(lg["data"][2:66] or "0", 16)
        if a not in out or b >= out[a][0]:
            out[a] = (b, r)
    return out


def verdict(r, at_b, before_b):
    """PASS / FAIL text for one aggregator from the field at B and at B-1"""
    if at_b != r:
        return f"FAIL slot {SLOT} bits {SHIFT}..{SHIFT + BITS - 1} = {at_b} at B, event round {r}"
    if before_b == r:
        return f"FAIL already {r} at B-1 (the field did not change in that block)"
    return f"PASS {before_b} -> {r}"


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--blocks", type=int, default=30_000, help="window back from the head (Base: 200 ms blocks)")
    ap.add_argument("--chunk", type=int, default=5_000)
    ap.add_argument("--rps", type=float, default=5)
    ap.add_argument("--addrs", default="", help="comma-separated candidate addresses (public nodes refuse an address-less "
                    "eth_getLogs; non-aggregators simply have no update). Default: config/base_svr_feeds.json + results/57")
    ap.add_argument("--out-dir", default=OUT)
    a = ap.parse_args()
    rpc = m.RPC(m.rpc_url("base", os.environ.get("ALCHEMY_KEY")) or "https://base-rpc.publicnode.com", a.rps)
    head = m.ih(rpc.call("eth_blockNumber", []))
    addrs = sorted({x.strip().lower() for x in (a.addrs.split(",") if a.addrs else default_addrs()) if x.strip()})
    logs = []
    for i in range(0, len(addrs), 10):  # publicnode: <= 10 addresses per eth_getLogs
        for lo in range(head - a.blocks, head + 1, a.chunk):
            hi = min(lo + a.chunk - 1, head)
            logs += rpc.call("eth_getLogs", [{"fromBlock": m.hx(lo), "toBlock": m.hx(hi), "address": addrs[i:i + 10],
                                              "topics": [T_SECONDARY]}])
    ups = last_updates(logs)
    lines = [f"SVR slot check: {len(ups)} aggregators with a secondary update in blocks {head - a.blocks}..{head} "
             f"({len(logs)} SecondaryRoundIdUpdated logs, OBSERVED)"]
    fails = 0
    for agg, (b, r) in sorted(ups.items()):
        at_b = field(rpc.call("eth_getStorageAt", [agg, hex(SLOT), m.hx(b)]))
        before = field(rpc.call("eth_getStorageAt", [agg, hex(SLOT), m.hx(b - 1)]))
        v = verdict(r, at_b, before)
        fails += v.startswith("FAIL")
        lines.append(f"  {agg}  block {b}  round {r}  {v}")
    lines.append(f"result: {len(ups) - fails} PASS, {fails} FAIL" + ("" if ups else " (no update in the window: widen --blocks)"))
    os.makedirs(a.out_dir, exist_ok=True)
    with open(os.path.join(a.out_dir, "report.txt"), "w") as fh:
        fh.write("\n".join(lines) + "\n")
    print("\n".join(lines))
    return 1 if fails or not ups else 0


if __name__ == "__main__":
    sys.exit(main())
