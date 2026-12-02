#!/usr/bin/env python3
"""
F1 long tail - UNTAKEN vault <-> DEX gaps: how often does a vault share trade on a DEX away from the vault's own
exact rate, how much NET could one flash-loan arb take, and HOW MANY BLOCKS does the gap stay open?

rate_arb_scan.py (M4) measured REALIZED arbs on 5 big venues (sDAI, sUSDS, ...). This study looks at EVERY
ERC-4626 vault that has a DEX pool against its own asset, including small ones big bots may not index, and
measures the gaps from the pools' own price events - taken or not.

  the arb (one tx, flash loan, nothing held):
    BUY   DEX share cheap:  flash asset -> buy shares on the DEX -> vault.redeem -> repay      (rate = previewRedeem)
    SELL  DEX share rich:   flash asset -> vault.deposit -> sell shares on the DEX -> repay    (rate = previewDeposit)

Method (no topic scans: works on free public RPCs that only allow address-filtered logs)
  1 pools  : enumerate Aerodrome V2 + every Slipstream factory (allPools(i)); token0/token1 by Multicall3
  2 vaults : every pool token with asset() != 0 AND previewRedeem(1 unit) > 0 (EXACT, latest block)
             + --vaults seeds + (if ENVIO_API_TOKEN) emitters of ERC-4626 Deposit/Withdraw in the window
  3 pairs  : vault <-> asset() pools = the enumerated ones + getPool/getPair on UniV2, UniV3, PancakeV3,
             Aerodrome, Slipstream (every fee tier / tick spacing)
  4 events : the window's logs of THOSE pools only: V3-style Swap (sqrtPrice + in-range liquidity after the swap)
             and V2 / Aerodrome Sync (reserves) -> one price state per event (OBSERVED)
  5 rates  : previewRedeem / previewDeposit of every vault every --rate-every blocks (archive Multicall3),
             linear in between; a sample-to-sample move > --jump-bps marks the interval UNSURE (losses,
             donations) -> those gaps are reported apart, never in the NET totals
  6 size   : per state and direction, the input that maximises profit (golden section on a concave curve):
             V3 = constant in-range liquidity (no tick crossing -> ESTIMATED), V2 = x*y=k, Aerodrome
             stable = x^3*y + y^3*x (the pool's own curve, float)
  7 episode: consecutive states of one pool + direction with NET > --min-net. duration = blocks until a state
             with no profit (closed) or the window end (open). Reported per episode:
               first  = NET at the first state (a same-block backrunner's prize: a fee war, R9)
               slow   = NET still there --react-blocks after the start (what a free-RPC bot could get)
NET = gross (asset units x DefiLlama price now, ESTIMATED) - --gas-usd (ASSUMED) - flash fee (--flash-fee-bps).

Not checked (say it in every report): withdraw limits (maxRedeem: e.g. a MetaMorpho vault whose markets are
fully borrowed), tick crossings, liquidity changes without a swap (Mint/Burn), Uniswap V4 pools, multi-hop
routes (vault -> other token). The top rows MUST be checked by hand before any code.

Run:   python3 tools/vault_gap_scan.py --days 30
       python3 tools/vault_gap_scan.py --days 1 --max-pools 2000      # quick look
Needs: an archive RPC with address-filtered eth_getLogs (default: ALCHEMY_KEY, else base-rpc.publicnode.com).
       ENVIO_API_TOKEN optional (finds vaults that trade only on Uniswap pools).
Writes results/46-vault-gaps/: report.txt, vaults.csv, episodes.csv (+ pools_cache.json for reruns).
"""
import argparse
import csv
import json
import math
import os
import statistics
import sys
import time
from collections import Counter, defaultdict

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liq_survey_multi as m  # noqa: E402
import l2_arb_scan as l2  # noqa: E402

OUT_DIR = "results/46-vault-gaps"
BLOCK_SECONDS = 2          # Base block time (EXACT, OP stack)
LLAMA = os.environ.get("LLAMA_COINS_URL", "https://coins.llama.fi")

# selectors / topics = keccak of the signature (pinned in test_vault_gap_scan.py)
SEL_ASSET = "0x38d52e0f"            # asset()
SEL_DECIMALS = "0x313ce567"         # decimals()
SEL_SYMBOL = "0x95d89b41"           # symbol()
SEL_TOKEN0 = "0x0dfe1681"           # token0()
SEL_TOKEN1 = "0xd21220a7"           # token1()
SEL_FEE = "0xddca3f43"              # fee()   V3 / Slipstream / PancakeV3: pips (1e-6)
SEL_STABLE = "0x22be3de1"           # stable()  Aerodrome V2
SEL_FACTORY = "0xc45a0155"          # factory()
SEL_PREVIEW_REDEEM = "0x4cdad506"   # previewRedeem(uint256)
SEL_PREVIEW_DEPOSIT = "0xef8b30f7"  # previewDeposit(uint256)
SEL_ALL_POOLS_LEN = "0xefde4e64"    # allPoolsLength()
SEL_ALL_POOLS = "0x41d1de97"        # allPools(uint256)
SEL_GETPOOL_U24 = "0x1698ee82"      # getPool(address,address,uint24)  UniV3, PancakeV3
SEL_GETPOOL_I24 = "0x28af8d0b"      # getPool(address,address,int24)   Slipstream
SEL_GETPOOL_BOOL = "0x79bc57d5"     # getPool(address,address,bool)    Aerodrome V2
SEL_GETPAIR = "0xe6a43905"          # getPair(address,address)         UniV2
SEL_GETFEE = "0xcc56b2c5"           # getFee(address,bool)  Aerodrome PoolFactory: bps (1e-4)

