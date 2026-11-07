#!/usr/bin/env python3
"""
L2 arbitrage scanner: what cyclic DEX arbitrage REALLY happened on an L2 (Base, Arbitrum, ...),
who took it, what it cost them, and how much is in LONG-TAIL pools (new / small tokens).

  PASS 1  every Swap log in the period (HyperSync) - Uniswap V2 + forks, Solidly/Aerodrome V2,
          Uniswap V3 + Slipstream + Algebra + PancakeSwap V3, Uniswap V4, Balancer V2 + V3 (Vault),
          DODO V2 (DVM/DSP/DPP), Curve (stableswap, -ng, crypto v2, tricrypto/twocrypto-ng),
          Maverick V2. Txs with >= 2 pools are kept.
          Balancer + DODO logs carry the token addresses themselves (no lookup needed).
  PASS 2  pool tokens, only for pools used in multi-pool txs (fast; cached in <out-dir>/_cache/):
          Uniswap V4 ids  -> PositionManager.poolKeys(id) via Multicall3 (pools without a PositionManager
                             position: optional slow history scan with --v4-scan)
          all other pools -> Multicall3 eth_call: token0()/token1() · Curve coins(i) · Maverick tokenA()/tokenB()
  PASS 3  pool age (optional, --age, slow: history scan), only pools in LONG-TAIL arbs
  ARB     per tx: the trader's net change per token over all its swaps.
          Arbitrage = >= 2 pools, NO token negative, and a profit in a token the trader PAID first
          (the cycle start). A normal trade A->B has -A, so it is never counted.
          Profit in a token first RECEIVED (fee-on-transfer leaks) is ignored.
  COST    arb tx gas + L1 fee, and ALL other txs the top bots sent in the period (failed or empty
          probes = spam) -> bot P&L = arb profit - everything it spent.
  SPLIT   major-token arbs vs LONG-TAIL (any token outside the --majors most-traded tokens),
          pool age at the time of the arb, DEX type, bots, leader share, est. capture for a new bot.

Labels:  OBSERVED swaps, amounts, gas, L1 fee, bots.  ESTIMATED USD (DefiLlama price now),
         "est. you" (average of bots #2-#10).  Not seen: arbs that also use CEX legs, sandwiches
         (2 txs), JIT liquidity, Curve TokenExchangeUnderlying (meta-pool underlying),
         Balancer V3 ERC4626 buffer wrap/unwrap legs, DODO V1, Maverick V1.

Needs: ENVIO_API_TOKEN (HyperSync) + any RPC for the block search and a few latest eth_calls
       (<CHAIN>_RPC_URL, RPC_PUBLIC_ONLY=1 = publicnode, or ALCHEMY_KEY).
Run:   python3 tools/l2_arb_scan.py --chains base --days 1
Out:   results/06-l2-arbitrage/<chain>_<start>_<N>d/  report.txt arbs.csv bots.csv tokens.csv
"""
import argparse
import csv
import datetime as dt
import glob
import gzip
import json
import os
import pickle
import statistics
import sys
import time
import urllib.request
from collections import Counter, defaultdict

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liq_survey_multi as m  # noqa: E402  (RPC, block search, constants)
from liq_stage1 import HyperSync, LLAMA, LLAMA_CHAIN  # noqa: E402

# ---------------------------------------------------------------- topics (keccak-verified)
T_V2_SWAP = "0xd78ad95fa46c994b6551d0da85fc275fe613ce37657fb8d5e3d130840159d822"    # Uniswap V2 + forks, Solidly V1
T_AERO_SWAP = "0xb3e2773606abfd36b5bd91394b3a54d1398336c65005baf7bf7a05efeffaf75b"  # Aerodrome / Velodrome V2
T_V3_SWAP = "0xc42079f94a6350d7e6235f29174924f928cc2ac818eb64fed8004e115fbcca67"    # Uni V3, Slipstream, Algebra
T_PCS_SWAP = "0x19b47279256b2a23a1665c810c8d55a1758940ee09377d4f8d26497a3577dc83"   # PancakeSwap V3
T_V4_SWAP = "0x40e9cecb9f5f1f1c5b9c97dec2917b7ee92e57ba5563708daca94dd84ad7112f"    # Uniswap V4 PoolManager
T_BAL2_SWAP = "0x2170c741c41531aec20e7c107c24eecfdd15e69c9bb0a8dd37b1840b9e0b207b"  # Balancer V2 Vault Swap(b32,a,a,u,u)
T_BAL3_SWAP = "0x0874b2d545cb271cdbda4e093020c452328b24af12382ed62c4d00f5c26709db"  # Balancer V3 Vault Swap(a,a,a,u,u,u,u)
T_DODO_SWAP = "0xc2c0245e056d5fb095f04cd6373bc770802ebd1e6c918eb78fdef843cdb37b0f"  # DODO V2 DODOSwap(a,a,u,u,a,a)
T_CRV_SWAP = "0x8b3e96f2b889fa771c53c981b40daf005f63f637f1869f707052d15a3dd97140"   # Curve stableswap(-ng) (a,i128,u,i128,u)
T_CRV2_SWAP = "0xb2e76ae99761dc136e598d4a629bb347eccb9532a5f8bbd72e18467c3c34cc98"  # Curve crypto v2 (a,u,u,u,u)
T_CRVNG_SWAP = "0x143f1f8e861fbdeddd5b46e844b7d3ac7b86a122f36e8c463859ee6811b1f29c" # Curve tri/twocrypto-ng (a,u,u,u,u,u,u)
T_MAV2_SWAP = "0x103ed084e94a44c8f5f6ba8e3011507c41063177e29949083c439777d8d63f60"  # Maverick V2 PoolSwap(a,a,(u,b,b,i32),u,u)
SWAPS = {T_V2_SWAP: "v2", T_AERO_SWAP: "aero", T_V3_SWAP: "v3", T_PCS_SWAP: "pcs", T_V4_SWAP: "v4",
         T_BAL2_SWAP: "bal2", T_BAL3_SWAP: "bal3", T_DODO_SWAP: "dodo",
         T_CRV_SWAP: "curve", T_CRV2_SWAP: "curve", T_CRVNG_SWAP: "curve", T_MAV2_SWAP: "mav"}

