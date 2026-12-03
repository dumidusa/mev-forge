#!/usr/bin/env python3
"""
Test the Base RPC pool from .env and free public Base endpoints; optionally rewrite BASE_RPC_POOL (2026-12-03).

  python3 tools/rpc_pool_check.py            # test only: prints host + OK/FAIL, never a URL path or key
  python3 tools/rpc_pool_check.py --fix      # backup .env -> .env.bak-<time>, then BASE_RPC_POOL = working
                                             # old entries + working public ones (max --max entries)

A URL counts as working when: eth_chainId == 0x2105 (8453) AND eth_blockNumber AND an eth_getLogs over the last 5 blocks (Alchemy free allows <= 10;
an 11-block test wrongly failed it 2026-12-03) (the bot reads logs by range) all answer within 8 s. Keys stay in .env; only host names are printed.
"""
import argparse
import json
import os
import shutil
import sys
import time
import urllib.request
from urllib.parse import urlparse

PUBLIC = [  # keyless public Base endpoints (each one is tested before use; none is trusted blindly)
    "https://mainnet.base.org",
    "https://base-rpc.publicnode.com",
    "https://base.drpc.org",
    "https://base.llamarpc.com",
    "https://1rpc.io/base",
    "https://base.meowrpc.com",
    "https://base-pokt.nodies.app",
    "https://gateway.tenderly.co/public/base",
    "https://endpoints.omniatech.io/v1/base/mainnet/public",
]


def host(u):
    return urlparse(u).hostname or "?"


def call(u, method, params, timeout=8):
    body = json.dumps({"jsonrpc": "2.0", "id": 1, "method": method, "params": params}).encode()
    req = urllib.request.Request(u, body, {"content-type": "application/json", "user-agent": "rpc-pool-check/1"})
    with urllib.request.urlopen(req, timeout=timeout) as r:
        d = json.load(r)
    if "error" in d:
        raise RuntimeError(str(d["error"].get("message", d["error"]))[:60])
    return d["result"]


def test(u):
    t = time.time()
    try:
        if call(u, "eth_chainId", []) != "0x2105":
            return False, "wrong chain"
        n = int(call(u, "eth_blockNumber", []), 16)
        call(u, "eth_getLogs", [{"fromBlock": hex(n - 4), "toBlock": hex(n),
                                  "address": "0x4200000000000000000000000000000000000006"}])
        return True, f"{(time.time() - t) * 1000:.0f} ms"
    except Exception as e:  # noqa: BLE001 - any failure = not usable
        msg = str(e)
        for k in ("402", "403", "429", "520", "name or service", "no such host", "timed out", "Name or service"):
            if k.lower() in msg.lower():
                return False, k
        return False, msg[:50]


def read_env(path):
    lines = open(path).read().splitlines()
    pool = []
    for ln in lines:
        if ln.startswith("BASE_RPC_POOL="):
            pool = [x.strip().strip('"').strip("'") for x in ln.split("=", 1)[1].split(",") if x.strip()]
    main = next((ln.split("=", 1)[1].strip().strip('"') for ln in lines if ln.startswith("BASE_RPC_URL=")), "")
    return lines, pool, main


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--env", default=".env")
    ap.add_argument("--fix", action="store_true")
    ap.add_argument("--max", type=int, default=8, help="max pool entries after --fix")
    a = ap.parse_args()
    if not os.path.exists(a.env):
        sys.exit(f"{a.env} not found (run from ~/mev-forge)")
    lines, pool, mainurl = read_env(a.env)
    print(f"== current BASE_RPC_POOL ({len(pool)} entries)")
    good = []
    for i, u in enumerate(pool, 1):
        ok, why = test(u)
        print(f"  #{i} {host(u):45} {'OK ' if ok else 'FAIL'} {why}")
        if ok:
            good.append(u)
    have = {host(u) for u in good} | ({host(mainurl)} if mainurl else set())
    print("== free public Base endpoints")
    extra = []
    for u in PUBLIC:
        if host(u) in have:
            print(f"  {host(u):48} (already used)")
            continue
        ok, why = test(u)
        print(f"  {host(u):48} {'OK ' if ok else 'FAIL'} {why}")
        if ok:
            extra.append(u)
    new = (good + extra)[: a.max]
    print(f"== result: {len(good)} of {len(pool)} old entries work · {len(extra)} public ones work → new pool {len(new)} entries")
    if not a.fix:
        print("test only: add --fix to write it (keeps a backup of .env)")
        return
    if len(new) < 2:
        sys.exit("refusing: fewer than 2 working entries (.env not changed)")
    bak = f"{a.env}.bak-{time.strftime('%m%d-%H%M')}"
    shutil.copy2(a.env, bak)
    out = [ln for ln in lines if not ln.startswith("BASE_RPC_POOL=")] + ["BASE_RPC_POOL=" + ",".join(new)]
    with open(a.env, "w") as f:
        f.write("\n".join(out) + "\n")
    os.chmod(a.env, 0o600)
    print(f"written: BASE_RPC_POOL = {', '.join(host(u) for u in new)}  (backup: {bak})")
    print("restart the bot to use it: ./tools/w6.sh restart")


if __name__ == "__main__":
    main()
