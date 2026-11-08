#!/usr/bin/env python3
"""Offline tests for scheduled_liq_scan.py (R12) and hs_topics.py: hand-made logs, no network."""
import io
import json
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import hs_topics as hs  # noqa: E402
import scheduled_liq_scan as s  # noqa: E402

W = lambda v: f"{v:064x}"
ASSET = "0x" + "a" * 40
T = lambda a: "0x" + "0" * 24 + a[2:]


def test_keccak():
    try:
        from Crypto.Hash import keccak
    except ImportError:
        print("  (pycryptodome missing: skipped)")
        return
    k = lambda x: "0x" + keccak.new(digest_bits=256, data=x.encode()).hexdigest()
    assert s.T_AAVE_CFG == k("CollateralConfigurationChanged(address,uint256,uint256,uint256)")
    assert s.T_COMP_CF == k("NewCollateralFactor(address,uint256,uint256)")
    assert s.T_PAYLOAD_EXEC == k("PayloadExecuted(uint40)") and s.T_PAYLOAD_QUEUE == k("PayloadQueued(uint40)")
    assert s.T_TL_EXEC == k("ExecuteTransaction(bytes32,address,uint256,string,bytes,uint256)")
    assert s.T_TL_QUEUE == k("QueueTransaction(bytes32,address,uint256,string,bytes,uint256)")
    for name, sig in (("SEL_PROVIDER", "ADDRESSES_PROVIDER()"), ("SEL_CONFIGURATOR", "getPoolConfigurator()"),
                      ("SEL_GET_CONFIG", "getConfiguration(address)"), ("SEL_UNDERLYING", "underlying()"),
                      ("SEL_COMPTROLLER", "comptroller()")):
        assert getattr(s, name) == k(sig)[:10], name


def test_decode_and_lt_bits():
    # Aave: LTV 75 %, LT 78 %, bonus 105 % (bps)
    a = s.decode_cut({"topics": [s.T_AAVE_CFG, T(ASSET)], "data": "0x" + W(7500) + W(7800) + W(10500),
                      "address": "0xCONF", "blockNumber": "0x64", "transactionHash": "0xAB"})
    assert a == dict(emitter="0xconf", block=100, tx="0xab", kind="aave", asset=ASSET, new=0.78, old=None), a
    # Compound: CF 0.80 -> 0.75
    c = s.decode_cut({"topics": [s.T_COMP_CF], "data": "0x" + W(int(ASSET, 16)) + W(8 * 10**17) + W(75 * 10**16),
                      "address": "0xc0", "blockNumber": "0x1", "transactionHash": "0x1"})
    assert c["kind"] == "compv2" and c["asset"] == ASSET and c["old"] == 0.8 and c["new"] == 0.75
    assert s.decode_cut({"topics": [s.T_AAVE_CFG], "data": "0x", "address": "0x", "blockNumber": "0x1",
                         "transactionHash": "0x"}) is None
    # ReserveConfigurationMap: LTV bits 0-15 = 7500, LT bits 16-31 = 8250, bonus bits 32-47 = 10500
    word = 7500 | (8250 << 16) | (10500 << 32)
    assert s.lt_from_config(word) == 8250


def test_governance_and_queue():
    gov = {"logs": [{"topics": [s.T_PAYLOAD_EXEC], "data": "0x" + W(42), "address": "0xPC"}]}
    assert s.governance_of(gov) == ("aave_gov", "0xpc", 42)
    assert s.queue_match({"topics": [s.T_PAYLOAD_QUEUE], "data": "0x" + W(42)}, "aave_gov", 42)
    assert not s.queue_match({"topics": [s.T_PAYLOAD_QUEUE], "data": "0x" + W(41)}, "aave_gov", 42)
    h = "0x" + "be" * 32
    tl = {"logs": [{"topics": [s.T_TL_EXEC, h, T("0x" + "1" * 40)], "data": "0x", "address": "0xTL"}]}
    assert s.governance_of(tl) == ("timelock", "0xtl", h)
    assert s.queue_match({"topics": [s.T_TL_QUEUE, h]}, "timelock", h)
    assert s.governance_of({"logs": []}) == ("direct", None, None)