T_PAIR_V2 = "0x0d3648bd0f6ba80134a33ba9275ac585d9d315f0ad8355cddefde31afa28d0e9"       # PairCreated(a,a,a,u)
T_PAIR_SOLIDLY = "0xc4805696c66d7cf352fc1d6bb633ad5ee82f6cb577c453024b6e0eb8306c6fc9"  # PairCreated(a,a,bool,a,u)
T_POOL_V3 = "0x783cca1c0412dd0d695e784568c96da2e9c22ff989357a2e8b1d9b2b4e6b7118"       # PoolCreated(a,a,u24,i24,a)
T_POOL_AERO = "0x2128d88d14c80cb081c1252a5acff7a264671bf199ce226b53788fb26065005e"     # PoolCreated(a,a,bool,a,u)
T_POOL_CL = "0xab0d57f0df537bb25e80245ef7748fa62353808c54d6e528a9dd20887aed9ac2"       # PoolCreated(a,a,i24,a)
T_POOL_ALGEBRA = "0x91ccaa7a278130b65168c3a0c8d3bcae84cf5e43704342bd3ec0b59e59c036db"  # Pool(a,a,a)
T_V4_INIT = "0xdd466e674ea557f56295e2d0218a125ea4b4f0f6f3307b95f85e6110838d6438"       # Initialize(...)
# where the pool address sits in the data words of each creation event
CREATION = {T_PAIR_V2: 0, T_PAIR_SOLIDLY: 1, T_POOL_V3: 1, T_POOL_AERO: 0, T_POOL_CL: 0, T_POOL_ALGEBRA: 0}

SEL_TOKEN0, SEL_TOKEN1 = "0x0dfe1681", "0xd21220a7"       # token0(), token1()
SEL_TOKEN_A, SEL_TOKEN_B = "0x0fc63d10", "0x5f64b55b"     # Maverick V2 tokenA(), tokenB()
SEL_COINS_U, SEL_COINS_I = "0xc6610657", "0x23746eb8"     # Curve coins(uint256), old pools coins(int128)
SEL_AGGREGATE3 = "0x82ad56cb"                             # Multicall3 aggregate3((address,bool,bytes)[])
MULTICALL3 = "0xca11bde05977b3631167028862be2a173976ca11"  # same address on every EVM chain
SEL_POOLKEYS = "0x86b6be7d"                               # V4 PositionManager poolKeys(bytes25)
V4_POSITION_MANAGER = {                                   # developers.uniswap.org v4 deployments
    "ethereum": "0xbd216513d74c8cf14cf4747e6aaa6420ff64ee9e",
    "base": "0x7c5f5a4bbd8fd63184577525326123b519429bdc",
    "arbitrum": "0xd88f38f930b7952f2db2432cb002e7abbf3dd869",
    "optimism": "0x3c3ea4b57a46241e54610e5f022e5c45859a1017",
    "polygon": "0x1ec2ebf4f37e7363fdfe3551602425af0b3ceef9",
    "bsc": "0x7a4a5c919ae2541aed11041a1aeee68f1287f95b",
    "avalanche": "0xb74b1f14d2754acfcbbe1a221023a5cf50ab8acd",
    "unichain": "0x4529a01c7a0410167c5740c487a8de60232617bf"}
ZERO = "0x" + "0" * 40
WRAPPED_NATIVE = {"base": "0x4200000000000000000000000000000000000006",
                  "optimism": "0x4200000000000000000000000000000000000006",
                  "arbitrum": "0x82af49447d8a07e3bd95bd0d56f35241523fbab1",
                  "ethereum": "0xc02aaa39b223fe8d0a0e5c4f27ead9083c756cc2"}


def addr_topic(t):
    return ("0x" + t[-40:]).lower() if t else None


def addr_word(w):
    return "0x" + f"{w:064x}"[-40:]


def signed(v):
    return v - (1 << 256) if v >= 1 << 255 else v


# ======================================================================== decoding (pure)
def pool_key(lg):
    """V4 pools live inside the PoolManager: key = 'v4:<id>'. Balancer V2: 'bal2:<poolId>' (all in the Vault).
    Balancer V3: the pool address (topic1). Everything else: the emitter address."""
    t0 = (lg.get("topic0") or "").lower()
    if t0 == T_V4_SWAP:
        return "v4:" + (lg.get("topic1") or "").lower()
    if t0 == T_BAL2_SWAP:
        return "bal2:" + (lg.get("topic1") or "").lower()
    if t0 == T_BAL3_SWAP:
        return addr_topic(lg.get("topic1")) or ""
    return (lg.get("address") or "").lower()


def swap_amounts(lg):
    """(kind, legs): legs = ((ref, received), ...) = how much of each token the POOL received
    (negative = pool paid out). ref = int -> index into the pool's token list (looked up later),
    ref = str -> the token address itself (Balancer, DODO)."""
    t0 = (lg.get("topic0") or "").lower()
    kind = SWAPS.get(t0)
    w = m.words(lg.get("data") or "0x")
    if kind in ("v2", "aero"):            # amount0In, amount1In, amount0Out, amount1Out
        if len(w) < 4:
            return None
        return kind, ((0, w[0] - w[2]), (1, w[1] - w[3]))
    if kind in ("v3", "pcs"):             # amount0, amount1 signed, pool perspective
        if len(w) < 2:
            return None
        return kind, ((0, signed(w[0])), (1, signed(w[1])))
    if kind == "v4":                      # amount0, amount1 = the SWAPPER's delta (code, not the doc comment)
        if len(w) < 2:
            return None
        return kind, ((0, -signed(w[0])), (1, -signed(w[1])))
    if kind in ("bal2", "bal3"):          # tokenIn = topic2, tokenOut = topic3; data amountIn, amountOut, ...
        if len(w) < 2 or not (lg.get("topic2") and lg.get("topic3")):
            return None
        return kind, ((addr_topic(lg["topic2"]), w[0]), (addr_topic(lg["topic3"]), -w[1]))
    if kind == "dodo":                    # fromToken, toToken, fromAmount, toAmount, trader, receiver
        if len(w) < 4:
            return None
        return kind, ((addr_word(w[0]), w[2]), (addr_word(w[1]), -w[3]))
    if kind == "curve":                   # sold_id, tokens_sold, bought_id, tokens_bought (, fee, price_scale)
        if len(w) < 4 or signed(w[0]) < 0 or signed(w[2]) < 0 or w[0] > 15 or w[2] > 15:
            return None
        return kind, ((w[0], w[1]), (w[2], -w[3]))
    if kind == "mav":                     # sender, recipient, (amount, tokenAIn, exactOutput, tickLimit), in, out
        if len(w) < 8:
            return None
        i, o = (0, 1) if w[3] else (1, 0)
        return kind, ((i, w[6]), (o, -w[7]))
    return None


