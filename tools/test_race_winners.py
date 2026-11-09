#!/usr/bin/env python3
"""offline tests for race_winners (hand-computed numbers, no network)"""
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import race_winners as rw  # noqa: E402


def test_keccak():
    try:
        from Crypto.Hash import keccak
    except ImportError:
        print("  (pycryptodome missing: keccak check skipped)")
        return
    sig = "Liquidate(bytes32,address,address,uint256,uint256,uint256,uint256,uint256)"
    assert "0x" + keccak.new(digest_bits=256, data=sig.encode()).hexdigest() == rw.T_LIQUIDATE


def liq_log():
    return {"address": rw.MORPHO, "topics": [rw.T_LIQUIDATE, "0x1", "0x2", "0x3"]}


def test_tx_facts():
    rc = {"to": "0xBOT", "from": "0xEOA", "gasUsed": hex(600_000), "effectiveGasPrice": hex(15_000_000_000 + 1_000_000),
          "status": "0x1", "logs": [liq_log(), liq_log(), {"address": "0xother", "topics": [rw.T_LIQUIDATE]}]}
    f = rw.tx_facts(rc, 1_000_000)  # base fee 0.001 gwei
    assert f == dict(winner="0xbot", sender="0xeoa", gas=600_000, prio_gwei=15.0, liqs=2, status=1), f
    assert rw.tx_facts(None, 0) is None


def test_summarize():
    rows = [dict(winner="0xa", sender="0x1", gas=600_000, prio_gwei=15.0, liqs=2, waiting=True, our_net_cents=5_000),
            dict(winner="0xa", sender="0x2", gas=300_000, prio_gwei=15.0, liqs=1, waiting=True, our_net_cents=500),
            dict(winner="0xb", sender="0x3", gas=400_000, prio_gwei=20.0, liqs=1, waiting=False, our_net_cents=None)]
    per, ov = rw.summarize(rows, 15.5, 2_000.0)
    a = per[0]
    assert a["winner"] == "0xa" and a["wins"] == 2 and a["senders"] == 2 and a["beat_by_floor"] == 1.0
    assert a["gas_per_liq_p50"] == 300_000 and per[1]["beat_by_floor"] == 0.0
    # gas per liquidation over all: 300k, 300k, 400k -> p50 300k; floor beats 2 of 3 winners' priorities
    assert ov["gas_per_liq_p50"] == 300_000 and abs(ov["floor_beats"] - 2 / 3) < 1e-9 and ov["winners"] == 2
    # a win at 15.5 gwei x 300k gas = 0.00465 ETH x $2,000 = $9.30; in-time races keep $50-9.30 and $5-9.30
    assert abs(ov["win_cost_usd"] - 9.30) < 1e-9 and ov["keep_neg"] == 1
    assert abs(ov["keep_p50"] - (50 - 9.30)) < 1e-9 or abs(ov["keep_p50"] - (5 - 9.30)) < 1e-9


if __name__ == "__main__":
    for name, fn in list(globals().items()):
        if name.startswith("test_"):
            fn()
            print("ok", name)
