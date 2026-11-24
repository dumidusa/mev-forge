#!/usr/bin/env python3
"""
Idea F  HyperEVM DEX arbitrage: is it worth a module for US (~$50 capital, flash only, free infra)?

DATA STUDY ONLY: read-only, never sends a transaction. Public RPC rpc.hyperliquid.xyz/evm (no key) + DefiLlama.

  BLOCKS   headers: every --stride-th block (timestamps -> hour of each swap, base fee) + 3 runs of consecutive blocks
           -> small vs big blocks (gas limit, interval), OBSERVED on-chain (the official docs host is not reachable
           from the cloud session: the design is MEASURED here, not read)
  LOGS     every Swap of 13 DEX event kinds (l2_arb_scan's 12 + Algebra Integral) + flash events (Uni V3 / Algebra
           Flash, Aave-fork FlashLoan, Morpho FlashLoan, Balancer V2 FlashLoan) + V3 Mint (venue names)
           eth_getLogs topic-only, <= 1,000 blocks per call (node limit), halves on "Response is too big",
           cached per piece on disk (resumable)
  POOLS    token0/token1 + factory() (Multicall3) · factory VERIFIED when getPair / getPool / poolByPair of the
           pool's own tokens returns the pool · venue NAME = V2 LP name() or the V3 position manager's name()
  ARBS     l2_arb_scan.detect_arb per tx (>= 2 pools, no token negative, profit in the token paid first)
  RECEIPTS each arb tx (JSON batches of 20): sender, bot contract, gas used x effective gas price -> NET
  WHO      leader share, top 5, bots, trigger: SAME block (next tx / later) or +k blocks after the last user swap
           on its pools, or NONE (no user swap in the last --gap-window blocks)
  GAP      after a big user swap (>= --big-usd), blocks until the first arb on that pool (or never)
  SPAM     every receipt of the header-run blocks (eth_getBlockReceipts): top bots' failed txs + their gas (failed
           txs have no logs; eth_getTransactionCount ignores the block tag on this node = latest, OBSERVED 2026-11-22)
  US       est. NET for us at 5 / 10 / 20 % share, median + p10 / p90 per arb

Labels: swaps, gas, senders, timings OBSERVED · USD = DefiLlama hourly price (ESTIMATED; tokens DefiLlama does not
know are left out = CLAUDE.md rule) · per 30 days = scaled (ESTIMATED) · shares for us = ASSUMED.
Not seen: arbs with a HyperCore leg (CoreWriter / spot precompile: needs capital on HyperCore anyway), venues whose
swap event we do not decode (counted as "undecoded"), reverted attempts' gas outside the sampled blocks.

Run:  python3 tools/hyperevm_arb_study.py --days 1            (sample first, ~10-15 min)
      python3 tools/hyperevm_arb_study.py --days 7            (re-uses the 1-day pieces on disk)
Out:  results/72-hyperevm-arb/  report.txt  arbs.csv  bots.csv  venues.csv  pairs.csv  gaps.csv  flash.csv
"""
import argparse
import csv
import gzip
import json
import os
import statistics
import sys
import time
from collections import Counter, defaultdict

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import flash_census as fc  # noqa: E402  (batched RPC with bounded retries, hourly DefiLlama prices, flash topics)
import l2_arb_scan as la  # noqa: E402  (swap decoders, detect_arb, multicall)

RPC_URL = os.environ.get("HYPEREVM_RPC_URL") or "https://rpc.hyperliquid.xyz/evm"
WHYPE = "0x5555555555555555555555555555555555555555"
ZERO = la.ZERO
CHAIN = "hyperevm"

# ---------------------------------------------------------------- topics (keccak-verified in tools/test_hyperevm_arb.py)
T_ALGI_SWAP = "0x121cb44ee54098b1a04743c487e7460d8dd429b27f88b1f4d4767396e1a59f79"   # Algebra Integral Swap(a,a,i256,i256,u160,u128,i24,u24,u24)
T_V3_MINT = "0x7a53080ba414158be7ec69b987b5fb7d07dee101fe85488f0853ae16239d0bde"     # V3 Mint(a,a,i24,i24,u128,u256,u256)
T_UNI3_FLASH = fc.T["FLASH_UNI3"]      # Flash(a,a,u256,u256,u256,u256)   (Uni V3 + forks + Algebra)
T_AAVE3_FLASH = fc.T["FLASH_AAVE3"]    # FlashLoan(a,a,a,u256,u8,u256,u16)
T_MORPHO_FLASH = fc.T["FLASH_MORPHO"]  # FlashLoan(a,a,u256)
T_BAL2_FLASH = fc.T["FLASH_BAL2"]      # FlashLoan(a,a,u256,u256)
SWAP_TOPICS = dict(la.SWAPS, **{T_ALGI_SWAP: "algi"})
FLASH_TOPICS = {T_UNI3_FLASH: "v3 flash", T_AAVE3_FLASH: "aave-fork flashLoan", T_MORPHO_FLASH: "morpho flashLoan",
                T_BAL2_FLASH: "balancer flashLoan"}
ALL_TOPICS = sorted(set(SWAP_TOPICS) | set(FLASH_TOPICS) | {T_V3_MINT})

SEL_FACTORY = "0xc45a0155"      # factory()
SEL_FEE = "0xddca3f43"          # fee()  (Uni V3)
SEL_TICKSPACING = "0xd0c93a7c"  # tickSpacing()
SEL_GETPAIR = "0xe6a43905"      # getPair(address,address)
SEL_GETPOOL_FEE = "0x1698ee82"  # getPool(address,address,uint24)
SEL_GETPOOL_TS = "0x28af8d0b"   # getPool(address,address,int24)  (Slipstream / Ramses-style CL)
SEL_POOLBYPAIR = "0xd9a641e1"   # poolByPair(address,address)    (Algebra)
SEL_NAME = "0x06fdde03"         # name()
SEL_FLASH_PREMIUM = "0x074b2e43"  # FLASHLOAN_PREMIUM_TOTAL()  (Aave V3)