def needs_lookup(legs):
    """True if some leg refers to a token by index (pool tokens must be known)."""
    return any(isinstance(ref, int) for ref, _ in legs)


def ptoks(entry):
    """pool registry entry (token0, token1[, token2 ...], created_block) -> the tokens."""
    return entry[:-1]


def creation_entry(lg):
    """Pool creation log -> (pool_key, token0, token1) or None."""
    t0 = (lg.get("topic0") or "").lower()
    if t0 == T_V4_INIT:
        if not (lg.get("topic1") and lg.get("topic2") and lg.get("topic3")):
            return None
        return "v4:" + lg["topic1"].lower(), addr_topic(lg["topic2"]), addr_topic(lg["topic3"])
    if t0 not in CREATION or not (lg.get("topic1") and lg.get("topic2")):
        return None
    w = m.words(lg.get("data") or "0x")
    i = CREATION[t0]
    if len(w) <= i:
        return None
    return addr_word(w[i]), addr_topic(lg["topic1"]), addr_topic(lg["topic2"])


def detect_arb(swaps, pools, native, wrapped):
    """swaps: [(log_index, pool_key, kind, legs)] of one tx (legs: see swap_amounts).
    pools: key -> (token0, token1[, ...], created_block|None), needed only for pools with index legs.
    Returns dict(profit={token: amount}, tokens=set, pools=[...], kinds=[...], leak={...}) or None.
    Raises KeyError if a pool (or a Curve coin index) is unknown (caller resolves it first)."""
    if len(swaps) < 2 or len({s[1] for s in swaps}) < 2:
        return None
    delta, first, toks = defaultdict(int), {}, set()
    for _, key, _, legs in sorted(swaps, key=lambda s: s[0]):
        for ref, recv in legs:
            if isinstance(ref, int):
                pt = ptoks(pools[key])
                if ref >= len(pt) or pt[ref] is None:
                    raise KeyError(f"{key} coin {ref}")
                tok = pt[ref]
            else:
                tok = ref
            if tok == native:            # V4 native ETH == wrapped ETH for netting
                tok = wrapped
            toks.add(tok)
            trader = -recv
            if trader == 0:
                continue
            first.setdefault(tok, "paid" if trader < 0 else "recv")
            delta[tok] += trader
    if any(v < 0 for v in delta.values()):
        return None
    profit = {t: v for t, v in delta.items() if v > 0 and first.get(t) == "paid"}
    leak = {t: v for t, v in delta.items() if v > 0 and first.get(t) == "recv"}
    if not profit:
        return None
    order = sorted(swaps, key=lambda s: s[0])
    return dict(profit=profit, leak=leak, tokens=toks, pools=[s[1] for s in order],
                kinds=sorted({s[2] for s in swaps}))


def classify(tokens, majors):
    return "major" if tokens <= majors else "long-tail"


def age_bucket(days):
    if days is None:
        return "unknown"
    for lim, name in ((1, "< 1 day"), (7, "1-7 days"), (30, "7-30 days")):
        if days < lim:
            return name
    return "> 30 days"


def summarize(rows, days):
    """rows: dicts with bot, net_usd. -> totals, bots, leader share, est. capture (avg of #2-#10), per 30 days."""
    scale = 30 / max(days, 1e-9)
    by = defaultdict(float)
    for r in rows:
        by[r["bot"]] += r["net_usd"]
    ranked = sorted(by.values(), reverse=True)
    pos = [v for v in ranked if v > 0]
    tot = sum(r["net_usd"] for r in rows)
    rest = ranked[1:10]
    return dict(n=len(rows), net=tot, net_30d=tot * scale, bots=len(by),
                leader=(pos[0] / sum(pos)) if pos else None,
                est_you_30d=(sum(rest) / len(rest) * scale) if rest else 0.0,
                median=statistics.median(r["net_usd"] for r in rows) if rows else None)


# ======================================================================== data collection
def fetch_swaps(hs, start, end, say):
    """PASS 1. Returns (multi-swap txs {hash: tx}, swap counts per pool, info) where
    info = dict(kind={key: kind}, maxidx={key: highest token index used}, tokens=Counter of explicit tokens)."""
    q = {"logs": [{"topics": [list(SWAPS)]}],
         "field_selection": {"log": ["block_number", "log_index", "transaction_hash", "address", "topic0", "topic1",
                                     "topic2", "topic3",
                                     "data"],
                             "transaction": ["hash", "from", "to", "transaction_index", "gas_used",
                                             "effective_gas_price", "l1_fee", "status"],
                             "block": ["number", "timestamp"]}}
    keep, counts, n = {}, Counter(), 0
    info = dict(kind={}, maxidx={}, tokens=Counter())
    for bt in hs.all(q, start, end, "swaps"):
        ts = {m.ih(b["number"]): m.ih(b.get("timestamp") or 0) for b in bt.get("blocks") or []}
        txs = {t["hash"].lower(): t for t in bt.get("transactions") or []}
        by_tx = defaultdict(list)
        for lg in bt.get("logs") or []:
            a = swap_amounts(lg)
            if a is None:
                continue
            key = pool_key(lg)
            if not key:
                continue
            counts[key] += 1
            n += 1
            info["kind"].setdefault(key, a[0])
            for ref, _ in a[1]:
                if isinstance(ref, int):
                    info["maxidx"][key] = max(info["maxidx"].get(key, 1), ref)
                else:
                    info["tokens"][ref] += 1
            by_tx[lg["transaction_hash"].lower()].append((m.ih(lg["log_index"]), key, a[0], a[1],
                                                          m.ih(lg["block_number"])))
        for h, sw in by_tx.items():
            if len(sw) < 2 or len({s[1] for s in sw}) < 2:
                continue
            t = txs.get(h, {})
            blk = sw[0][4]
            keep[h] = dict(tx=h, block=blk, ts=ts.get(blk, 0), txi=m.ih(t.get("transaction_index") or 0),
                           eoa=(t.get("from") or "").lower(), bot=(t.get("to") or "").lower(),
                           cost_wei=m.ih(t.get("gas_used") or 0) * m.ih(t.get("effective_gas_price") or 0)
                           + m.ih(t.get("l1_fee") or 0),
                           swaps=[s[:4] for s in sw])
    kinds = Counter(info["kind"][k] for k in counts)
    say(f"   {n:,} swaps, {len(counts):,} pools ({', '.join(f'{k} {v:,}' for k, v in kinds.most_common())}), "
        f"{len(keep):,} txs with >= 2 pools")
    return keep, counts, info