T_V3_SWAP = "0xc42079f94a6350d7e6235f29174924f928cc2ac818eb64fed8004e115fbcca67"   # Swap(a,a,i256,i256,u160,u128,i24)
T_PCS_SWAP = "0x19b47279256b2a23a1665c810c8d55a1758940ee09377d4f8d26497a3577dc83"  # + (u128,u128) PancakeV3
T_V2_SYNC = "0x1c411e9a96e071241c2f21f7726b17ae89e3cab4c78be50e062b03a9fffbbad1"   # Sync(uint112,uint112)
T_AERO_SYNC = "0xcf2aa50876cdfbb541206f89af0ee78d44a2abf8d328e37fa4917f982149848a"  # Sync(uint256,uint256)
T_4626_DEPOSIT = "0xdcbc1c05240f31ff3ad067ef1ee35ce4997762752e3a095284754544f4c709d7"
T_4626_WITHDRAW = "0xfbde797d201c681b91056529119e0b02407c7bb96a4a2c75c01fc9667232c8db"
PRICE_TOPICS = [T_V3_SWAP, T_PCS_SWAP, T_V2_SYNC, T_AERO_SYNC]

# Base factories. Source of each: config/base.json quoters -> factory() on-chain (2026-12-02), or the protocol's
# docs; every run checks code + a WETH/USDC lookup before it uses a factory (check_factories).
AERO_V2 = "0x420dd381b31aef6683db6b902084cb0ffece40da"        # config/base.json aerodrome_pool_factory
SLIPSTREAM = ["0x5e7bb104d84c7cb9b682aac2f3d509f5f406809a",   # slipstream_quoter.factory()
              "0xade65c38cd4849adba595a4323a8c7ddfe89716a",   # slipstream_caps_quoter.factory()
              "0xf8f2eb4940cfe7d13603dddd87f123820fc061ef"]   # slipstream_g3_quoter.factory()
UNIV3 = "0x33128a8fc17869897dce68ed026d694621f6fdfd"          # univ3_quoter_v2.factory()
UNIV2 = "0x8909dc15e40173ff4699343b6eb8132c65e18ec6"          # docs.uniswap.org v2 Base deployments
PCSV3 = "0x0bfbcf9fa4f9c56b0f40a671ad40e0805a091865"          # PancakeSwap v3 docs (same on every chain)
V3_FEES = [100, 500, 3000, 10000]
PCS_FEES = [100, 500, 2500, 10000]
CL_SPACINGS = [1, 10, 50, 100, 200, 2000]
UNIV2_FEE_BPS = 30          # UniV2 fee (EXACT for Uniswap's own factory)
WETH = "0x4200000000000000000000000000000000000006"
USDC = "0x833589fcd6edb6e08f4c7c32d4f71b54bda02913"


# ======================================================================== pure helpers
def w32(x):
    if isinstance(x, str):
        return f"{int(x, 16):064x}"
    return f"{x % (1 << 256):064x}"


def ret_addr(ret):
    if not ret or len(ret) < 32:
        return None
    v = int.from_bytes(ret[:32], "big")
    if v == 0 or v >= 1 << 160:
        return None
    return "0x" + f"{v:040x}"


def ret_uint(ret):
    return int.from_bytes(ret[:32], "big") if ret and len(ret) >= 32 else None


def ret_symbol(ret):
    """ABI string (or bytes32) -> text; '?' if unreadable."""
    try:
        if len(ret) >= 96 and int.from_bytes(ret[:32], "big") == 32:
            n = int.from_bytes(ret[32:64], "big")
            return ret[64:64 + n].decode("utf-8", "replace") or "?"
        if len(ret) == 32:
            return ret.rstrip(b"\0").decode("utf-8", "replace") or "?"
    except Exception:
        pass
    return "?"


def decode_state(lg):
    """Price event -> (kind, state) or None. V3-style: ('v3', (sqrtPrice float, liquidity)); V2 / Aerodrome Sync:
    ('res', (reserve0, reserve1)). The state is the pool's state AFTER the event (OBSERVED).
    Accepts both log shapes: eth_getLogs ('topics' list) and HyperSync ('topic0')."""
    t0 = (lg.get("topic0") or (lg.get("topics") or [""])[0] or "").lower()
    w = m.words(lg.get("data") or "0x")
    if t0 in (T_V3_SWAP, T_PCS_SWAP):
        if len(w) < 4:
            return None
        sqrt_x96, liq = w[2], w[3]
        if sqrt_x96 == 0:
            return None
        return "v3", (sqrt_x96 / 2 ** 96, float(liq))
    if t0 in (T_V2_SYNC, T_AERO_SYNC):
        if len(w) < 2:
            return None
        return "res", (float(w[0]), float(w[1]))
    return None


# ------------------------------------------------------------------ swap curves (raw units, floats = ESTIMATED)
def v3_out(s, liq, fee, amount_in, zero_for_one):
    """Constant in-range liquidity (no tick crossing). s = sqrt(price raw token1/token0), fee as a fraction."""
    a = amount_in * (1 - fee)
    if a <= 0 or liq <= 0:
        return 0.0
    if zero_for_one:                      # token0 in -> token1 out, price down
        s2 = liq * s / (liq + a * s)
        return liq * (s - s2)
    s2 = s + a / liq                      # token1 in -> token0 out, price up
    return liq * (1 / s - 1 / s2)


def v2_out(r_in, r_out, fee, amount_in):
    a = amount_in * (1 - fee)
    if a <= 0 or r_in <= 0 or r_out <= 0:
        return 0.0
    return a * r_out / (r_in + a)


def _stable_k(x, y):
    return x * y * (x * x + y * y)


