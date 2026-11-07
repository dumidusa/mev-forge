#!/usr/bin/env python3
"""offline: the probe never shows a URL's key, and reads .env lines"""
import os
import random
import sys
import tempfile

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import rpc_limits as r  # noqa: E402

assert r.host_of("https://lb.drpc.live/base/SECRETKEY123") == "lb.drpc.live"
assert "SECRET" not in r.host_of("https://base-mainnet.g.alchemy.com/v2/SECRET")
with tempfile.TemporaryDirectory() as d:
    p = os.path.join(d, ".env")
    open(p, "w").write("X=1\nBASE_RPC_URL='https://h.example/k'\n")
    os.environ.pop("BASE_RPC_URL", None)
    assert r.url_from("BASE_RPC_URL", p) == "https://h.example/k"
s = r.shapes(1000, random.Random(1))
assert any(n == "1100 addresses" and len(q["address"]) == 1100 for n, _, q in s)
assert all(int(q["toBlock"], 16) - int(q["fromBlock"], 16) + 1 == k for _, k, q in s)
print("test_rpc_limits OK")
