#!/usr/bin/env python3
"""Offline tests for svr_multi.py + strategy_report.py (no network).  Run:  python3 tools/test_strategy_sprint.py"""
import csv
import os
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liq_stage1 as s1  # noqa: E402
import strategy_report as sr  # noqa: E402
import svr_check as svr  # noqa: E402
import svr_multi as sm  # noqa: E402

DAY = 86400
COLS = ["chain", "protocol", "venue", "tx", "bot", "borrower", "block", "ts", "bonus_usd", "verified"]


def row(chain, tx, bot, bonus, ts=0, proto="morpho", borrower="0xb1", venue="0xv", verified="True", block="1"):
    return dict(chain=chain, protocol=proto, venue=venue, tx=tx, bot=bot, borrower=borrower, block=block,
                ts=ts, bonus_usd=bonus, verified=verified)


def write(dirpath, name, rows):
    os.makedirs(os.path.join(dirpath, name), exist_ok=True)
    p = os.path.join(dirpath, name, "liqs.csv")
    with open(p, "w", newline="") as fh:
        w = csv.DictWriter(fh, fieldnames=COLS)
        w.writeheader()
        w.writerows(rows)
    return p


def log(i, topic):
    return dict(logIndex=hex(i), topics=[topic])


class TestSprint(unittest.TestCase):
    def test_classify_any_protocol(self):
        self.assertEqual(sm.classify(dict(logs=[log(2, s1.T_AAVE), log(1, svr.TOPIC_SECONDARY)])), "SVR")
        self.assertEqual(sm.classify(dict(logs=[log(1, s1.T_AAVE), log(2, svr.TOPIC_SECONDARY)])), "PUBLIC")  # after: not the cause
        self.assertEqual(sm.classify(dict(logs=[log(1, s1.T_COMPV2)])), "PUBLIC")

    def test_load_dedupe_verified_and_superseded(self):
        with tempfile.TemporaryDirectory() as d:
            a = write(d, "core", [row("base", "0x1", "A", 10), row("base", "0x1", "A", 10),
                                  row("base", "0x2", "A", 99, verified="False")])
            b = write(d, "_superseded", [row("base", "0x9", "A", 50), row("optimism", "0x3", "B", 7)])
            got = sm.load_liqs([a, b])
        self.assertEqual(sorted((r["chain"], r["tx"]) for r in got), [("base", "0x1"), ("optimism", "0x3")])

    def test_sample_top_tx_per_chain(self):
        rows = [row("base", "0x1", "A", 5.0), row("base", "0x1", "A", 6.0, borrower="0xb2"), row("base", "0x2", "A", 10.0),
                row("arb", "0x3", "B", 1.0)]
        for r in rows:
            r["bonus_usd"] = float(r["bonus_usd"])
        got = sm.sample(rows, 1)
        self.assertEqual(sorted((g["chain"], g["tx"], g["bonus_usd"]) for g in got), [("arb", "0x3", 1.0), ("base", "0x1", 11.0)])

    def test_market_net_hand_computed(self):
        # base morpho, 30-day span: bot A 6000, B 3000, C 1000 -> total 10,000 / 30 d
        # capture = avg(#2..#10) / total = (3000 + 1000) / 2 / 10000 = 0.20
        # SVR share 0.5 -> PUBLIC 5000 -> NET us = 5000 x 0.20 x 0.80 = 800 -> add-on
        rows = [row("base", "0x1", "A", 6000.0, ts=0), row("base", "0x2", "B", 3000.0, ts=15 * DAY),
                row("base", "0x3", "C", 1000.0, ts=30 * DAY)]
        mk = sr.rows_by_market(rows, {("base", "morpho"): (0.5, None)}, sr.chain_days(rows))
        r = mk[0]
        self.assertEqual((r["gross_30d"], r["public_30d"], r["capture"], r["net_us_30d"], r["verdict"]), (10000, 5000, 0.2, 800, "add-on"))
        self.assertEqual((r["bots"], r["leader"], r["median"]), (3, 0.6, 3000.0))

    def test_bribe_cuts_net(self):
        # same market, builders took 75 % of the public winners' bonus: 800 x (1 - 0.75) = 200 -> park
        rows = [row("ethereum", "0x1", "A", 6000.0, ts=0), row("ethereum", "0x2", "B", 3000.0, ts=15 * DAY),
                row("ethereum", "0x3", "C", 1000.0, ts=30 * DAY)]
        r = sr.rows_by_market(rows, {("ethereum", "morpho"): (0.5, 0.75)}, sr.chain_days(rows))[0]
        self.assertEqual((r["net_us_30d"], r["verdict"], r["bribe_share"]), (200, "park", 0.75))

    def test_classify_bundle_and_bribe(self):
        rc = dict(transactionIndex="0x5", logs=[log(9, s1.T_AAVE)], effectiveGasPrice=hex(30), gasUsed=hex(100))
        self.assertEqual(sm.classify(rc, [3]), "SVR_BUNDLE")   # the SVR update tx at index 3, before ours (5)
        self.assertEqual(sm.classify(rc, [7]), "PUBLIC")       # after ours: not the cause
        self.assertEqual(sm.classify(rc, [0]), "PUBLIC")       # 5 txs before: another feed's update, not a bundle
        # priority (30 - 10) x 100 = 2000 wei + a nested 500 wei coinbase transfer
        header = dict(baseFeePerGas=hex(10), miner="0xCB")
        trace = dict(to="0xbot", value="0x0", calls=[dict(to="0xpool", calls=[dict(to="0xcb", value=hex(500))])])
        self.assertEqual(sm.bribe_wei(rc, header, trace), 2500)
        self.assertEqual(sm.bribe_wei(rc, header, None), 2000)

    def test_summarize_bribe_share_public_only(self):
        s = [dict(chain="ethereum", protocol="aave", bonus_usd=100.0, cls="PUBLIC", bribe_usd="60"),
             dict(chain="ethereum", protocol="aave", bonus_usd=300.0, cls="SVR_BUNDLE", bribe_usd=""),
             dict(chain="ethereum", protocol="aave", bonus_usd=100.0, cls="PUBLIC", bribe_usd="20")]
        r = sm.summarize(s, [])[0]
        self.assertEqual((r["svr_share"], r["bribe_share"]), (0.6, 0.4))   # 300/500 SVR; (60+20)/200 bribe

    def test_oev_topics_match_keccak(self):
        # second, independent keccak (pycryptodome) for the signatures read from the primary sources
        try:
            from Crypto.Hash import keccak
        except ImportError:
            self.skipTest("pycryptodome not installed")
        k = lambda sig: "0x" + keccak.new(digest_bits=256, data=sig.encode()).hexdigest()
        self.assertEqual(sm.T_PYTH_UPDATE, k("PriceFeedUpdate(bytes32,uint64,int64,uint64)"))
        self.assertEqual(sm.T_ATLAS, {k("MetacallResult(address,address,bool,uint256,uint256)"),
                                      k("SolverTxResult(address,address,address,address,uint256,bool,bool,uint256)")})
        self.assertEqual(sm.T_API3_OEV, {k("PaidOevBid(uint256,address,uint256,uint256,address)"),
                                         k("UpdatedDappOevDataFeed(uint256,address,bytes32,int224,uint32)"),
                                         k("UpdatedOevProxyBeaconWithSignedData(bytes32,address,bytes32,int224,uint32)"),
                                         k("UpdatedOevProxyBeaconSetWithSignedData(bytes32,address,bytes32,int224,uint32)")})

    def test_classify_oev_and_pull(self):
        atlas, api3 = sorted(sm.T_ATLAS)[0], sorted(sm.T_API3_OEV)[0]
        rc = lambda *logs: dict(transactionIndex="0x5", logs=list(logs))
        # RedStone Atom: Atlas logs its result AFTER the liquidation -> still an auction
        self.assertEqual(sm.classify(rc(log(1, s1.T_MORPHO), log(2, atlas))), "ATLAS")
        # Base Chainlink SVR also runs on Atlas: SVR wins the label (more specific)
        self.assertEqual(sm.classify(rc(log(1, svr.TOPIC_SECONDARY), log(2, s1.T_MORPHO), log(3, atlas))), "SVR")
        self.assertEqual(sm.classify(rc(log(1, api3), log(2, s1.T_AAVE))), "API3_OEV")
        self.assertEqual(sm.classify(rc(log(1, sm.T_PYTH_UPDATE), log(2, s1.T_EULER))), "PULL_SELF")
        self.assertEqual(sm.classify(rc(log(1, s1.T_EULER), log(2, sm.T_PYTH_UPDATE))), "PUBLIC")   # pushed after: not the trigger
        self.assertEqual(sm.classify(rc(log(1, sm.T_PYTH_UPDATE), log(2, s1.T_EULER)), [4]), "SVR_BUNDLE")
        # RedStone pull: payload + marker 0x000002ed57011e0000 at the end of the (forwarded) calldata
        self.assertEqual(sm.classify(rc(log(1, s1.T_MORPHO)), (), "0xabcd" + "11" * 64 + "000002ED57011E0000"), "PULL_SELF")
        self.assertEqual(sm.classify(rc(log(1, s1.T_MORPHO)), (), "0xabcd" + "11" * 64), "PUBLIC")

    def test_summarize_class_split_and_pull_winners(self):
        s = [dict(chain="hyperevm", protocol="morpho", tx="0x1", bonus_usd=600.0, cls="ATLAS", bribe_usd=""),
             dict(chain="hyperevm", protocol="morpho", tx="0x2", bonus_usd=300.0, cls="PULL_SELF", bribe_usd="30"),
             dict(chain="hyperevm", protocol="morpho", tx="0x3", bonus_usd=100.0, cls="PULL_SELF", bribe_usd="0")]
        r = sm.summarize(s, [])[0]
        self.assertEqual((r["svr_share"], r["atlas_share"], r["chainlink_share"], r["pull_share"], r["bribe_share"]),
                         (0.6, 0.6, 0.0, 0.4, 0.075))   # bribe = 30 / (300 + 100)
        rows = [dict(chain="hyperevm", tx="0x2", bot="A"), dict(chain="hyperevm", tx="0x3", bot="B")]
        pw = sr.pull_winners(s, rows)[0]
        self.assertEqual((pw["usd"], pw["bots"], pw["leader"]), (400, 2, 0.75))

    def test_unknown_svr_flagged_not_zeroed(self):
        rows = [row("arb", "0x1", "A", 100.0, ts=0), row("arb", "0x2", "B", 100.0, ts=30 * DAY)]
        r = sr.rows_by_market(rows, {}, sr.chain_days(rows))[0]
        self.assertIsNone(r["svr_share"])
        self.assertEqual(r["public_30d"], 200)

    def test_niches(self):
        rows = [row("base", "0x1", "A", 3.0, ts=0, borrower="0xaa"), row("arb", "0x2", "B", 700.0, ts=7200, borrower="0xaa", venue="0xfork"),
                row("base", "0x3", "A", 2.0, ts=30 * DAY, borrower="0xbb"), row("arb", "0x4", "B", 1.0, ts=30 * DAY, borrower="0xcc", venue="0xfork")]
        days = sr.chain_days(rows)
        self.assertEqual(sr.cross_chain(rows), (1, 703, 2.0))    # 0xaa: base then arb 2 h later
        self.assertEqual(sr.dust(rows, days)["base"], (2, 5))   # 3 + 2 below $5, 30-day span
        lt = sr.long_tail(rows, days)
        # arb span = 30 d - 2 h = 29.917 d -> 701 x 30 / 29.917 = 702.95 -> 703
        self.assertEqual([(r["chain"], r["venue"], r["gross_30d"], r["bots"]) for r in lt], [("arb", "0xfork", 703, 1)])


if __name__ == "__main__":
    unittest.main(verbosity=1)