def test_effect_lift():
    cut = dict(ts=1000, block=50)
    liqs = [dict(ts=1000, block=50, bonus_usd=100.0, bot="a"), dict(ts=1500, block=52, bonus_usd=50.0, bot="a"),
            dict(ts=40000, block=900, bonus_usd=30.0, bot="b"), dict(ts=999_999, block=10**6, bonus_usd=9.0, bot="c")]
    e = s.effect(cut, liqs, normal_per_day=0.5, hours=24)     # window 1000 .. 87400
    assert e["liqs_after"] == 3 and e["bonus_after"] == 180.0 and e["first_blocks"] == 2
    assert e["expected_liqs"] == 0.5 and e["lift"] == 6.0 and e["winners"] == 2 and e["top_bot_share"] == 0.667
    assert s.effect(cut, [], 0.0, 24)["lift"] == 0.0


def test_report_empty_and_full():
    assert "topic closed" in "\n".join(s.report([], 90, 24))
    c = dict(chain="base", kind="aave", asset=ASSET, old=0.8, new=0.75, gov="aave_gov", lead_h=26.0, liqs_after=4,
             expected_liqs=0.2, lift=20.0, first_blocks=3, bonus_after=3000.0, winners=2, top_bot_share=0.75)
    txt = "\n".join(s.report([c], 90, 24))
    assert "lead time queue → execute: p50 26 h" in txt and "$1,000/30d" in txt, txt


def test_hypersync_pagination():
    pages = [{"data": [{"logs": [{"block_number": 5, "transaction_hash": "0x1", "log_index": 0, "address": "0xAB",
                                  "topic0": "0xt", "topic1": None, "data": "0x"}]}], "next_block": 10},
             {"data": [{"logs": [{"block_number": 12, "transaction_hash": "0x2", "log_index": 3, "address": "0xab",
                                  "topic0": "0xt", "topic1": "0xu", "data": "0x"}]}], "next_block": 21}]
    sent = []

    class Resp(io.BytesIO):
        def __enter__(self):
            return self

        def __exit__(self, *a):
            return False

    def opener(req, timeout):
        sent.append(json.loads(req.data))
        return Resp(json.dumps(pages[len(sent) - 1]).encode())
    out = hs.hypersync("base", "tok", ["0xt"], 0, 20, address="0xab", say=lambda *_: None, opener=opener)
    assert [o["blockNumber"] for o in out] == ["0x5", "0xc"] and out[1]["topics"] == ["0xt", "0xu"]
    assert sent[0]["logs"][0]["address"] == ["0xab"] and sent[1]["from_block"] == 10


def test_rpc_logs_halving():
    class R:
        def __init__(self):
            self.calls = []

        def call(self, method, params):
            f = params[0]
            lo, hi = int(f["fromBlock"], 16), int(f["toBlock"], 16)
            self.calls.append((lo, hi))
            if hi - lo + 1 > 300:
                raise RuntimeError("block range too large")
            return [{"b": lo}] if lo <= 400 <= hi else []
    r = R()
    out = s.hs.rpc_logs(r, ["0xt"], 0, 999, window=1000, min_window=100)
    assert out == [{"b": out[0]["b"]}] and len(out) == 1
    ok = [c for c in r.calls if c[1] - c[0] + 1 <= 300]
    assert sum(c[1] - c[0] + 1 for c in ok) == 1000      # each block read once


