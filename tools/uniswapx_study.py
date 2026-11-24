#!/usr/bin/env python3
"""
Idea B - UniswapX filling: DATA STUDY ONLY (no bot code, read-only, never sends a tx).
Question: can a no-inventory filler (reactor callback -> DEX swap -> pay the user) with ~$50 and free infra earn
>= $500/month NET filling UniswapX orders at their own signed price?

Per chain x reactor x month (default 90 days):
  1 Fill events: count, $ volume, fillers (leader, top 5), median order size
  2 filler margin per fill = value(input received) - value(all outputs paid, fee outputs included) -> GROSS;
    minus the fill's share of its tx gas -> NET. p10 / median / p90, top-10 share
  3 how the price was won: phase of the auction at the fill (exclusive RFQ window / soft-override / open decay /
    after decay), seconds or blocks after decayStart, legacy Priority reactor: the winner's priority fee
  4 style: direct fill from an EOA's inventory vs an executor contract; DEX swap logs in the same tx (callback)
  5 order visibility: --probe-minutes polls the public order API (docs: 4 RPS, no key, last 50 orders) and matches
    the orders it saw with the on-chain fills -> how early an order is visible (run it where api.uniswap.org answers)
  6 addressable pie for a permissionless filler (fills outside the RFQ exclusive window) -> est. for us at 2/5/10 %

Method (amounts EXACT, USD ESTIMATED):
  * Fill(bytes32 orderHash, address filler, address swapper, uint256 nonce) on every reactor (README deployments,
    each checked on-chain: code + permit2() == Permit2 + Fill events)
  * the signed order is in the tx calldata even when an executor contract wraps it: find the 32-byte word
    "reactor address" followed by "swapper", step back by the order type's ABI head size, check the head offset,
    ABI-decode, check reactor + swapper + nonce == the Fill. Then resolve it exactly like the reactor does at that
    block (cosigner overrides, linear / nonlinear block decay, exclusivity override, priority-fee scaling)
    -> input and output amounts the reactor moved. Self-check vs the ERC-20 Transfer logs where we have them.
  * prices: DefiLlama /prices/historical at the fill's 5-minute bucket (disk cache)
  * Ethereum: Fill logs from eth.blockscout.com (no key), tx bodies from publicnode (batched), DEX check on a
    sample of fill txs via Blockscout v2 logs. Ethereum NET is BEFORE builder tips paid in ETH (coinbase transfers
    are not logs) -> an UPPER bound there.
  * other chains: HyperSync (ENVIO_API_TOKEN, env only) with JoinAll = the tx + all its logs -> DEX check on all
    fills + failed txs sent to the fillers' contracts (cost of lost tries)

Topics/selectors: keccak-verified in tools/test_uniswapx_study.py.
Output: results/69-uniswapx/<chain>/report.txt, fills.csv, monthly.csv, fillers.csv, params.json
Run:   python3 tools/uniswapx_study.py --chains ethereum --days 3                  (sample, cloud OK)
       ENVIO_API_TOKEN=... python3 tools/uniswapx_study.py --chains base,arbitrum,unichain --days 90   (A1 / Mac)
       python3 tools/uniswapx_study.py --chains ethereum,base,arbitrum,unichain --probe-minutes 30    (order API)
"""
import argparse
import csv
import json
import os
import random
import sys
import threading
import time
import urllib.error
import urllib.request
from collections import Counter, defaultdict
from concurrent.futures import ThreadPoolExecutor

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import dutch_auction_study as da  # noqa: E402  (http_json, Limiter, llama_at, swap/flash topics, pct, month)
import liq_survey_multi as m  # noqa: E402  (RPC, rpc_url, PUBLIC_RPC, block_at, ih, STABLE)

# ------------------------------------------------------------------ topics / selectors (keccak-verified in the test)
T_FILL = "0x78ad7ec0e9f89e74012afa58738b6b661c024cb0fd185ee2f616c0a28924bd66"      # Fill(bytes32,address,address,uint256)
T_TRANSFER = "0xddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef"  # Transfer(address,address,uint256)
T_WETH_DEPOSIT = "0xe1fffcc4923d04b559f4d29a8bfc6cda04eb5b0d3c460751c2402c5c5cc9109c"  # Deposit(address,uint256)
T_WETH_WITHDRAW = "0x7fcf532c15f0a6db0bd6d0e038bea71d30d808c7d98cb3bf7268a95bf5081b65"  # Withdrawal(address,uint256)
SEL = {"execute": "0x3f62192e", "executeWithCallback": "0x0d335884", "executeBatch": "0x0d7a16c3",
       "executeBatchWithCallback": "0x13fb72c7", "feeController": "0x6999b377", "permit2": "0x12261ee7"}
PERMIT2 = "0x000000000022d473030f116ddee9f6b43ac78ba3"

# reactors: Uniswap/UniswapX README "Deployment Addresses" (main, fetched 2026-11-22; v1.1.0 README for excl-v1).
# "(memory)" = not in today's README, from older UniswapX docs: kept only if the on-chain check passes.
REACTORS = {
    "ethereum": [("V2Dutch", "0x00000011f84b9aa48e5f8aa8b9897600006289be", "v2"),
                 ("V3Dutch", "0x0000000015757c461808ea25eb309638b62681cf", "v3"),
                 ("ExclDutch", "0x6000da47483062a0d734ba3dc7576ce6a0b645c4", "excl"),
                 ("ExclDutch-v1.0", "0xe80bf394d190851e215d5f67b67f8f5a52783f1e", "excl")],
    "base": [("Priority", "0x000000001ec5656dcdb24d90dfa42742738de729", "prio"),
             ("V3Dutch", "0x000000008a8330b5d1f43a62bf4c673a49f27ba0", "v3")],
    "arbitrum": [("V3Dutch", "0xb274d5f4b833b61b340b654d600a864fb604a87c", "v3"),
                 ("V2Dutch(memory)", "0x1bd1aadc9e230626c44a139d7e70d842749351eb", "v2")],
    "unichain": [("V3Dutch", "0x000000005af66799d1a6317714d66800f9ca1406", "v3"),
                 ("Priority(memory)", "0x00000006021a6bce796be7ba509bbba71e956e37", "prio")],
}
WETH = {"ethereum": "0xc02aaa39b223fe8d0a0e5c4f27ead9083c756cc2", "base": "0x4200000000000000000000000000000000000006",
        "arbitrum": "0x82af49447d8a07e3bd95bd0d56f35241523fbab1", "unichain": "0x4200000000000000000000000000000000000006"}
LLAMA_CHAIN = {"ethereum": "ethereum", "base": "base", "arbitrum": "arbitrum", "unichain": "unichain"}
API_ORDER_TYPE = {"ethereum": "Dutch_V2", "base": "Dutch_V3", "arbitrum": "Dutch_V3", "unichain": "Dutch_V3"}
NATIVE = "0x0000000000000000000000000000000000000000"
MPS, BPS = 10 ** 7, 10 ** 4
ADDRESSABLE = {"open", "decay", "after_decay", "override"}   # phases a permissionless filler can take


# ------------------------------------------------------------------ minimal ABI decoder (no eth_abi dependency)
def T(*xs):
    return ("tuple", list(xs))


def A(x):
    return ("array", x)


ADDR, UINT, INT, BYTES = "address", "uint", "int", "bytes"
ORDER_INFO = T(ADDR, ADDR, UINT, UINT, ADDR, BYTES)            # reactor, swapper, nonce, deadline, validation, data
DUTCH_IN, DUTCH_OUT = T(ADDR, UINT, UINT), T(ADDR, UINT, UINT, ADDR)
SPEC = {
    "excl": T(ORDER_INFO, UINT, UINT, ADDR, UINT, DUTCH_IN, A(DUTCH_OUT)),
    "v2": T(ORDER_INFO, ADDR, DUTCH_IN, A(DUTCH_OUT), T(UINT, UINT, ADDR, UINT, UINT, A(UINT)), BYTES),
    "v3": T(ORDER_INFO, ADDR, UINT, T(ADDR, UINT, T(UINT, A(INT)), UINT, UINT),
            A(T(ADDR, UINT, T(UINT, A(INT)), ADDR, UINT, UINT)), T(UINT, ADDR, UINT, UINT, A(UINT)), BYTES),
    "prio": T(ORDER_INFO, ADDR, UINT, UINT, T(ADDR, UINT, UINT), A(T(ADDR, UINT, UINT, ADDR)), T(UINT), BYTES),
}


def is_dyn(s):
    if s in (BYTES,) or (isinstance(s, tuple) and s[0] == "array"):
        return True
    if isinstance(s, tuple) and s[0] == "tuple":
        return any(is_dyn(c) for c in s[1])
    return False


def static_size(s):
    if isinstance(s, tuple) and s[0] == "tuple":
        return sum(static_size(c) for c in s[1])
    return 32


def head_size(s):
    return sum(32 if is_dyn(c) else static_size(c) for c in s[1])


def _word(d, at):
    if at < 0 or at + 32 > len(d):
        raise ValueError("abi: read past the end")
    return int.from_bytes(d[at:at + 32], "big")


def abi_decode(s, d, at):
    """value of type s whose encoding starts at byte `at` of d (offsets inside are relative to their own tuple)"""
    if s == UINT:
        return _word(d, at)
    if s == INT:
        v = _word(d, at)
        return v - (1 << 256) if v >> 255 else v
    if s == ADDR:
        v = _word(d, at)
        if v >> 160:
            raise ValueError("abi: dirty address")
        return "0x" + format(v, "040x")
    if s == BYTES:
        n = _word(d, at)
        if n > len(d):
            raise ValueError("abi: bytes too long")
        return bytes(d[at + 32:at + 32 + n])
    kind, sub = s
    if kind == "array":
        n = _word(d, at)
        if n > 64:
            raise ValueError("abi: array too long")
        base, out = at + 32, []
        for i in range(n):
            if is_dyn(sub):
                out.append(abi_decode(sub, d, base + _word(d, base + 32 * i)))
            else:
                out.append(abi_decode(sub, d, base + i * static_size(sub)))
        return out
    out, pos = [], at                      # tuple
    for c in sub:
        if is_dyn(c):
            off = _word(d, pos)
            if off > len(d):
                raise ValueError("abi: offset out of range")
            out.append(abi_decode(c, d, at + off))
            pos += 32
        else:
            out.append(abi_decode(c, d, pos))
            pos += static_size(c)
    return out


def word_of(addr):
    return bytes(12) + bytes.fromhex(addr[2:].lower())