# Flash sources checked on-chain (code must exist; fee read where the contract exposes it)
FLASH_SOURCES = {
    "0x00a89d7a5a02160f20150ebea7a2b5e4879a1a8b": "HyperLend (Aave V3 fork pool, config/hyperevm.json)",
    "0x68e37de8d93d3496ae143f2e900490f6280c57cd": "Morpho Blue (config/hyperevm.json)",
    "0xba12222222228d8ba445958a75a0704d566bf2c8": "Balancer V2 Vault (same address on every chain)",
}



# ======================================================================== pure helpers (tested offline)
def swap_amounts(lg):
    """l2_arb_scan.swap_amounts + Algebra Integral (same amount0/amount1 words as V3, pool perspective)."""
    if (lg.get("topic0") or "").lower() == T_ALGI_SWAP:
        w = fc_words(lg.get("data") or "0x")
        if len(w) < 2:
            return None
        return "algi", ((0, la.signed(w[0])), (1, la.signed(w[1])))
    return la.swap_amounts(lg)


def fc_words(data):
    d = data[2:] if data.startswith("0x") else data
    return [int(d[i:i + 64], 16) for i in range(0, len(d) - len(d) % 64, 64)]


def to_log(raw):
    """eth_getLogs item -> compact dict (the shape l2_arb_scan decodes + block / tx position)"""
    t = raw.get("topics") or []
    return {"block": int(raw["blockNumber"], 16), "tx_index": int(raw.get("transactionIndex") or "0x0", 16),
            "tx": raw["transactionHash"].lower(), "log_index": int(raw.get("logIndex") or "0x0", 16),
            "address": (raw.get("address") or "").lower(), "data": raw.get("data") or "0x",
            **{f"topic{i}": (t[i].lower() if i < len(t) else None) for i in range(4)}}


def pct(xs, q):
    xs = sorted(xs)
    if not xs:
        return None
    k = (len(xs) - 1) * q
    lo, hi = int(k), min(int(k) + 1, len(xs) - 1)
    return xs[lo] + (xs[hi] - xs[lo]) * (k - lo)


def interp_ts(block, marks):
    """marks: sorted [(block, ts)] -> timestamp of `block` by linear interpolation (ESTIMATED to ~1 s)."""
    if not marks:
        return None
    if block <= marks[0][0]:
        return marks[0][1]
    if block >= marks[-1][0]:
        return marks[-1][1]
    lo, hi = 0, len(marks) - 1
    while hi - lo > 1:
        mid = (lo + hi) // 2
        if marks[mid][0] <= block:
            lo = mid
        else:
            hi = mid
    (b0, t0), (b1, t1) = marks[lo], marks[hi]
    return t0 + (t1 - t0) * (block - b0) / max(b1 - b0, 1)


def block_stats(headers):
    """headers: [(number, ts, gas_limit, gas_used, n_tx, base_fee)] of CONSECUTIVE runs -> small vs big blocks.
    A block is BIG when its gas limit is above the run's minimum (dual-block design). Intervals are the timestamp
    steps between consecutive blocks of the same kind (timestamps are whole seconds: OBSERVED resolution)."""
    if not headers:
        return {}
    hs = sorted(headers)
    small_gl = min(h[2] for h in hs)
    out = {"small_gas_limit": small_gl, "n": len(hs)}
    big = [h for h in hs if h[2] > small_gl]
    out["big_gas_limit"] = max((h[2] for h in big), default=None)
    out["big_share"] = len(big) / len(hs)
    num = {h[0] for h in hs}
    steps = [b[1] - a[1] for a, b in zip(hs, hs[1:]) if b[0] == a[0] + 1]
    out["step_p50"] = pct(steps, 0.5)
    out["blocks_per_s"] = (len(steps) / max(sum(steps), 1)) if steps else None
    bg = sorted(big)
    bsteps = [b[1] - a[1] for a, b in zip(bg, bg[1:]) if b[0] - a[0] < 400]
    out["big_interval_p50"] = pct(bsteps, 0.5)
    out["big_interval_blocks_p50"] = pct([b[0] - a[0] for a, b in zip(bg, bg[1:]) if b[0] - a[0] < 400], 0.5)
    out["txs_small_p50"] = pct([h[4] for h in hs if h[2] == small_gl], 0.5)
    out["txs_big_p50"] = pct([h[4] for h in big], 0.5)
    out["gas_used_small_p90"] = pct([h[3] for h in hs if h[2] == small_gl], 0.9)
    out["gas_used_big_p90"] = pct([h[3] for h in big], 0.9)
    out["base_fee_p50"] = pct([h[5] for h in hs], 0.5)
    out["contiguous"] = len(num) == len(hs)
    return out


def trigger_of(arb, last_user_swap, window):
    """arb: dict(block, tx_index, pools). last_user_swap(pool, block, tx_index) -> (block, tx_index) of the newest
    non-arb swap on that pool strictly before the arb, or None. Returns (class, blocks_after):
      SAME-NEXT   the user swap is in the same block, the arb is the very next tx (classic backrun)
      SAME-LATER  same block, other txs in between
      +k          k blocks later (1 <= k <= window): the gap stayed open for k blocks
      NONE        no user swap on its pools in the last `window` blocks (CEX / HyperCore-driven or stale)"""
    best = None
    for p in set(arb["pools"]):
        s = last_user_swap(p, arb["block"], arb["tx_index"])
        if s and (best is None or s > best):
            best = s
    if best is None or arb["block"] - best[0] > window:
        return "NONE", None
    k = arb["block"] - best[0]
    if k == 0:
        return ("SAME-NEXT" if arb["tx_index"] == best[1] + 1 else "SAME-LATER"), 0
    return f"+{k}", k


def trig_bucket(cls):
    if cls in ("SAME-NEXT", "SAME-LATER", "NONE"):
        return cls
    k = int(cls[1:])
    return "+1" if k == 1 else "+2..5" if k <= 5 else "+6..20" if k <= 20 else "+21.."


def gap_blocks(big_swaps, arbs_by_pool, window):
    """big_swaps: [(pool, block, tx_index)] -> for each: blocks until the first arb tx that touches the pool after it
    (0 = same block), None = no arb within `window` blocks. arbs_by_pool: pool -> sorted [(block, tx_index)]."""
    import bisect
    out = []
    for pool, b, i in big_swaps:
        xs = arbs_by_pool.get(pool) or []
        j = bisect.bisect_right(xs, (b, i))
        if j < len(xs) and xs[j][0] - b <= window:
            out.append(xs[j][0] - b)
        else:
            out.append(None)
    return out


