#!/usr/bin/env python3
"""Offline test for liq_survey_multi.rpc_url: any provider per chain, same env names as the Go bot."""
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liq_survey_multi as m  # noqa: E402

NAMES = ("BASE_RPC_URL", "RPC_BASE", "BASE_RPC", "HYPEREVM_RPC_URL", "RPC_HYPEREVM", "ETHEREUM_RPC_URL", "RPC_ETHEREUM")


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


if __name__ == "__main__":
    for name, fn in list(globals().items()):
        if name.startswith("test_"):
            fn()
            print("ok", name)