class FakeChain:
    """Aave pool 0xp1 (provider 0xpv -> configurator 0xcf) + Compound cToken 0xct (comptroller 0xcm, underlying ASSET)"""
    P, PV, CF, CT, CM, PC = ("0x" + c * 40 for c in "1234ef")

    def __init__(self):
        self.methods = []

    def call(self, method, params, retries=6):
        self.methods.append(method)
        if method == "eth_call":
            to, data, blk = params[0]["to"].lower(), params[0]["data"], params[1]
            if data == s.SEL_PROVIDER and to == self.P:
                return "0x" + W(int(self.PV, 16))
            if data == s.SEL_CONFIGURATOR and to == self.PV:
                return "0x" + W(int(self.CF, 16))
            if data == s.SEL_COMPTROLLER and to == self.CT:
                return "0x" + W(int(self.CM, 16))
            if data.startswith(s.SEL_GET_CONFIG) and to == self.P:
                assert blk == hex(99) and data[10:] == ASSET[2:].rjust(64, "0"), (blk, data)   # block BEFORE the cut
                return "0x" + W(7500 | (8250 << 16))          # old LT 82.5 %
            if data == s.SEL_UNDERLYING and to == "0x" + "c" * 40:
                return "0x" + W(int(ASSET, 16))
            raise RuntimeError("revert")
        if method == "eth_getLogs":
            f = params[0]
            if s.T_AAVE_CFG in f["topics"][0]:
                return [{"topics": [s.T_AAVE_CFG, T(ASSET)], "data": "0x" + W(7500) + W(8000) + W(10500),
                         "address": self.CF, "blockNumber": hex(100), "transactionHash": "0xcut1"},
                        {"topics": [s.T_AAVE_CFG, T(ASSET)], "data": "0x" + W(7500) + W(9000) + W(10500),   # raise: no cut
                         "address": self.CF, "blockNumber": hex(100), "transactionHash": "0xraise"},
                        {"topics": [s.T_COMP_CF], "data": "0x" + W(int("c" * 40, 16)) + W(8 * 10**17) + W(7 * 10**17),
                         "address": self.CM, "blockNumber": hex(200), "transactionHash": "0xcut2"}]
            if f["topics"][0] == [s.T_PAYLOAD_QUEUE]:
                assert f["address"] == self.PC
                return [{"topics": [s.T_PAYLOAD_QUEUE], "data": "0x" + W(7), "blockNumber": hex(40)}]
            return []
        if method == "eth_getBlockByNumber":
            return {"timestamp": hex(10_000 + int(params[0], 16) * 100)}
        if method == "eth_getTransactionReceipt":
            if params[0] == "0xcut1":
                return {"logs": [{"topics": [s.T_PAYLOAD_EXEC], "data": "0x" + W(7), "address": self.PC}]}
            return {"logs": []}
        raise AssertionError(method)


def test_scan_chain_fake():
    fc = FakeChain()
    old_url, old_rpc, old_tok = s.m.rpc_url, s.m.RPC, os.environ.pop("ENVIO_API_TOKEN", None)
    s.m.rpc_url, s.m.RPC = (lambda c, k=None: "http://fake"), (lambda url, rps: fc)
    try:
        rows = [dict(chain="base", protocol="aave", venue=fc.P, tok_c=ASSET, block=100, ts=20_000, bonus_usd=500.0, bot="a"),
                dict(chain="base", protocol="aave", venue=fc.P, tok_c=ASSET, block=5_000, ts=1_000_000, bonus_usd=1.0, bot="b"),
                dict(chain="base", protocol="compv2", venue=fc.CT, tok_c=ASSET, block=201, ts=30_100, bonus_usd=70.0, bot="c")]

        class A:
            key, rps, hours, queue_days = None, 5, 24, 14
            block_s = {"base": 2}
        cuts = s.scan_chain("base", rows, A, lambda *_: None)
    finally:
        s.m.rpc_url, s.m.RPC = old_url, old_rpc
        if old_tok:
            os.environ["ENVIO_API_TOKEN"] = old_tok
    by = {c["tx"]: c for c in cuts}
    assert set(by) == {"0xcut1", "0xcut2"}, by.keys()                 # the LT raise is not a cut
    a = by["0xcut1"]
    assert a["old"] == 0.825 and a["new"] == 0.8 and a["deployment"] == fc.P and a["gov"] == "aave_gov"
    assert a["lead_h"] == round((10_000 + 100 * 100 - (10_000 + 40 * 100)) / 3600, 1)
    assert a["liqs_after"] == 1 and a["bonus_after"] == 500.0 and a["first_blocks"] == 1
    c = by["0xcut2"]
    assert c["deployment"] == fc.CM and c["gov"] == "direct" and c["liqs_after"] == 1 and c["bonus_after"] == 70.0