def share_table(rows, key, value="net_usd"):
    """-> [(key, n, sum, share)] sorted by sum, share of the positive total"""
    by, n = defaultdict(float), Counter()
    for r in rows:
        k = key(r)
        by[k] += r[value]
        n[k] += 1
    tot = sum(v for v in by.values() if v > 0) or 1.0
    return [(k, n[k], v, v / tot) for k, v in sorted(by.items(), key=lambda kv: -kv[1])]


def est_for_us(rows, days, shares=(0.05, 0.10, 0.20)):
    """NET per 30 days for us at a share of the arbs (count share = $ share: ASSUMED we win a random slice, not the
    biggest ones) + per-arb median / p10 / p90 of what we would win."""
    scale = 30 / max(days, 1e-9)
    tot = sum(r["net_usd"] for r in rows)
    per = [r["net_usd"] for r in rows]
    return {"net_30d_all": tot * scale,
            "us": {s: tot * scale * s for s in shares},
            "p10": pct(per, 0.1), "p50": pct(per, 0.5), "p90": pct(per, 0.9)}


def verdict(us10, build_days=5, loss_usd=0.01):
    """FIRST-DOLLAR MODE (Dumidu 2026-11-22): build if est. NET for us >= $100/month AND build <= ~1 week AND a loss
    costs cents."""
    if us10 is None:
        return "❓ not measurable"
    ok = us10 >= 100 and build_days <= 7 and loss_usd <= 0.10
    return "✅ build (first-dollar mode)" if ok else "❌ below the first-dollar line"


def flag_concentration(table, what):
    """table rows from share_table -> a warning line when the top row holds > 50 %"""
    if table and table[0][3] > 0.5:
        return f"⚠ concentration: {what} {table[0][0]} = {100 * table[0][3]:.0f} % of NET"
    return None


# ======================================================================== RPC
class Rpc(fc.Rpc):
    """flash_census.Rpc + longer bounded retries for the Hyperliquid node: "rate limited" (~30-40 req/min from one
    IP, OBSERVED 2026-11-22) and "invalid block height" on a head that is not served yet (retry, then give up)."""

    def call(self, method, params, retries=10, timeout=90):
        for attempt in range(6):
            try:
                return super().call(method, params, retries=retries, timeout=timeout)
            except fc.RPCError as e:
                msg = str(e).lower()
                if "invalid block height" in msg or "no answer" in msg:
                    time.sleep(min(5 * (attempt + 1), 30))
                    continue
                raise
        raise fc.RPCError(f"{method}: still failing after 6 rounds")


def head_block(rpc):
    return int(rpc.call("eth_blockNumber", []), 16) - 5   # a few blocks back: the newest one is sometimes not served


def block_ts(rpc, b):
    return int(rpc.call("eth_getBlockByNumber", [hex(b), False])["timestamp"], 16)


def block_at(rpc, ts, lo, hi):
    """first block with timestamp >= ts (binary search, ~22 header reads)"""
    while lo < hi:
        mid = (lo + hi) // 2
        if block_ts(rpc, mid) < ts:
            lo = mid + 1
        else:
            hi = mid
    return lo


# ======================================================================== collection
def say(*a):
    print(*a, flush=True)


