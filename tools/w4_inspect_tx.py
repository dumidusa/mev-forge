#!/usr/bin/env python3
"""
Print what a liquidation tx did, in order: every log (contract, event), the tx target and selector.
Read-only. Used to see WHY a position was healthy right before the winner's tx (W4 replay, 2026-10-21).
Run:  python3 tools/w4_inspect_tx.py 0xTX [0xTX ...]     (default: the txs in contracts/test/fixtures/replays.json)
"""
import json
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liq_survey_multi as m  # noqa: E402

# topic0 -> name (keccak-verified with pycryptodome 2026-10-21; test_w4_replay_cases.py pins the first two)
KNOWN = {
    "0xa4946ede45d0c6f06a0f5ce92c9ad3b4751452d2fe0e25010783bcab57a67e41": "Morpho Liquidate",
    "0x0559884fd3a460db3073b7fc896cc77986f16e378210ded43186175bf646fc5f": "Chainlink AnswerUpdated",
    "0xc797025feeeaf2cd924c99e9205acb8ec04d5cad21c41ce637a38fb6dee6016a": "Chainlink NewTransmission",
    "0xddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef": "ERC20 Transfer",
    "0x9d9bd501d0657d7dfe415f779a620a62b78bc508ddc0891fbbd8b7ac0f8fce87": "Morpho AccrueInterest",
}


def main():
    key = os.environ.get("ALCHEMY_KEY")
    if not key and not os.environ.get("BASE_RPC"):
        sys.exit("need ALCHEMY_KEY or BASE_RPC")
    rpc = m.RPC(os.environ.get("BASE_RPC") or f"https://base-mainnet.g.alchemy.com/v2/{key}", 10)
    txs = sys.argv[1:]
    if not txs:
        with open("contracts/test/fixtures/replays.json") as fh:
            txs = list(dict.fromkeys(c["tx"] for c in json.load(fh)["cases"]))
    for h in txs:
        tx = rpc.call("eth_getTransactionByHash", [h])
        rc = rpc.call("eth_getTransactionReceipt", [h])
        print(f"\n== tx {h}  block {m.ih(rc['blockNumber'])} index {m.ih(rc['transactionIndex'])}  "
              f"to {tx['to']}  selector {tx['input'][:10]}  gas {m.ih(rc['gasUsed'])}")
        for lg in rc["logs"]:
            t0 = lg["topics"][0].lower() if lg["topics"] else ""
            print(f"   log {m.ih(lg['logIndex']):4d}  {lg['address']}  {KNOWN.get(t0, t0[:18] + '…')}")


if __name__ == "__main__":
    main()
