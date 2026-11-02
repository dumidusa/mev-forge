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
SEL_PARTIAL = "0xb7a16251"         # updateDataFeedsValuesPartial(bytes32[]) = what the pushers call (OBSERVED 2026-11-02)
GATEWAYS = ["https://oracle-gateway-1.a.redstone.finance", "https://oracle-gateway-2.a.redstone.finance"]
SERVICES = ["redstone-primary-prod", "redstone-main-demo", "redstone-arbitrum-prod", "redstone-avalanche-prod"]
SEL_ADAPTER = "0x47043b00"         # getPriceFeedAdapter()
SEL_LATEST = "0x50d25bcd"          # latestAnswer()
SOURCES = {"WHYPE": "0xb60224122830fd6cf5119f548477a190310d2c94",   # HyperLend oracle getSourceOfAsset (OBSERVED)
           "USDC": "0xedc6287d3d41b322af600317628d7e226dd3add4"}
RANDOM = "0x000000000000000000000000000000000000dead"
MARKER = bytes.fromhex("000002ed57011e0000")   # RedStone REDSTONE_MARKER (svr_multi.py: RedstoneConstants.sol)
WINNER_TX = "0xbfb8af8e94bd7c9199f0787a500378081fd267a8f47a5ecca47ed1f168969524"   # a winning PULL_SELF liq


def payload_of(calldata):
    """the RedStone payload inside a calldata: everything up to the END of the last marker (RedStone parses from
    the end: marker | 3-byte unsigned-metadata size | metadata | 2-byte package count | packages; bytes before the
    payload are ignored by the parser). -> (prefix incl. payload, package timestamp in ms) or (None, None)"""
    i = calldata.rfind(MARKER)
    if i < 0:
        return None, None
    end = i + len(MARKER)
    meta = int.from_bytes(calldata[i - 3:i], "big")
    p = i - 3 - meta                   # start of the unsigned metadata = end of the package count
    count = int.from_bytes(calldata[p - 2:p], "big")
    q = p - 2                          # end of the LAST data package
    if count == 0 or q < 78:
        return calldata[:end], None
    # one data package = data points | timestamp (6) | value byte size (4) | data points count (3) | signature (65)
    ts = int.from_bytes(calldata[q - 65 - 3 - 4 - 6:q - 65 - 3 - 4], "big")
    return calldata[:end], ts


def feed_name(word_hex):
    """bytes32 data feed id -> its text ("HYPE", "BTC" ...) or the hex"""
    b = bytes.fromhex(word_hex)
    t = b.rstrip(b"\0")
    return t.decode() if t and all(32 <= c < 127 for c in t) else "0x" + word_hex[:16]


def decode_payload(calldata):
    """RedStone payload (parsed from the end like the contracts do) -> dict(meta, packages=[{ts, feeds}]) or None.
    package = data points (count x (32-byte feed id + value)) | timestamp 6 | value size 4 | count 3 | signature 65"""
    i = calldata.rfind(MARKER)
    if i < 0:
        return None
    msize = int.from_bytes(calldata[i - 3:i], "big")
    meta = calldata[i - 3 - msize:i - 3]
    q = i - 3 - msize
    n = int.from_bytes(calldata[q - 2:q], "big")
    q -= 2
    pkgs = []
    for _ in range(n):
        if q < 78:
            break
        sig_end, q = q, q - 65
        cnt = int.from_bytes(calldata[q - 3:q], "big")
        vsz = int.from_bytes(calldata[q - 7:q - 3], "big")
        ts = int.from_bytes(calldata[q - 13:q - 7], "big")
        q -= 13
        start = q - cnt * (32 + vsz)
        feeds = []
        for k in range(cnt):
            o = start + k * (32 + vsz)
            feeds.append((feed_name(calldata[o:o + 32].hex()), int.from_bytes(calldata[o + 32:o + 32 + vsz], "big")))
        pkgs.append(dict(ts=ts, feeds=feeds, sig=calldata[sig_end - 65:sig_end].hex()[:16]))
        q = start
    return dict(meta=meta.decode("utf-8", "replace"), packages=pkgs[::-1])


def gateway_check(say):
    """is the signed data free to download? (the bot would fetch it before each push)"""
    import json
    import urllib.request
    for g in GATEWAYS:
        for sv in SERVICES:
            url = f"{g}/data-packages/latest/{sv}"
            try:
                with urllib.request.urlopen(urllib.request.Request(url, headers={"User-Agent": "mev-forge/1.0"}), timeout=15) as r:
                    d = json.load(r)
                want = [k for k in ("HYPE", "kHYPE_FUNDAMENTAL/USD", "UBTC", "BTC", "ETH", "USDC") if k in d]
                one = (d.get("HYPE") or [{}])
                say(f"    {g.split('//')[1][:24]} {sv:24s} ✅ {len(d)} feeds · has {want} · HYPE signers {len(one)} · "
                    f"ts {one[0].get('timestampMilliseconds')}")
            except Exception as e:
                say(f"    {g.split('//')[1][:24]} {sv:24s} ❌ {str(e)[:70]}")