def stable_out(r_in, r_out, dec_in, dec_out, fee, amount_in):
    """Aerodrome / Velodrome stable pool: x^3*y + y^3*x = k on amounts scaled to 18 decimals (Pool.sol _k / _get_y),
    solved by bisection in floats. Returns raw units of the out token."""
    a = amount_in * (1 - fee)
    if a <= 0 or r_in <= 0 or r_out <= 0:
        return 0.0
    x, y = r_in / 10 ** dec_in, r_out / 10 ** dec_out
    k = _stable_k(x, y)
    x2 = x + a / 10 ** dec_in
    lo, hi = 0.0, y
    for _ in range(64):
        mid = (lo + hi) / 2
        if _stable_k(x2, mid) < k:
            lo = mid
        else:
            hi = mid
    return (y - hi) * 10 ** dec_out


def golden_max(f, hi, iters=80):
    """argmax, max of a unimodal (concave) f on [0, hi]."""
    if hi <= 0:
        return 0.0, 0.0
    g = (math.sqrt(5) - 1) / 2
    a, b = 0.0, hi
    c, d = b - g * (b - a), a + g * (b - a)
    fc, fd = f(c), f(d)
    for _ in range(iters):
        if fc < fd:
            a, c, fc = c, d, fd
            d = a + g * (b - a)
            fd = f(d)
        else:
            b, d, fd = d, c, fc
            c = b - g * (b - a)
            fc = f(c)
    x = (a + b) / 2
    return x, f(x)


def best_arb(pool, state, r_redeem, r_deposit):
    """Best profit (raw asset units) per direction at one pool state.
    pool: dict(kind 'v3' | 'v2' | 'stable', fee (fraction), share_is0 (bool), dec_share, dec_asset).
    r_redeem  = assets you get per raw share when redeeming (previewRedeem), None = redeem not possible.
    r_deposit = assets you pay per raw share when depositing (1 / previewDeposit rate), None = not possible.
    Returns {'buy': (size, profit), 'sell': (size, profit)} (profit <= 0 -> no arb)."""
    kind, fee, s0 = pool["kind"], pool["fee"], pool["share_is0"]
    out = {}

    def dex(amount_in, asset_in):
        """DEX swap: asset_in True = asset -> share."""
        if kind == "v3":
            s, liq = state
            # token0 in <=> zero_for_one. asset is token0 when the share is token1.
            zfo = (not s0) if asset_in else s0
            return v3_out(s, liq, fee, amount_in, zfo)
        r0, r1 = state
        r_share, r_asset = (r0, r1) if s0 else (r1, r0)
        if kind == "v2":
            return v2_out(r_asset, r_share, fee, amount_in) if asset_in else v2_out(r_share, r_asset, fee, amount_in)
        if asset_in:
            return stable_out(r_asset, r_share, pool["dec_asset"], pool["dec_share"], fee, amount_in)
        return stable_out(r_share, r_asset, pool["dec_share"], pool["dec_asset"], fee, amount_in)

    # size bound: V3 = input that would move sqrt price 4x (far past any sane optimum): token1 in ~ L*s,
    # token0 in ~ L/s. V2 / stable = the input side's reserve
    if kind == "v3":
        s, liq = state
        bound_asset = liq * s * 4 if s0 else liq / s * 4      # asset = token1 when the share is token0
        bound_share = liq / s * 4 if s0 else liq * s * 4
    else:
        r0, r1 = state
        bound_share, bound_asset = (r0, r1) if s0 else (r1, r0)

    # pre-filter (exact for the marginal trade): no arb unless the gap beats the fee
    p = dex_price(pool, state)
    if r_redeem and not p < r_redeem * (1 - fee):
        r_redeem = None
        out["buy"] = (0.0, 0.0)
    if r_deposit and not p * (1 - fee) > r_deposit:
        r_deposit = None
        out["sell"] = (0.0, 0.0)

    if r_redeem:
        size, prof = golden_max(lambda a: dex(a, True) * r_redeem - a, bound_asset)
        out["buy"] = (size, prof)
    if r_deposit:
        # spend a assets -> a / r_deposit shares -> sell them on the DEX
        size, prof = golden_max(lambda a: dex(a / r_deposit, False) - a, bound_share * r_deposit)
        out["sell"] = (size, prof)
    return out


def dex_price(pool, state):
    """Marginal DEX price: assets per raw share (fees excluded) - for the report only."""
    s0 = pool["share_is0"]
    if pool["kind"] == "v3":
        p = state[0] ** 2               # token1 per token0
        return p if s0 else 1 / p
    r0, r1 = state
    r_share, r_asset = (r0, r1) if s0 else (r1, r0)
    if pool["kind"] == "v2":
        return r_asset / r_share
    # stable: dy/dx of x^3y + y^3x at the scaled point, back to raw units
    x, y = r_share / 10 ** pool["dec_share"], r_asset / 10 ** pool["dec_asset"]
    dydx = (3 * x * x * y + y ** 3) / (x ** 3 + 3 * x * y * y)
    return dydx * 10 ** pool["dec_asset"] / 10 ** pool["dec_share"]


# ------------------------------------------------------------------ rates over time
def interp_rate(samples, block, jump_bps):
    """samples: sorted [(block, rate or None)]. Linear between the two samples around `block`.
    Returns (rate or None, unsure). unsure = the two samples differ by > jump_bps (or one is missing)."""
    if not samples:
        return None, True
    if block <= samples[0][0]:
        return samples[0][1], samples[0][1] is None
    if block >= samples[-1][0]:
        return samples[-1][1], samples[-1][1] is None
    lo, hi = 0, len(samples) - 1
    while hi - lo > 1:
        mid = (lo + hi) // 2
        if samples[mid][0] <= block:
            lo = mid
        else:
            hi = mid
    (b0, r0), (b1, r1) = samples[lo], samples[hi]
    if r0 is None or r1 is None:
        return (r0 or r1), True
    unsure = abs(r1 / r0 - 1) * 1e4 > jump_bps
    t = (block - b0) / (b1 - b0) if b1 > b0 else 0.0
    return r0 + (r1 - r0) * t, unsure