def test_old_threshold_from_history():
    """2026-11-08: the old LT comes from the previous config event (HyperSync from block 0): no archive call"""
    fc = FakeChain()
    got = []

    def fake_logs(chain, topics, start, end, address=None, rpc=None, token=None, say=print):
        got.append((start, end))
        if s.T_AAVE_CFG in topics:
            return [{"topics": [s.T_AAVE_CFG, T(ASSET)], "data": "0x" + W(7500) + W(8000) + W(10500),
                     "address": fc.CF, "blockNumber": hex(100), "logIndex": "0x1", "transactionHash": "0xcut1"},
                    {"topics": [s.T_AAVE_CFG, T(ASSET)], "data": "0x" + W(7500) + W(8600) + W(10500),   # history: LT 86 %
                     "address": fc.CF, "blockNumber": hex(50), "logIndex": "0x0", "transactionHash": "0xold"}]
        return [{"topics": [s.T_PAYLOAD_QUEUE], "data": "0x" + W(7), "blockNumber": hex(40)}]
    old_url, old_rpc, old_logs = s.m.rpc_url, s.m.RPC, s.hs.logs
    old_tok = os.environ.get("ENVIO_API_TOKEN")
    os.environ["ENVIO_API_TOKEN"] = "test"
    s.m.rpc_url, s.m.RPC, s.hs.logs = (lambda c, k=None: "http://fake"), (lambda url, rps: fc), fake_logs
    try:
        rows = [dict(chain="base", protocol="aave", venue=fc.P, tok_c=ASSET, block=100, ts=20_000, bonus_usd=500.0, bot="a"),
                dict(chain="base", protocol="aave", venue=fc.P, tok_c=ASSET, block=5_000, ts=1_000_000, bonus_usd=1.0, bot="b")]

        class A:
            key, rps, hours, queue_days = None, 5, 24, 14
            block_s = {"base": 0.2}
        cuts = s.scan_chain("base", rows, A, lambda *_: None)
    finally:
        s.m.rpc_url, s.m.RPC, s.hs.logs = old_url, old_rpc, old_logs
        if old_tok is None:
            os.environ.pop("ENVIO_API_TOKEN", None)
        else:
            os.environ["ENVIO_API_TOKEN"] = old_tok
    assert got[0] == (0, 5_000), got                      # history from block 0
    assert [c["tx"] for c in cuts] == ["0xcut1"] and cuts[0]["old"] == 0.86 and cuts[0]["new"] == 0.8
    calls = [m for m in fc.methods if m == "eth_call"]
    assert len(calls) == 2, fc.methods                    # provider + configurator only: no archive getConfiguration


def test_old_block_fallbacks():
    """2026-11-08: publicnode refuses old headers + receipts (Base skipped): interpolate ts, HyperSync for gov logs"""
    class Refuse:
        def call(self, method, params, retries=6):
            raise RuntimeError("HTTP 403: Archive requests require a personal token")
    rows = [dict(block=1_000, ts=10_000), dict(block=2_000, ts=10_200), dict(block=3_000, ts=12_200)]
    assert s.block_ts(Refuse(), 1_500, rows) == 10_100          # half way between 1,000 and 2,000
    assert s.block_ts(Refuse(), 2_000, rows) == 10_200 and s.block_ts(Refuse(), 500, rows) == 10_000
    assert s.block_ts(Refuse(), 2_500, rows) == 11_200
    got = []

    def fake_logs(chain, topics, start, end, address=None, rpc=None, token=None, say=print):
        got.append((start, end, tuple(topics)))
        return [{"transactionHash": "0xcut", "topics": [s.T_PAYLOAD_EXEC, "0x" + "0" * 63 + "7"], "address": "0xpc",
                 "data": "0x"}, {"transactionHash": "0xother", "topics": [s.T_TL_EXEC], "address": "0xtl", "data": "0x"}]
    old_logs, old_tok = s.hs.logs, os.environ.get("ENVIO_API_TOKEN")
    s.hs.logs, os.environ["ENVIO_API_TOKEN"] = fake_logs, "t"
    try:
        rec = s.tx_logs("base", Refuse(), dict(tx="0xcut", block=42), lambda *_: None)
    finally:
        s.hs.logs = old_logs
        if old_tok is None:
            os.environ.pop("ENVIO_API_TOKEN", None)
        else:
            os.environ["ENVIO_API_TOKEN"] = old_tok
    assert got == [(42, 42, (s.T_PAYLOAD_EXEC, s.T_TL_EXEC))] and len(rec["logs"]) == 1
    assert s.governance_of(rec) == ("aave_gov", "0xpc", 7)


if __name__ == "__main__":
    for name, fn in list(globals().items()):
        if name.startswith("test_"):
            fn()
            print("ok", name)