def merge_pass1(parts):
    """PASS 1 results of disjoint block ranges -> one (txs, counts, info). Pure: tested."""
    txs, counts = {}, Counter()
    info = dict(kind={}, maxidx={}, tokens=Counter())
    for k, c, i in parts:
        txs.update(k)
        counts.update(c)
        for key, kind in i["kind"].items():
            info["kind"].setdefault(key, kind)
        for key, v in i["maxidx"].items():
            info["maxidx"][key] = max(info["maxidx"].get(key, 1), v)
        info["tokens"].update(i["tokens"])
    return txs, counts, info


def fetch_swaps_resumable(hs, start, end, say, cdir, chain, piece=3600):
    """PASS 1 in pieces of `piece` blocks (3600 = 2 h on Base); each finished piece is saved, so a run that dies
    (Mac asleep, network reset: 2026-10-30 calm-day run stopped at 10 %) resumes at the first missing piece."""
    os.makedirs(cdir, exist_ok=True)
    parts, done = [], 0
    for lo in range(start, end + 1, piece):
        hi = min(lo + piece - 1, end)
        path = os.path.join(cdir, f"{chain}_part_{lo}_{hi}.pkl.gz")
        if os.path.exists(path):
            with gzip.open(path, "rb") as fh:
                parts.append(pickle.load(fh))
            done += 1
            continue
        say(f"   piece {lo:,}..{hi:,} ({(lo - start) // piece + 1} of {(end - start) // piece + 1})")
        part = fetch_swaps(hs, lo, hi, say)
        with gzip.open(path + ".tmp", "wb") as fh:
            pickle.dump(part, fh)
        os.replace(path + ".tmp", path)  # a piece file exists only when complete
        parts.append(part)
    if done:
        say(f"   resumed: {done} pieces from the cache")
    txs, counts, info = merge_pass1(parts)
    kinds = Counter(info["kind"][k] for k in counts)
    say(f"   TOTAL PASS 1: {sum(counts.values()):,} swaps, {len(counts):,} pools "
        f"({', '.join(f'{k} {v:,}' for k, v in kinds.most_common())}), {len(txs):,} txs with >= 2 pools")
    return txs, counts, info


def chunks(xs, n):
    xs = list(xs)
    return [xs[i:i + n] for i in range(0, len(xs), n)]


def resolve_v4_by_call(rpc, ids, pools, pm, max_calls, say, batch=300):
    """V4 ids -> (currency0, currency1, None) from PositionManager.poolKeys(first 25 bytes of the id).
    Only pools that ever had a PositionManager position are there (tickSpacing 0 = not set)."""
    ids = sorted(k for k in ids if k not in pools)
    ok = calls = 0
    for part in chunks(ids, batch):
        if calls >= max_calls:
            break
        flat = [(pm, SEL_POOLKEYS + k[3:].removeprefix("0x")[:50].ljust(64, "0")) for k in part]
        calls += 1
        try:
            res = mc_decode(rpc.call("eth_call", [{"to": MULTICALL3, "data": mc_encode(flat)}, "latest"]))
        except Exception:
            continue
        if len(res) != len(part):
            continue
        for k, (success, ret) in zip(part, res):
            if not success or len(ret) < 160:
                continue
            w = [int.from_bytes(ret[i:i + 32], "big") for i in range(0, 160, 32)]
            if w[3] == 0:                              # tickSpacing 0 -> key not stored
                continue
            pools[k] = (addr_word(w[0]), addr_word(w[1]), None)
            ok += 1
    say(f"   v4: {ok:,} of {len(ids):,} pool ids found in the PositionManager ({calls} eth_calls)")


def fetch_v4_pools(hs, end, ids, pools, say):
    """SLOW fallback (--v4-scan): V4 ids -> tokens + created block from Initialize events (one history scan)."""
    ids = sorted(k for k in ids if k not in pools)
    found = 0
    for part in chunks(ids, 5000) if ids else []:
        q = {"logs": [{"topics": [[T_V4_INIT], [k[3:] for k in part]]}],
             "field_selection": {"log": ["block_number", "topic0", "topic1", "topic2", "topic3", "data"]}}
        for bt in hs.all(q, 0, end, "v4 pools"):
            for lg in bt.get("logs") or []:
                e = creation_entry(lg)
                if e and e[0] not in pools:
                    pools[e[0]] = (e[1], e[2], m.ih(lg["block_number"]))
                    found += 1
    say(f"   v4: {found:,} of {len(ids):,} pool ids found")


def fetch_ages(hs, end, tokens, want, pools, say):
    """Creation block of the pools in `want`, from creation events filtered by token (topic1 or topic2)."""
    want = {k for k in want if k in pools and pools[k][-1] is None}
    found = 0
    for part in chunks(sorted(tokens), 300):
        topic = ["0x" + t[2:].rjust(64, "0") for t in part]
        q = {"logs": [{"topics": [list(CREATION), topic]}, {"topics": [list(CREATION), [], topic]}],
             "field_selection": {"log": ["block_number", "topic0", "topic1", "topic2", "topic3", "data"]}}
        for bt in hs.all(q, 0, end, "pool age"):
            for lg in bt.get("logs") or []:
                e = creation_entry(lg)
                if e and e[0] in want and pools[e[0]][-1] is None:
                    pools[e[0]] = (*ptoks(pools[e[0]]), m.ih(lg["block_number"]))
                    found += 1
    say(f"   pool age: {found:,} of {len(want):,} long-tail pools dated")


def mc_encode(calls):
    """Multicall3 aggregate3 calldata for [(target, calldata_hex)], allowFailure = true."""
    heads, tails, pos = [], [], 32 * len(calls)
    for to, cd in calls:
        b = bytes.fromhex(cd[2:] if cd.startswith("0x") else cd)
        pad = b + b"\0" * (-len(b) % 32)
        t = (int(to, 16).to_bytes(32, "big") + (1).to_bytes(32, "big") + (96).to_bytes(32, "big")
             + len(b).to_bytes(32, "big") + pad)
        heads.append(pos.to_bytes(32, "big"))
        tails.append(t)
        pos += len(t)
    body = (32).to_bytes(32, "big") + len(calls).to_bytes(32, "big") + b"".join(heads) + b"".join(tails)
    return SEL_AGGREGATE3 + body.hex()


