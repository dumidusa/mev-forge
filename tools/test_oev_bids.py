#!/usr/bin/env python3
"""Offline tests for oev_bids.py (hand-made logs and numbers, no network)."""
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import oev_bids as ob  # noqa: E402

E18 = 10 ** 18
SOLVER_A, SOLVER_B, WETH = "0x" + "a" * 40, "0x" + "b" * 40, "0x" + "e" * 40


def w(*vals):
    return "0x" + "".join(f"{v:064x}" for v in vals)


def topic(a):
    return "0x" + "0" * 24 + a[2:]


def atlas_log(solver, token, amount, executed, success):
    return {"topics": [ob.T_SOLVER_TX_RESULT, topic("0x" + "1" * 40), topic(solver), topic("0x" + "2" * 40)],
            "data": w(int(token, 16), amount, int(executed), int(success), 0)}


def test_keccak():
    try:
        from Crypto.Hash import keccak
    except ImportError:
        print("  (pycryptodome missing: keccak check skipped)")
        return
    k = lambda s: "0x" + keccak.new(digest_bits=256, data=s.encode()).hexdigest()
    assert ob.T_SOLVER_TX_RESULT == k("SolverTxResult(address,address,address,address,uint256,bool,bool,uint256)")
    assert ob.T_PAID_OEV_BID == k("PaidOevBid(uint256,address,uint256,uint256,address)")
    assert k("UpdatedOevProxyBeaconWithSignedData(bytes32,address,bytes32,int224,uint32)") in ob.T_API3_V1
    assert k("UpdatedOevProxyBeaconSetWithSignedData(bytes32,address,bytes32,int224,uint32)") in ob.T_API3_V1


def test_atlas_two_solvers_winner_is_the_successful_one():
    # solver A bid 0.5 WETH but its call failed; solver B bid 0.3 WETH and succeeded -> B paid 0.3 WETH
    rc = {"logs": [atlas_log(SOLVER_A, WETH, 5 * E18 // 10, True, False),
                   atlas_log(SOLVER_B, WETH, 3 * E18 // 10, True, True)]}
    kind, bids, v1 = ob.bids_of(rc)
    assert kind == "atlas" and len(bids) == 2 and not v1
    win = ob.winning_bid(bids)
    assert win["solver"] == SOLVER_B and win["amount"] == 3 * E18 // 10 and win["token"] == WETH
    assert abs(ob.usd(win, {WETH: (2000.0, 18, "WETH")}, 0) - 600.0) < 1e-9   # 0.3 x $2,000
    assert ob.usd(win, {}, 2000.0) is None                                      # token without a price


def test_api3_paid_bid_native_and_v1():
    rc = {"logs": [{"topics": [ob.T_PAID_OEV_BID, topic("0x" + "7" * 40), topic(SOLVER_A)],
                    "data": w(2 * E18, 1_761_000_000, int("0x" + "9" * 40, 16))},
                   {"topics": [list(ob.T_API3_V1)[0]], "data": "0x"}]}
    kind, bids, v1 = ob.bids_of(rc)
    assert kind == "api3" and v1
    win = ob.winning_bid(bids)
    assert win["token"] == ob.ZERO and win["solver"] == SOLVER_A
    assert abs(ob.usd(win, {}, 25.0) - 50.0) < 1e-9        # 2 native coins x $25
    assert ob.bids_of({"logs": []}) == ("none", [], False)


def test_summarize_and_keep():
    rows = [dict(chain="avalanche", cls="API3_OEV", tx="1", bonus_usd=1000.0, bid_usd=900.0, winner=SOLVER_A, solvers=1, api3_v1=False),
            dict(chain="avalanche", cls="API3_OEV", tx="2", bonus_usd=1000.0, bid_usd=500.0, winner=SOLVER_A, solvers=1, api3_v1=False),
            dict(chain="avalanche", cls="API3_OEV", tx="3", bonus_usd=1000.0, bid_usd=100.0, winner=SOLVER_B, solvers=3, api3_v1=False),
            dict(chain="avalanche", cls="API3_OEV", tx="4", bonus_usd=500.0, bid_usd=None, winner="", solvers=0, api3_v1=True),
            dict(chain="base", cls="SVR", tx="5", bonus_usd=100.0, bid_usd=99.0, winner=SOLVER_B, solvers=2, api3_v1=False)]
    st = {(s["chain"], s["cls"]): s for s in ob.summarize(rows)}
    a = st[("avalanche", "API3_OEV")]
    # ratios 0.9, 0.5, 0.1 -> p50 0.5, keep 50 %; winners A (2) and B (1) -> top 2/3; one v1 bid hidden
    assert a["txs"] == 4 and a["bid_seen"] == 3 and a["gross_usd"] == 3500.0 and a["v1_hidden"] == 1
    assert abs(a["bid_p50"] - 0.5) < 1e-12 and abs(a["keep_p50"] - 0.5) < 1e-12
    assert abs(a["top_winner"] - 2 / 3) < 1e-12 and a["winners"] == 2 and a["solvers_p50"] == 1
    assert abs(st[("base", "SVR")]["keep_p50"] - 0.01) < 1e-12
    out = []
    txt = "\n".join(ob.report(ob.summarize(rows), out.append))
    assert "avalanche  API3_OEV" in txt and "50 %" in txt and "1 API3 v1" in txt


if __name__ == "__main__":
    for name, fn in list(globals().items()):
        if name.startswith("test_"):
            fn()
            print("ok", name)