# ------------------------------------------------------------------ episodes
def episodes(states, net_fn, end_block, min_net, react):
    """states: [(block, log_index, state)] sorted. net_fn(block, state) -> (net_usd, unsure).
    An episode = consecutive states with net > min_net. Returns dicts with start, close (None = open at end),
    duration (blocks), first, max, slow (= net of the state alive at start + react, 0 if closed before), unsure."""
    out, cur = [], None
    for i, (blk, _li, st) in enumerate(states):
        net, unsure = net_fn(blk, st)
        if net > min_net:
            if cur is None:
                cur = dict(start=blk, first=net, max=net, unsure=unsure, path=[(blk, net)])
            else:
                cur["max"] = max(cur["max"], net)
                cur["unsure"] = cur["unsure"] or unsure
                cur["path"].append((blk, net))
        elif cur is not None:
            out.append(_close(cur, blk, react))
            cur = None
    if cur is not None:
        out.append(_close(cur, None, react, end_block))
    return out


def _close(cur, close_block, react, end_block=None):
    last = close_block if close_block is not None else end_block + 1
    target = cur["start"] + react
    slow = 0.0
    if last > target:                         # still open `react` blocks after the start
        for blk, net in cur["path"]:          # the state alive at `target` = the last one at or before it
            if blk <= target:
                slow = net
            else:
                break
    path = cur.pop("path")
    return dict(cur, close=close_block, duration=last - cur["start"], slow=slow, states=len(path))


def quantiles(xs):
    if not xs:
        return 0.0, 0.0, 0.0
    xs = sorted(xs)
    q = lambda p: xs[min(len(xs) - 1, int(p * len(xs)))]  # noqa: E731
    return q(0.10), statistics.median(xs), q(0.90)


def verdict(slow_month):
    """CLAUDE.md section 6 PRIORITY rule on the slow (free-RPC) NET per month."""
    if slow_month >= 2000:
        return "FOCUS (>= $2k/month)"
    if slow_month >= 500:
        return "cheap add-on ($500-2k/month)"
    return "no extra work (< $500/month)"