def fetch_logs(rpc, start, end, cdir, piece=20_000, chunk=1_000):
    """all swap / flash / mint logs in [start, end]; each `piece` of blocks is cached as one gz file (resumable)"""
    os.makedirs(cdir, exist_ok=True)
    logs, t0 = [], time.time()
    first = start - start % piece
    pieces = list(range(first, end + 1, piece))
    for n, p in enumerate(pieces):
        a, z = max(p, start), min(p + piece - 1, end)
        full = os.path.join(cdir, f"logs_{p}.json.gz")             # a whole piece (re-usable by any window)
        part = os.path.join(cdir, f"logs_{a}_{z}.json.gz")         # an edge piece of this window
        path = full if (a == p and z == p + piece - 1) else part
        got = None
        for cand in (full, path):
            if os.path.exists(cand):
                with gzip.open(cand, "rt") as f:
                    got = [x for x in json.load(f) if a <= x["block"] <= z]
                break
        if got is None:
            got, b, size = [], a, chunk
            while b <= z:
                e = min(z, b + size - 1)
                try:
                    res = rpc.call("eth_getLogs", [{"fromBlock": hex(b), "toBlock": hex(e), "topics": [ALL_TOPICS]}])
                except fc.RPCError as ex:
                    if size <= 10:
                        raise
                    size = max(size // 2, 10)   # "Response is too big" / max range: halve (bounded at 10 blocks)
                    continue
                got += [to_log(x) for x in res]
                b = e + 1
                size = min(size * 2, chunk) if len(res) < 2000 else size
            with gzip.open(path + ".tmp", "wt") as f:
                json.dump(got, f)
            os.replace(path + ".tmp", path)
        logs += got
        el = time.time() - t0
        say(f"   logs piece {n + 1}/{len(pieces)}  blocks {a:,}..{z:,}  {len(got):,} logs  total {len(logs):,}  "
            f"{el:.0f} s  (~{el / (n + 1) * (len(pieces) - n - 1) / 60:.0f} min left)")
    return logs


def fetch_headers(rpc, blocks, cache_path):
    """[(number, ts, gas_limit, gas_used, n_tx, base_fee)] for the given blocks (JSON batches, cached)"""
    have = {}
    if os.path.exists(cache_path):
        with open(cache_path) as f:
            have = {int(k): tuple(v) for k, v in json.load(f).items()}
    want = sorted(set(blocks) - set(have))
    for i in range(0, len(want), 20):
        part = want[i:i + 20]
        res = rpc.batch("eth_getBlockByNumber", [[hex(b), False] for b in part])
        for b, h in zip(part, res):
            if h:
                have[b] = (b, int(h["timestamp"], 16), int(h["gasLimit"], 16), int(h["gasUsed"], 16),
                           len(h.get("transactions") or []), int(h.get("baseFeePerGas") or "0x0", 16))
        if i and i % 400 == 0:
            say(f"   headers {i:,}/{len(want):,}")
    with open(cache_path, "w") as f:
        json.dump({str(k): v for k, v in have.items()}, f)
    return [have[b] for b in blocks if b in have]


def mcall(rpc, calls, batch=200):
    """[(target, calldata)] -> [(ok, bytes)] via Multicall3 (latest state)"""
    out = []
    for i in range(0, len(calls), batch):
        part = calls[i:i + batch]
        try:
            out += la.mc_decode(rpc.call("eth_call", [{"to": la.MULTICALL3, "data": la.mc_encode(part)}, "latest"]))
        except Exception:
            out += [(False, b"")] * len(part)
    return out


def addr_arg(a):
    return a[2:].lower().rjust(64, "0")


def decode_str(b):
    try:
        if len(b) >= 96:
            n = int.from_bytes(b[32:64], "big")
            return b[64:64 + n].decode(errors="ignore").strip("\x00") or None
        if len(b) == 32:
            return b.rstrip(b"\0").decode(errors="ignore") or None
    except Exception:
        pass
    return None


def resolve_pools(rpc, keys, cache_path):
    """pool -> dict(t0, t1, factory, fee, ts) (cached; latest state)"""
    cache = {}
    if os.path.exists(cache_path):
        with open(cache_path) as f:
            cache = json.load(f)
    todo = sorted(k for k in keys if k not in cache and k.startswith("0x") and len(k) == 42)
    sels = [la.SEL_TOKEN0, la.SEL_TOKEN1, SEL_FACTORY, SEL_FEE, SEL_TICKSPACING]
    for i in range(0, len(todo), 60):
        part = todo[i:i + 60]
        res = mcall(rpc, [(p, s) for p in part for s in sels], batch=300)
        for j, p in enumerate(part):
            r = res[j * len(sels):(j + 1) * len(sels)]
            word = [int.from_bytes(b[:32], "big") if ok and len(b) >= 32 else None for ok, b in r]
            ad = [la.addr_word(w) if w is not None and w >> 160 == 0 else None for w in word[:3]]
            cache[p] = dict(t0=ad[0], t1=ad[1], factory=ad[2], fee=word[3] if word[3] is not None and word[3] < 1 << 24 else None,
                            ts=la.signed(word[4]) if word[4] is not None else None)
        if i and i % 600 == 0:
            say(f"   pools {i:,}/{len(todo):,}")
    with open(cache_path, "w") as f:
        json.dump(cache, f)
    return cache


def verify_factories(rpc, pools, swaps_per_pool, mints):
    """factory -> dict(pools, swaps, verified, how, name). VERIFIED = the factory's own lookup for the pool's tokens
    returns the pool (OBSERVED, latest state). NAME = V2 pair name() or the name() of the V3 position manager
    (owner topic of the pool's Mint events)."""
    fac = defaultdict(lambda: dict(pools=[], swaps=0))
    for p, info in pools.items():
        if info.get("factory"):
            fac[info["factory"]]["pools"].append(p)
            fac[info["factory"]]["swaps"] += swaps_per_pool.get(p, 0)
    calls, idx = [], []
    for f, d in fac.items():
        top = max(d["pools"], key=lambda p: swaps_per_pool.get(p, 0))
        d["top_pool"] = top
        i = pools[top]
        t0, t1 = i["t0"] or ZERO, i["t1"] or ZERO
        tries = [("getPair", SEL_GETPAIR + addr_arg(t0) + addr_arg(t1)),
                 ("poolByPair", SEL_POOLBYPAIR + addr_arg(t0) + addr_arg(t1))]
        if i.get("fee") is not None:
            tries.append(("getPool(fee)", SEL_GETPOOL_FEE + addr_arg(t0) + addr_arg(t1) + f"{i['fee']:064x}"))
        if i.get("ts") is not None:
            tries.append(("getPool(tickSpacing)", SEL_GETPOOL_TS + addr_arg(t0) + addr_arg(t1) + f"{i['ts'] % (1 << 256):064x}"))
        for how, cd in tries:
            calls.append((f, cd))
            idx.append((f, how))
        calls.append((top, SEL_NAME))
        idx.append((f, "pair.name"))
        npms = Counter(mints[p] for p in d["pools"] if p in mints)
        npm = npms.most_common(1)[0][0] if npms else None
        if npm:
            calls.append((npm, SEL_NAME))
            idx.append((f, "npm.name"))
    res = mcall(rpc, calls, batch=200)
    for (f, how), (ok, b) in zip(idx, res):
        d = fac[f]
        if how in ("pair.name", "npm.name"):
            nm = decode_str(b) if ok else None
            if nm and not d.get("name"):
                d["name"] = nm
            continue
        if ok and len(b) >= 32 and la.addr_word(int.from_bytes(b[:32], "big")) == d["top_pool"]:
            d["verified"], d["how"] = True, how
    return fac


def fetch_receipts(rpc, txs, cache_path):
    """tx -> (from, to, gas_used, eff_gas_price, status) (cached)"""
    have = {}
    if os.path.exists(cache_path):
        with gzip.open(cache_path, "rt") as f:
            have = json.load(f)
    want = sorted(set(txs) - set(have))
    t0 = time.time()
    for i in range(0, len(want), 20):
        part = want[i:i + 20]
        res = rpc.batch("eth_getTransactionReceipt", [[h] for h in part])
        for h, r in zip(part, res):
            if r:
                have[h] = ((r.get("from") or "").lower(), (r.get("to") or "").lower(), int(r["gasUsed"], 16),
                           int(r.get("effectiveGasPrice") or "0x0", 16), int(r.get("status") or "0x1", 16))
        if i and i % 400 == 0:
            el = time.time() - t0
            say(f"   receipts {i:,}/{len(want):,}  ({el / i * (len(want) - i) / 60:.0f} min left)")
            with gzip.open(cache_path, "wt") as f:
                json.dump(have, f)
    with gzip.open(cache_path, "wt") as f:
        json.dump(have, f)
    return have


def spam_stats(receipts, bots, arb_tx, hype_per_wei):
    """receipts of sampled blocks -> per bot contract: ok arbs, ok other, failed, gas $ of each group (OBSERVED).
    receipts: [(tx, from, to, gas_used, eff_price, status)]"""
    out = defaultdict(lambda: dict(arb=0, other=0, failed=0, gas_arb=0.0, gas_other=0.0, gas_failed=0.0, eoas=set()))
    for tx, fr, to, gu, gp, st in receipts:
        if to not in bots:
            continue
        x = out[to]
        x["eoas"].add(fr)
        usd = gu * gp * hype_per_wei
        k = "failed" if st != 1 else "arb" if tx in arb_tx else "other"
        x[k] += 1
        x["gas_" + k] += usd
    return out


def spam_sample(rpc, blocks, bots, arb_tx, hype_per_wei, cache_path):
    """every receipt of `blocks` (eth_getBlockReceipts, JSON batches of 20, cached) -> spam_stats"""
    have = {}
    if os.path.exists(cache_path):
        with gzip.open(cache_path, "rt") as f:
            have = {int(k): v for k, v in json.load(f).items()}
    want = [b for b in blocks if b not in have]
    for i in range(0, len(want), 20):
        part = want[i:i + 20]
        res = rpc.batch("eth_getBlockReceipts", [[hex(b)] for b in part])
        for b, rcs in zip(part, res):
            if rcs is None:
                continue
            have[b] = [(r["transactionHash"].lower(), (r.get("from") or "").lower(), (r.get("to") or "").lower(),
                        int(r["gasUsed"], 16), int(r.get("effectiveGasPrice") or "0x0", 16), int(r.get("status") or "0x1", 16))
                       for r in rcs]
    with gzip.open(cache_path, "wt") as f:
        json.dump({str(k): v for k, v in have.items()}, f)
    allr = [tuple(x) for b in blocks if b in have for x in have[b]]
    st = spam_stats(allr, bots, arb_tx, hype_per_wei)
    return dict(blocks=sum(1 for b in blocks if b in have), txs=len(allr),
                failed_all=sum(1 for x in allr if x[5] != 1), per_bot=st)


def flash_fees(rpc):
    """on-chain facts about each flash source: code size, fee where readable"""
    out = {}
    for a, name in FLASH_SOURCES.items():
        code = rpc.call("eth_getCode", [a, "latest"])
        row = dict(name=name, code_bytes=(len(code) - 2) // 2)
        if "Aave" in name and row["code_bytes"]:
            try:
                row["premium_bps"] = int(rpc.call("eth_call", [{"to": a, "data": SEL_FLASH_PREMIUM}, "latest"]), 16)
            except Exception:
                row["premium_bps"] = None
        out[a] = row
    return out


# ======================================================================== main
def run(a):
    rpc = Rpc(RPC_URL, rps=a.rps, max_batch=20)
    os.makedirs(a.out_dir, exist_ok=True)
    cdir = os.path.join(a.out_dir, "_cache")
    os.makedirs(cdir, exist_ok=True)
    say(f"[1/8] head + range ({a.days} days) ...")
    end = a.end_block or head_block(rpc)
    end_ts = block_ts(rpc, end)
    start = block_at(rpc, end_ts - int(a.days * 86400), max(end - int(a.days * 86400 * 3), 1), end)
    days = (end_ts - block_ts(rpc, start)) / 86400
    say(f"   blocks {start:,}..{end:,} = {end - start + 1:,} blocks, {days:.2f} days")

    say("[2/8] headers: timestamps every %d blocks + 3 runs of %d consecutive blocks" % (a.stride, a.run_len))
    marks_b = list(range(start, end + 1, a.stride)) + [end]
    runs = [b for r0 in (start, (start + end) // 2, end - a.run_len) for b in range(r0, r0 + a.run_len)]
    hdr = fetch_headers(rpc, sorted(set(marks_b) | set(runs)), os.path.join(cdir, "headers.json"))
    byb = {h[0]: h for h in hdr}
    marks = sorted((h[0], h[1]) for h in hdr)
    bstats = block_stats([byb[b] for b in runs if b in byb])
    say(f"   {bstats}")

    say("[3/8] logs (swaps + flash + mint), cached per 20k blocks")
    logs = fetch_logs(rpc, start, end, cdir)
    swaps = [lg for lg in logs if lg["topic0"] in SWAP_TOPICS]
    flashes = [lg for lg in logs if lg["topic0"] in FLASH_TOPICS]
    mints = {}
    for lg in logs:
        if lg["topic0"] == T_V3_MINT and lg["topic1"]:
            mints.setdefault(lg["address"], la.addr_topic(lg["topic1"]))   # owner = the position manager
    say(f"   {len(swaps):,} swaps · {len(flashes):,} flash events · {len(mints):,} pools with a V3 Mint")

    say("[4/8] pools: tokens + factory (multicall) + factory verification")
    keys = {la.pool_key(lg) for lg in swaps}
    pinfo = resolve_pools(rpc, keys, os.path.join(cdir, "pools.json"))
    pools = {k: (v["t0"], v["t1"], None) for k, v in pinfo.items() if v.get("t0") and v.get("t1")}
    spp = Counter(la.pool_key(lg) for lg in swaps)
    fac = verify_factories(rpc, {k: v for k, v in pinfo.items() if k in keys and v.get("t0")}, spp, mints)

    say("[5/8] arbitrage per tx")
    by_tx = defaultdict(list)
    for lg in swaps:
        sa = swap_amounts(lg)
        if sa:
            by_tx[lg["tx"]].append((lg["log_index"], la.pool_key(lg), sa[0], sa[1], lg["block"], lg["tx_index"]))
    arbs, skipped = [], 0
    for h, ss in by_tx.items():
        try:
            r = la.detect_arb([s[:4] for s in ss], pools, ZERO, WHYPE)
        except KeyError:
            skipped += 1
            continue
        if r:
            arbs.append(dict(r, tx=h, block=ss[0][4], tx_index=ss[0][5]))
    arb_tx = {x["tx"] for x in arbs}
    say(f"   {len(by_tx):,} txs with swaps · {sum(1 for v in by_tx.values() if len({s[1] for s in v}) >= 2):,} multi-pool"
        f" · {len(arbs):,} arbs · {skipped} skipped (unknown pool)")

    say("[6/8] prices (DefiLlama hourly) + receipts of the arb txs")
    hour = lambda b: int(interp_ts(b, marks) // 3600 * 3600)  # noqa: E731
    need = defaultdict(set)
    for x in arbs:
        for t in x["profit"]:
            need[t].add(hour(x["block"]))
        need[WHYPE].add(hour(x["block"]))
    big_cand = []
    for h, ss in by_tx.items():
        if h in arb_tx:
            continue
        for s in ss:
            p = pools.get(s[1])
            if not p:
                continue
            for ref, amt in s[3]:
                tok = p[ref] if isinstance(ref, int) else ref
                if tok and amt > 0:
                    need[tok].add(hour(s[4]))
                    big_cand.append((s[1], s[4], s[5], tok, amt))
    px = fc.llama_prices(CHAIN, need, say, cache=os.path.join(cdir, "prices.json"))
    with open(os.path.join(cdir, "prices.json"), "w") as f:
        json.dump({f"{k[0]}@{k[1]}": v for k, v in px.items()}, f)
    rc = fetch_receipts(rpc, arb_tx, os.path.join(cdir, "receipts.json.gz"))

    rows, unpriced = [], 0
    for x in arbs:
        hr = hour(x["block"])
        usd = 0.0
        ok = True
        for t, amt in x["profit"].items():
            p = px.get((t, hr))
            if p is None:
                ok = False
                break
            usd += amt * p
        r = rc.get(x["tx"])
        hype = px.get((WHYPE, hr))
        if not ok or r is None or hype is None:
            unpriced += 1
            continue
        gas_usd = r[2] * r[3] * hype
        syms = "/".join(sorted(t[:8] for t in x["tokens"]))
        rows.append(dict(tx=x["tx"], block=x["block"], tx_index=x["tx_index"], day=time.strftime("%Y-%m-%d", time.gmtime(hr)),
                         eoa=r[0], bot=r[1], gross_usd=usd, gas_usd=gas_usd, net_usd=usd - gas_usd, gas_used=r[2],
                         gas_price_gwei=r[3] / 1e9, pools=x["pools"], tokens=sorted(x["tokens"]), pair=syms,
                         venues="+".join(sorted({(fac.get(pinfo.get(p, {}).get("factory") or "", {}).get("name")
                                                  or (pinfo.get(p, {}).get("factory") or "?")[:10]) for p in set(x["pools"])})),
                         n_pools=len(set(x["pools"]))))
    say(f"   {len(rows):,} priced arbs · {unpriced:,} unpriced (token without DefiLlama price or no receipt)")

    say("[7/8] triggers + gap duration")
    user_swaps = defaultdict(list)       # pool -> sorted [(block, tx_index)] of NON-arb swaps
    for h, ss in by_tx.items():
        if h in arb_tx:
            continue
        for s in ss:
            user_swaps[s[1]].append((s[4], s[5]))
    for v in user_swaps.values():
        v.sort()
    import bisect

    def last_user(pool, b, i):
        xs = user_swaps.get(pool)
        if not xs:
            return None
        j = bisect.bisect_left(xs, (b, i)) - 1
        return xs[j] if j >= 0 else None

    for r in rows:
        r["trigger"], r["blocks_after"] = trigger_of(r, last_user, a.gap_window)
    arbs_by_pool = defaultdict(list)
    for x in arbs:
        for p in set(x["pools"]):
            arbs_by_pool[p].append((x["block"], x["tx_index"]))
    for v in arbs_by_pool.values():
        v.sort()
    bigs = []
    for pool, b, i, tok, amt in big_cand:
        p = px.get((tok, hour(b)))
        if p is not None and amt * p >= a.big_usd:
            bigs.append((pool, b, i, amt * p))
    gaps = gap_blocks([(p, b, i) for p, b, i, _ in bigs], arbs_by_pool, a.gap_window)

    say("[8/8] spam sample: every receipt of the header runs (failed txs have no logs) + flash sources")
    by_bot = defaultdict(float)
    for r in rows:
        by_bot[r["bot"]] += r["net_usd"]
    top = [b for b, _ in sorted(by_bot.items(), key=lambda kv: -kv[1])[:a.top_bots]]
    eoas = defaultdict(set)
    for r in rows:
        eoas[r["bot"]].add(r["eoa"])
    hype_mid = statistics.median([v for (t, _), v in px.items() if t == WHYPE] or [0])
    spam = spam_sample(rpc, sorted(set(runs)), set(top), arb_tx, hype_mid, os.path.join(cdir, "spam.json.gz"))
    ffees = flash_fees(rpc)
    return dict(start=start, end=end, days=days, bstats=bstats, n_swaps=len(swaps), flashes=flashes, fac=fac,
                pinfo=pinfo, spp=spp, rows=rows, unpriced=unpriced, n_arbs=len(arbs), skipped=skipped,
                bigs=bigs, gaps=gaps, spam=spam, eoas=eoas, top=top, ffees=ffees, by_tx=by_tx, arb_tx=arb_tx,
                rpc_calls=rpc.calls, hype_px=hype_mid * 1e18)


def money(v):
    if v is None:
        return "-"
    if abs(v) < 1:
        return f"${v:.4f}"
    return f"${v:,.2f}" if abs(v) < 100 else f"${v:,.0f}"


def report(r, a):
    L = []
    w = L.append
    d, rows = r["days"], r["rows"]
    scale = 30 / max(d, 1e-9)
    w("=" * 100)
    w(f"IDEA F  HyperEVM DEX arbitrage   blocks {r['start']:,}..{r['end']:,}  ({d:.2f} days)   read-only, public RPC")
    w("=" * 100)
    b = r["bstats"]
    w("")
    w("BLOCKS (OBSERVED, 3 runs of consecutive headers; official docs not reachable from here -> measured, not read)")
    w(f"  small blocks: gas limit {b.get('small_gas_limit'):,} · timestamp step p50 {b.get('step_p50')} s · "
      f"{b.get('blocks_per_s') or 0:.2f} blocks/s · txs p50 {b.get('txs_small_p50')}")
    if b.get("big_gas_limit"):
        w(f"  big blocks:   gas limit {b['big_gas_limit']:,} · {100 * b['big_share']:.1f} % of blocks · every "
          f"{b.get('big_interval_blocks_p50')} blocks (~{b.get('big_interval_p50')} s) · txs p50 {b.get('txs_big_p50')}")
    else:
        w("  big blocks:   none seen in the runs")
    w(f"  base fee p50 {(b.get('base_fee_p50') or 0) / 1e9:.3f} gwei · HYPE ${r['hype_px']:.2f} (DefiLlama, period median)")

    w("")
    w(f"VENUES (factory() of every pool that swapped; VERIFIED = factory lookup returns the pool, OBSERVED)")
    w(f"  {'factory':44s} {'name (on-chain name())':34s} {'pools':>6s} {'swaps':>8s}  verified")
    for f, x in sorted(r["fac"].items(), key=lambda kv: -kv[1]["swaps"])[:20]:
        w(f"  {f:44s} {str(x.get('name') or '?')[:34]:34s} {len(x['pools']):6d} {x['swaps']:8,d}  "
          f"{'✅ ' + x.get('how', '') if x.get('verified') else '❌ not verified'}")
    nofac = sum(n for p, n in r["spp"].items() if not (r["pinfo"].get(p) or {}).get("factory"))
    w(f"  swaps on pools without factory() (V4 / Balancer / Curve / custom): {nofac:,} of {r['n_swaps']:,}")

    w("")
    w("ARBITRAGE (OBSERVED txs, USD ESTIMATED with DefiLlama hourly; NET = GROSS - gas of the arb tx)")
    w(f"  arb txs {r['n_arbs']:,} · priced {len(rows):,} · unpriced {r['unpriced']:,} · skipped {r['skipped']}")
    if not rows:
        w("  no priced arbs")
        return L
    G = sum(x["gross_usd"] for x in rows)
    N = sum(x["net_usd"] for x in rows)
    gas = [x["gas_usd"] for x in rows]
    w(f"  GROSS {money(G)} · gas {money(sum(gas))} · NET {money(N)}  in {d:.2f} d  -> NET {money(N * scale)} / 30 d (all bots)")
    w(f"  per arb NET: p10 {money(pct([x['net_usd'] for x in rows], .1))} · median {money(pct([x['net_usd'] for x in rows], .5))}"
      f" · p90 {money(pct([x['net_usd'] for x in rows], .9))} · max {money(max(x['net_usd'] for x in rows))}")
    w(f"  gas per arb tx: median {money(pct(gas, .5))} (p90 {money(pct(gas, .9))}) · gas used p50 "
      f"{pct([x['gas_used'] for x in rows], .5):,.0f} · gas price p50 {pct([x['gas_price_gwei'] for x in rows], .5):.2f} gwei (OBSERVED)")
    neg = sum(1 for x in rows if x["net_usd"] < 0)
    w(f"  arbs with NET < 0 after their own gas: {neg:,} ({100 * neg / len(rows):.0f} %)")

    w("")
    w("WHO WINS (bot = tx.to contract; EOAs = senders)")
    bt = share_table(rows, lambda x: x["bot"])
    w(f"  bots {len(bt)} · leader {100 * bt[0][3]:.0f} % of NET · top 5 {100 * sum(t[3] for t in bt[:5]):.0f} %")
    for k, n, v, s in bt[:8]:
        w(f"   {k}  {n:6,d} arbs  NET {money(v):>10s} ({100 * s:4.1f} %)  EOAs {len(r['eoas'][k]):3d}")
    sp = r["spam"]
    w(f"  SPAM sample (every receipt of {sp['blocks']:,} blocks, {sp['txs']:,} txs, {sp['failed_all']:,} failed; OBSERVED):")
    for k, x in sorted(sp["per_bot"].items(), key=lambda kv: -(kv[1]["arb"] + kv[1]["failed"] + kv[1]["other"])):
        w(f"   {k}  ok arbs {x['arb']:4d} · ok other {x['other']:4d} · FAILED {x['failed']:4d}  "
          f"gas $ arbs {x['gas_arb']:.4f} · other {x['gas_other']:.4f} · failed {x['gas_failed']:.4f}")

    w("")
    w(f"TRIGGER: the newest user swap on the arb's pools (window {a.gap_window} blocks)")
    tb = Counter(trig_bucket(x["trigger"]) for x in rows)
    tn = defaultdict(float)
    for x in rows:
        tn[trig_bucket(x["trigger"])] += x["net_usd"]
    for k in ("SAME-NEXT", "SAME-LATER", "+1", "+2..5", "+6..20", "+21..", "NONE"):
        if tb.get(k):
            w(f"  {k:10s} {tb[k]:6,d} arbs ({100 * tb[k] / len(rows):4.1f} %)  NET {money(tn[k]):>10s} ({100 * tn[k] / N if N else 0:5.1f} %)")

    w("")
    gp = r["gaps"]
    closed = [g for g in gp if g is not None]
    w(f"GAP DURATION after big user swaps (>= ${a.big_usd:,.0f}, non-arb txs): {len(gp):,} swaps")
    if gp:
        w(f"  first arb on that pool: same block {sum(1 for g in closed if g == 0):,} · 1 block {sum(1 for g in closed if g == 1):,} · "
          f"2-5 {sum(1 for g in closed if 2 <= g <= 5):,} · 6-{a.gap_window} {sum(1 for g in closed if g > 5):,} · "
          f"never within {a.gap_window} blocks {len(gp) - len(closed):,} ({100 * (len(gp) - len(closed)) / len(gp):.0f} %)")
        if closed:
            w(f"  blocks to the first arb: p50 {pct(closed, .5)} · p90 {pct(closed, .9)} "
              f"(1 block ≈ {1 / (b.get('blocks_per_s') or 1):.1f} s)")

    w("")
    w("PAIRS / DAYS / VENUES (concentration: one row > 50 % -> flag)")
    for what, key in (("pair", lambda x: x["pair"]), ("day", lambda x: x["day"]), ("venues", lambda x: x["venues"])):
        t = share_table(rows, key)
        w(f"  by {what}:")
        for k, n, v, s in t[:6]:
            w(f"    {str(k)[:60]:60s} {n:6,d}  NET {money(v):>10s} ({100 * s:4.1f} %)")
        fl = flag_concentration(t, what)
        if fl:
            w("  " + fl)

    w("")
    w("FLASH SOURCES (on-chain: code + fee where readable; events = flash events in the period)")
    fl_n = Counter(FLASH_TOPICS[x["topic0"]] for x in r["flashes"])
    fl_arb = Counter(FLASH_TOPICS[x["topic0"]] for x in r["flashes"] if x["tx"] in r["arb_tx"])
    for k in FLASH_TOPICS.values():
        w(f"  {k:22s} events {fl_n.get(k, 0):6,d} · inside arb txs {fl_arb.get(k, 0):5,d}")
    for addr, x in r["ffees"].items():
        w(f"  {x['name'][:52]:52s} code {x['code_bytes']:6,d} B" + (f" · FLASHLOAN_PREMIUM_TOTAL {x['premium_bps']} bps" if x.get('premium_bps') is not None else ""))
    w("  V2 forks: flash swap = the pair's swap fee (UniV2 code: 0.3 % ASSUMED per fork) · V3 forks: flash() fee = the pool fee tier")

    w("")
    e = est_for_us(rows, d)
    w("EST. FOR US (NET / 30 d, ESTIMATED; share ASSUMED = a random slice of the arbs at the winners' gas)")
    w(f"  all bots {money(e['net_30d_all'])} / 30 d -> 5 % {money(e['us'][0.05])} · 10 % {money(e['us'][0.10])} · 20 % {money(e['us'][0.20])}")
    w(f"  per arb we would win: p10 {money(e['p10'])} · median {money(e['p50'])} · p90 {money(e['p90'])}")
    w(f"  a lost try costs ~ the gas of a revert: ≤ median arb gas {money(pct(gas, .5))} (OBSERVED upper bound)")
    w(f"  FIRST-DOLLAR verdict at 10 %: {verdict(e['us'][0.10], loss_usd=pct(gas, .5) or 0)}")
    w("")
    w(f"rpc calls {r['rpc_calls']:,}")
    return L


def write(out, r, lines):
    os.makedirs(out, exist_ok=True)
    with open(os.path.join(out, "report.txt"), "w") as f:
        f.write("\n".join(lines) + "\n")
    rows = r["rows"]
    cols = ["tx", "block", "tx_index", "day", "bot", "eoa", "gross_usd", "gas_usd", "net_usd", "gas_used", "gas_price_gwei",
            "n_pools", "pair", "venues", "trigger", "blocks_after"]
    with open(os.path.join(out, "arbs.csv"), "w", newline="") as f:
        cw = csv.writer(f)
        cw.writerow(cols)
        for x in sorted(rows, key=lambda x: -x["net_usd"]):
            cw.writerow([round(x[c], 4) if isinstance(x[c], float) else x[c] for c in cols])
    with open(os.path.join(out, "bots.csv"), "w", newline="") as f:
        cw = csv.writer(f)
        cw.writerow(["bot", "arbs", "net_usd", "share", "eoas", "sample_ok_arbs", "sample_ok_other", "sample_failed", "sample_failed_gas_usd"])
        for k, n, v, s in share_table(rows, lambda x: x["bot"]):
            x = r["spam"]["per_bot"].get(k)
            cw.writerow([k, n, round(v, 4), round(s, 4), len(r["eoas"][k])]
                        + ([x["arb"], x["other"], x["failed"], round(x["gas_failed"], 6)] if x else ["", "", "", ""]))
    with open(os.path.join(out, "venues.csv"), "w", newline="") as f:
        cw = csv.writer(f)
        cw.writerow(["factory", "name", "pools", "swaps", "verified", "how", "top_pool"])
        for fa, x in sorted(r["fac"].items(), key=lambda kv: -kv[1]["swaps"]):
            cw.writerow([fa, x.get("name") or "", len(x["pools"]), x["swaps"], bool(x.get("verified")), x.get("how") or "", x.get("top_pool")])
    with open(os.path.join(out, "pairs.csv"), "w", newline="") as f:
        cw = csv.writer(f)
        cw.writerow(["pair", "arbs", "net_usd", "share"])
        for k, n, v, s in share_table(rows, lambda x: x["pair"]):
            cw.writerow([k, n, round(v, 2), round(s, 4)])
    with open(os.path.join(out, "gaps.csv"), "w", newline="") as f:
        cw = csv.writer(f)
        cw.writerow(["pool", "block", "tx_index", "swap_usd", "blocks_to_first_arb"])
        for (p, b, i, u), g in zip(r["bigs"], r["gaps"]):
            cw.writerow([p, b, i, round(u, 2), "" if g is None else g])
    with open(os.path.join(out, "flash.csv"), "w", newline="") as f:
        cw = csv.writer(f)
        cw.writerow(["tx", "block", "source", "emitter", "in_arb_tx"])
        for x in r["flashes"]:
            cw.writerow([x["tx"], x["block"], FLASH_TOPICS[x["topic0"]], x["address"], x["tx"] in r["arb_tx"]])


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--days", type=float, default=1.0)
    ap.add_argument("--end-block", type=int, default=0, help="0 = head")
    ap.add_argument("--out-dir", default="results/72-hyperevm-arb")
    ap.add_argument("--rps", type=float, default=0.6, help="public node: ~30-40 requests/min (OBSERVED)")
    ap.add_argument("--stride", type=int, default=2_000, help="one header per N blocks (timestamps)")
    ap.add_argument("--run-len", type=int, default=200, help="consecutive headers per run (small vs big blocks)")
    ap.add_argument("--big-usd", type=float, default=5_000)
    ap.add_argument("--gap-window", type=int, default=50)
    ap.add_argument("--top-bots", type=int, default=10)
    a = ap.parse_args()
    t0 = time.time()
    r = run(a)
    lines = report(r, a)
    out = os.path.join(a.out_dir, f"{time.strftime('%Y-%m-%d', time.gmtime())}_{a.days:g}d")
    write(out, r, lines)
    print("\n".join(lines))
    say(f"\nwritten: {out}/report.txt + arbs.csv bots.csv venues.csv pairs.csv gaps.csv flash.csv  ({(time.time() - t0) / 60:.0f} min)")


if __name__ == "__main__":
    main()
