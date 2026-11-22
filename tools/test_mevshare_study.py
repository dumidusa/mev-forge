#!/usr/bin/env python3
"""offline tests for mevshare_study (hand-computed numbers, no network)"""
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import mevshare_study as ms  # noqa: E402

V2, V3, V4 = (next(t for t, k in ms.SWAP_TOPICS.items() if k == x) for x in ("univ2", "univ3", "univ4"))


def test_keccak():
    try:
        from Crypto.Hash import keccak
    except ImportError:
        print("  (pycryptodome missing: keccak check skipped; same topics are checked by the Go tests)")
        return
    sigs = {"univ2": "Swap(address,uint256,uint256,uint256,uint256,address)",
            "univ3": "Swap(address,address,int256,int256,uint160,uint128,int24)",
            "univ4": "Swap(bytes32,address,int128,int128,uint160,uint128,int24,uint24)",
            "curve": "TokenExchange(address,int128,uint256,int128,uint256)",
            "balancer": "Swap(bytes32,address,address,uint256,uint256)"}
    for t, k in ms.SWAP_TOPICS.items():
        assert "0x" + keccak.new(digest_bits=256, data=sigs[k].encode()).hexdigest() == t, k
    assert "0x" + keccak.new(digest_bits=256, data=b"Transfer(address,address,uint256)").hexdigest() == ms.T_TRANSFER


def test_classify_and_pool_id():
    ev = {"hash": "0xA", "logs": [{"address": "0xP2", "topics": [V2], "data": "0x"},
                                  {"address": "0xPM", "topics": [V4, "0xPOOLID"], "data": "0x00ff"}]}
    kind, sw = ms.classify(ev)
    assert kind == "swap" and sw == [("univ2", "0xp2", False), ("univ4", "0xpoolid", True)], sw
    assert ms.classify({"logs": [{"address": ms.NATIVE, "topics": ["0x1"]}]})[0] == "transfer"
    assert ms.classify({"logs": [], "txs": []})[0] == "empty"
    assert ms.classify({"logs": [], "txs": [{"to": "0x1"}]})[0] == "other"
    assert ms.visible("0x0000") is False and ms.visible("0x01") is True and ms.visible("") is False


def test_census_dedup_and_coverage():
    evs = [{"hash": "0xa", "logs": [{"address": "0xp", "topics": [V3], "data": "0x01"}]},
           {"hash": "0xA", "logs": [{"address": "0xp", "topics": [V3], "data": "0x01"}]},  # repeat
           {"hash": "0xb", "logs": [{"address": "0xq", "topics": [V2], "data": "0x"},
                                    {"address": "0xm", "topics": [V4, "0xid"], "data": "0x"}], "txs": [{"to": "0x1"}]},
           {"hash": "0xc", "logs": [{"address": "0xt", "topics": [ms.T_TRANSFER]}]}]
    c, hints = ms.census(evs)
    assert c["events"] == 3 and c["kinds"]["repeat"] == 1 and c["kinds"]["swap"] == 2 and c["kinds"]["transfer"] == 1
    assert c["hints_visible"] == 1 and c["hints_covered"] == 1 and c["tx_fields"] == 1  # 0xb has a V4 swap: not covered
    assert [h for h, _ in hints] == ["0xa", "0xb"]


def blk(miner, txs, base=10):
    return {"miner": miner, "baseFeePerGas": hex(base), "transactions": txs, "timestamp": "0x1"}