def mc_decode(hexdata):
    """aggregate3 return data -> [(success, return_bytes)]."""
    b = bytes.fromhex(hexdata[2:] if hexdata.startswith("0x") else hexdata)
    u = lambda i: int.from_bytes(b[i:i + 32], "big")  # noqa: E731
    arr = u(0)
    n = u(arr)
    out = []
    for j in range(n):
        t = arr + 32 + u(arr + 32 + 32 * j)
        ok, off = u(t), u(t + 32)
        ln = u(t + off)
        out.append((bool(ok), b[t + off + 32: t + off + 32 + ln]))
    return out


def plan_calls(k, kind, maxidx, curve_sel=SEL_COINS_U):
    """The token lookups one pool needs, in token order."""
    if kind == "curve":
        return [curve_sel + f"{i:064x}" for i in range(maxidx.get(k, 1) + 1)]
    if kind == "mav":
        return [SEL_TOKEN_A, SEL_TOKEN_B]
    return [SEL_TOKEN0, SEL_TOKEN1]


def resolve_by_call(rpc, keys, pools, max_calls, say, info=None, batch=300):
    """Pool tokens by eth_call (Multicall3, `batch` sub-calls per eth_call) for every pool not yet known.
    Not possible for V4 ids / Balancer V2 ids (those come from events). Curve pools whose coins(uint256)
    fails are retried with the old coins(int128). max_calls caps the number of eth_calls."""
    kind = (info or {}).get("kind", {})
    maxidx = (info or {}).get("maxidx", {})
    todo = [k for k in keys if k not in pools and not k.startswith(("v4:", "bal2:"))]
    calls, ok = 0, 0

    def run(pool_list, sel):
        nonlocal calls, ok
        failed = []
        group, n = [], 0
        groups = []
        for k in pool_list:
            pc = plan_calls(k, kind.get(k), maxidx, sel)
            if n + len(pc) > batch and group:
                groups.append(group)
                group, n = [], 0
            group.append((k, pc))
            n += len(pc)
        if group:
            groups.append(group)
        for gi, g in enumerate(groups):
            if calls >= max_calls:
                failed += [k for k, _ in g]
                continue
            flat = [(k, cd) for k, pc in g for cd in pc]
            calls += 1
            try:
                res = mc_decode(rpc.call("eth_call", [{"to": MULTICALL3, "data": mc_encode(flat)}, "latest"]))
            except Exception:
                res = None
            if not res or len(res) != len(flat):
                failed += [k for k, _ in g]
                continue
            i = 0
            for k, pc in g:
                toks = []
                for success, ret in res[i:i + len(pc)]:
                    toks.append(addr_word(int.from_bytes(ret[:32], "big")) if success and len(ret) >= 32 else None)
                i += len(pc)
                if all(toks):
                    pools[k] = (*toks, None)
                    ok += 1
                else:
                    failed.append(k)
            if gi and gi % 20 == 0:
                say(f"   multicall {gi}/{len(groups)}")
        return failed

    failed = run(todo, SEL_COINS_U)
    old_curve = [k for k in failed if kind.get(k) == "curve"]
    if old_curve:
        run(old_curve, SEL_COINS_I)
    say(f"   eth_call (multicall) resolved {ok:,} of {len(todo):,} pools ({calls} eth_calls, budget {max_calls})")


def load_cache(path):
    try:
        with open(path) as f:
            return {k: tuple(v) for k, v in json.load(f).items()}
    except Exception:
        return {}


def save_cache(path, pools):
    try:
        os.makedirs(os.path.dirname(path), exist_ok=True)
        with open(path + ".tmp", "w") as f:
            json.dump({k: list(v) for k, v in pools.items()}, f)
        os.replace(path + ".tmp", path)
    except Exception as e:
        print(f"   (cache not saved: {e})")


def llama_prices(chain, tokens, native_id):
    """Current USD price, decimals and symbol per token (DefiLlama). Missing tokens are absent."""
    out, ch = {}, LLAMA_CHAIN.get(chain, chain)
    keys = [f"{ch}:{t}" for t in sorted(tokens)]
    for i in range(0, len(keys), 60):
        url = f"{LLAMA}/prices/current/{','.join(keys[i:i + 60])}"
        for attempt in range(3):
            try:
                with urllib.request.urlopen(urllib.request.Request(url, headers=m.UA), timeout=30) as r:
                    data = json.load(r).get("coins", {})
                break
            except Exception:
                data = {}
                time.sleep(2 * (attempt + 1))
        for k, v in data.items():
            if v.get("price") is not None and v.get("decimals") is not None:
                out[k.split(":", 1)[1].lower()] = (float(v["price"]), int(v["decimals"]), v.get("symbol") or "?")
    nat = m.simple_prices([native_id]).get(native_id)
    return out, nat


def bot_spend(hs, bots, start, end, say):
    """Every tx sent to the given bot contracts: count, failed, total cost (native wei)."""
    if not bots:
        return {}
    q = {"transactions": [{"to": sorted(bots)}],
         "field_selection": {"transaction": ["hash", "to", "status", "gas_used", "effective_gas_price", "l1_fee"]}}
    out = defaultdict(lambda: [0, 0, 0])  # txs, failed, cost wei
    # bots spam many txs per block: > 1 MB per 200 blocks on Base (2026-10-22) -> allow tiny ranges
    for bt in hs.all(q, start, end, "bot txs", min_span=5):
        for t in bt.get("transactions") or []:
            b = (t.get("to") or "").lower()
            if b not in bots:
                continue
            x = out[b]
            x[0] += 1
            x[1] += 1 if m.ih(t.get("status", 1)) != 1 else 0
            x[2] += m.ih(t.get("gas_used") or 0) * m.ih(t.get("effective_gas_price") or 0) + m.ih(t.get("l1_fee") or 0)
    return out


