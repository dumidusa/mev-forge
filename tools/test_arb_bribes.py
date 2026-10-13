#!/usr/bin/env python3
"""Offline tests for arb_bribes.py (no BigQuery).  Run:  python3 tools/test_arb_bribes.py"""
import os
import sqlite3
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import arb_bribes as ab  # noqa: E402

E18, GWEI = 10 ** 18, 10 ** 9


def make_db(path):
    con = sqlite3.connect(path)
    con.execute("CREATE TABLE scan_runs (run_id TEXT, created_at TEXT, start_block INT, end_block INT)")
    con.execute("CREATE TABLE scan_hist_arbs (run_id TEXT, tx_hash TEXT, sub INT, block_number INT, start_token TEXT,"
                " observed_gross TEXT, gas_used INT, effective_gas_price TEXT, base_fee TEXT)")
    con.execute("INSERT INTO scan_runs VALUES ('old', '2026-10-01', 1, 2)")
    con.execute("INSERT INTO scan_runs VALUES ('new', '2026-10-07', 100, 200)")
    rows = [("new", "0xA", 0, 150, ab.WETH, str(E18 // 2), 200_000, str(12 * GWEI), str(10 * GWEI)),
            ("new", "0xA", 1, 150, ab.WETH, str(E18 // 2), 200_000, str(12 * GWEI), str(10 * GWEI)),
            ("new", "0xB", 0, 160, "0xdai", "5000", 100_000, "1", "1"),          # non-WETH start: skipped
            ("old", "0xC", 0, 1, ab.WETH, str(E18), 1, "1", "1")]                # other run: ignored
    con.executemany("INSERT INTO scan_hist_arbs VALUES (?,?,?,?,?,?,?,?,?)", rows)
    con.commit()
    return con


class TestArbBribes(unittest.TestCase):
    def test_load_latest_run_sums_subcycles_and_skips_non_weth(self):
        with tempfile.TemporaryDirectory() as d:
            con = make_db(os.path.join(d, "t.db"))
            run = ab.latest_run(con)
            self.assertEqual(run, ("new", 100, 200))
            txs, skipped = ab.load_arbs(con, "new")
        self.assertEqual(skipped, 1)
        self.assertEqual(len(txs), 1)
        self.assertEqual(txs[0]["gross_wei"], E18)  # two half-ETH sub-cycles in one tx

    def test_measure_share(self):
        t = dict(tx="0xa", block=150, gross_wei=E18, gas=200_000, eff=str(12 * GWEI), base=str(10 * GWEI))
        pay = dict(bot="0xbot", gas=200_000, eff=str(12 * GWEI), base_fee=str(10 * GWEI),
                   coinbase_wei=str(int(0.8978 * E18)))
        r = ab.measure(t, pay)
        self.assertAlmostEqual(r["base_cost_eth"], 0.002)      # 200k x 10 gwei, burned
        self.assertAlmostEqual(r["priority_eth"], 0.0004)      # 200k x 2 gwei, to builder
        self.assertAlmostEqual(r["pre_builder_eth"], 0.998)
        self.assertAlmostEqual(r["paid_eth"], 0.8982)
        self.assertAlmostEqual(r["share"], 0.9)
        self.assertAlmostEqual(r["kept_eth"], 0.0998)

    def test_summarize_weighted_vs_median(self):
        def row(pre, paid, cb=0.0):
            return dict(pre_builder_eth=pre, paid_eth=paid, coinbase_eth=cb, priority_eth=paid - cb,
                        share=paid / pre if pre > 0 else None, bot="0xb")
        rows = [row(10.0, 9.9, 9.0), row(0.01, 0.002), row(0.02, 0.004), row(-0.001, 0.0)]
        s = ab.summarize(rows)
        self.assertEqual((s["n"], s["excluded"], s["coinbase_txs"]), (3, 1, 1))
        self.assertAlmostEqual(s["weighted"], 9.906 / 10.03)     # big tx dominates: ~98.8%
        self.assertAlmostEqual(s["median"], 0.2)                 # typical small tx: 20%
        big = [b for b in s["buckets"] if b["lo"] == 10][0]
        self.assertEqual(big["n"], 1)
        self.assertAlmostEqual(big["weighted"], 0.99)

    def test_report_prints_scanner_command(self):
        rows = [dict(pre_builder_eth=1.0, paid_eth=0.9, coinbase_eth=0.8, priority_eth=0.1, share=0.9, bot="0xb")]
        out = []
        ab.report(ab.summarize(rows), ("run", 1, 2), 0, 888.872034, out.append)
        text = "\n".join(out)
        self.assertIn("--priority-gwei 0 --builder-share-bps 9000", text)
        self.assertIn("= 88.9 ETH", text)


class TestRealistic(unittest.TestCase):
    def make(self, d):
        con = make_db(os.path.join(d, "r.db"))
        con.execute("CREATE TABLE scan_groups (run_id TEXT, group_id INT, kind TEXT, cand_id INT, best_episode INT)")
        con.execute("CREATE TABLE scan_candidates (run_id TEXT, cand_id INT, net_pre_builder TEXT, gas_used INT,"
                    " priority_fee TEXT, eth_usd TEXT)")
        con.execute("CREATE TABLE scan_episodes (run_id TEXT, episode_id INT, class TEXT)")
        # opp 1: small public (0.005 ETH after est. priority 100k gas x 1 gwei = 0.0001 -> 0.0051 before builder)
        # opp 2: big backrun_only 20 ETH;  opp 3: gross group (not an economic opportunity) -> ignored
        con.executemany("INSERT INTO scan_groups VALUES (?,?,?,?,?)",
                        [("new", 1, "valid", 10, 100), ("new", 2, "valid", 20, 200), ("new", 3, "gross", 30, 300)])
        con.executemany("INSERT INTO scan_candidates VALUES (?,?,?,?,?,?)",
                        [("new", 10, str(5 * 10 ** 15), 100_000, str(GWEI), "3000/1"),
                         ("new", 20, str(20 * E18), 0, "0", "3000"), ("new", 30, str(E18), 0, "0", "3000")])
        con.executemany("INSERT INTO scan_episodes VALUES (?,?,?)",
                        [("new", 100, "public"), ("new", 200, "backrun_only")])
        con.commit()
        return con

    def test_load_and_reprice(self):
        with tempfile.TemporaryDirectory() as d:
            opps = ab.load_opps(self.make(d), "new")
        self.assertEqual(len(opps), 2)
        small = [o for o in opps if o["group"] == 1][0]
        self.assertAlmostEqual(small["pre_base_eth"], 0.0051)     # estimated priority fee added back
        self.assertEqual((small["cls"], small["eth_usd"]), ("public", 3000.0))
        summary = {"buckets": [dict(weighted=w) for w in (0.8, 0.5, 0.3, None, 0.0)]}
        obs = ab.bucket_shares(summary, "observed")
        self.assertEqual(obs, [0.8, 0.5, 0.3, 0.3, 0.0])         # empty 1-10 ETH bucket -> nearest measured
        comp = ab.bucket_shares(summary, "competitive")
        self.assertEqual(comp, [0.8, 0.5, 0.8, 0.8, 0.8])         # big sizes pay the most competitive share
        r = {x["group"]: x for x in ab.reprice(opps, comp)}
        self.assertAlmostEqual(r[1]["net_eth"], 0.0051 * 0.2)
        self.assertAlmostEqual(r[2]["net_eth"], 20 * 0.2)
        r = {x["group"]: x for x in ab.reprice(opps, obs)}
        self.assertAlmostEqual(r[2]["net_eth"], 20.0)             # observed: big ones paid ~0%

    def test_realistic_report_runs(self):
        with tempfile.TemporaryDirectory() as d:
            opps = ab.load_opps(self.make(d), "new")
        summary = {"buckets": [dict(weighted=w) for w in (0.8, 0.5, 0.3, None, 0.0)]}
        out = []
        res = ab.realistic_report(opps, summary, 7.0, out.append)
        text = "\n".join(out)
        self.assertIn("COMPETITIVE builder shares", text)
        self.assertIn("class backrun_only", text)
        self.assertIn("you at 10% capture", text)
        self.assertEqual(len(res["observed"]), 2)


if __name__ == "__main__":
    unittest.main(verbosity=1)
