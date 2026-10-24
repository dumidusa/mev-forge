#!/usr/bin/env python3
"""
I5 - can Stage 1 scan a chain at all? Tests every candidate chain BEFORE a long run, so a dead endpoint
never costs an hour (CLAUDE.md pre-run checklist).

  per chain   1 RPC     eth_blockNumber answers (Alchemy <chain>-mainnet, or RPC_<CHAIN> from the env)
              2 archive eth_getBalance at the block of --days ago answers (Stage 1 prices with the protocol's
                        oracle AT the liquidation block: a pruned node cannot)
              3 HyperSync  https://<chain id>.hypersync.xyz/height answers (the logs come from there)
  output   results/25-strategies/chain_probe.txt  +  chains_ok.txt (comma list, used by research_all.sh)

Run:  python3 tools/chain_probe.py --chains linea,sei,mantle,fraxtal,metis,mode
"""
import argparse
import json
import os
import sys
import time
import urllib.request

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liq_survey_multi as m  # noqa: E402

OUT_DIR = "results/25-strategies"


def hypersync_ok(chain, timeout=20):
    host = m.HYPERSYNC_SLUG.get(chain, m.CHAIN_ID.get(chain))
    url = os.environ.get(f"HYPERSYNC_URL_{chain.upper()}", f"https://{host}.hypersync.xyz/query").rsplit("/", 1)[0] + "/height"
    try:
        with urllib.request.urlopen(urllib.request.Request(url, headers=m.UA), timeout=timeout) as r:
            return int(json.load(r).get("height", 0)) > 0, url
    except Exception as e:
        return False, f"{url}: {str(e)[:60]}"


def probe(chain, rpc, days, hs_check=hypersync_ok):
    """-> (ok, reason). rpc: object with .call(method, params)."""
    try:
        tip = m.ih(rpc.call("eth_blockNumber", []))
        head = rpc.call("eth_getBlockByNumber", [m.hx(tip), False])
    except Exception as e:
        return False, f"RPC: {str(e)[:70]}"
    try:
        t0 = m.ih(head["timestamp"]) - int(days * 86400)
        old = m.block_at(rpc, t0, m.FIRST_EVM_BLOCK.get(chain, 0), tip)
        rpc.call("eth_getBalance", ["0x" + "0" * 39 + "1", m.hx(old)])
    except Exception as e:
        return False, f"no archive state {days:g} days back: {str(e)[:60]}"
    ok, where = hs_check(chain)
    if not ok:
        return False, f"HyperSync: {where}"
    return True, f"tip {tip:,}, archive ok at block {old:,}, HyperSync ok"


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--chains", default="linea,sei,mantle,fraxtal,metis,mode")
    ap.add_argument("--days", type=float, default=90)
    ap.add_argument("--out-dir", default=OUT_DIR)
    a = ap.parse_args()
    key = os.environ.get("ALCHEMY_KEY")
    lines, good = [f"chain probe {time.strftime('%Y-%m-%d %H:%M')} (RPC, archive {a.days:g} d back, HyperSync)"], []
    for c in [x.strip() for x in a.chains.split(",") if x.strip()]:
        if c not in m.CHAINS:
            lines.append(f"  {c:10} SKIP  unknown chain (add it to liq_survey_multi.CHAINS)")
            continue
        url = os.environ.get(f"RPC_{c.upper()}") or (f"https://{m.CHAINS[c][0]}.g.alchemy.com/v2/{key}" if key else None)
        if not url:
            lines.append(f"  {c:10} SKIP  no ALCHEMY_KEY / RPC_{c.upper()}")
            continue
        ok, why = probe(c, m.RPC(url, 5), a.days)
        lines.append(f"  {c:10} {'OK  ' if ok else 'FAIL'}  {why}")
        if ok:
            good.append(c)
    os.makedirs(a.out_dir, exist_ok=True)
    with open(os.path.join(a.out_dir, "chain_probe.txt"), "w") as fh:
        fh.write("\n".join(lines) + "\n")
    with open(os.path.join(a.out_dir, "chains_ok.txt"), "w") as fh:
        fh.write(",".join(good))
    print("\n".join(lines))
    print(f"usable: {','.join(good) or 'none'}  -> {a.out_dir}/chains_ok.txt")


if __name__ == "__main__":
    main()