# ======================================================================== main
def scan_chain(chain, a, t0, t1, say):
    url = m.rpc_url(chain, a.key)
    rpc = m.RPC(url, a.rps)
    hs = HyperSync(chain, a.envio_token, rps=a.hs_rps)
    native_id = m.CHAINS[chain][2]
    wrapped = WRAPPED_NATIVE.get(chain, ZERO)
    # PASS 1 is the slow part (Base, 1 day: 100 min, 2.3M swaps): cached on disk, --reuse-last loads it
    cdir = os.path.join(a.out_dir, "_cache")
    old = [p for p in sorted(glob.glob(os.path.join(cdir, f"{chain}_pass1_*.pkl.gz")), key=os.path.getmtime)
           if time.time() - os.path.getmtime(p) < 3 * 86400]   # never reuse data older than 3 days
    if a.reuse_last and old:
        with gzip.open(old[-1], "rb") as fh:
            c = pickle.load(fh)
        start, end, days, txs, counts, info = c["start"], c["end"], c["days"], c["txs"], c["counts"], c["info"]
        say(f"[{chain}] PASS 1 from cache {old[-1]}: blocks {start:,} .. {end:,} ({days:.2f} days), {len(txs):,} multi-pool txs")
    else:
        say(f"[{chain}] finding the block range (about 50 RPC calls, ~10 s) ...")
        latest = m.ih(rpc.call("eth_blockNumber", []))
        head = rpc.call("eth_getBlockByNumber", [m.hx(latest), False])
        now = m.ih(head["timestamp"])
        start = m.block_at(rpc, t0, m.FIRST_EVM_BLOCK.get(chain, 0), latest)
        end = m.block_at(rpc, min(t1, now), start, latest)
        days = (min(t1, now) - t0) / 86400
        say(f"[{chain}] blocks {start:,} .. {end:,}  ({days:.2f} days)")
        say(f"[{chain}] PASS 1: swaps")
        txs, counts, info = fetch_swaps_resumable(hs, start, end, say, cdir, chain)
        path = os.path.join(cdir, f"{chain}_pass1_{start}_{end}.pkl.gz")
        with gzip.open(path, "wb") as fh:
            pickle.dump(dict(start=start, end=end, days=days, txs=txs, counts=counts, info=info), fh)
        for f in glob.glob(os.path.join(cdir, f"{chain}_part_*.pkl.gz")):
            os.remove(f)  # the full PASS 1 file replaces the pieces
        say(f"   saved {path} (rerun with --reuse-last to skip PASS 1)")
    needed = {s[1] for t in txs.values() for s in t["swaps"] if needs_lookup(s[3])}
    say(f"[{chain}] PASS 2: pool tokens for {len(needed):,} pools")
    cache_path = os.path.join(a.out_dir, "_cache", f"{chain}_pools.json")
    cache = load_cache(cache_path)
    pools = {k: v for k, v in cache.items() if k in needed}
    say(f"   cache: {len(pools):,} known")
    v4ids = {k for k in needed if k.startswith("v4:") and k not in pools}
    if v4ids and chain in V4_POSITION_MANAGER:
        resolve_v4_by_call(rpc, v4ids, pools, V4_POSITION_MANAGER[chain], a.max_calls, say)
    if a.v4_scan and any(k not in pools for k in v4ids):
        fetch_v4_pools(hs, end, v4ids, pools, say)
    resolve_by_call(rpc, sorted(needed, key=lambda k: -counts[k]), pools, a.max_calls, say, info)
    cache.update(pools)
    save_cache(cache_path, cache)

    # majors = the most-swapped tokens of the period (+ wrapped native, always)
    tok_count = Counter(info["tokens"])         # Balancer / DODO legs name their tokens
    for k, n in counts.items():
        if k in pools:
            for tk in ptoks(pools[k]):
                tok_count[tk] += n
    if ZERO in tok_count:                       # V4 native ETH counts as wrapped ETH
        tok_count[wrapped] += tok_count.pop(ZERO)
    majors = {t for t, _ in tok_count.most_common(a.majors)} | {wrapped}

    arbs, skipped, leaks = [], 0, 0
    for t in txs.values():
        try:
            r = detect_arb(t["swaps"], pools, ZERO, wrapped)
        except KeyError:
            skipped += 1
            continue
        if r is None:
            continue
        if r["leak"]:
            leaks += 1
        arbs.append(dict(t, **r))
    say(f"[{chain}] {len(arbs):,} arbitrage txs  ({skipped:,} multi-pool txs skipped: unknown pool)")

    if a.age:
        lt = [x for x in arbs if classify(x["tokens"], majors) == "long-tail"]
        lt_pools = {k for x in lt for k in x["pools"]}
        lt_toks = {tk for x in lt for tk in x["tokens"] - majors}
        say(f"[{chain}] PASS 3: age of {len(lt_pools):,} pools in long-tail arbs")
        fetch_ages(hs, end, lt_toks, lt_pools, pools, say)
        cache.update(pools)
        save_cache(cache_path, cache)

    prices, nat_px = llama_prices(chain, {tk for x in arbs for tk in x["profit"]} | majors, native_id)
    if not nat_px:
        sys.exit(f"no {native_id} price")
    blk_s = days * 86400 / max(end - start, 1)  # measured average block time of the period
    unpriced = 0
    for x in arbs:
        usd, ok = 0.0, True
        for tk, amt in x["profit"].items():
            p = prices.get(tk)
            if not p:
                ok = False
                continue
            usd += amt / 10 ** p[1] * p[0]
        x["profit_usd"] = usd if ok else None
        unpriced += 0 if ok else 1
        x["cost_usd"] = x["cost_wei"] / 1e18 * nat_px
        x["net_usd"] = (usd - x["cost_usd"]) if ok else None
        x["cls"] = classify(x["tokens"], majors)
        ages = [(x["block"] - pools[k][-1]) * blk_s / 86400 for k in x["pools"] if pools.get(k) and pools[k][-1] is not None]
        x["age_days"] = min(ages) if ages else None
        x["age"] = age_bucket(x["age_days"])
        x["dex"] = "+".join(x["kinds"])
        x["syms"] = ",".join(sorted(prices.get(tk, (0, 0, tk[:8]))[2] for tk in x["tokens"]))
    priced = [x for x in arbs if x["net_usd"] is not None and x["profit_usd"] < a.max_usd]
    huge = [x for x in arbs if x["net_usd"] is not None and x["profit_usd"] >= a.max_usd]

    # bot P&L including ALL their txs (spam / failed probes)
    by_bot = defaultdict(float)
    for x in priced:
        by_bot[x["bot"]] += x["net_usd"]
    top = [b for b, _ in sorted(by_bot.items(), key=lambda kv: -kv[1])[: a.top_bots]]
    say(f"[{chain}] PASS 4: all txs of the top {len(top)} bots (spam / failed probes)")
    try:
        spend = bot_spend(hs, set(top), start, end, say)
    except Exception as e:  # the VALIDITY VIEW does not need it: report without the spam cost
        say(f"   ⚠ spam cost NOT measured ({str(e)[:80]}): P&L after spam unknown, VALIDITY VIEW still valid")
        spend = None
    return dict(chain=chain, days=days, start=start, end=end, arbs=arbs, priced=priced, huge=huge,
                skipped=skipped, leaks=leaks, unpriced=unpriced, majors=majors, prices=prices, nat_px=nat_px,
                spend=spend, n_multi=len(txs), n_pools=len(counts), hs_calls=hs.calls, rpc_calls=rpc.calls)


