#!/usr/bin/env python3
"""
I4 on HyperLend: can ANY bot push the RedStone price the winners push before they liquidate? (read-only)

Winners' txs on HyperLend (pool 0x00a8...1a8b) start with RedStone ValueUpdate from adapter 0xe4ae... and carry the
RedStone marker in their calldata (2026-11-02, Mac). Before building a RedStone payload step, prove the push is open:

  1. HyperSync: every ValueUpdate(uint256,bytes32,uint256) of the adapter in the last N blocks -> txs, their senders,
     the feed ids pushed  (Alchemy's free tier refuses wide eth_getLogs ranges on HyperEVM: HTTP 400)
  2. eth_call updateDataFeedsValues(1) from a random address with NO payload -> the revert data says why it fails
     (a "missing / bad payload" error = anyone may call with valid RedStone data · an "unauthorised updater" error = whitelist)
  3. the oracle sources HyperLend reads (WHYPE, USDC): latestAnswer + getPriceFeedAdapter -> same adapter?

Needs ALCHEMY_KEY + ENVIO_API_TOKEN (env). Selectors / topic keccak-verified in tools/test_redstone_check.py.
Run: python3 tools/redstone_check.py [--blocks 86400]        (HyperEVM 1 s blocks: 86,400 = 1 day)
"""
import argparse
import collections
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liq_stage1 as s1  # noqa: E402
import liq_survey_multi as m  # noqa: E402

ADAPTER = "0xe4ae88743c3834d0c492eabc47384c84bcadc6a6"     # emitted ValueUpdate in winning tx 0xbfb8af8e... (OBSERVED)
T_VALUE_UPDATE = "0xf36866d965ee70c8632ff558f5cf8d41ee9ca1d0d0bc7700786e57be60747390"  # ValueUpdate(uint256,bytes32,uint256)
SEL_UPDATE = "0xc14c9204"          # updateDataFeedsValues(uint256)
SEL_ADAPTER = "0x47043b00"         # getPriceFeedAdapter()
SEL_LATEST = "0x50d25bcd"          # latestAnswer()
SOURCES = {"WHYPE": "0xb60224122830fd6cf5119f548477a190310d2c94",   # HyperLend oracle getSourceOfAsset (OBSERVED)
           "USDC": "0xedc6287d3d41b322af600317628d7e226dd3add4"}
RANDOM = "0x000000000000000000000000000000000000dead"


def feed_name(word_hex):
    """bytes32 data feed id -> its text ("HYPE", "BTC" ...) or the hex"""
    b = bytes.fromhex(word_hex)
    t = b.rstrip(b"\0")
    return t.decode() if t and all(32 <= c < 127 for c in t) else "0x" + word_hex[:16]


def revert_reason(err):
    """the error a call returned -> short text (selector, or the Error(string) text)"""
    if not isinstance(err, str):
        return str(err)[:200]
    return err[:300]


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--blocks", type=int, default=86400)
    ap.add_argument("--sample", type=int, default=150, help="txs whose sender is looked up")
    a = ap.parse_args()
    key, token = os.environ.get("ALCHEMY_KEY"), os.environ.get("ENVIO_API_TOKEN")
    if not key or not token:
        sys.exit("needs ALCHEMY_KEY and ENVIO_API_TOKEN in the environment")
    rpc = m.RPC(f"https://{m.CHAINS['hyperevm'][0]}.g.alchemy.com/v2/{key}", 8)
    hs = s1.HyperSync("hyperevm", token)
    head = int(rpc.call("eth_blockNumber", []), 16)
    q = {"logs": [{"address": [ADAPTER], "topics": [[T_VALUE_UPDATE]]}],
         "field_selection": {"log": ["transaction_hash", "data", "block_number"], "transaction": ["hash", "from"]}}
    txs, senders, feeds = set(), collections.Counter(), collections.Counter()
    for bt in hs.all(q, head - a.blocks, head, "ValueUpdate logs"):
        for t in bt.get("transactions") or []:
            senders[(t.get("from") or "").lower()] += 1
        for lg in bt.get("logs") or []:
            txs.add(lg["transaction_hash"].lower())
            d = (lg.get("data") or "0x")[2:]
            if len(d) >= 128:
                feeds[feed_name(d[64:128])] += 1
    print(f"RedStone adapter {ADAPTER} on HyperEVM, last {a.blocks:,} blocks (~{a.blocks / 3600:.0f} h)  [OBSERVED]")
    print(f"  price-push txs: {len(txs):,} · distinct senders: {len(senders)}")
    for s, n in senders.most_common(10):
        print(f"    {s}  {n} txs")
    print(f"  feeds pushed: {feeds.most_common(12)}")
    try:
        r = rpc.call("eth_call", [{"from": RANDOM, "to": ADAPTER, "data": SEL_UPDATE + f"{1:064x}"}, "latest"])
        print(f"  push from a random address, no payload -> returned {r[:80]} (no revert?!)")
    except Exception as e:  # the revert is the answer
        print(f"  push from a random address, no payload -> REVERT: {revert_reason(str(e))}")
    for name, src in SOURCES.items():
        out = []
        for label, sel in (("latestAnswer", SEL_LATEST), ("getPriceFeedAdapter", SEL_ADAPTER)):
            try:
                out.append(f"{label} {rpc.call('eth_call', [{'to': src, 'data': sel}, 'latest'])[:66]}")
            except Exception as e:
                out.append(f"{label} ERR {str(e)[:60]}")
        print(f"  {name} source {src}: " + " · ".join(out))
    print("READ: many senders + a payload-type revert = open race (anyone with RedStone data) · "
          "1-2 senders + an 'updater' revert = whitelist (idea 2 closed on HyperLend)")


if __name__ == "__main__":
    main()
