#!/usr/bin/env python3
"""
Shared helper (2026-11-07, R12 / R16 / R18): any-topic log search on any chain.

  HyperSync (ENVIO_API_TOKEN): topic-only queries over the whole range, no block-range limits
  JSON-RPC fallback: adaptive eth_getLogs windows (public nodes refuse topic-only queries -> pass `address`)

Logs come back in the eth_getLogs shape (hex blockNumber / logIndex, topics list) so decoders are shared.
"""
import json
import os
import sys
import time
import urllib.error
import urllib.request

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liq_survey_multi as m  # noqa: E402

FIELDS = ["block_number", "transaction_hash", "log_index", "address", "topic0", "topic1", "topic2", "topic3", "data"]


def hs_url(chain):
    slug = m.HYPERSYNC_SLUG.get(chain) or m.CHAIN_ID[chain]
    return os.environ.get(f"HYPERSYNC_URL_{chain.upper()}") or f"https://{slug}.hypersync.xyz/query"


def to_rpc_shape(lg):
    bn, li = lg["block_number"], lg["log_index"]
    return {"blockNumber": bn if isinstance(bn, str) else hex(bn), "transactionHash": lg["transaction_hash"],
            "logIndex": li if isinstance(li, str) else hex(li), "address": (lg.get("address") or "").lower(),
            "topics": [t for t in (lg.get(f"topic{i}") for i in range(4)) if t], "data": lg.get("data") or "0x"}


def hypersync(chain, token, topics, start, end, address=None, say=print, opener=None):
    """all logs whose topic0 is in `topics` (optionally from `address`) in [start, end]"""
    sel = {"topics": [list(topics)]}
    if address:
        sel["address"] = [address] if isinstance(address, str) else list(address)
    opener = opener or urllib.request.urlopen
    out, frm, last = [], start, time.time()
    while frm <= end:
        q = {"from_block": frm, "to_block": end + 1, "logs": [sel], "field_selection": {"log": FIELDS}}
        req = urllib.request.Request(hs_url(chain), data=json.dumps(q).encode(),
                                     headers={**m.UA, "Authorization": f"Bearer {token}"})
        res = None
        for attempt in range(6):
            try:
                with opener(req, timeout=120) as r:
                    res = json.load(r)
                break
            except urllib.error.HTTPError as e:
                if e.code in (401, 403):
                    raise RuntimeError(f"HyperSync auth failed ({e.code}): check ENVIO_API_TOKEN")
                if attempt == 5:
                    raise
                time.sleep(2 ** attempt)
            except Exception:
                if attempt == 5:
                    raise
                time.sleep(2 ** attempt)
        data = res.get("data") or []
        for bt in (data if isinstance(data, list) else [data]):
            out += [to_rpc_shape(lg) for lg in (bt.get("logs") or [])]
        nxt = res.get("next_block")
        if nxt is None or nxt <= frm:
            break
        frm = nxt
        if time.time() - last > 10:
            last = time.time()
            say(f"    [{chain}] hypersync {100 * (frm - start) / max(end - start, 1):5.1f}% · {len(out):,} logs")
    return out


def rpc_logs(rpc, topics, start, end, address=None, window=10_000, min_window=100):
    """eth_getLogs in adaptive windows (halve on refusal, grow back after small answers)"""
    out, frm = [], start
    while frm <= end:
        to = min(frm + window - 1, end)
        f = {"fromBlock": hex(frm), "toBlock": hex(to), "topics": [list(topics)]}
        if address:
            f["address"] = address
        try:
            res = rpc.call("eth_getLogs", [f]) or []
        except Exception:
            if window <= min_window:
                raise
            window = max(window // 2, min_window)
            continue
        out += res
        frm = to + 1
        if len(res) < 100:
            window = min(window * 2, 100_000)
    return out


def logs(chain, topics, start, end, address=None, rpc=None, token=None, say=print):
    """HyperSync when a token is set, else JSON-RPC (needs `rpc`)"""
    token = token if token is not None else os.environ.get("ENVIO_API_TOKEN")
    if token:
        return hypersync(chain, token, topics, start, end, address, say)
    if rpc is None:
        raise RuntimeError(f"[{chain}] no ENVIO_API_TOKEN and no RPC for log search")
    return rpc_logs(rpc, topics, start, end, address)