def report(r, a, say):
    d, P = r["days"], r["priced"]
    say("=" * 110)
    say(f"L2 ARBITRAGE SCAN  {r['chain']}  blocks {r['start']:,}..{r['end']:,}  ({d:.2f} days)   "
        f"realized cyclic arbitrage, OBSERVED on-chain")
    say("=" * 110)
    say(f"multi-pool txs {r['n_multi']:,} · arbitrage txs {len(r['arbs']):,} · skipped (unknown pool) {r['skipped']:,} · "
        f"profit token without price {r['unpriced']:,} · ignored fee-on-transfer leaks in {r['leaks']:,}")
    if r["huge"]:
        say(f"set aside: {len(r['huge'])} arbs with profit >= ${a.max_usd:,.0f} (check by hand: exploit / mispriced token?)")
    tot = summarize(P, d)
    gross = sum(x["profit_usd"] for x in P)
    gas = sum(x["cost_usd"] for x in P)
    say(f"\nTOTAL  gross ${gross:,.0f}  - arb tx gas ${gas:,.0f}  = net ${tot['net']:,.0f}  "
        f"(${tot['net_30d']:,.0f} / 30 days, all bots)   median arb ${tot['median'] or 0:,.2f}")

    say("\nMAJOR vs LONG-TAIL  (long-tail = touches a token outside the "
        f"{len(r['majors'])} most-traded tokens)")
    say(f"   {'class':10} {'arbs':>7} {'net $':>10} {'net $/30d':>11} {'bots':>5} {'leader':>7} {'est. you $/30d':>15} {'median $':>9}")
    for cls in ("major", "long-tail"):
        s = summarize([x for x in P if x["cls"] == cls], d)
        say(f"   {cls:10} {s['n']:7,d} {s['net']:10,.0f} {s['net_30d']:11,.0f} {s['bots']:5d} "
            f"{fmt_pct(s['leader']):>7} {s['est_you_30d']:15,.0f} {s['median'] or 0:9,.2f}")

    say("\nLONG-TAIL BY POOL AGE (youngest pool in the arb)")
    say(f"   {'age':10} {'arbs':>7} {'net $/30d':>11} {'bots':>5} {'leader':>7} {'est. you $/30d':>15}")
    lt = [x for x in P if x["cls"] == "long-tail"]
    for b in ("< 1 day", "1-7 days", "7-30 days", "> 30 days", "unknown"):
        s = summarize([x for x in lt if x["age"] == b], d)
        if s["n"]:
            say(f"   {b:10} {s['n']:7,d} {s['net_30d']:11,.0f} {s['bots']:5d} {fmt_pct(s['leader']):>7} {s['est_you_30d']:15,.0f}")

    say("\nBY DEX MIX")
    mix = defaultdict(list)
    for x in P:
        mix[x["dex"]].append(x)
    for k, xs in sorted(mix.items(), key=lambda kv: -sum(x["net_usd"] for x in kv[1]))[:8]:
        s = summarize(xs, d)
        say(f"   {k:18} {s['n']:7,d} arbs  net ${s['net_30d']:10,.0f}/30d  bots {s['bots']:4d}  leader {fmt_pct(s['leader'])}")

    say("\nTOP LONG-TAIL TOKENS (by arb net $)")
    tok = defaultdict(list)
    for x in lt:
        for t in x["tokens"] - r["majors"]:
            tok[t].append(x)
    say(f"   {'token':44} {'sym':10} {'arbs':>6} {'net $/30d':>10} {'bots':>5} {'leader':>7}")
    for t, xs in sorted(tok.items(), key=lambda kv: -sum(x["net_usd"] for x in kv[1]))[:15]:
        s = summarize(xs, d)
        sym = r["prices"].get(t, (0, 0, "?"))[2]
        say(f"   {t:44} {sym[:10]:10} {s['n']:6d} {s['net_30d']:10,.0f} {s['bots']:5d} {fmt_pct(s['leader']):>7}")

    say("\nTOP BOTS  (P&L includes ALL txs they sent in the period: failed and empty probes = spam)")
    say(f"   {'bot contract':44} {'arbs':>6} {'arb net $':>10} {'all txs':>8} {'failed':>7} {'spam $':>8} {'P&L $':>10} {'LT %':>5}")
    by = defaultdict(list)
    for x in P:
        by[x["bot"]].append(x)
    arb_tx = {x["tx"] for x in P}
    rows, total_pnl = [], 0.0
    for b, xs in sorted(by.items(), key=lambda kv: -sum(x["net_usd"] for x in kv[1]))[: a.top_bots]:
        net = sum(x["net_usd"] for x in xs)
        sp = (r["spend"] or {}).get(b)
        if sp:
            all_cost = sp[2] / 1e18 * r["nat_px"]
            spam = max(all_cost - sum(x["cost_usd"] for x in xs if x["tx"] in arb_tx), 0.0)
        else:
            spam = None
        pnl = net - (spam or 0.0)
        total_pnl += pnl
        ltp = sum(x["net_usd"] for x in xs if x["cls"] == "long-tail") / net if net > 0 else 0
        rows.append(dict(bot=b, arbs=len(xs), arb_net_usd=round(net, 2), txs=sp[0] if sp else None,
                         failed=sp[1] if sp else None, spam_usd=None if spam is None else round(spam, 2),
                         pnl_usd=round(pnl, 2), long_tail_share=round(ltp, 3)))
        say(f"   {b:44} {len(xs):6d} {net:10,.0f} {sp[0] if sp else '-':>8} {sp[1] if sp else '-':>7} "
            f"{'-' if spam is None else f'{spam:,.0f}':>8} {pnl:10,.0f} {100 * ltp:4.0f}%")
    if r["spend"] is None:
        say("   top bots P&L after spam: NOT MEASURED (spam query failed)")
    else:
        say(f"   top {len(rows)} bots P&L after spam: ${total_pnl:,.0f} (${total_pnl * 30 / max(d, 1e-9):,.0f} / 30 days)")
    arb_net = sum(x["arb_net_usd"] for x in rows)
    # M3 (docs/STRATEGY.md): a Base validity tx that loses is never included -> pays no gas -> no spam cost
    say(f"   VALIDITY VIEW (M3): same arbs with $0 for lost attempts: ${arb_net:,.0f} (${arb_net * 30 / max(d, 1e-9):,.0f} / 30 days)"
        + (" (spam cost not measured)" if r["spend"] is None else f" vs ${total_pnl * 30 / max(d, 1e-9):,.0f} after spam")
        + f" - top {len(rows)} bots together, before any validity fee")
    say(f"""
net $      = profit tokens x DefiLlama price now - gas + L1 fee of the arb tx   [ESTIMATED USD, OBSERVED amounts]
P&L $      = arb net - cost of every OTHER tx the bot sent (failed or no-arb probes)     [OBSERVED cost]
est. you   = average of bots #2-#10 of that class [ESTIMATED heuristic]
leader     = share of positive net taken by the #1 bot
Only realized, single-tx, on-chain cycles are seen (no CEX legs). DEXes: Uni V2/V3/V4 + forks, Aerodrome,
Slipstream, Algebra, PancakeSwap V3, Balancer V2/V3, DODO V2, Curve, Maverick V2. Pool age: Uni/Aero/V4 only.
RPC calls {r['rpc_calls']:,} · HyperSync requests {r['hs_calls']:,}""")
    return rows