# ======================================================================== chain access
class Chain:
    def __init__(self, rpc, say, batch=400):
        self.rpc, self.say, self.batch, self.calls = rpc, say, batch, 0

    def multicall(self, calls, block="latest"):
        """[(to, calldata)] -> [(ok, bytes)] in order; batches of self.batch; a failed batch is split in two."""
        out = []
        for i in range(0, len(calls), self.batch):
            out.extend(self._mc(calls[i:i + self.batch], block))
        return out

    def _mc(self, part, block):
        self.calls += 1
        try:
            res = l2.mc_decode(self.rpc.call("eth_call", [{"to": l2.MULTICALL3, "data": l2.mc_encode(part)},
                                                          block if isinstance(block, str) else hex(block)]))
            if len(res) == len(part):
                return res
        except Exception as e:
            if len(part) == 1:
                return [(False, b"")]
            if "execution reverted" not in str(e) and "out of gas" not in str(e).lower() and len(part) <= 8:
                raise
        half = len(part) // 2
        return self._mc(part[:half], block) + self._mc(part[half:], block)

    def logs(self, addresses, topics, start, end, span=50_000, per_call=10):
        """Address-filtered eth_getLogs over [start, end]: `per_call` addresses per request (publicnode allows 10,
        2026-12-02; an 'addresses' limit error halves it), the block window shrinks on provider limits and grows
        back (never above a window that failed)."""
        out, addrs, gi = [], sorted(addresses), 0
        while gi < len(addrs):
            group, frm, size, ceiling, last = addrs[gi:gi + per_call], start, span, span, time.time()
            mark = len(out)
            while frm <= end:
                to = min(frm + size - 1, end)
                try:
                    res = self.rpc.call("eth_getLogs", [{"address": group, "fromBlock": hex(frm), "toBlock": hex(to),
                                                         "topics": [topics]}])
                except (m.RPCError, RuntimeError) as e:
                    if "addresses" in str(e).lower() and len(group) > 1:
                        per_call = max(len(group) // 2, 1)
                        group = addrs[gi:gi + per_call]
                        del out[mark:]            # restart this group from the window start: no gaps, no duplicates
                        frm = start
                        self.say(f"   logs: provider address limit -> {per_call} addresses per request")
                        continue
                    if size <= 50:
                        raise
                    ceiling = max(size // 2, 50)
                    size = ceiling
                    self.say(f"   logs: window -> {size:,} blocks ({str(e)[:60]})")
                    continue
                out.extend(res)
                frm = to + 1
                if len(res) < 2000:
                    size = min(size * 2, ceiling)
                if time.time() - last > 15:
                    last = time.time()
                    self.say(f"   logs: pools {gi + 1}-{gi + len(group)} of {len(addrs)}, "
                             f"{100 * (frm - start) / max(end - start, 1):.0f}%  ({len(out):,} events)")
            gi += len(group)
        return out


def check_factories(ch):
    """Each factory must have code and return a pool for WETH/USDC; a factory that fails is dropped (said)."""
    W, U = w32(WETH), w32(USDC)
    probes = [("univ3", UNIV3, SEL_GETPOOL_U24 + W + U + w32(500)),
              ("pcsv3", PCSV3, SEL_GETPOOL_U24 + W + U + w32(500)),
              ("univ2", UNIV2, SEL_GETPAIR + W + U),
              ("aero", AERO_V2, SEL_GETPOOL_BOOL + W + U + w32(0))]
    probes += [(f"cl{i}", f, SEL_ALL_POOLS_LEN) for i, f in enumerate(SLIPSTREAM)]
    res = ch.multicall([(to, cd) for _, to, cd in probes])
    ok = {}
    for (name, to, _), (success, ret) in zip(probes, res):
        good = success and (ret_addr(ret) if not name.startswith("cl") else (ret_uint(ret) or 0) > 0)
        ok[name] = bool(good)
        if not good:
            ch.say(f"   factory {name} {to}: check FAILED -> not used")
    return ok


def enumerate_pools(ch, ok, max_pools):
    """Aerodrome V2 + Slipstream pools: {pool: dict(kind, factory)} (newest first when capped)."""
    facs = [("aero", AERO_V2)] + [(f"cl{i}", f) for i, f in enumerate(SLIPSTREAM)]
    facs = [(n, f) for n, f in facs if ok.get(n)]
    lens = ch.multicall([(f, SEL_ALL_POOLS_LEN) for _, f in facs])
    pools = {}
    for (name, f), (success, ret) in zip(facs, lens):
        n = ret_uint(ret) if success else 0
        idx = list(range(n - 1, -1, -1))[:max_pools] if max_pools else list(range(n))
        res = ch.multicall([(f, SEL_ALL_POOLS + w32(i)) for i in idx])
        got = 0
        for success2, r in res:
            a = ret_addr(r) if success2 else None
            if a:
                pools[a] = dict(kind="aero" if name == "aero" else "cl", factory=f)
                got += 1
        ch.say(f"   {name} {f}: {n:,} pools, read {got:,}")
    return pools


def pool_tokens(ch, pools):
    todo = [p for p in pools if "token0" not in pools[p]]
    calls = [(p, s) for p in todo for s in (SEL_TOKEN0, SEL_TOKEN1)]
    res = ch.multicall(calls)
    for i, p in enumerate(todo):
        (ok0, r0), (ok1, r1) = res[2 * i], res[2 * i + 1]
        pools[p]["token0"] = ret_addr(r0) if ok0 else None
        pools[p]["token1"] = ret_addr(r1) if ok1 else None


def find_vaults(ch, tokens, extra):
    """Tokens that are ERC-4626 vaults: asset() != 0 and previewRedeem(1 share unit) > 0 at the latest block.
    Returns {vault: dict(asset, dec_share, dec_asset, symbol)}."""
    toks = sorted(set(t for t in tokens if t) | set(extra))
    res = ch.multicall([(t, SEL_ASSET) for t in toks])
    cand = {t: ret_addr(r) for t, (ok_, r) in zip(toks, res) if ok_ and ret_addr(r)}
    ch.say(f"   asset() answered on {len(cand):,} of {len(toks):,} tokens")
    if not cand:
        return {}
    keys = sorted(cand)
    allt = sorted(set(keys) | set(cand.values()))
    dres = ch.multicall([(t, SEL_DECIMALS) for t in allt])
    dec = {t: ret_uint(r) for t, (ok_, r) in zip(allt, dres) if ok_ and ret_uint(r) is not None and ret_uint(r) <= 36}
    keys = [v for v in keys if v in dec and cand[v] in dec]
    pres = ch.multicall([(v, SEL_PREVIEW_REDEEM + w32(10 ** dec[v])) for v in keys])
    sres = ch.multicall([(v, SEL_SYMBOL) for v in keys] + [(cand[v], SEL_SYMBOL) for v in keys])
    vaults = {}
    for i, v in enumerate(keys):
        ok_, r = pres[i]
        if not (ok_ and (ret_uint(r) or 0) > 0):
            continue
        sv, sa = sres[i], sres[len(keys) + i]
        vaults[v] = dict(asset=cand[v], dec_share=dec[v], dec_asset=dec[cand[v]],
                         symbol=ret_symbol(sv[1]) if sv[0] else "?", asset_symbol=ret_symbol(sa[1]) if sa[0] else "?")
    return vaults


def lookup_pairs(ch, vaults, ok):
    """getPool / getPair for every vault <-> asset on every checked factory. Returns {pool: dict(kind, factory)}."""
    calls, meta = [], []
    for v, info in vaults.items():
        a, b = sorted([v, info["asset"]])
        A, B = w32(a), w32(b)
        if ok.get("univ3"):
            for f in V3_FEES:
                calls.append((UNIV3, SEL_GETPOOL_U24 + A + B + w32(f)))
                meta.append(("v3", UNIV3))
        if ok.get("pcsv3"):
            for f in PCS_FEES:
                calls.append((PCSV3, SEL_GETPOOL_U24 + A + B + w32(f)))
                meta.append(("pcs", PCSV3))
        if ok.get("univ2"):
            calls.append((UNIV2, SEL_GETPAIR + A + B))
            meta.append(("univ2", UNIV2))
        if ok.get("aero"):
            for st in (0, 1):
                calls.append((AERO_V2, SEL_GETPOOL_BOOL + A + B + w32(st)))
                meta.append(("aero", AERO_V2))
        for i, fac in enumerate(SLIPSTREAM):
            if ok.get(f"cl{i}"):
                for sp in CL_SPACINGS:
                    calls.append((fac, SEL_GETPOOL_I24 + A + B + w32(sp)))
                    meta.append(("cl", fac))
    found = {}
    for (kind, fac), (success, ret) in zip(meta, ch.multicall(calls)):
        p = ret_addr(ret) if success else None
        if p:
            found[p] = dict(kind=kind, factory=fac)
    return found


def pool_details(ch, pools):
    """fee (fraction) and stable flag per pool. V3-style: fee() in pips. Aerodrome: factory.getFee(pool, stable)."""
    plist = sorted(pools)
    res = ch.multicall([(p, SEL_FEE) for p in plist] + [(p, SEL_STABLE) for p in plist])
    n = len(plist)
    aero_calls = []
    for i, p in enumerate(plist):
        info = pools[p]
        okf, rf = res[i]
        oks, rs = res[n + i]
        if info["kind"] in ("v3", "pcs", "cl"):
            info["fee"] = (ret_uint(rf) / 1e6) if okf and ret_uint(rf) is not None else None
            info["curve"] = "v3"
        elif info["kind"] == "univ2":
            info["fee"] = UNIV2_FEE_BPS / 1e4
            info["curve"] = "v2"
        else:   # aero
            stable = bool(ret_uint(rs)) if oks else False
            info["curve"] = "stable" if stable else "v2"
            aero_calls.append((p, stable))
    if aero_calls:
        fres = ch.multicall([(AERO_V2, SEL_GETFEE + w32(p) + w32(int(st))) for p, st in aero_calls])
        for (p, st), (okf, rf) in zip(aero_calls, fres):
            bps = ret_uint(rf) if okf else None
            # fallback = Aerodrome defaults (ASSUMED): 5 bps stable, 30 bps volatile
            pools[p]["fee"] = (bps if bps is not None else (5 if st else 30)) / 1e4
            pools[p]["fee_assumed"] = bps is None


def hypersync_vaults(days_start, days_end, say):
    """Optional: emitters of ERC-4626 Deposit / Withdraw in the window (needs ENVIO_API_TOKEN)."""
    token = os.environ.get("ENVIO_API_TOKEN")
    if not token:
        return set()
    from liq_stage1 import HyperSync
    hs = HyperSync("base", token)
    q = {"logs": [{"topics": [[T_4626_DEPOSIT, T_4626_WITHDRAW]]}], "field_selection": {"log": ["address"]}}
    seen = Counter()
    for bt in hs.all(q, days_start, days_end, "4626 events"):
        for lg in bt.get("logs") or []:
            seen[(lg.get("address") or "").lower()] += 1
    say(f"   HyperSync: {len(seen):,} contracts emitted ERC-4626 Deposit/Withdraw")
    return set(seen)


def llama_prices(tokens):
    out = {}
    keys = [f"base:{t}" for t in sorted(tokens)]
    for i in range(0, len(keys), 60):
        url = f"{LLAMA}/prices/current/{','.join(keys[i:i + 60])}"
        for attempt in range(3):
            try:
                import urllib.request
                with urllib.request.urlopen(urllib.request.Request(url, headers=m.UA), timeout=30) as r:
                    data = json.load(r).get("coins", {})
                break
            except Exception:
                data = {}
                time.sleep(2 * (attempt + 1))
        for k, v in data.items():
            if v.get("price") is not None:
                out[k.split(":", 1)[1].lower()] = float(v["price"])
    return out


def sample_rates(ch, vaults, start, end, every):
    """{vault: {'redeem': [(block, assets per raw share)], 'deposit': [(block, assets per raw share)]}}."""
    blocks = list(range(start, end + 1, every))
    if blocks[-1] != end:
        blocks.append(end)
    vs = sorted(vaults)
    out = {v: {"redeem": [], "deposit": []} for v in vs}
    t0 = time.time()
    for bi, b in enumerate(blocks):
        calls = []
        for v in vs:
            calls.append((v, SEL_PREVIEW_REDEEM + w32(10 ** vaults[v]["dec_share"])))
            calls.append((v, SEL_PREVIEW_DEPOSIT + w32(10 ** vaults[v]["dec_asset"])))
        res = ch.multicall(calls, block=b)
        for i, v in enumerate(vs):
            (okr, rr), (okd, rd) = res[2 * i], res[2 * i + 1]
            red = ret_uint(rr) if okr else None
            dep = ret_uint(rd) if okd else None
            out[v]["redeem"].append((b, red / 10 ** vaults[v]["dec_share"] if red else None))
            # deposit 10^dec_asset assets -> dep shares: assets per share = 10^dec_asset / dep
            out[v]["deposit"].append((b, 10 ** vaults[v]["dec_asset"] / dep if dep else None))
        if bi and bi % 50 == 0:
            ch.say(f"   rates: {bi}/{len(blocks)} samples ({(time.time() - t0) / 60:.1f} min)")
    return out


# ======================================================================== study
def run(a, say):
    url = a.rpc or (f"https://base-mainnet.g.alchemy.com/v2/{os.environ['ALCHEMY_KEY']}"
                    if os.environ.get("ALCHEMY_KEY") else "https://base-rpc.publicnode.com")
    ch = Chain(m.RPC(url, a.rps), say)
    end = a.end_block or m.ih(ch.rpc.call("eth_blockNumber", []))
    start = end - int(a.days * 86400 / BLOCK_SECONDS)
    say(f"Base blocks {start:,}..{end:,} ({a.days:g} days)  RPC: {'custom' if a.rpc else url.split('/v2/')[0]}")

    os.makedirs(a.out_dir, exist_ok=True)
    cache_path = os.path.join(a.out_dir, "pools_cache.json")
    cache = {}
    if os.path.exists(cache_path) and not a.fresh:
        with open(cache_path) as f:
            cache = json.load(f)

    say("1 factories + pools")
    ok = check_factories(ch)
    if cache.get("pools") and cache.get("max_pools") == a.max_pools:
        pools = cache["pools"]
        say(f"   {len(pools):,} pools from cache ({cache_path})")
    else:
        pools = enumerate_pools(ch, ok, a.max_pools)
        pool_tokens(ch, pools)
        with open(cache_path, "w") as f:
            json.dump({"max_pools": a.max_pools, "pools": pools}, f)

    say("2 vaults")
    seeds = {s.strip().lower() for s in (a.vaults or "").split(",") if s.strip()}
    seeds |= hypersync_vaults(start, end, say)
    tokens = {t for p in pools.values() for t in (p.get("token0"), p.get("token1")) if t}
    vaults = find_vaults(ch, tokens, seeds)
    say(f"   {len(vaults):,} ERC-4626 vaults (asset() + previewRedeem > 0)")

    say("3 vault <-> asset pools")
    pairs = {}
    for p, info in pools.items():
        t0, t1 = info.get("token0"), info.get("token1")
        for share, other in ((t0, t1), (t1, t0)):
            if share in vaults and other == vaults[share]["asset"]:
                pairs[p] = dict(info)
    for p, info in lookup_pairs(ch, vaults, ok).items():
        pairs.setdefault(p, info)
    if not pairs:
        say("   no vault <-> asset pool found")
        return None
    missing = [p for p in pairs if "token0" not in pairs[p]]
    if missing:
        pool_tokens(ch, {p: pairs[p] for p in missing})
    pool_details(ch, pairs)
    for p, info in list(pairs.items()):
        share = info["token0"] if info.get("token0") in vaults else info.get("token1")
        if share not in vaults or info.get("fee") is None:
            pairs.pop(p)
            continue
        info.update(share=share, share_is0=(share == info["token0"]), dec_share=vaults[share]["dec_share"],
                    dec_asset=vaults[share]["dec_asset"])
    kinds = Counter(i["kind"] for i in pairs.values())
    say(f"   {len(pairs):,} pools ({', '.join(f'{k} {n}' for k, n in kinds.most_common())}) for "
        f"{len({i['share'] for i in pairs.values()}):,} vaults")

    say("4 price events (address-filtered logs)")
    raw = ch.logs(set(pairs), PRICE_TOPICS, start, end, per_call=a.addr_per_call)
    states = defaultdict(list)
    for lg in raw:
        p = (lg.get("address") or "").lower()
        d = decode_state(lg)
        if p not in pairs or d is None:
            continue
        kind, st = d
        if (kind == "v3") != (pairs[p]["curve"] == "v3"):
            continue
        states[p].append((m.ih(lg["blockNumber"]), m.ih(lg["logIndex"]), st))
    for p in states:
        states[p].sort(key=lambda x: (x[0], x[1]))
    say(f"   {len(raw):,} events, {len(states):,} pools traded in the window")

    used = {pairs[p]["share"] for p in states}
    if not used:
        say("   no trades on any vault pool in the window")
        return None
    say(f"5 vault rates every {a.rate_every:,} blocks (archive)")
    rates = sample_rates(ch, {v: vaults[v] for v in used}, start, end, a.rate_every)
    px = llama_prices({vaults[v]["asset"] for v in used})

    say("6+7 sizing + episodes")
    rows, per_pool = [], {}
    for p, sts in states.items():
        info = pairs[p]
        v = info["share"]
        asset = vaults[v]["asset"]
        price = px.get(asset)
        if price is None:
            say(f"   {vaults[v]['symbol']}: no DefiLlama price for its asset -> skipped (no USD value)")
            continue
        unit = 10 ** vaults[v]["dec_asset"]
        pool = dict(kind=info["curve"], fee=info["fee"], share_is0=info["share_is0"],
                    dec_share=info["dec_share"], dec_asset=info["dec_asset"])
        for direction, key in (("buy", "redeem"), ("sell", "deposit")):
            samples = rates[v][key]

            def net_fn(blk, st, _s=samples, _d=direction):
                r, unsure = interp_rate(_s, blk, a.jump_bps)
                if not r:
                    return 0.0, True
                res = best_arb(pool, st, r if _d == "buy" else None, r if _d == "sell" else None)
                size, prof = res.get(_d, (0.0, 0.0))
                gross = prof / unit * price
                flash = size / unit * price * a.flash_fee_bps / 1e4
                return gross - flash - a.gas_usd, unsure

            eps = episodes(sts, net_fn, end, a.min_net, a.react_blocks)
            for e in eps:
                rows.append(dict(pool=p, dex=info["kind"], fee_bps=round(info["fee"] * 1e4, 2), vault=v,
                                 symbol=vaults[v]["symbol"], asset_symbol=vaults[v]["asset_symbol"],
                                 direction=direction, start=e["start"], close=e["close"] if e["close"] else "",
                                 duration=e["duration"], states=e["states"], first=round(e["first"], 2),
                                 max=round(e["max"], 2), slow=round(e["slow"], 2), unsure=int(e["unsure"])))
        last = sts[-1]
        r_now, _ = interp_rate(rates[v]["redeem"], last[0], a.jump_bps)
        per_pool[p] = dict(events=len(sts), dex_px=dex_price(pool, last[2]), rate=r_now)
    return dict(rows=rows, per_pool=per_pool, pairs=pairs, vaults=vaults, start=start, end=end, rpc_calls=ch.calls)


def summarize(r, a):
    """Per vault: episodes, open >= react, NET first / slow (sure only) scaled to 30 days, verdict."""
    scale = 30 / a.days
    by = defaultdict(list)
    for x in r["rows"]:
        by[x["vault"]].append(x)
    out = []
    for v, xs in by.items():
        sure = [x for x in xs if not x["unsure"]]
        slow = [x["slow"] for x in sure if x["slow"] > 0]
        days = Counter((x["start"] - r["start"]) * BLOCK_SECONDS // 86400 for x in sure)
        slow_by_day = defaultdict(float)
        for x in sure:
            slow_by_day[(x["start"] - r["start"]) * BLOCK_SECONDS // 86400] += x["slow"]
        tot_slow = sum(slow)
        top_day = max(slow_by_day.values()) / tot_slow if tot_slow else 0.0
        p10, p50, p90 = quantiles([x["first"] for x in sure])
        out.append(dict(vault=v, symbol=xs[0]["symbol"], asset=xs[0]["asset_symbol"],
                        pools=len({x["pool"] for x in xs}), episodes=len(sure), unsure=len(xs) - len(sure),
                        same_block=sum(1 for x in sure if x["duration"] == 0),
                        open_react=sum(1 for x in sure if x["duration"] > a.react_blocks),
                        first_month=round(sum(x["first"] for x in sure) * scale, 2),
                        slow_month=round(tot_slow * scale, 2), first_p10=round(p10, 2), first_p50=round(p50, 2),
                        first_p90=round(p90, 2), top_day_share=round(top_day, 3), active_days=len(days)))
    out.sort(key=lambda x: -x["slow_month"])
    return out


def report(r, summ, a):
    L = []
    say = L.append
    tot_first = sum(x["first_month"] for x in summ)
    tot_slow = sum(x["slow_month"] for x in summ)
    say("F1 long tail - vault <-> DEX gaps on Base (study 46)")
    say(f"window {a.days:g} days, blocks {r['start']:,}..{r['end']:,}; react = {a.react_blocks} blocks "
        f"({a.react_blocks * BLOCK_SECONDS} s); gas ${a.gas_usd} per arb (ASSUMED); flash fee {a.flash_fee_bps} bps "
        f"(ASSUMED); min NET ${a.min_net}")
    say(f"{len(r['vaults']):,} vaults found, {len(r['pairs']):,} vault<->asset pools, "
        f"{len(r['per_pool']):,} traded; {r['rpc_calls']:,} multicalls")
    say("")
    say("TOTAL per 30 days (NET, sure episodes only, ESTIMATED: asset price now, constant V3 liquidity)")
    say(f"  first-state NET (same-block backrunner, a fee war - R9: winners tip ~56 %): ${tot_first:,.2f}")
    say(f"  slow NET (still open {a.react_blocks} blocks later = a free-RPC bot):          ${tot_slow:,.2f}")
    say(f"  verdict on slow NET: {verdict(tot_slow)}")
    say("")
    hdr = (f"{'vault':<14}{'asset':<8}{'pools':>6}{'eps':>6}{'same':>6}{'open>k':>7}{'first$/30d':>12}"
           f"{'slow$/30d':>11}{'p50 first':>10}{'p90':>8}{'topday':>8}{'unsure':>7}")
    say(hdr)
    for x in summ[:40]:
        say(f"{x['symbol'][:13]:<14}{x['asset'][:7]:<8}{x['pools']:>6}{x['episodes']:>6}{x['same_block']:>6}"
            f"{x['open_react']:>7}{x['first_month']:>12,.2f}{x['slow_month']:>11,.2f}{x['first_p50']:>10,.2f}"
            f"{x['first_p90']:>8,.2f}{100 * x['top_day_share']:>7.0f}%{x['unsure']:>7}")
    if not summ:
        say("(no episode with NET > min NET)")
    say("")
    conc = [x for x in summ if x["slow_month"] and tot_slow and x["slow_month"] / tot_slow > 0.5]
    if conc:
        say(f"⚠ concentration: {conc[0]['symbol']} = {100 * conc[0]['slow_month'] / tot_slow:.0f} % of the slow NET")
    say("NOT checked: maxRedeem / withdraw limits (MetaMorpho liquidity), tick crossings, Mint/Burn between swaps,")
    say("Uniswap V4 pools, multi-hop routes, whether a flash loan of the asset exists. Check the top rows by hand.")
    return L


def write(a, r, summ, lines):
    os.makedirs(a.out_dir, exist_ok=True)
    if r["rows"]:
        with open(os.path.join(a.out_dir, "episodes.csv"), "w", newline="") as f:
            w = csv.DictWriter(f, fieldnames=list(r["rows"][0]))
            w.writeheader()
            w.writerows(r["rows"])
    with open(os.path.join(a.out_dir, "vaults.csv"), "w", newline="") as f:
        fields = ["vault", "symbol", "asset", "pools", "episodes", "unsure", "same_block", "open_react",
                  "first_month", "slow_month", "first_p10", "first_p50", "first_p90", "top_day_share", "active_days"]
        w = csv.DictWriter(f, fieldnames=fields)
        w.writeheader()
        w.writerows(summ)
    with open(os.path.join(a.out_dir, "report.txt"), "w") as f:
        f.write("\n".join(lines) + "\n")


def main():
    ap = argparse.ArgumentParser(description=__doc__.split("\n")[1])
    ap.add_argument("--days", type=float, default=30)
    ap.add_argument("--end-block", type=int, default=0, help="0 = latest")
    ap.add_argument("--rpc", default="", help="archive RPC URL (default: Alchemy if ALCHEMY_KEY, else publicnode)")
    ap.add_argument("--rps", type=float, default=8.0)
    ap.add_argument("--max-pools", type=int, default=0, help="newest N pools per factory (0 = all)")
    ap.add_argument("--vaults", default="", help="extra vault addresses, comma separated")
    ap.add_argument("--rate-every", type=int, default=1800, help="blocks between vault rate samples (1800 = 1 h)")
    ap.add_argument("--jump-bps", type=float, default=50, help="rate move between samples that marks UNSURE")
    ap.add_argument("--react-blocks", type=int, default=3, help="blocks a slow (free-RPC) bot needs")
    ap.add_argument("--gas-usd", type=float, default=0.03, help="cost of one arb tx (ASSUMED, Base ~350k gas)")
    ap.add_argument("--flash-fee-bps", type=float, default=0.0, help="0 = Morpho flash loan (ASSUMED available)")
    ap.add_argument("--min-net", type=float, default=0.01)
    ap.add_argument("--addr-per-call", type=int, default=10, help="pool addresses per eth_getLogs (publicnode: 10)")
    ap.add_argument("--fresh", action="store_true", help="ignore pools_cache.json")
    ap.add_argument("--out-dir", default=OUT_DIR)
    a = ap.parse_args()
    t0 = time.time()

    def say(s):
        print(s, flush=True)
    r = run(a, say)
    if r is None:
        os.makedirs(a.out_dir, exist_ok=True)
        with open(os.path.join(a.out_dir, "report.txt"), "w") as f:
            f.write("F1 long tail: no vault <-> asset pool traded in the window.\n")
        return
    summ = summarize(r, a)
    lines = report(r, summ, a)
    write(a, r, summ, lines)
    print("\n" + "\n".join(lines))
    print(f"\nwrote {a.out_dir}/report.txt, vaults.csv, episodes.csv  ({(time.time() - t0) / 60:.1f} min)")


if __name__ == "__main__":
    main()
