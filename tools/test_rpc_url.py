#!/usr/bin/env python3
"""Offline test for liq_survey_multi.rpc_url: any provider per chain, same env names as the Go bot."""
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liq_survey_multi as m  # noqa: E402

NAMES = ("BASE_RPC_URL", "RPC_BASE", "BASE_RPC", "HYPEREVM_RPC_URL", "RPC_HYPEREVM", "ETHEREUM_RPC_URL", "RPC_ETHEREUM",
         "RPC_PUBLIC_ONLY")  # PUBLIC=1 runs export it before the offline tests (2026-11-08 Mac run)


def clean():
    for n in NAMES:
        os.environ.pop(n, None)


def test_order_and_per_chain():
    clean()
    assert m.rpc_url("base", "k1") == "https://base-mainnet.g.alchemy.com/v2/k1"     # nothing set: Alchemy
    assert m.rpc_url("base", None) is None and m.rpc_url("nochain", "k1") is None
    os.environ["BASE_RPC"] = "https://old-name"
    assert m.rpc_url("base", "k1") == "https://old-name"                             # the old Base name still works
    os.environ["RPC_BASE"] = "https://rpc-base"
    assert m.rpc_url("base", "k1") == "https://rpc-base"
    os.environ["BASE_RPC_URL"] = "https://lb.drpc.org/base/KEY"
    assert m.rpc_url("base", "k1") == "https://lb.drpc.org/base/KEY"                 # the Go bot's name wins
    # a Base URL never reaches another chain
    assert m.rpc_url("hyperevm", "k1") == "https://hyperliquid-mainnet.g.alchemy.com/v2/k1"
    os.environ["HYPEREVM_RPC_URL"] = "https://lb.drpc.org/hyperliquid/KEY"
    assert m.rpc_url("HyperEVM", None) == "https://lb.drpc.org/hyperliquid/KEY"      # works without an Alchemy key
    assert m.provider_of("https://lb.drpc.org/base/KEY?x=1") == "lb.drpc.org"
    clean()


def test_public_only():
    """RPC_PUBLIC_ONLY=1: research never uses the live bot's dRPC key or Alchemy (2026-11-08)"""
    clean()
    os.environ["BASE_RPC_URL"] = "https://lb.drpc.org/base/KEY"
    os.environ["RPC_PUBLIC_ONLY"] = "1"
    try:
        assert m.rpc_url("base", "k1") == "https://base-rpc.publicnode.com"
        assert "KEY" not in (m.rpc_url("base", "k1") or "") and "alchemy" not in (m.rpc_url("ethereum", "k1") or "")
        assert m.rpc_url("hyperevm", "k1") == "https://rpc.hyperliquid.xyz/evm"
        assert m.rpc_url("zksync", "k1") is None                  # no public URL known: the tool skips the chain
        assert all(set(m.PUBLIC_RPC) <= set(m.CHAINS) for _ in [0])
    finally:
        os.environ.pop("RPC_PUBLIC_ONLY", None)
        clean()


def test_block_at_reads_recent_blocks_only():
    """2026-11-08: publicnode refuses old headers ("archive"): block_at steps back from the head first"""
    class R:
        def __init__(self):
            self.reads = []

        def call(self, method, params):
            n = int(params[0], 16)
            self.reads.append(n)
            if n < 900_000:
                raise RuntimeError("HTTP 403: Archive requests require a personal token")
            return {"timestamp": hex(1_000_000 + n // 5)}          # 5 blocks per second, like Base
    for target in (999_999, 950_000, 1_000_000, 990_001):
        r = R()
        ts = 1_000_000 + target // 5
        want = min(n for n in range(target - 10, 1_000_001) if 1_000_000 + n // 5 >= ts)
        assert m.block_at(r, ts, 0, 1_000_000) == want and min(r.reads) >= 900_000


if __name__ == "__main__":
    saved = {n: os.environ[n] for n in NAMES if n in os.environ}  # the caller's env comes back after the tests
    for name, fn in list(globals().items()):
        if name.startswith("test_"):
            fn()
            print("ok", name)
    os.environ.update(saved)