def revert_reason(err):
    """the error a call returned -> short text (selector, or the Error(string) text)"""
    if not isinstance(err, str):
        return str(err)[:200]
    return err[:300]


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--blocks", type=int, default=86400)
    ap.add_argument("--sample", type=int, default=150, help="txs whose sender is looked up")
    ap.add_argument("--replay", default=WINNER_TX, help="winning tx whose RedStone payload is replayed from a random address")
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
    last_by_sender = {}
    for bt in hs.all(q, head - a.blocks, head, "ValueUpdate logs"):
        for t in bt.get("transactions") or []:
            f = (t.get("from") or "").lower()
            senders[f] += 1
            last_by_sender[f] = t["hash"]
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
    # the decisive test, v2: a regular pusher's tx, replayed UNCHANGED (same to, same calldata) from a random address
    # at the block before it. The first replay (winner's payload into updateDataFeedsValues) failed even for the winner
    # = a wrong call shape (multi-feed adapter, and the winner's CONTRACT made the call), not a whitelist proof.
    for snd, h in list(last_by_sender.items())[:2]:
        t = rpc.call("eth_getTransactionByHash", [h])
        dp = decode_payload(bytes.fromhex(t["input"][2:]))
        if dp:
            b = rpc.call("eth_getBlockByNumber", [t["blockNumber"], False])
            print(f"\n  pusher payload: metadata '{dp['meta']}' · {len(dp['packages'])} signed packages · block time "
                  f"{int(b['timestamp'], 16)} s")
            for pk in dp["packages"][:6]:
                print(f"    package ts {pk['ts']} ms · sig {pk['sig']}… · {pk['feeds'][:4]}")
        blk = hex(int(t["blockNumber"], 16) - 1)
        print(f"\n  pusher {snd[:12]}… tx {h[:12]}…: to {t['to']} ({'= adapter' if t['to'].lower() == ADAPTER else 'NOT the adapter'}) · "
              f"function {t['input'][:10]} · calldata {len(t['input']) // 2 - 1} bytes · RedStone marker "
              f"{bytes.fromhex(t['input'][2:]).rfind(MARKER) >= 0}")
        for who, frm in (("random address", RANDOM), ("the pusher itself", snd)):
            try:
                r = rpc.call("eth_call", [{"from": frm, "to": t["to"], "data": t["input"]}, blk])
                print(f"    replay from {who:18s} at block-1 -> ✅ OK ({r[:20]})")
            except Exception as e:
                print(f"    replay from {who:18s} at block-1 -> ❌ REVERT {revert_reason(str(e))}")

    print("\n  RedStone gateways (free signed data? the bot would fetch it before each push):")
    gateway_check(print)

    # v1 (kept for the record): the winner's own RedStone data, pushed by a random address at the block before its tx
    t = rpc.call("eth_getTransactionByHash", [a.replay])
    cd = bytes.fromhex(t["input"][2:])
    pre, ts = payload_of(cd)
    blk = hex(int(t["blockNumber"], 16) - 1)
    print(f"\n  replay of {a.replay[:12]}… (block {int(t['blockNumber'], 16):,}): payload found {pre is not None}, "
          f"package timestamp {ts} ms")
    if pre is not None and ts:
        data = SEL_UPDATE + f"{ts:064x}" + pre.hex()
        for who, frm in (("random address", RANDOM), ("the winner itself", t["from"])):
            try:
                r = rpc.call("eth_call", [{"from": frm, "to": ADAPTER, "data": data}, blk])
                print(f"    push from {who:18s} at block-1 -> ✅ OK ({r[:20]})")
            except Exception as e:
                print(f"    push from {who:18s} at block-1 -> ❌ REVERT {revert_reason(str(e))}")
    print("READ v2: pusher replay from a random address ✅ = anyone with RedStone data may push (open race) · "
          "random ❌ + pusher ✅ = whitelist · both ❌ = the replay itself is off (state / time), not an answer")
    print("READ (logs): many senders + a payload-type revert = open race (anyone with RedStone data) · "
          "1-2 senders + an 'updater' revert = whitelist (idea 2 closed on HyperLend)")


if __name__ == "__main__":
    main()
