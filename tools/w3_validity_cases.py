#!/usr/bin/env python3
"""
W3.5 - pick real past Morpho liquidations on Base that a VALIDITY TX would have taken, as fork-test cases
for contracts/test/ValidityReplay.t.sol.

A validity tx (Base Cobalt) waits in the sequencer on a predicate over the Chainlink aggregator's storage
and is promoted RIGHT AFTER the price update that makes the position liquidatable. The fork test replays
exactly that: state just before the update tx -> apply the update (vm.transact) -> our liquidation.

  1. input     deep_liqs.csv (tools/base_morpho_deep.py) rows with same_block = True: the market's own
               Chainlink update and the winner's liquidation are in ONE block (gap_txs = txs between them)
  2. no SVR    receipts whose first logs carry SecondaryRoundIdUpdated are auction wins (svr_check.classify):
               there is no public update tx to wait for -> skipped
  3. update    the AnswerUpdated tx at transactionIndex = winner's txi - gap_txs (the market's feed, from
               base_morpho_deep) - else the last AnswerUpdated before the winner (ASSUMED, flagged)
  4. cases     same fields + routes as tools/w4_replay_cases.py, plus update / gap / updateExact
  5. output    contracts/test/fixtures/validity.json  (no keys inside)

Needs:  ALCHEMY_KEY (archive). Run:  python3 tools/w3_validity_cases.py --n 15
Then:   cd contracts && forge test --match-contract ValidityReplay -vv
"""
import argparse
import csv
import json
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liq_survey_multi as m  # noqa: E402
import liq_net_stage2 as s2  # noqa: E402
import svr_check as svr  # noqa: E402
import w4_replay_cases as w4  # noqa: E402

OUT = "contracts/test/fixtures/validity.json"


def truthy(v):
    return str(v).strip().lower() in ("true", "1", "yes")


def pick_same_block(rows, n):
    """Biggest GROSS first, same-block liquidations only, one entry per tx (the receipt has all its liqs)."""
    rows = [r for r in rows if r.get("tx") and truthy(r.get("same_block"))]
    return w4.pick(rows, n)


def update_tx(logs, winner_txi, gap):
    """(hash, exact): the AnswerUpdated tx `gap` txs before the winner; else the last one before it."""
    if gap not in (None, ""):
        want = winner_txi - int(float(gap))
        for lg in logs:
            if lg["topics"] and lg["topics"][0].lower() == w4.TOPIC_ANSWER_UPDATED and m.ih(lg["transactionIndex"]) == want:
                return lg["transactionHash"].lower(), True
    pre = w4.pre_updates(logs, winner_txi)
    return (pre[-1], False) if pre else (None, False)


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--liqs", default=next((p for p in w4.DEFAULT_IN if os.path.exists(p)), w4.DEFAULT_IN[0]))
    ap.add_argument("--n", type=int, default=15, help="number of winner txs to keep (biggest GROSS bonus first)")
    ap.add_argument("--scan", type=int, default=80, help="max candidate txs to read (SVR ones are skipped)")
    ap.add_argument("--routes", type=int, default=3)
    ap.add_argument("--out", default=OUT)
    ap.add_argument("--rps", type=float, default=10)
    a = ap.parse_args()
    key = os.environ.get("ALCHEMY_KEY")
    if not key and not os.environ.get("BASE_RPC"):
        sys.exit("need ALCHEMY_KEY (archive) or BASE_RPC")
    rpc = m.RPC(os.environ.get("BASE_RPC") or f"https://base-mainnet.g.alchemy.com/v2/{key}", a.rps)
    with open(a.liqs) as fh:
        rows = pick_same_block(list(csv.DictReader(fh)), a.scan)
    print(f"input {a.liqs}: {len(rows)} same-block candidate txs (biggest GROSS bonus first)")
    q, res = s2.Quoter(rpc), w4.Resolver(rpc)
    cases, kept, n_svr, n_noupd = [], 0, 0, 0
    for r in rows:
        if kept >= a.n:
            break
        rc = rpc.call("eth_getTransactionReceipt", [r["tx"]])
        if svr.classify(rc)[0] == "SVR":
            n_svr += 1
            continue
        block, txi = m.ih(rc["blockNumber"]), m.ih(rc["transactionIndex"])
        blogs = rpc.call("eth_getLogs", [{"fromBlock": m.hx(block), "toBlock": m.hx(block), "topics": [w4.TOPIC_ANSWER_UPDATED]}])
        upd, exact = update_tx(blogs, txi, r.get("gap_txs"))
        if not upd:
            n_noupd += 1
            continue
        got = w4.build_cases(rpc, q, res, r, rc, block, w4.pre_updates(blogs, txi), a.routes,
                             extra=dict(update=upd, updateExact=exact, gap=int(float(r.get("gap_txs") or 0))))
        if got:
            kept += 1
            cases += got
    os.makedirs(os.path.dirname(a.out), exist_ok=True)
    with open(a.out, "w") as fh:
        json.dump(dict(source=a.liqs, n=len(cases), cases=cases), fh, indent=1)
    print(f"skipped: {n_svr} SVR auction wins, {n_noupd} without an update tx before the winner")
    print(f"saved {a.out}: {len(cases)} cases from {kept} txs ({rpc.calls} RPC calls)")


if __name__ == "__main__":
    main()
