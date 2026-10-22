#!/usr/bin/env python3
"""Offline tests for chain_probe.py (no network).  Run:  python3 tools/test_chain_probe.py"""
import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import chain_probe as cp  # noqa: E402


class FakeRPC:
    """1 block per second; `pruned_below` blocks have no state (archive missing)."""

    def __init__(self, tip=10_000_000, pruned_below=None, dead=False):
        self.tip, self.pruned_below, self.dead = tip, pruned_below, dead

    def call(self, method, params):
        if self.dead:
            raise RuntimeError("HTTP 404: unknown chain")
        if method == "eth_blockNumber":
            return hex(self.tip)
        if method == "eth_getBlockByNumber":
            return {"timestamp": hex(int(params[0], 16))}
        if method == "eth_getBalance":
            if self.pruned_below is not None and int(params[1], 16) < self.pruned_below:
                raise RuntimeError("missing trie node")
            return "0x0"
        raise AssertionError(method)


class TestProbe(unittest.TestCase):
    ok_hs = staticmethod(lambda c: (True, "x"))

    def test_good_chain(self):
        ok, why = cp.probe("mode", FakeRPC(), 90, self.ok_hs)
        self.assertTrue(ok, why)
        self.assertIn("archive ok at block 2,224,000", why)   # 10,000,000 - 90 x 86,400 (1 block / s)

    def test_pruned_node_fails_on_archive(self):
        ok, why = cp.probe("mode", FakeRPC(pruned_below=9_000_000), 90, self.ok_hs)
        self.assertFalse(ok)
        self.assertIn("no archive state", why)

    def test_dead_rpc_and_missing_hypersync(self):
        self.assertIn("RPC:", cp.probe("mode", FakeRPC(dead=True), 90, self.ok_hs)[1])
        ok, why = cp.probe("mode", FakeRPC(), 90, lambda c: (False, "no host"))
        self.assertFalse(ok)
        self.assertIn("HyperSync", why)


if __name__ == "__main__":
    unittest.main(verbosity=1)
