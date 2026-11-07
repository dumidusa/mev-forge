#!/usr/bin/env python3
"""
What eth_getLogs shapes does THIS RPC provider accept, and how fast? (2026-11-07)

Base makes 5 blocks/s (200 ms, OBSERVED), so the bot must fetch MANY blocks per call. Free providers limit that
differently (OBSERVED on publicnode: whole-block logs only 1 block per call, at most 10 addresses, no topic-only
search). This sends a few eth_getLogs and prints one table row each: shape, blocks, seconds, bytes, logs or error.

  run (Oracle):  python3 tools/rpc_limits.py                  (URL from BASE_RPC_URL in the env or in .env)
                 python3 tools/rpc_limits.py --env RPC2_URL   (another provider)
The URL is never printed (host only). ~20 calls, 0.5 s apart. Stop the bot first (it shares the rate limit).
"""
import argparse
import json
import os
import random
import time
import urllib.parse
import urllib.request

MORPHO = "0xBBBBBbbBBb9cC5e90e3b3Af64bdAF62C37EEFFCb"   # Morpho Blue on Base (config/base.json)
AAVE_POOL = "0xA238Dd80C259a72e81d7e4664a9801593F98d1c5"  # Aave V3 Pool on Base (config/base.json)
ANSWER_UPDATED = "0x0559884fd3a460db3073b7fc896cc77986f16e378210ded43186175bf646fc5f"  # keccak-checked in internal/oracle tests


def host_of(url):
    """the host only: the path / query of a provider URL often IS the key"""
    return urllib.parse.urlparse(url).hostname or "?"


def url_from(env_name, dotenv=".env"):
    u = os.environ.get(env_name, "")
    if u or not os.path.exists(dotenv):
        return u
    with open(dotenv) as f:
        for line in f:
            if line.startswith(env_name + "="):
                return line.split("=", 1)[1].strip().strip('"').strip("'")
    return ""


def call(url, method, params, timeout=30):
    body = json.dumps({"jsonrpc": "2.0", "id": 1, "method": method, "params": params}).encode()
    req = urllib.request.Request(url, data=body, headers={"Content-Type": "application/json", "User-Agent": "rpc-limits"})
    t0 = time.time()
    try:
        raw = urllib.request.urlopen(req, timeout=timeout).read()
    except urllib.error.HTTPError as e:
        return None, f"HTTP {e.code}", time.time() - t0, 0
    except Exception as e:  # timeout, reset
        return None, type(e).__name__, time.time() - t0, 0
    dt = time.time() - t0
    try:
        r = json.loads(raw)
    except ValueError:
        return None, "not JSON", dt, len(raw)
    if "error" in r:
        return None, str(r["error"].get("message", r["error"]))[:70], dt, len(raw)
    return r.get("result"), "", dt, len(raw)


def shapes(head, rnd):
    fake = lambda n: ["0x%040x" % rnd.getrandbits(160) for _ in range(n)]
    core = [MORPHO, AAVE_POOL]
    out = []
    for k in (1, 2, 5, 20):
        out.append((f"whole blocks", k, {"fromBlock": hex(head - k + 1), "toBlock": hex(head)}))
    for n, addrs in ((2, core), (10, core + fake(8)), (100, core + fake(98)), (1100, core + fake(1098))):
        for k in (5, 100, 1000):
            out.append((f"{n} addresses", k, {"fromBlock": hex(head - k + 1), "toBlock": hex(head), "address": addrs}))
    for k in (5, 100, 1000):
        out.append(("topic AnswerUpdated", k, {"fromBlock": hex(head - k + 1), "toBlock": hex(head), "topics": [[ANSWER_UPDATED]]}))
    return out


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--env", default="BASE_RPC_URL", help="env var (or .env line) holding the provider URL")
    ap.add_argument("--gap", type=float, default=0.5, help="seconds between calls")
    a = ap.parse_args()
    url = url_from(a.env)
    if not url.startswith("http"):
        raise SystemExit(f"{a.env} not set (env or .env)")
    res, err, _, _ = call(url, "eth_blockNumber", [])
    if err:
        raise SystemExit(f"{host_of(url)}: eth_blockNumber failed: {err}")
    head = int(res, 16) - 10  # a few blocks back: every node has them
    print(f"provider {host_of(url)} · head ~{head} · eth_getLogs shapes (OBSERVED)")
    print(f"{'shape':22} {'blocks':>6} {'secs':>6} {'bytes':>9}  result")
    for name, k, q in shapes(head, random.Random(1)):
        time.sleep(a.gap)
        r, err, dt, size = call(url, "eth_getLogs", [q])
        print(f"{name:22} {k:6d} {dt:6.2f} {size:9d}  {('ERROR ' + err) if err else str(len(r)) + ' logs'}")
    print("READ: the bot needs ONE call per second covering ~5 blocks with its ~1,100 addresses (or a topic search)."
          " Paste this table to Claude.")


if __name__ == "__main__":
    main()
