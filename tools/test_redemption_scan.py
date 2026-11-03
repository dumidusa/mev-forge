#!/usr/bin/env python3
"""Offline tests for redemption_scan.py (hand-computed numbers, no network)."""
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import redemption_scan as rs  # noqa: E402
import l2_arb_scan as la  # noqa: E402

E18 = 10 ** 18
REDEEMER, CONTRACT, COIN, OTHER = "0x" + "a" * 40, "0x" + "b" * 40, "0x" + "c" * 40, "0x" + "d" * 40
TM1, TM2 = "0x" + "1" * 40, "0x" + "2" * 40


def words(*vals):
    return "0x" + "".join(f"{v:064x}" for v in vals)


def red_log(tm, tx, block, actual, sent, fee):
    return {"address": tm, "transaction_hash": tx, "block_number": block,
            "data": words(actual, actual, sent, fee, 3333 * E18, 3350 * E18)}


def topic(a):
    return "0x" + "0" * 24 + a[2:]


def transfer(tok, frm, to, v):
    return {"address": tok, "topic0": rs.ds.T_TRANSFER, "topic1": topic(frm), "topic2": topic(to), "data": words(v)}


def test_keccak():
    try:
        from Crypto.Hash import keccak
    except ImportError:
        print("  (pycryptodome missing: keccak check skipped)")
        return
    k = "0x" + keccak.new(digest_bits=256, data=b"Redemption(uint256,uint256,uint256,uint256,uint256,uint256)").hexdigest()
    assert rs.T_REDEMPTION == k


def test_decode_and_fee_rate():
    r = rs.decode(words(1000 * E18, 990 * E18, 2985 * 10 ** 14, 15 * 10 ** 14, 3333 * E18, 3350 * E18))
    assert r["attempted"] == 1000 * E18 and r["actual"] == 990 * E18
    assert abs(rs.fee_rate(r) - 0.005) < 1e-12          # 0.0015 / (0.2985 + 0.0015) = 0.5 %
    assert rs.decode("0x" + "00" * 64) is None              # too short = not a Liquity v2 Redemption


def test_group_two_branches_one_tx():
    # branch 1: 1,000 coins at 0.5 % fee · branch 2: 500 coins at 1 % fee (0.99 sent, 0.01 kept), same tx
    logs = [red_log(TM1, "0xT1", 10, 1000 * E18, 2985 * 10 ** 14, 15 * 10 ** 14),
            red_log(TM2, "0xT1", 10, 500 * E18, 99 * 10 ** 16, 1 * 10 ** 16),
            red_log(TM1, "0xT2", 11, 200 * E18, 1, 0),
            red_log(TM1, "0xT3", 12, 0, 0, 0)]                # actual 0 = nothing redeemed -> dropped
    txs = {"0xt1": {"from": REDEEMER.upper().replace("0X", "0x"), "to": CONTRACT}, "0xt2": {"from": OTHER, "to": TM1}}
    rows = rs.group(logs, txs, {10: 86400 * 3, 11: 86400 * 4})
    assert [r["tx"] for r in rows] == ["0xt1", "0xt2"]       # biggest first, zero-redemption tx gone
    r = rows[0]
    assert r["branches"] == 2 and abs(r["redeemed_usd"] - 1500) < 1e-9
    assert abs(r["fee_usd"] - 10.0) < 1e-9                    # 1000 x 0.5 % + 500 x 1 % = 5 + 5
    assert abs(r["fee_rate"] - 10 / 1500) < 1e-12
    assert r["redeemer"] == REDEEMER and r["emitters"] == f"{TM1};{TM2}" and r["ts"] == 86400 * 3


def test_burned_coin_and_atomic():
    logs = [transfer(OTHER, REDEEMER, rs.ZERO, 5 * E18),          # a smaller burn (e.g. a fee token)
            transfer(COIN, CONTRACT, rs.ZERO, 1500 * E18),        # the redeemed coin, burned from the contract
            transfer(COIN, "0x" + "9" * 40, rs.ZERO, 9999 * E18),  # someone else's burn: not ours
            {"address": "0xpool", "topic0": la.T_V2_SWAP, "data": "0x"}]
    assert rs.burned_coin(logs, {REDEEMER, CONTRACT}) == COIN
    assert rs.atomic(logs) == 1 and rs.atomic(logs[:3]) == 0


def test_report_numbers():
    day = 86400
    rows = [dict(tx="a", ts=0, redeemer=REDEEMER, redeemed_usd=3000.0, fee_usd=15.0, fee_rate=0.005),
            dict(tx="b", ts=10 * day, redeemer=OTHER, redeemed_usd=1000.0, fee_usd=5.0, fee_rate=0.005)]
    sampled = [dict(redeemed_usd=3000.0, net_usd=12.0, swaps=2, coin_price=0.99),
               dict(redeemed_usd=1000.0, net_usd=-3.0, swaps=0, coin_price="")]
    out = []
    L = rs.report("hyperevm", 30, rows, sampled, out.append)
    txt = "\n".join(L)
    # span 10 days -> x3 to 30 days: redeemed $4,000 -> $12,000/30 d; positive NET $12 / 100 % coverage x3 = $36
    assert "redeemed $4,000 (≈ $12,000/30 d)" in txt, txt
    assert "leader " + REDEEMER + " = 75 %" in txt
    assert "atomic (DEX swap in the tx) 50 %" in txt
    assert "≈ all redeemers NET $36/30 d" in txt
    assert "5 % share ≈ $2/30 d" in txt
    assert "one day > 50 %" in txt                     # day 0 = 75 % of all


def test_report_empty():
    out = []
    L = rs.report("base", 90, [], [], out.append)
    assert "no Redemption logs" in "\n".join(L)


if __name__ == "__main__":
    for name, fn in list(globals().items()):
        if name.startswith("test_"):
            fn()
            print("ok", name)