def test_analyse_block_refund_and_backrun():
    # user at index 0 swaps on pool P; index 1 = searcher backrun on P (prio 5 wei/gas x 100k gas);
    # index 2 = builder refunds the user 0.9 ETH -> payment = 0.9 / 90 % = 1 ETH
    user_pools = {"0xp": "univ2"}
    nxt = {"to": "0xBOT", "effectiveGasPrice": hex(15), "gasUsed": hex(100_000),
           "logs": [{"address": "0xP", "topics": [V2]}, {"address": "0xP3", "topics": [V3]}]}
    txs = [{"from": "0xuser", "to": "0xrouter", "value": "0x0"}, {"from": "0xs", "to": "0xbot", "value": "0x0"},
           {"from": "0xBUILDER", "to": "0xUSER", "value": hex(9 * 10**17)}, {"from": "0xbuilder", "to": "0xprop", "value": "0x5"}]
    r = ms.analyse_block(blk("0xbuilder", txs), 0, "0xUser", user_pools, nxt, 90)
    assert r["backrun"] and r["searcher"] == "0xbot" and r["prio_wei"] == 500_000
    assert r["refund_wei"] == 9 * 10**17 and r["pay_wei"] == 10**18 and r["pay_src"] == "refund", r
    # refund paid by the LAST tx's sender (builder EOA != fee recipient) also counts
    r2 = ms.analyse_block(blk("0xfeerecipient", txs), 0, "0xuser", user_pools, nxt, 90)
    assert r2["refund_wei"] == 9 * 10**17
    # no refund, backrun on another pool -> no backrun, nothing paid
    nxt_other = dict(nxt, logs=[{"address": "0xQ", "topics": [V2]}])
    r3 = ms.analyse_block(blk("0xbuilder", txs[:2]), 0, "0xuser", user_pools, nxt_other, 90)
    assert not r3["backrun"] and r3["pay_wei"] == 0 and r3["pay_src"] == "none"
    # one pool only, or the same router as the user -> another user, not a backrun
    one = dict(nxt, logs=[{"address": "0xP", "topics": [V2]}])
    assert not ms.analyse_block(blk("0xbuilder", txs[:2]), 0, "0xuser", user_pools, one, 90)["backrun"]
    assert not ms.analyse_block(blk("0xbuilder", txs[:2]), 0, "0xuser", user_pools, nxt, 90, "0xbot")["backrun"]
    # backrun, no refund -> priority fee = lower bound
    r4 = ms.analyse_block(blk("0xbuilder", txs[:2]), 0, "0xuser", user_pools, nxt, 90)
    assert r4["pay_wei"] == 500_000 and r4["pay_src"] == "prio"


def test_summarize_grid():
    eth = 3000.0
    rows = [dict(landed=True, backrun=True, searcher="0xa", pay_wei=10**18, covered=True, refund_wei=9 * 10**17,
                 pay_src="refund", builder="0xb"),                                     # $3,000
            dict(landed=True, backrun=True, searcher="0xb", pay_wei=10**17, covered=False, pay_src="prio", builder="0xb"),
            dict(landed=True, backrun=False, pay_wei=0, covered=True, builder="0xb"),
            dict(landed=False, covered=True)]
    ov = ms.summarize(rows, swaps_per_day=100, covered_share=0.5, eth_usd=eth, shares=(0.05,), keeps=(0.10,))
    assert ov["landed"] == 3 and ov["backrun"] == 2 and ov["refund_seen"] == 1 and ov["searchers"] == 2
    # mean per sampled hint = (3000 + 300) / 4 = 825 -> pie30 = 825 x 100 x 30
    assert abs(ov["mean_per_hint"] - 825) < 1e-9 and abs(ov["pie30"] - 2_475_000) < 1e-6
    # covered: 3 rows, $3,000 -> mean 1,000 x 100 x 0.5 x 30 = 1.5M ; us = 1.5M x 5 % x (0.1/0.9)
    assert abs(ov["pie30_cov"] - 1_500_000) < 1e-6
    assert abs(ov["grid"][(0.05, 0.10)] - 1_500_000 * 0.05 / 9) < 1e-6
    assert abs(ov["top1_share"] - 3000 / 3300) < 1e-9


def test_find_landed_by_content():
    # hand numbers: ref block 1000 at t=12,000 s; hint received at 11,976 s -> block 1000 - 2 = 998
    assert ms.block_at(11_976_000, 1000, 12_000) == 998
    lg = {"address": "0xpool", "topics": [ms.TOPIC_V3 if hasattr(ms, "TOPIC_V3") else
                                          "0xc42079f94a6350d7e6235f29174924f928cc2ac818eb64fed8004e115fbcca67", "0xa"],
          "data": "0x01"}

    class R:
        def call(self, m, p):
            assert m == "eth_getLogs" and p[0]["fromBlock"] == hex(997) and p[0]["toBlock"] == hex(1004)
            return [dict(lg, data="0x02", transactionHash="0xother"), dict(lg, transactionHash="0xuser")]
    assert ms.find_landed(R(), 11_976_000, [lg], (1000, 12_000)) == "0xuser"
    assert ms.find_landed(R(), None, [lg], (1000, 12_000)) is None


def test_census_keeps_time_and_visible_logs():
    v3 = "0xc42079f94a6350d7e6235f29174924f928cc2ac818eb64fed8004e115fbcca67"
    c, _ = ms.census([{"_t": 5, "hash": "0xH", "logs": [{"address": "0xp", "topics": [v3], "data": "0x"},
                                                        {"address": "0xq", "topics": [v3], "data": "0x07"}]}])
    t, logs = c["raw"]["0xh"]
    assert t == 5 and [x["address"] for x in logs] == ["0xq"]


if __name__ == "__main__":
    for name, fn in list(globals().items()):
        if name.startswith("test_") and callable(fn):
            fn()
            print("ok", name)
    print("all mevshare_study tests passed")