def locate_orders(calldata, kind, reactor, swapper):
    """every order of `kind` for (reactor, swapper) inside calldata, wherever an executor put it.
    -> list of decoded struct values. A false match fails the head-offset check or the ABI decode."""
    d = calldata if isinstance(calldata, (bytes, bytearray)) else bytes.fromhex((calldata or "0x")[2:])
    pat, hs, out, i = word_of(reactor) + word_of(swapper), head_size(SPEC[kind]), [], 0
    while True:
        p = d.find(pat, i)
        if p < 0:
            return out
        i = p + 1
        s = p - hs
        if s < 0 or _word(d, s) != hs:          # first head word = offset of OrderInfo = head size
            continue
        try:
            out.append(abi_decode(SPEC[kind], d, s))
        except (ValueError, IndexError):
            continue


# ------------------------------------------------------------------ resolution = the reactor's math at the fill
def mul_div_down(a, b, c):
    return a * b // c


def mul_div_up(a, b, c):
    return -((-a * b) // c)


def linear(start_pt, end_pt, cur, a0, a1, up_when_decreasing=False, up_when_increasing=False):
    """DutchDecayLib / NonlinearDutchDecayLib linear segment (int amounts, rounding flags per lib)"""
    if cur >= end_pt:
        return a1
    el, du = cur - start_pt, end_pt - start_pt
    if a1 < a0:
        f = mul_div_up if up_when_decreasing else mul_div_down
        return a0 - f(a0 - a1, el, du)
    f = mul_div_up if up_when_increasing else mul_div_down
    return a0 + f(a1 - a0, el, du)


def dutch_decay(a0, a1, t0, t1, now):
    if a0 == a1:
        return a0
    if t1 <= now:
        return a1
    if t0 >= now:
        return a0
    return linear(t0, t1, now, a0, a1)


def curve_points(rel_blocks, n):
    return [(rel_blocks >> (16 * i)) & 0xFFFF for i in range(n)]


def nonlinear_delta(curve, block_delta, is_input):
    """NonlinearDutchDecayLib.locateCurvePosition + v3Linear{Input,Output}Decay -> curveDelta (int)"""
    rel_blocks, amts = curve
    pts = curve_points(rel_blocks, len(amts))
    if pts[0] >= block_delta:
        s, e, a0, a1 = 0, pts[0], 0, amts[0]
    else:
        s = e = pts[-1]
        a0 = a1 = amts[-1]
        for i in range(1, len(amts)):
            if pts[i] >= block_delta:
                s, e, a0, a1 = pts[i - 1], pts[i], amts[i - 1], amts[i]
                break
    if is_input:     # v3LinearInputDecay: decreasing -> down, increasing -> up
        return linear(s, e, block_delta, a0, a1, up_when_decreasing=False, up_when_increasing=True)
    return linear(s, e, block_delta, a0, a1, up_when_decreasing=True, up_when_increasing=False)


def v3_decay(start_amt, curve, decay_start, bn, lo, hi, is_input):
    if decay_start >= bn or not curve[1]:
        return max(lo, min(hi, start_amt))
    delta = nonlinear_delta(curve, min(bn - decay_start, 0xFFFF), is_input)
    r = start_amt - delta
    if delta > 0 and start_amt < delta:
        r = lo
    return max(lo, min(hi, r))


def phase_of(excl, filler, end_excl, now, start, end):
    """phase of the auction at the fill. end_excl = decayStart (exclusivity ends there; reactor: rights if now > end)"""
    has_excl = excl != NATIVE
    if has_excl and now <= end_excl:
        return "exclusive" if excl == filler else "override"
    if now <= start:
        return "open"
    if end is not None and now >= end:
        return "after_decay"
    return "decay"


def resolve(kind, o, filler, ts, bn, base_fee=None, tx_gas_price=None):
    """decoded order -> dict(input=(token, amount), outputs=[(token, amount, recipient)], phase, auction facts).
    Pure function of the order and the fill's block / tx = what the reactor transferred (EXACT, up to protocol fees)."""
    info = o[0]
    r = dict(reactor=info[0], swapper=info[1], nonce=info[2], deadline=info[3], approx="")
    if kind == "excl":
        _, t0, t1, excl, obps, inp, outs = o
        r["input"] = (inp[0], dutch_decay(inp[1], inp[2], t0, t1, ts))
        res = [(x[0], dutch_decay(x[1], x[2], t0, t1, ts), x[3]) for x in outs]
        start_out, end_out = outs[0][1], outs[0][2]
        r.update(decay_start=t0, decay_end=t1, unit="s", after_start=ts - t0)
        r["phase"] = phase_of(excl, filler, t0, ts, t0, t1)
    elif kind == "v2":
        _, cosigner, inp, outs, cd, _sig = o
        t0, t1, excl, obps, in_ovr, out_ovr = cd
        i0 = in_ovr if in_ovr else inp[1]
        r["input"] = (inp[0], dutch_decay(i0, inp[2], t0, t1, ts))
        res = []
        for j, x in enumerate(outs):
            s0 = out_ovr[j] if j < len(out_ovr) and out_ovr[j] else x[1]
            res.append((x[0], dutch_decay(s0, x[2], t0, t1, ts), x[3]))
        start_out = out_ovr[0] if out_ovr and out_ovr[0] else outs[0][1]
        end_out = outs[0][2]
        r.update(decay_start=t0, decay_end=t1, unit="s", after_start=ts - t0)
        r["phase"] = phase_of(excl, filler, t0, ts, t0, t1)
    elif kind == "v3":
        _, cosigner, start_base_fee, inp, outs, cd, _sig = o
        b0, excl, obps, in_ovr, out_ovr = cd
        i_start = in_ovr if in_ovr else inp[1]
        o_starts = [(out_ovr[j] if j < len(out_ovr) and out_ovr[j] else x[1]) for j, x in enumerate(outs)]
        if inp[4] or any(x[5] for x in outs):          # base-fee gas adjustment (docs: unused today)
            if base_fee is None:
                r["approx"] = "gas-adjustment without base fee"
            else:
                gd = base_fee - start_base_fee
                adj = (lambda k: mul_div_down(k, gd, 10 ** 9)) if gd >= 0 else (lambda k: -mul_div_up(k, -gd, 10 ** 9))
                if inp[4]:
                    i_start = max(0, min(inp[3], i_start + adj(inp[4])))
                o_starts = [max(x[4], s - adj(x[5])) if x[5] else s for s, x in zip(o_starts, outs)]
        r["input"] = (inp[0], v3_decay(i_start, inp[2], b0, bn, 0, inp[3], True))
        res = [(x[0], v3_decay(s, x[2], b0, bn, x[4], 2 ** 256 - 1, False), x[3]) for s, x in zip(o_starts, outs)]
        curve_len = max([curve_points(c[0], len(c[1]))[-1] for c in [inp[2]] + [x[2] for x in outs] if c[1]] or [0])
        start_out, end_out = o_starts[0], o_starts[0] - (outs[0][2][1][-1] if outs[0][2][1] else 0)
        r.update(decay_start=b0, decay_end=b0 + curve_len if curve_len else None, unit="blocks", after_start=bn - b0)
        r["phase"] = phase_of(excl, filler, b0, bn, b0, b0 + curve_len if curve_len else None)
    elif kind == "prio":
        _, cosigner, start_blk, baseline, inp, outs, cd, _sig = o
        target = cd[0]
        eff_start = target if (cosigner != NATIVE and bn < start_blk and target < start_blk) else start_blk
        if base_fee is None or tx_gas_price is None:
            fee, r["approx"] = 0, "no base fee: priority scaling not applied"
        else:
            fee = max(tx_gas_price - base_fee - baseline, 0) if tx_gas_price >= base_fee else 0
        sf = fee * inp[2]
        amt_in = 0 if sf >= MPS else (inp[1] if sf == 0 else mul_div_down(inp[1], MPS - sf, MPS))
        r["input"] = (inp[0], amt_in)
        res = [(x[0], x[1] if x[2] == 0 else mul_div_up(x[1], MPS + fee * x[2], MPS), x[3]) for x in outs]
        excl, obps = NATIVE, 0
        start_out, end_out = outs[0][1], outs[0][1]
        r.update(decay_start=eff_start, decay_end=None, unit="blocks", after_start=bn - eff_start,
                 prio_fee_wei=fee, improve_mps=min(fee * max(inp[2], max(x[2] for x in outs) if outs else 0), MPS))
        r["phase"] = "priority"
    else:
        raise ValueError(kind)
    out0_pre = res[0][1] if res else None          # before the override scaling: the auction's own price
    # ExclusivityLib: outside its rights a filler pays outputs x (1 + bps); override bps 0 = strict (would revert)
    if kind != "prio" and r["phase"] == "override":
        res = [(t, mul_div_up(a, BPS + obps, BPS), rc) for t, a, rc in res]
    r.update(outputs=res, excl_filler=excl, override_bps=obps, start_out0=start_out, end_out0=end_out,
             excl_winner=(excl != NATIVE and excl == filler))
    r["decay_frac"] = (start_out - out0_pre) / (start_out - end_out) if out0_pre is not None and start_out != end_out else None
    return r


# ------------------------------------------------------------------ data access
class Src:
    """logs + tx bodies for one chain. Ethereum: Blockscout + publicnode. Others: HyperSync (JoinAll)."""

    def __init__(self, chain, a, say):
        self.chain, self.a, self.say = chain, a, say
        self.rpc_url = m.rpc_url(chain) or m.PUBLIC_RPC.get(chain)
        self.rpc = m.RPC(self.rpc_url, a.rpc_rps)
        self.lim_bs, self.lim_rpc = da.Limiter(a.rps), da.Limiter(a.rpc_rps)
        self.token = os.environ.get("ENVIO_API_TOKEN")
        self.use_hs = chain != "ethereum" or os.environ.get("UNIX_HYPERSYNC") == "1"
        self.hs = None
        self.spans = {}
        self.idle_assumed = []
        self.v2 = False
        if not self.use_hs:
            mode = a.bs_logs
            if mode == "auto":
                try:
                    req = urllib.request.Request("https://eth.blockscout.com/api?module=block&action=eth_block_number",
                                                 headers=da.UA)
                    urllib.request.urlopen(req, timeout=30).read()
                    mode = "api"
                except Exception:
                    mode = "v2"
            self.v2 = mode == "v2"
            say(f"  Ethereum logs: Blockscout {'v2 (keyless /api answers 429 -> v2 pages, gas used ESTIMATED from the sample)' if self.v2 else '/api getLogs'}")
        if self.use_hs:
            if not self.token:
                raise SystemExit(f"{chain}: needs ENVIO_API_TOKEN (HyperSync); only Ethereum works without it")
            from liq_stage1 import HyperSync
            self.hs = HyperSync(chain, self.token, rps=a.hs_rps)

    def call(self, to, data):
        try:
            return self.rpc.call("eth_call", [{"to": to, "data": data}, "latest"])
        except Exception:
            return None

    def code_len(self, addr):
        try:
            return (len(self.rpc.call("eth_getCode", [addr, "latest"]) or "0x") - 2) // 2
        except Exception:
            return -1

    # --- Ethereum: Blockscout Fill logs (gasPrice + gasUsed come with every log)
    def bs_get(self, url, timeout=120, retries=4):
        """one Blockscout call; a 429 that outlasts http_json's own retries -> pause and try again (bounded: ~1 h).
        2026-11-22: the keyless /api answered 429 for many minutes after ~30 calls from the cloud (OBSERVED)"""
        for attempt in range(6):
            try:
                return da.http_json(url, lim=self.lim_bs, timeout=timeout, retries=retries)
            except RuntimeError as e:
                if "too many retries" not in str(e) and "429" not in str(e):
                    raise
                self.say(f"    Blockscout keeps answering 429 -> pause 10 min ({attempt + 1}/6)")
                time.sleep(600)
        raise RuntimeError("Blockscout: rate limited for ~1 h, stopping (re-run resumes from the cache)")

    def bs_pages(self, url, max_pages=20):
        """all items of a Blockscout v2 list endpoint (50 per page). next_page_params booleans must be lowercase
        (Python's True -> HTTP 422, OBSERVED). More than max_pages -> RuntimeError (never a silently cut list)"""
        items, q = [], ""
        for _ in range(max_pages):
            d = self.bs_get(url + q, timeout=45, retries=2)        # internal-txs is slow: fail fast, skip the tx
            items += d.get("items") or []
            nxt = d.get("next_page_params")
            if not nxt:
                return items
            q = ("&" if "?" in url else "?") + "&".join(
                f"{k}={str(v).lower() if isinstance(v, bool) else v}" for k, v in nxt.items())
        raise RuntimeError(f"more than {max_pages} pages: {url[:80]}")

    def bs_logs(self, address, start, end):
        """adaptive span: aim at ~600 logs per call (the cap is 1,000) -> no wasted oversize calls"""
        out, a_ = [], start
        span = self.spans.get(address, 3000)
        while a_ <= end:
            b_ = min(a_ + span - 1, end)
            url = (f"https://eth.blockscout.com/api?module=logs&action=getLogs&fromBlock={a_}&toBlock={b_}"
                   f"&address={address}&topic0={T_FILL}")
            d = self.bs_get(url)
            res = d.get("result") or []
            if not isinstance(res, list):
                raise RuntimeError(f"blockscout: {str(d)[:200]}")
            if len(res) >= 1000 and b_ > a_:
                span = max(span // 2, 1)
                continue
            for x in res:
                t = x["topics"]
                out.append(dict(address=x["address"].lower(), topics=[(y or "").lower() for y in t], data=x["data"],
                                block=int(x["blockNumber"], 16), ts=int(x["timeStamp"], 16),
                                tx=x["transactionHash"].lower(), log_index=int(x["logIndex"] or "0x0", 16),
                                gas_used=int(x.get("gasUsed") or "0x0", 16), gas_price=int(x.get("gasPrice") or "0x0", 16)))
            a_ = b_ + 1
            if len(res) < 300:
                span = min(int(span * 1.6) + 1, 200_000)
            elif len(res) > 800:
                span = max(int(span * 0.7), 1)
        self.spans[address] = span
        return out

    def bs_logs_v2(self, address, start, end):
        """Blockscout v2 /addresses/{a}/logs, keyset cursor (block_number, index), newest first, 50 per page.
        Used when the keyless /api answers 429 (OBSERVED 2026-11-22 from the cloud; v2 kept answering 200).
        No gasUsed / gasPrice here: gas comes from the tx body (price) and the sampled txs (used, ESTIMATED)."""
        out, cur = [], dict(block_number=end + 1, index=0)
        while cur:
            d = self.bs_get(f"https://eth.blockscout.com/api/v2/addresses/{address}/logs?block_number="
                            f"{cur['block_number']}&index={cur['index']}")
            stop = False
            for x in d.get("items") or []:
                bn = int(x["block_number"])
                if bn < start:
                    stop = True
                    break
                if bn > end:
                    continue
                tp = [(y or "").lower() for y in (x.get("topics") or []) if y]
                if not tp or tp[0] != T_FILL:
                    continue
                out.append(dict(address=address.lower(), topics=tp, data=x.get("data") or "0x", block=bn,
                                ts=iso_ts(x.get("block_timestamp")), tx=x["transaction_hash"].lower(),
                                log_index=int(x.get("index") or 0), gas_used=None, gas_price=None))
            cur = None if stop else d.get("next_page_params")
        return out

    def has_fills(self, address, start, end):
        """cheap presence check before the per-window loop: an idle reactor costs ~7 calls for 90 days, not 90"""
        if self.v2:
            # an idle address makes v2 scan far back and time out (OBSERVED 2026-11-23: 4 x 120 s on an idle
            # reactor, busy ones answer in ~1 s) -> short, bounded try; a timeout = treated as idle, and SAID
            try:
                d = da.http_json(f"https://eth.blockscout.com/api/v2/addresses/{address}/logs?block_number={end + 1}"
                                 f"&index=0", lim=self.lim_bs, timeout=30, retries=2)
            except Exception as e:
                self.say(f"  ⚠ presence check for {address} failed ({type(e).__name__}) -> treated as NO fills "
                         f"(an idle reactor; busy ones answer at once)")
                self.idle_assumed.append(address)
                return False
            return any(int(x["block_number"]) >= start for x in d.get("items") or [])
        # /api getLogs over 100k blocks of an idle address timed out too (OBSERVED 2026-11-23) -> 25k-block steps,
        # newest first (a live reactor answers in the first step), bounded; a failure = treated as idle, and SAID
        span = 25_000
        try:
            for b_ in range(end, start - 1, -span):
                d = da.http_json(f"https://eth.blockscout.com/api?module=logs&action=getLogs&fromBlock="
                                 f"{max(b_ - span + 1, start)}&toBlock={b_}&address={address}&topic0={T_FILL}",
                                 lim=self.lim_bs, timeout=60, retries=2)
                if d.get("result"):
                    return True
        except Exception as e:
            self.say(f"  ⚠ presence check for {address} failed ({type(e).__name__}) -> treated as NO fills")
            self.idle_assumed.append(address)
        return False

    def tx_bodies(self, hashes):
        """publicnode JSON-RPC batch eth_getTransactionByHash (old receipts are pruned there, tx bodies are not)"""
        got, todo = {}, list(hashes)
        for _round in range(4):
            miss = []
            for i in range(0, len(todo), self.a.batch):
                chunk = todo[i:i + self.a.batch]
                body = [{"jsonrpc": "2.0", "id": j, "method": "eth_getTransactionByHash", "params": [h]}
                        for j, h in enumerate(chunk)]
                try:
                    res = da.http_json(self.rpc_url, body, lim=self.lim_rpc, retries=5, timeout=90)
                except Exception as e:
                    self.say(f"    tx batch failed ({str(e)[:60]}), will retry")
                    miss += chunk
                    continue
                by_id = {x.get("id"): x for x in res} if isinstance(res, list) else {}
                for j, h in enumerate(chunk):
                    t = (by_id.get(j) or {}).get("result")
                    if t:
                        got[h] = t
                    else:
                        miss.append(h)
            if not miss:
                break
            todo = miss
            time.sleep(2)
        return got

    # --- HyperSync: Fill logs + their tx (input, gas) + all logs of those txs + blocks (base fee)
    def hs_window(self, reactors, start, end):
        q = {"logs": [{"address": reactors, "topics": [[T_FILL]]}], "join_mode": "JoinAll",
             "field_selection": {
                 "log": ["block_number", "log_index", "transaction_hash", "address", "topic0", "topic1", "topic2",
                         "topic3", "data"],
                 "transaction": ["hash", "from", "to", "input", "value", "gas_used", "effective_gas_price",
                                 "max_priority_fee_per_gas", "l1_fee", "status", "block_number"],
                 "block": ["number", "timestamp", "base_fee_per_gas"]}}
        txs, logs, blocks = {}, defaultdict(list), {}
        for bt in self.hs.all(q, start, end, f"{self.chain} fills", min_span=20, skip_failed=True):
            for b in bt.get("blocks") or []:
                blocks[m.ih(b["number"])] = (m.ih(b.get("timestamp") or 0), m.ih(b.get("base_fee_per_gas") or 0))
            for t in bt.get("transactions") or []:
                txs[t["hash"].lower()] = t
            for lg in bt.get("logs") or []:
                logs[lg["transaction_hash"].lower()].append(lg)
        return txs, logs, blocks

    def hs_failed(self, contracts, start, end):
        """failed txs (status 0) sent to the fillers' contracts / reactors: the cost of lost tries (upper bound: a
        failed call to an executor is not always a UniswapX try)"""
        q = {"transactions": [{"to": contracts, "status": 0}],
             "field_selection": {"transaction": ["hash", "from", "to", "gas_used", "effective_gas_price", "l1_fee",
                                                 "block_number", "status"], "block": ["number", "timestamp"]}}
        self.hs.query(dict(q, from_block=max(end - 1000, start), to_block=end + 1), attempts=2)   # a bad filter -> raises
        out = []
        for bt in self.hs.all(q, start, end, f"{self.chain} failed txs", min_span=200, skip_failed=False):
            out += bt.get("transactions") or []
        return out


def iso_ts(s):
    """'2026-09-03T23:13:59.000000Z' -> unix seconds (UTC)"""
    import calendar
    return calendar.timegm(time.strptime((s or "1970-01-01T00:00:00")[:19], "%Y-%m-%dT%H:%M:%S"))


def topic_addr(t):
    return "0x" + (t or "0x")[-40:].lower()


def decode_fill_log(lg):
    """Fill(orderHash indexed, filler indexed, swapper indexed, nonce) -> dict"""
    tp = lg["topics"]
    data = lg.get("data") or "0x"
    return dict(order_hash=tp[1], filler=topic_addr(tp[2]), swapper=topic_addr(tp[3]),
                nonce=int(data[2:66], 16) if len(data) >= 66 else 0)


def build_records(chain, kind_of, fills, txmeta, base_fees):
    """fills: [{address, topics, data, block, ts, tx, log_index}] ; txmeta: {tx: {input, from, to, gas_used,
    gas_price, l1_fee, prio}} -> one record per Fill with the resolved amounts"""
    per_tx = Counter(f["tx"] for f in fills)
    out = []
    for f in fills:
        d = decode_fill_log(f)
        kind = kind_of[f["address"]]
        t = txmeta.get(f["tx"]) or {}
        rec = dict(chain=chain, reactor=f["address"], kind=kind, block=f["block"], ts=f["ts"], tx=f["tx"],
                   log_index=f["log_index"], fills_in_tx=per_tx[f["tx"]], tx_from=(t.get("from") or "").lower(),
                   tx_to=(t.get("to") or "").lower(), gas_used=t.get("gas_used"), gas_price=t.get("gas_price"),
                   l1_fee=t.get("l1_fee") or 0, max_prio=t.get("max_prio"), base_fee=base_fees.get(f["block"]),
                   sel=(t.get("input") or "")[:10], **d)
        rec["style"] = "direct" if rec["tx_from"] == d["filler"] else "contract"
        rec["decoded"] = False
        if t.get("input"):
            try:
                cands = [o for o in locate_orders(t["input"], kind, f["address"], d["swapper"]) if o[0][2] == d["nonce"]]
            except Exception:
                cands = []
            if cands:
                try:
                    r = resolve(kind, cands[0], d["filler"], f["ts"], f["block"], rec["base_fee"], rec["gas_price"])
                    rec.update(decoded=True, input_token=r["input"][0], input_amt=str(r["input"][1]),
                               outputs=[[x[0], str(x[1]), x[2]] for x in r["outputs"]], phase=r["phase"],
                               excl_filler=r["excl_filler"], override_bps=r["override_bps"],
                               excl_winner=r["excl_winner"], decay_start=r["decay_start"], decay_end=r["decay_end"],
                               unit=r["unit"], after_start=r["after_start"], decay_frac=r["decay_frac"],
                               prio_fee_wei=r.get("prio_fee_wei"), improve_mps=r.get("improve_mps"), approx=r["approx"])
                except Exception as e:
                    rec["decode_err"] = str(e)[:60]
        out.append(rec)
    return out


def transfer_check(rec, logs):
    """resolved amounts vs the tx's ERC-20 Transfer logs: input (swapper -> anyone) and every ERC-20 output
    (-> recipient). None = no logs to check against; True / False = all amounts found / something missing"""
    if not rec.get("decoded") or logs is None:
        return None
    tr = Counter()
    for lg in logs:
        tp = [(x or "").lower() for x in (lg.get("topics") or [lg.get("topic0"), lg.get("topic1"), lg.get("topic2"),
                                                                  lg.get("topic3")])]
        if len(tp) >= 3 and tp[0] == T_TRANSFER and (lg.get("data") or "0x") != "0x":
            try:
                amt = int(lg["data"][:66], 16)
            except ValueError:
                continue
            addr = (lg.get("address") if isinstance(lg.get("address"), str) else (lg.get("address") or {}).get("hash"))
            tr[((addr or "").lower(), topic_addr(tp[1]), topic_addr(tp[2]), amt)] += 1
    ok = any(k[0] == rec["input_token"] and k[1] == rec["swapper"] and k[3] == int(rec["input_amt"]) for k in tr)
    for tok, amt, rcp in rec["outputs"]:
        if tok == NATIVE:
            continue
        ok = ok and any(k[0] == tok and k[2] == rcp and k[3] == int(amt) for k in tr)
    return ok


def dex_counts(logs):
    if logs is None:
        return None, None
    sw, fl = da.swap_topics(), da.flash_topics()
    t0s = []
    for lg in logs:
        tp = lg.get("topics") or [lg.get("topic0")]
        t0s.append((tp[0] or "").lower() if tp else "")
    return sum(1 for t in t0s if t in sw), sum(1 for t in t0s if t in fl)


def tx_flows(logs, addrs, native=None, weth=None):
    """net ERC-20 flow (token -> int, + = received) of the filler side (Fill.filler + tx.from) in one tx.
    native=None (logs only): WETH and ETH are treated as one coin and the order's native outputs are subtracted at
    valuation; a DEX/router paying native ETH to the filler is then invisible.
    native=[(from, to, wei), ...] (internal txs + the top-level value): FULL accounting, ETH booked under `weth`,
    WETH Deposit/Withdrawal of the filler side booked too (wrap/unwrap is not a Transfer) -> nothing is subtracted
    later (the ETH paid to the reactor is in `native`). Profit swept to a third address = outflow (LOWER bound)."""
    if logs is None:
        return None
    net = Counter()
    if native is not None and weth:
        for frm, to, wei in native:
            v = int(wei)
            if to in addrs and frm not in addrs:
                net[weth] += v
            elif frm in addrs and to not in addrs:
                net[weth] -= v
        for lg in logs:
            tp = [(x or "").lower() for x in (lg.get("topics") or [])]
            adr = lg.get("address") if isinstance(lg.get("address"), str) else (lg.get("address") or {}).get("hash")
            if (adr or "").lower() == weth and len(tp) >= 2 and tp[0] in (T_WETH_DEPOSIT, T_WETH_WITHDRAW) \
                    and topic_addr(tp[1]) in addrs:
                try:
                    wad = int((lg.get("data") or "0x")[:66], 16)
                except ValueError:
                    continue
                net[weth] += wad if tp[0] == T_WETH_DEPOSIT else -wad
    for lg in logs:
        tp = [(x or "").lower() for x in (lg.get("topics") or [])]
        if len(tp) >= 3 and tp[0] == T_TRANSFER and (lg.get("data") or "0x") != "0x":
            try:
                amt = int(lg["data"][:66], 16)
            except ValueError:
                continue
            tok = (lg.get("address") if isinstance(lg.get("address"), str) else (lg.get("address") or {}).get("hash")) or ""
            frm, to = topic_addr(tp[1]), topic_addr(tp[2])
            if to in addrs and frm not in addrs:
                net[tok.lower()] += amt
            elif frm in addrs and to not in addrs:
                net[tok.lower()] -= amt
    return {k: str(v) for k, v in net.items() if v}


# ------------------------------------------------------------------ per-chain collection (cached per window)
def check_reactors(src, chain, say):
    ok = []
    for name, addr, kind in REACTORS[chain]:
        n = src.code_len(addr)
        p2 = src.call(addr, SEL["permit2"])
        fc = src.call(addr, SEL["feeController"])
        good = n > 0 and p2 and p2[-40:].lower() == PERMIT2[2:]
        fee = (fc and int(fc, 16) != 0)
        say(f"  reactor {name:17} {addr}  code {n:>6} B · permit2() {'= Permit2' if good else 'MISSING'}"
            f" · feeController {'SET (protocol fee outputs are NOT in the decode -> check)' if fee else 'none'}"
            f"{'' if good else '  -> skipped'}")
        if good:
            ok.append((name, addr, kind, bool(fee)))
    return ok


def collect(chain, a, src, reactors, start, head, t_start, t_head, cache_dir, say):
    kind_of = {r[1]: r[2] for r in reactors}
    if not src.use_hs:
        key = os.path.join(cache_dir, f"{chain}_active_{start}_{head}.json")
        if os.path.exists(key):
            with open(key) as f:
                act = json.load(f)
        else:
            # a reactor with fills in ANY cached window is active, no presence call (2026-11-23: a timed-out check
            # marked ExclDutch, 60k fills, as idle). Only reactors never seen in the cache are checked.
            seen = set()
            for fn in os.listdir(cache_dir):
                pr = fn[:-5].split("_") if fn.endswith(".json") else []
                if len(pr) == 4 and pr[0] == chain and pr[1].isdigit() and pr[2].isdigit() and pr[3].isdigit():
                    with open(os.path.join(cache_dir, fn)) as f:
                        seen |= {x.get("reactor") for x in json.load(f)}
            act = [r[1] for r in reactors if r[1] in seen or src.has_fills(r[1], start, head)]
            if not src.idle_assumed:                          # a failed check is never cached
                with open(key, "w") as f:
                    json.dump(act, f)
        say(f"  reactors with fills in the range: {len(act)}/{len(reactors)} (the others are not queried per window)")
        reactors = [r for r in reactors if r[1] in act]
    bps = (head - start) / max(t_head - t_start, 1)              # blocks per second, measured
    win = max(int(86400 * bps * a.window_days), 100)
    recs = []
    # any cached window that covers blocks we need is reused (a re-run has a new head -> other window edges;
    # 2026-11-23: a worker restart killed a 90-day run after ~50 windows), only the gaps are fetched
    cached = []
    for fn in os.listdir(cache_dir):
        pr = fn[:-5].split("_") if fn.endswith(".json") else []
        if len(pr) == 4 and pr[0] == chain and pr[3] == str(len(reactors)) and pr[1].isdigit() and pr[2].isdigit():
            cached.append((int(pr[1]), int(pr[2]), os.path.join(cache_dir, fn)))
    cached.sort()
    wins, pos = [], start
    while pos <= head:
        hit = [c for c in cached if c[0] <= pos <= c[1]]
        if hit:
            c = max(hit, key=lambda c: c[1])
            wins.append((pos, min(c[1], head), c[2]))
            pos = c[1] + 1
            continue
        nxt = min([c[0] for c in cached if c[0] > pos] or [head + 1])
        we = min(pos + win - 1, nxt - 1, head)
        wins.append((pos, we, None))
        pos = we + 1
    for i, (ws, we, cpath) in enumerate(wins):
        if cpath:
            with open(cpath) as f:
                got = [r for r in json.load(f) if ws <= r["block"] <= we]
            recs += got
            say(f"  window {i + 1}/{len(wins)} blocks {ws:,}-{we:,}: {len(got):,} fills (cache)")
            continue
        path = os.path.join(cache_dir, f"{chain}_{ws}_{we}_{len(reactors)}.json")
        t0 = time.time()
        if not src.use_hs:
            fills = []
            for _, addr, _, _ in reactors:
                fills += src.bs_logs_v2(addr, ws, we) if src.v2 else src.bs_logs(addr, ws, we)
            hashes = sorted({f["tx"] for f in fills})
            bodies = src.tx_bodies(hashes)
            meta = {}
            gas = {f["tx"]: (f["gas_used"], f["gas_price"]) for f in fills}
            for h in hashes:
                b = bodies.get(h) or {}
                meta[h] = dict(input=b.get("input"), to=b.get("to"), **{"from": b.get("from")},
                               gas_used=gas[h][0], gas_price=gas[h][1] if gas[h][1] is not None else
                               (int(b["gasPrice"], 16) if b.get("gasPrice") else None),
                               max_prio=int(b["maxPriorityFeePerGas"], 16) if b.get("maxPriorityFeePerGas") else None)
            got = build_records(chain, kind_of, fills, meta, {})
            missing = sum(1 for h in hashes if h not in bodies)
            for r in got:
                r["n_logs"] = None
        else:
            txs, logs, blocks = src.hs_window([r[1] for r in reactors], ws, we)
            fills, meta = [], {}
            for h, ls in logs.items():
                for lg in ls:
                    if (lg.get("topic0") or "").lower() == T_FILL and (lg.get("address") or "").lower() in kind_of:
                        bn = m.ih(lg["block_number"])
                        fills.append(dict(address=lg["address"].lower(), block=bn, ts=blocks.get(bn, (0, 0))[0], tx=h,
                                          topics=[(lg.get(k) or "").lower() for k in ("topic0", "topic1", "topic2", "topic3")],
                                          data=lg.get("data") or "0x", log_index=m.ih(lg["log_index"])))
            for h in {f["tx"] for f in fills}:
                t = txs.get(h) or {}
                meta[h] = dict(input=t.get("input"), to=t.get("to"), **{"from": t.get("from")},
                               gas_used=m.ih(t.get("gas_used") or 0), gas_price=m.ih(t.get("effective_gas_price") or 0),
                               l1_fee=m.ih(t.get("l1_fee") or 0),
                               max_prio=m.ih(t["max_priority_fee_per_gas"]) if t.get("max_priority_fee_per_gas") else None)
            got = build_records(chain, kind_of, fills, meta, {b: v[1] for b, v in blocks.items()})
            missing = sum(1 for f in fills if f["tx"] not in txs)
            for r in got:
                ls = logs.get(r["tx"])
                only_fills = ls is not None and all((x.get("topic0") or "").lower() == T_FILL for x in ls)
                lg2 = None if (ls is None or only_fills) else [dict(x, topics=[x.get("topic0"), x.get("topic1"),
                                                                                 x.get("topic2"), x.get("topic3")]) for x in ls]
                r["n_logs"] = len(ls) if lg2 is not None else None
                r["swaps"], r["flash"] = dex_counts(lg2)
                r["check"] = transfer_check(r, lg2)
                r["flows"] = tx_flows(lg2, {r["filler"], r["tx_from"]})
        got.sort(key=lambda r: (r["block"], r["log_index"]))
        with open(path, "w") as f:
            json.dump(got, f)
        recs += got
        dec = sum(1 for r in got if r["decoded"])
        say(f"  window {i + 1}/{len(wins)} blocks {ws:,}-{we:,}: {len(got):,} fills, decoded {dec:,}"
            f"{f', tx bodies missing {missing}' if missing else ''} ({time.time() - t0:.0f} s)")
    return recs


def needs_full(c, rs):
    """the extra 3+ calls (all log pages, internal txs = native ETH) are paid only where the number matters and
    logs-only can be wrong: the TAIL (a few huge fills decide the pie) and V2 open-phase fills whose log list may be
    cut (exactly 50 = one Blockscout page). Cloud Blockscout allows ~30 calls then 429 for ~10 min (OBSERVED
    2026-11-23) -> full accounting for all ~950 sampled txs ≈ 10 h. Body fills stay logs-only (invisible native ETH
    -> not flat -> excluded = LOWER bound); other cut lists are left unmeasured (flows None)"""
    lg = c.get("logs")
    if any(r.get("tail") for r in rs):
        return True
    return lg is not None and len(lg) == 50 and any(r["kind"] == "v2" and r.get("phase") in ADDRESSABLE for r in rs)


def stable_sample(rng, rows, n, cache):
    """random sample of n rows; a drawn tx that is NOT cached is swapped for an unused cached tx of the SAME day when
    there is one -> the day mix stays random (the cache holds an older 3-day sample: reusing it blindly would
    over-weight those days), but a re-run with a new head block does not fetch ~900 new txs (cloud Blockscout:
    ~30 calls, then 429 for 10 min, OBSERVED 2026-11-23)"""
    cached = lambda r: isinstance(cache.get(r["tx"]), (dict, list))       # noqa: E731
    draw = rng.sample(rows, min(len(rows), n))
    taken = {id(r) for r in draw}
    spare = defaultdict(list)
    for r in rows:
        if cached(r) and id(r) not in taken:
            spare[r["ts"] // 86400].append(r)
    for v in spare.values():
        rng.shuffle(v)
    out = []
    for r in draw:
        sp = spare.get(r["ts"] // 86400)
        out.append(sp.pop() if not cached(r) and sp else r)
    return out


def dex_sample_eth(src, recs, n, cache_dir, say, tail=25):
    """Ethereum: Blockscout v2 logs for a sample of fill txs (per reactor: top `tail` addressable by |GROSS| + n random
    addressable + n/4 others) -> DEX swaps + self-check + token flows"""
    path = os.path.join(cache_dir, "ethereum_txlogs.json")
    cache = {}
    if os.path.exists(path):
        with open(path) as f:
            cache = json.load(f)
    # the question is "what can a permissionless no-inventory filler get" -> sample the ADDRESSABLE fills (outside the
    # RFQ window) first; a smaller random sample of the rest keeps the overall callback-share line honest
    # PER REACTOR (one busy reactor must not eat the whole sample) + the TAIL: the top-`tail` addressable fills by
    # price-based |GROSS| are always checked on-chain, because a few huge fills decide the pie and their price-based
    # margin is the noisiest (crash minutes: 5-min prices lag the market by up to ~10 %, OBSERVED 2026-10-29)
    rng = random.Random(7)
    pick = []
    for reactor in sorted({r["reactor"] for r in recs}):
        priced = [r for r in recs if r["reactor"] == reactor and r.get("in_usd") and r.get("gross") is not None]
        addr = [r for r in priced if r.get("phase") in ADDRESSABLE]
        rest = [r for r in priced if r.get("phase") not in ADDRESSABLE]
        top = sorted((r for r in addr if not r.get("outlier")), key=lambda r: -abs(r["gross"]))[:tail]
        for r in top:
            r["tail"] = True
        body = [r for r in addr if not r.get("tail")]
        pick += top + stable_sample(rng, body, n, cache) + stable_sample(rng, rest, max(n // 4, 50), cache)
    pick = list({r["tx"]: r for r in pick}.values())
    by_tx = defaultdict(list)
    for r in recs:
        by_tx[r["tx"]].append(r)
    for i, r in enumerate(pick):
        c0 = cache.get(r["tx"])
        if isinstance(c0, list):
            c0 = cache[r["tx"]] = dict(logs=c0, gas_used=None)
        if not (isinstance(c0, dict) and (c0.get("v") == 2 or not needs_full(c0, by_tx[r["tx"]]))):
            try:
                base = f"https://eth.blockscout.com/api/v2/transactions/{r['tx']}"
                logs = [dict(address=(x.get("address") or {}).get("hash", "").lower(),
                             topics=[(t or "").lower() for t in (x.get("topics") or []) if t],
                             data=x.get("data") or "0x") for x in src.bs_pages(base + "/logs")]
                t = src.bs_get(base)
                native = [((x.get("from") or {}).get("hash", "").lower(), (x.get("to") or {}).get("hash", "").lower(),
                           str(x.get("value") or "0")) for x in src.bs_pages(base + "/internal-transactions")
                          if int(x.get("value") or 0) and x.get("success", True) is not False]
                native.append(((t.get("from") or {}).get("hash", "").lower(), ((t.get("to") or {}) or {}).get("hash", "").lower(),
                               str(t.get("value") or "0")))       # the top-level call's own value
                cache[r["tx"]] = dict(v=2, logs=logs, native=native, gas_used=int(t.get("gas_used") or 0) or None)
            except Exception as e:
                cache[r["tx"]] = c0 if isinstance(c0, dict) else None      # keep the logs-only entry (approx.)
                say(f"    tx logs {r['tx'][:12]} failed ({str(e)[:40]})" + (" -> logs-only kept" if c0 else ""))
        if (i + 1) % 50 == 0:
            say(f"    DEX check {i + 1}/{len(pick)} txs")
            with open(path, "w") as f:
                json.dump(cache, f)
    with open(path, "w") as f:
        json.dump(cache, f)
    for h in {r["tx"] for r in pick}:
        c = cache.get(h)
        if isinstance(c, list):                       # cache from before gas_used was stored
            c = dict(logs=c, gas_used=None)
        lg = c.get("logs") if c else None
        for r in by_tx[h]:
            if c and c.get("gas_used") and not r.get("gas_used"):
                r["gas_used"], r["gas_est"] = c["gas_used"], False
            r["swaps"], r["flash"] = dex_counts(lg)
            r["n_logs"] = len(lg) if lg is not None else None
            r["check"] = transfer_check(r, lg)
            nat = c.get("native") if c else None
            cut = lg is not None and len(lg) == 50 and c.get("v") != 2      # maybe one page of more -> not measured
            r["flows"] = None if cut else tx_flows(lg, {r["filler"], r["tx_from"]}, native=nat, weth=WETH["ethereum"])
            r["native_seen"] = nat is not None
    return len(pick)


# ------------------------------------------------------------------ prices
def price_all(chain, recs, a, cache_dir, say):
    path = os.path.join(cache_dir, f"{chain}_llama_{a.price_bucket}.json")
    cache = {}
    if os.path.exists(path):
        with open(path) as f:
            cache = {(int(k.split("|")[0]), k.split("|")[1]): (tuple(v) if v else None) for k, v in json.load(f).items()}
    weth = WETH[chain]
    need = defaultdict(set)
    for r in recs:
        if r.get("decoded"):
            b = r["ts"] // a.price_bucket
            need[b] |= {r["input_token"], weth} | {(o[0] if o[0] != NATIVE else weth) for o in r["outputs"]}
            need[b] |= set((r.get("flows") or {}).keys())
    todo = [b for b, toks in need.items() if any((b, t) not in cache for t in toks)]
    say(f"  prices: {len(need):,} {a.price_bucket // 60}-min buckets, {len(todo):,} to fetch from DefiLlama")
    lock, done, last = threading.Lock(), [0], [time.time()]

    def one(b):
        local = {}
        da.llama_at(LLAMA_CHAIN[chain], sorted(need[b]), b * a.price_bucket + a.price_bucket // 2, local, a.price_bucket)
        with lock:
            cache.update(local)
            done[0] += 1
            if time.time() - last[0] > 20:
                last[0] = time.time()
                say(f"    prices {done[0]:,}/{len(todo):,} buckets")
                save()

    def save():
        with open(path, "w") as f:
            json.dump({f"{k[0]}|{k[1]}": v for k, v in cache.items()}, f)

    with ThreadPoolExecutor(a.llama_threads) as ex:
        list(ex.map(one, todo))
    save()
    for r in recs:
        if not r.get("decoded"):
            continue
        b = r["ts"] // a.price_bucket
        px = lambda t: cache.get((b, weth if t == NATIVE else t))     # noqa: E731
        pin = px(r["input_token"])
        outs = [px(o[0]) for o in r["outputs"]]
        pe = px(weth)
        r["in_sym"] = pin[2] if pin else "?"
        r["out_sym"] = (outs[0][2] if outs and outs[0] else "?") if r["outputs"] else "?"
        if r["outputs"] and r["outputs"][0][0] == NATIVE:
            r["out_sym"] = "ETH"
        r["pair"] = f"{r['in_sym']}->{r['out_sym']}"
        r["in_usd"] = int(r["input_amt"]) / 10 ** pin[1] * pin[0] if pin else None
        r["out_usd"] = sum(int(o[1]) / 10 ** p[1] * p[0] for o, p in zip(r["outputs"], outs)) if all(outs) else None
        r["fee_usd"] = sum(int(o[1]) / 10 ** p[1] * p[0] for o, p in zip(r["outputs"], outs)
                           if o[2] != r["swapper"]) if all(outs) else None
        r["eth_usd"] = pe[0] if pe else None
        r["realized"] = r["flat"] = None
        if r["in_usd"] is not None and r["out_usd"] is not None:
            r["gross"] = r["in_usd"] - r["out_usd"]
            # a margin > 20 % of the order = a bad price (mock / illiquid token): kept in counts, out of $ stats
            r["outlier"] = abs(r["gross"]) > 0.2 * max(r["in_usd"], 1e-9)
            r["stable_pair"] = r["in_sym"].upper() in m.STABLE and r["out_sym"].upper() in m.STABLE
        else:
            r["gross"] = r["net"] = None
    realize(recs, cache, a.price_bucket, weth)


def realize(recs, cache, bucket, weth):
    """REALIZED profit per tx from the filler side's token flows (tx_flows), WETH and ETH as one coin: the order's
    native outputs are taken off the WETH balance (unwrap + pay is not a Transfer). flat = no leg left over bigger than
    5 % of the tx's input $ -> the filler bought the outputs in the same tx (callback). A DEX that pays native ETH
    straight to the filler is invisible -> a big -WETH leg -> not flat -> excluded (not counted as a loss).
    The tx's realized $ is split over its fills by input $."""
    by_tx = defaultdict(list)
    for r in recs:
        if r.get("decoded") and r.get("flows") is not None:
            by_tx[r["tx"]].append(r)
    for h, rs in by_tx.items():
        b = rs[0]["ts"] // bucket
        net = Counter({t: int(v) for t, v in rs[0]["flows"].items()})
        for r in rs:
            if r.get("native_seen"):                  # full accounting: the ETH paid out is already in the flows
                continue
            for o in r["outputs"]:
                if o[0] == NATIVE:
                    net[weth] -= int(o[1])
        vals, ok = [], True
        for t, v in net.items():
            if not v:
                continue
            p = cache.get((b, t))
            if not p:
                ok = False
                break
            vals.append(v / 10 ** p[1] * p[0])
        tin = sum(r["in_usd"] or 0 for r in rs)
        if not ok or tin <= 0 or any(r.get("in_usd") is None for r in rs):
            continue
        real = sum(vals)
        flat = max([abs(x) for x in vals] or [0]) <= 0.05 * tin
        for r in rs:
            r["realized"], r["flat"] = real * r["in_usd"] / tin, flat


def apply_gas(recs):
    """gas share of each fill in USD, NET = GROSS - gas. A fill without gas_used (Blockscout v2) takes the median
    gas_used per fill of the sampled txs of the same filler (else of all sampled) -> gas_est = True (ESTIMATED)"""
    known = defaultdict(list)
    for r in recs:
        if r.get("gas_used") and not r.get("gas_est"):
            known[r["filler"]].append(r["gas_used"] / max(r["fills_in_tx"], 1))
    allk = sorted(x for v in known.values() for x in v)
    med = {f: sorted(v)[len(v) // 2] for f, v in known.items()}
    for r in recs:
        if not r.get("gas_used") or r.get("gas_est"):
            g = med.get(r["filler"]) or (allk[len(allk) // 2] if allk else None)
            r["gas_used"], r["gas_est"] = (int(g * max(r["fills_in_tx"], 1)) if g else None), True
        if r.get("eth_usd") is None:
            r["gas_usd"] = None
        else:
            wei = (r["gas_used"] or 0) * (r["gas_price"] or 0) + (r["l1_fee"] or 0)
            r["gas_usd"] = wei / 1e18 * r["eth_usd"] / max(r["fills_in_tx"], 1)
        r["net"] = r["gross"] - (r["gas_usd"] or 0) if r.get("gross") is not None else None
        r["realized_net"] = r["realized"] - (r["gas_usd"] or 0) if r.get("realized") is not None else None


# ------------------------------------------------------------------ report
def share_line(counter, total, n=5):
    if not total:
        return "-"
    return " · ".join(f"{k[:10]}… {100 * v / total:.0f} %" for k, v in counter.most_common(n))


def report(chain, a, recs, reactors, days, failed, n_dex, say):
    pct, fmt = da.pct, da.fmt
    scale = 30.0 / days
    L = [f"UNISWAPX FILLS · {chain} · last {days:g} days · {time.strftime('%Y-%m-%d', time.gmtime())} · "
         f"counts OBSERVED · amounts EXACT (decoded orders) · USD ESTIMATED (DefiLlama {a.price_bucket // 60}-min)"]
    summ = {}
    for name, addr, kind, fee in reactors:
        rs = [r for r in recs if r["reactor"] == addr]
        L.append(f"\n== {name} ({kind}) {addr} ==")
        if not rs:
            L.append("  no fills in the window")
            continue
        dec = [r for r in rs if r["decoded"]]
        pr = [r for r in dec if r.get("gross") is not None and not r.get("outlier")]
        L.append(f"  fills {len(rs):,} ({len(rs) * scale:,.0f}/30 d) · txs {len({r['tx'] for r in rs}):,} · decoded "
                 f"{len(dec):,} ({100 * len(dec) / len(rs):.1f} %) · priced {len(pr):,} · price outliers "
                 f"{sum(1 for r in dec if r.get('outlier'))}")
        vol = [r["in_usd"] for r in dec if r.get("in_usd") and not r.get("outlier")]
        L.append(f"  volume ${sum(vol):,.0f} (≈ ${sum(vol) * scale:,.0f}/30 d) · order size p10 ${fmt(pct(vol, .1))} "
                 f"p50 ${fmt(pct(vol, .5))} p90 ${fmt(pct(vol, .9))}")
        cnt = Counter(r["filler"] for r in rs)
        volc = Counter()
        for r in dec:
            if r.get("in_usd") and not r.get("outlier"):
                volc[r["filler"]] += r["in_usd"]
        L.append(f"  fillers (Fill.filler) {len(cnt)} · by count: {share_line(cnt, len(rs))}")
        L.append(f"  by $ volume: {share_line(volc, sum(volc.values()))}")
        eoa = Counter(r["tx_from"] for r in rs)
        L.append(f"  sending EOAs {len(eoa)} · top 3 by count: {share_line(eoa, len(rs), 3)}")
        # margin
        g = [r["gross"] for r in pr]
        n_ = [r["net"] for r in pr]
        gsum, nsum = sum(g), sum(n_)
        top10 = sum(sorted((x for x in n_ if x > 0), reverse=True)[:10])
        pos = sum(x for x in n_ if x > 0)
        L.append(f"  filler GROSS per fill (input $ - outputs $): p10 ${fmt(pct(g, .1), 2)} p50 ${fmt(pct(g, .5), 2)} "
                 f"p90 ${fmt(pct(g, .9), 2)} · sum ${gsum:,.0f} (≈ ${gsum * scale:,.0f}/30 d)")
        L.append(f"  filler NET per fill (- gas share): p10 ${fmt(pct(n_, .1), 2)} p50 ${fmt(pct(n_, .5), 2)} "
                 f"p90 ${fmt(pct(n_, .9), 2)} · sum ${nsum:,.0f} (≈ ${nsum * scale:,.0f}/30 d) · positive part "
                 f"${pos * scale:,.0f}/30 d · top 10 fills = {100 * top10 / pos:.0f} % of it" if pos else
                 f"  filler NET: sum ${nsum:,.0f}")
        bp = [10000 * r["gross"] / r["in_usd"] for r in pr if r["in_usd"]]
        L.append(f"  GROSS in bps of the order: p10 {fmt(pct(bp, .1), 1)} p50 {fmt(pct(bp, .5), 1)} p90 {fmt(pct(bp, .9), 1)}"
                 f" · gas per fill p50 ${fmt(pct([r['gas_usd'] for r in pr if r.get('gas_usd') is not None], .5), 3)}")
        ge = sum(1 for r in pr if r.get("gas_est"))
        if ge:
            L.append(f"  gas used ESTIMATED for {ge}/{len(pr)} fills (median per filler of the sampled txs; v2 logs carry no gas)")
        st = [10000 * r["gross"] / r["in_usd"] for r in pr if r.get("stable_pair") and r["in_usd"]]
        if st:
            L.append(f"  cross-check stable->stable fills ({len(st)}, price noise ~0): GROSS bps p50 {pct(st, .5):.1f} "
                     f"p90 {pct(st, .9):.1f}")
        fees = [r["fee_usd"] for r in pr if r.get("fee_usd")]
        if fees:
            L.append(f"  fee outputs (recipient != swapper, paid by the filler, inside GROSS): {len(fees)} fills, "
                     f"sum ${sum(fees):,.0f}")
        # phases
        ph = Counter(r.get("phase") for r in dec)
        phn = defaultdict(float)
        for r in pr:
            phn[r["phase"]] += r["net"]
        L.append("  phase at fill (count · NET $): " + " · ".join(
            f"{k} {v} ({100 * v / len(dec):.0f} %) ${phn.get(k, 0):,.0f}" for k, v in ph.most_common()))
        ex = [r for r in dec if r.get("excl_filler") and r["excl_filler"] != NATIVE]
        if ex:
            L.append(f"  orders with an RFQ exclusive filler: {len(ex)} ({100 * len(ex) / len(dec):.0f} %) · filled by that "
                     f"filler {100 * sum(1 for r in ex if r['excl_winner']) / len(ex):.0f} % · override bps p50 "
                     f"{fmt(pct([r['override_bps'] for r in ex], .5))}")
        aft = [r["after_start"] for r in dec if r.get("after_start") is not None]
        unit = dec[0].get("unit") if dec else ""
        if aft:
            L.append(f"  fill vs decayStart ({unit}): p10 {fmt(pct(aft, .1))} p50 {fmt(pct(aft, .5))} p90 {fmt(pct(aft, .9))}"
                     f" · before/at start {100 * sum(1 for x in aft if x <= 0) / len(aft):.0f} %")
        dfr = [r["decay_frac"] for r in dec if r.get("decay_frac") is not None and r["phase"] in ("decay", "after_decay")]
        if dfr:
            L.append(f"  open-decay fills: share of the decay used p10 {pct(dfr, .1):.2f} p50 {pct(dfr, .5):.2f} "
                     f"p90 {pct(dfr, .9):.2f} (0 = start price, 1 = floor)")
        if kind == "prio":
            pf = [r["prio_fee_wei"] / 1e9 for r in dec if r.get("prio_fee_wei") is not None]
            im = [r["improve_mps"] / 1000 for r in dec if r.get("improve_mps") is not None]
            if pf:
                L.append(f"  winners' priority fee above baseline (gwei): p50 {pct(pf, .5):.6f} p90 {pct(pf, .9):.6f} · "
                         f"user improvement bps p50 {pct(im, .5):.1f} p90 {pct(im, .9):.1f}")
        mp = [r["max_prio"] / 1e9 for r in rs if r.get("max_prio") is not None]
        if mp and chain == "ethereum":
            L.append(f"  maxPriorityFeePerGas (gwei, upper bound of the tip per gas): p50 {pct(mp, .5):.2f} p90 {pct(mp, .9):.2f}")
        # style
        sty = Counter(r["style"] for r in rs)
        L.append(f"  style: direct EOA fill (inventory) {sty['direct']} · via contract {sty['contract']}")
        dx = [r for r in rs if r.get("swaps") is not None]
        if dx:
            w = sum(1 for r in dx if r["swaps"] > 0)
            wn = sum(r["net"] for r in dx if r["swaps"] > 0 and r.get("net") is not None and not r.get("outlier"))
            alln = sum(r["net"] for r in dx if r.get("net") is not None and not r.get("outlier"))
            L.append(f"  DEX swap logs in the same tx (callback-style, no inventory needed): {w}/{len(dx)} fills "
                     f"({100 * w / len(dx):.0f} %) · their NET ${wn:,.0f} of ${alln:,.0f} · flash loan in "
                     f"{sum(1 for r in dx if r['flash'])}" + (" (sample)" if chain == "ethereum" else ""))
        ck = [r["check"] for r in rs if r.get("check") is not None]
        if ck:
            L.append(f"  self-check decoded amounts == Transfer logs: {sum(ck)}/{len(ck)} ({100 * sum(ck) / len(ck):.0f} %)")
        lr = [r for r in dec if r.get("realized_net") is not None]
        cbf = [r for r in lr if (r.get("swaps") or 0) > 0 and r.get("flat")]
        acb = [r for r in cbf if r["phase"] in ADDRESSABLE]
        n_addr_all = sum(1 for r in dec if r.get("phase") in ADDRESSABLE)
        n_addr_logs = sum(1 for r in lr if r["phase"] in ADDRESSABLE)
        real30 = None
        if lr:
            rn = [r["realized_net"] for r in cbf]
            L.append(f"  REALIZED on-chain (token flows of filler + sender; noise only on the leftover): fills with logs "
                     f"{len(lr)} · flat DEX-callback {len(cbf)} ({100 * len(cbf) / len(lr):.0f} %) · their NET p10 "
                     f"${fmt(pct(rn, .1), 2)} p50 ${fmt(pct(rn, .5), 2)} p90 ${fmt(pct(rn, .9), 2)} sum ${sum(rn):,.0f}")
            if n_addr_logs:
                # BODY = random addressable sample, scaled to all non-tail addressable fills · TAIL = the top fills by
                # |price GROSS|, all checked on-chain -> counted exactly once, never scaled
                n_tail = sum(1 for r in dec if r.get("phase") in ADDRESSABLE and r.get("tail"))
                body_logs = sum(1 for r in lr if r["phase"] in ADDRESSABLE and not r.get("tail"))
                an = [r["realized_net"] for r in acb if not r.get("tail")]
                tl = [r for r in acb if r.get("tail")]
                body30 = sum(an) * ((n_addr_all - n_tail) / body_logs) * scale if body_logs else 0.0
                tail30 = sum(r["realized_net"] for r in tl) * scale
                real30 = body30 + tail30
                L.append(f"  REALIZED, addressable BODY (random sample): {len(an)}/{body_logs} sampled fills are flat "
                         f"DEX-callback · NET p10 ${fmt(pct(an, .1), 2)} p50 ${fmt(pct(an, .5), 2)} p90 ${fmt(pct(an, .9), 2)} "
                         f"sum ${sum(an):,.0f} -> scaled to {n_addr_all - n_tail} fills ≈ ${body30:,.0f}/30 d")
                tl_all = [r for r in lr if r["phase"] in ADDRESSABLE and r.get("tail")]
                if tl_all:
                    gp = sum(r["net"] for r in tl_all if r.get("net") is not None)
                    L.append(f"  REALIZED, addressable TAIL (top {n_tail} by |price GROSS|, all checked): {len(tl_all)} with logs · "
                             f"price-based NET ${gp:,.0f} vs REALIZED (flat callback only) ${sum(r['realized_net'] for r in tl):,.0f} "
                             f"({len(tl)} flat) ≈ ${tail30:,.0f}/30 d")
                    for r in sorted(tl, key=lambda r: -r["realized_net"])[:5]:
                        L.append(f"    {time.strftime('%Y-%m-%d', time.gmtime(r['ts']))} {r['phase']:<11} {r['pair']:<14} "
                                 f"in ${r['in_usd']:,.0f} · price NET ${r['net']:,.0f} · REALIZED ${r['realized_net']:,.0f} · "
                                 f"filler {r['filler'][:10]} · tx {r['tx'][:12]}")
                L.append(f"  REALIZED pie (body + tail) ≈ ${real30:,.0f}/30 d (all fillers of this kind)"
                         + (f" · ⚠ tail = {100 * tail30 / real30:.0f} %" if real30 > 0 and tail30 / real30 > .5 else ""))
                fa = Counter(r["filler"] for r in acb)
                if acb:
                    L.append(f"  flat DEX-callback fillers in the open phases: {len(fa)} · {share_line(fa, len(acb), 3)}")
        ap = [r for r in pr if r["phase"] in ADDRESSABLE]
        apn = sum(r["net"] for r in ap)
        app = sum(r["net"] for r in ap if r["net"] > 0)
        L.append(f"  ADDRESSABLE for a permissionless filler (phase open/decay/after/override): {len(ap)} fills, NET "
                 f"${apn * scale:,.0f}/30 d (positive part ${app * scale:,.0f}/30 d)")
        # month table
        bym = defaultdict(lambda: [0, 0.0, 0.0, Counter()])
        for r in rs:
            b = bym[da.month(r["ts"])]
            b[0] += 1
            b[3][r["filler"]] += 1
            if r.get("gross") is not None and not r.get("outlier"):
                b[1] += r["in_usd"]
                b[2] += r["net"]
        L.append("  per month (fills · volume · NET · leader share): " + " · ".join(
            f"{k} {v[0]} ${v[1]:,.0f} ${v[2]:,.0f} {100 * v[3].most_common(1)[0][1] / v[0]:.0f} %" for k, v in sorted(bym.items())))
        # concentration
        conc = []
        pair = Counter()
        day = Counter()
        for r in pr:
            if r["net"] > 0:
                pair[r["pair"]] += r["net"]
                day[time.strftime("%Y-%m-%d", time.gmtime(r["ts"]))] += r["net"]
        if pos:
            p1, d1 = pair.most_common(1)[0], day.most_common(1)[0]
            conc.append(f"top pair {p1[0]} {100 * p1[1] / pos:.0f} % · top day {d1[0]} {100 * d1[1] / pos:.0f} % of positive NET")
            if p1[1] / pos > .5 or d1[1] / pos > .5:
                conc.append("⚠ > 50 % concentration")
            L.append("  concentration: " + " · ".join(conc))
        summ[name] = dict(fills30=len(rs) * scale, vol30=sum(vol) * scale, net30=nsum * scale, pos30=pos * scale,
                          addr_net30=apn * scale, addr_pos30=app * scale, real30=real30,
                          leader=cnt.most_common(1)[0][0], leader_share=cnt.most_common(1)[0][1] / len(rs))
    if failed is not None:
        cost = sum(m.ih(t.get("gas_used") or 0) * m.ih(t.get("effective_gas_price") or 0) + m.ih(t.get("l1_fee") or 0)
                   for t in failed) / 1e18
        L.append(f"\n== failed txs to the fillers' contracts + reactors (status 0, upper bound of lost tries) ==\n"
                 f"  {len(failed):,} txs ({len(failed) * scale:,.0f}/30 d) · gas {cost:.4f} ETH total "
                 f"({cost * scale:.4f} ETH/30 d) · senders {len({(t.get('from') or '').lower() for t in failed})}")
    L.append("\n== est. for us (ESTIMATED; RULE: build only if ≥ $500/month NET) ==")
    L.append("  OUR pie = REALIZED NET of flat DEX-callback fills outside the RFQ window (the only kind a no-inventory,")
    L.append("  non-quoter filler can do). Price-based addressable NET shown for reference (5-min price noise: ± tens of bps)")
    for k, s in summ.items():
        pie = max(s.get("real30") or 0, 0)
        L.append(f"  {k:<17} fills/30 d {s['fills30']:,.0f} · leader {100 * s['leader_share']:.0f} % · price-based addressable "
                 f"NET ${s['addr_net30']:,.0f} · REALIZED pie {'-' if s.get('real30') is None else f'${pie:,.0f}'}/30 d "
                 f"→ 2 % ${0.02 * pie:,.0f} · 5 % ${0.05 * pie:,.0f} · 10 % ${0.10 * pie:,.0f} /month")
    if chain == "ethereum":
        L.append("  Ethereum NET is before builder tips paid in ETH (not visible in logs) -> too high")
    say("\n".join(L))
    return L, summ


FILL_COLS = ["ts", "block", "tx", "log_index", "kind", "reactor", "order_hash", "filler", "tx_from", "tx_to", "swapper",
             "style", "fills_in_tx", "decoded", "phase", "excl_winner", "override_bps", "after_start", "unit",
             "decay_frac", "prio_fee_wei", "improve_mps", "pair", "in_usd", "out_usd", "fee_usd", "gross", "gas_usd",
             "net", "realized", "realized_net", "flat", "gas_est", "outlier", "swaps", "flash", "check", "max_prio", "approx"]


def run_chain(chain, a, say):
    say(f"\n######## {chain} ########")
    src = Src(chain, a, say)
    out = os.path.join(a.out_dir, chain)
    cache_dir = os.path.join(a.out_dir, "_cache")
    os.makedirs(out, exist_ok=True)
    os.makedirs(cache_dir, exist_ok=True)
    reactors = check_reactors(src, chain, say)
    if not reactors:
        say(f"{chain}: no reactor passed the on-chain check -> skipped")
        return None
    head = m.ih(src.rpc.call("eth_blockNumber", []))
    t_head = m.ih(src.rpc.call("eth_getBlockByNumber", [hex(head), False])["timestamp"])
    head -= 5                                                 # stay off the reorg edge
    start = m.block_at(src.rpc, t_head - int(a.days * 86400), 1, head)
    t_start = m.ih(src.rpc.call("eth_getBlockByNumber", [hex(start), False])["timestamp"])
    days = (t_head - t_start) / 86400
    say(f"{chain}: blocks {start:,}-{head:,} ({days:.2f} d) · logs via {'HyperSync' if src.use_hs else 'Blockscout'}")
    recs = collect(chain, a, src, reactors, start, head, t_start, t_head, cache_dir, say)
    say(f"{chain}: {len(recs):,} fills · decoded {sum(1 for r in recs if r['decoded']):,}")
    skipped = getattr(src.hs, "skipped_blocks", 0) if src.hs else 0
    if skipped:
        say(f"  ⚠ HyperSync skipped {skipped:,} blocks ({100 * skipped / max(head - start, 1):.2f} % of the range): counts are a LOWER bound")
    if not a.no_price:
        price_all(chain, recs, a, cache_dir, say)
    n_dex = 0
    if not src.use_hs and recs and a.dex_sample:
        n_dex = dex_sample_eth(src, recs, a.dex_sample, cache_dir, say, a.tail_top)
        if not a.no_price:
            price_all(chain, recs, a, cache_dir, say)          # prices for the tokens in the sampled flows
    apply_gas(recs)
    failed = None
    if src.use_hs and recs and not a.no_failed:
        top = [f for f, _ in Counter(r["filler"] for r in recs if r["style"] == "contract").most_common(30)]
        try:
            failed = src.hs_failed(sorted(set(top) | {r[1] for r in reactors}), start, head)
        except Exception as e:
            say(f"  failed-tx query not measured ({str(e)[:80]})")
    L, summ = report(chain, a, recs, reactors, days, failed, n_dex, say)
    for addr in src.idle_assumed:
        L.insert(1, f"⚠ reactor {addr}: presence check timed out -> ASSUMED no fills (0 in the 3-day sample)")
    if skipped:
        L.insert(1, f"⚠ HyperSync skipped {skipped:,} blocks ({100 * skipped / max(head - start, 1):.2f} %): LOWER bound")
    with open(os.path.join(out, "report.txt"), "w") as f:
        f.write("\n".join(L) + "\n")
    da.write_csv(os.path.join(out, "fills.csv"), recs, FILL_COLS)
    by = defaultdict(lambda: [0, 0.0, 0.0, 0.0, Counter()])
    for r in recs:
        b = by[(r["kind"], r["reactor"], da.month(r["ts"]))]
        b[0] += 1
        b[4][r["filler"]] += 1
        if r.get("gross") is not None and not r.get("outlier"):
            b[1] += r["in_usd"]
            b[2] += r["gross"]
            b[3] += r["net"]
    with open(os.path.join(out, "monthly.csv"), "w", newline="") as f:
        w = csv.writer(f)
        w.writerow(["kind", "reactor", "month", "fills", "volume_usd", "gross_usd", "net_usd", "leader", "leader_share"])
        for (k, rc, mo), v in sorted(by.items()):
            ld = v[4].most_common(1)[0]
            w.writerow([k, rc, mo, v[0], round(v[1], 2), round(v[2], 2), round(v[3], 2), ld[0], round(ld[1] / v[0], 3)])
    fl = defaultdict(lambda: [0, 0.0, 0.0, Counter(), Counter()])
    for r in recs:
        x = fl[r["filler"]]
        x[0] += 1
        x[3][r["style"]] += 1
        x[4][r.get("phase")] += 1
        if r.get("net") is not None and not r.get("outlier"):
            x[1] += r["in_usd"]
            x[2] += r["net"]
    with open(os.path.join(out, "fillers.csv"), "w", newline="") as f:
        w = csv.writer(f)
        w.writerow(["filler", "fills", "volume_usd", "net_usd", "styles", "phases"])
        for k, v in sorted(fl.items(), key=lambda kv: -kv[1][0]):
            w.writerow([k, v[0], round(v[1], 2), round(v[2], 2), dict(v[3]), dict(v[4])])
    with open(os.path.join(out, "params.json"), "w") as f:
        json.dump(dict(chain=chain, days=days, start_block=start, head_block=head, reactors=reactors,
                       price_bucket_s=a.price_bucket, dex_sample=n_dex, summary=summ), f, indent=1)
    return summ


# ------------------------------------------------------------------ order API probe (#5)
API = "https://api.uniswap.org/v2/orders"


def probe(a, say):
    """poll GET /v2/orders (docs: no key, max 4 RPS, last 50 orders) for --probe-minutes, all chains round-robin at
    --probe-rps total; then match the orders seen with on-chain fills -> visible before the fill? how early?"""
    chains = [c.strip() for c in a.chains.split(",") if c.strip()]
    seen = {c: {} for c in chains}
    t_end, i, n429, errs = time.time() + 60 * a.probe_minutes, 0, 0, Counter()
    say(f"probe: {a.probe_minutes} min, {a.probe_rps} req/s total over {chains}")
    lim = da.Limiter(a.probe_rps)
    while time.time() < t_end:
        c = chains[i % len(chains)]
        i += 1
        url = f"{API}?orderStatus=open&chainId={m.CHAIN_ID[c]}&orderType={API_ORDER_TYPE[c]}&limit=50"
        lim.wait()
        try:
            req = urllib.request.Request(url, headers={"User-Agent": "uniswapx-study/1.0", "Accept": "application/json"})
            with urllib.request.urlopen(req, timeout=20) as r:
                d = json.load(r)
        except urllib.error.HTTPError as e:
            errs[e.code] += 1
            if e.code == 429:                 # docs: do not retry, back off until the 5-min window clears
                n429 += 1
                say("  429 TOO_MANY_REQUESTS -> pause 5 min")
                time.sleep(300)
            continue
        except Exception as e:
            errs[type(e).__name__] += 1
            time.sleep(2)
            continue
        now = time.time()
        for o in d.get("orders") or []:
            h = (o.get("orderHash") or "").lower()
            if h and h not in seen[c]:
                seen[c][h] = dict(first_seen=now, created=o.get("createdAt"), status=o.get("orderStatus"),
                                  type=o.get("type"), cosigner=json.dumps(o.get("cosignerData") or {})[:300])
        if i % (20 * len(chains)) == 0:
            say(f"  {int((t_end - now) / 60)} min left · orders seen " + " · ".join(f"{k} {len(v)}" for k, v in seen.items()))
    say(f"probe done · HTTP errors {dict(errs)}")
    t0 = min([v["first_seen"] for s in seen.values() for v in s.values()] or [time.time()]) - 300
    for c in chains:
        out = os.path.join(a.out_dir, c)
        os.makedirs(out, exist_ok=True)
        L = [f"ORDER API PROBE · {c} · {a.probe_minutes} min · {time.strftime('%Y-%m-%d %H:%M', time.gmtime())} UTC · OBSERVED"]
        fills = {}
        try:
            src = Src(c, a, say)
            reactors = check_reactors(src, c, say)
            head = m.ih(src.rpc.call("eth_blockNumber", []))
            start = m.block_at(src.rpc, int(t0), 1, head)
            if src.use_hs:
                txs, logs, blocks = src.hs_window([r[1] for r in reactors], start, head)
                for ls in logs.values():
                    for lg in ls:
                        if (lg.get("topic0") or "").lower() == T_FILL:
                            fills[(lg.get("topic1") or "").lower()] = blocks.get(m.ih(lg["block_number"]), (0, 0))[0]
            else:
                for _, addr, _, _ in reactors:
                    for lg in (src.bs_logs_v2(addr, start, head) if src.v2 else src.bs_logs(addr, start, head)):
                        fills[lg["topics"][1]] = lg["ts"]
        except SystemExit as e:
            L.append(f"  on-chain fills not fetched: {e}")
        except Exception as e:
            L.append(f"  on-chain fills not fetched: {str(e)[:100]}")
        s = seen[c]
        win = {h: t for h, t in fills.items() if t >= t0 + 300}
        hit = [(h, win[h] - s[h]["first_seen"]) for h in win if h in s]
        L.append(f"  orders seen in the API {len(s)} · fills on-chain in the window {len(win)} · fills whose order we saw "
                 f"first {len(hit)} ({100 * len(hit) / len(win):.0f} %)" if win else f"  orders seen {len(s)} · no fills matched")
        if hit:
            lead = [x for _, x in hit]
            L.append(f"  lead time API-first-seen -> fill (s): p10 {da.pct(lead, .1):.1f} p50 {da.pct(lead, .5):.1f} "
                     f"p90 {da.pct(lead, .9):.1f} · negative = we saw it after the fill (cache)")
        L.append(f"  orders seen that got filled on-chain: {sum(1 for h in s if h in fills)} / {len(s)}")
        with open(os.path.join(out, "probe_report.txt"), "w") as f:
            f.write("\n".join(L) + "\n")
        with open(os.path.join(out, "api_orders.csv"), "w", newline="") as f:
            w = csv.writer(f)
            w.writerow(["order_hash", "first_seen", "created", "status", "type", "filled_ts", "cosigner"])
            for h, v in s.items():
                w.writerow([h, round(v["first_seen"], 1), v["created"], v["status"], v["type"], fills.get(h), v["cosigner"]])
        say("\n".join(L))


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--chains", default="ethereum")
    ap.add_argument("--days", type=float, default=90)
    ap.add_argument("--rps", type=float, default=0.5, help="Blockscout (429 for minutes after bursts, OBSERVED)")
    ap.add_argument("--rpc-rps", type=float, default=2.0, help="publicnode batch requests per second")
    ap.add_argument("--hs-rps", type=float, default=2.0)
    ap.add_argument("--batch", type=int, default=40, help="tx bodies per JSON-RPC batch")
    ap.add_argument("--window-days", type=float, default=1.0, help="cache unit (one file per window)")
    ap.add_argument("--price-bucket", type=int, default=300, help="DefiLlama price bucket, seconds")
    ap.add_argument("--llama-threads", type=int, default=4)
    ap.add_argument("--tail-top", type=int, default=25, help="Ethereum: the top N addressable fills per reactor by |price GROSS| are always checked on-chain (the tail decides the pie)")
    ap.add_argument("--dex-sample", type=int, default=400, help="Ethereum: addressable fill txs checked for DEX swaps + flows (Blockscout v2, 2 calls each) + 1/4 as many others")
    ap.add_argument("--bs-logs", default="auto", choices=["auto", "api", "v2"],
                    help="Ethereum log source: Blockscout /api getLogs or v2 pages (auto: v2 when /api answers 429)")
    ap.add_argument("--no-price", action="store_true")
    ap.add_argument("--no-failed", action="store_true", help="skip the failed-tx query (HyperSync chains)")
    ap.add_argument("--probe-minutes", type=float, default=0, help="> 0: order API probe instead of the study")
    ap.add_argument("--probe-rps", type=float, default=1.0, help="total, all chains (docs limit: 4 RPS)")
    ap.add_argument("--out-dir", default="results/69-uniswapx")
    a = ap.parse_args()
    for c in a.chains.split(","):
        if c.strip() and c.strip() not in REACTORS:
            sys.exit(f"unknown chain {c}: {list(REACTORS)}")
    t0 = time.time()
    say = lambda s: print(s, flush=True)       # noqa: E731
    if a.probe_minutes > 0:
        probe(a, say)
    else:
        for c in a.chains.split(","):
            if c.strip():
                run_chain(c.strip(), a, say)
    print(f"\ndone in {(time.time() - t0) / 60:.1f} min")


if __name__ == "__main__":
    main()