def fmt_pct(x):
    return "-" if x is None else f"{100 * x:.0f}%"


def write(out_dir, r, bots, lines):
    os.makedirs(out_dir, exist_ok=True)
    cols = ["tx", "block", "ts", "txi", "bot", "eoa", "cls", "age", "age_days", "dex", "syms", "profit_usd",
            "cost_usd", "net_usd"]
    with open(os.path.join(out_dir, "arbs.csv"), "w", newline="") as f:
        w = csv.DictWriter(f, fieldnames=cols + ["tokens", "pools", "profit_raw"], extrasaction="ignore")
        w.writeheader()
        for x in r["arbs"]:
            w.writerow(dict({k: x.get(k) for k in cols}, tokens=" ".join(sorted(x["tokens"])),
                            pools=" ".join(x["pools"]), profit_raw=json.dumps({k: str(v) for k, v in x["profit"].items()})))
    if bots:
        with open(os.path.join(out_dir, "bots.csv"), "w", newline="") as f:
            w = csv.DictWriter(f, fieldnames=list(bots[0]))
            w.writeheader()
            w.writerows(bots)
    tok = defaultdict(lambda: [0, 0.0, set()])
    for x in r["priced"]:
        for t in x["tokens"]:
            v = tok[t]
            v[0] += 1
            v[1] += x["net_usd"]
            v[2].add(x["bot"])
    with open(os.path.join(out_dir, "tokens.csv"), "w", newline="") as f:
        w = csv.writer(f)
        w.writerow(["token", "symbol", "major", "arbs", "net_usd", "bots"])
        for t, (n, net, bs) in sorted(tok.items(), key=lambda kv: -kv[1][1]):
            w.writerow([t, r["prices"].get(t, (0, 0, "?"))[2], t in r["majors"], n, round(net, 2), len(bs)])
    with open(os.path.join(out_dir, "report.txt"), "w") as f:
        f.write("\n".join(lines) + "\n")
    print(f"\nsaved in {out_dir}/: report.txt arbs.csv bots.csv tokens.csv")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--chains", default="base")
    ap.add_argument("--days", type=float, default=1, help="how many days back from --end (default 1)")
    ap.add_argument("--end", help="YYYY-MM-DD (UTC, default now)")
    ap.add_argument("--majors", type=int, default=12, help="the N most-swapped tokens count as 'major'")
    ap.add_argument("--top-bots", type=int, default=25, help="bots whose ALL txs are fetched for spam cost")
    ap.add_argument("--max-calls", type=int, default=2000, help="eth_call budget (each = one multicall of ~150 pools)")
    ap.add_argument("--age", action="store_true", help="also look up pool age (slow: scans history)")
    ap.add_argument("--v4-scan", action="store_true",
                    help="V4 pools not in the PositionManager: scan Initialize history (slow)")
    ap.add_argument("--max-usd", type=float, default=50_000, help="single arbs above this are set aside for review")
    ap.add_argument("--rps", type=float, default=15)
    ap.add_argument("--hs-rps", type=float, default=3)
    ap.add_argument("--key", default=os.environ.get("ALCHEMY_KEY"))
    ap.add_argument("--envio-token", default=os.environ.get("ENVIO_API_TOKEN"))
    ap.add_argument("--out-dir", default=os.path.join("results", "06-l2-arbitrage"))
    ap.add_argument("--reuse-last", action="store_true", help="load PASS 1 (swaps) from the newest cache of the chain")
    a = ap.parse_args()
    if not a.envio_token:
        sys.exit("need ENVIO_API_TOKEN")
    # 2026-11-08: any RPC works for the block search + latest eth_calls (env URL, RPC_PUBLIC_ONLY=1 publicnode, Alchemy)
    missing = [c for c in a.chains.split(",") if c.strip() and not m.rpc_url(c.strip(), a.key)]
    if missing:
        sys.exit(f"no RPC for {missing}: set <CHAIN>_RPC_URL, RPC_PUBLIC_ONLY=1 or ALCHEMY_KEY")
    t1 = int(dt.datetime.fromisoformat(a.end).replace(tzinfo=dt.timezone.utc).timestamp()) if a.end else int(time.time())
    t0 = int(t1 - a.days * 86400)
    for chain in [c.strip() for c in a.chains.split(",") if c.strip()]:
        if chain not in m.CHAINS:
            sys.exit(f"unknown chain {chain}")
        lines = []

        def say(s=""):
            print(s, flush=True)
            lines.append(s)

        r = scan_chain(chain, a, t0, t1, say)
        bots = report(r, a, say)
        day = dt.datetime.fromtimestamp(t0, dt.timezone.utc).strftime("%Y-%m-%d")
        write(os.path.join(a.out_dir, f"{chain}_{day}_{a.days:g}d"), r, bots, lines)


if __name__ == "__main__":
    main()
