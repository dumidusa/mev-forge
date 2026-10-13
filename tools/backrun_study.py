#!/usr/bin/env python3
"""
Backrun study: when liquidators dump seized collateral on a DEX, does the DEX price fall
below the real price, for how long, and how much did the bots that bought it back make?

Input: deep_liqs.csv (+ deep_oracle.csv) from tools/base_morpho_deep.py.

  1. waves         liquidations grouped like the deep study (gap --wave-gap blocks)
  2. dump pools    found from the liquidation txs themselves (receipts): the pools liquidators
                   really sell on. Only pools of exactly collateral/loan token are priced.
  3. swaps         every Swap/Sync on those pools from wave start - --pre to end + --post (HyperSync)
  4. reference     Chainlink feeds behind the Morpho oracle at that block/log      [OBSERVED]
  5. per wave      collateral dumped inside liquidation txs, worst DEX price vs oracle,
                   recovery time, buys of collateral below oracle (= realized backruns):
                   who and how much they made, best possible single backrun

Labels:
  OBSERVED   swaps, pool prices after each event, Chainlink answers, who traded
  ESTIMATED  backrun profit = collateral bought x oracle price - loan token paid (gross: no gas,
             assumes resale at the oracle price e.g. on a CEX). Chainlink lags CEX by up to its
             deviation threshold (often 0.5-1%) -> gaps smaller than that are not reliable.
             best single backrun on V3 pools = single-tick approximation (current liquidity only)
  ASSUMED    fee of Aerodrome/Uniswap V2 pools = 0.30% unless the pool reports fee()
Not priced:  Uniswap V4 (singleton), pools not paired directly with the loan token (counted).

Needs: ALCHEMY_KEY (receipts, eth_call), ENVIO_API_TOKEN (HyperSync).
Run:   python3 tools/backrun_study.py                       # all waves with bonus >= $500
       python3 tools/backrun_study.py --min-wave-usd 5000   # only big waves, faster
Output: backrun_report.txt, backrun_waves.csv, backrun_swaps.csv, backrun_bots.csv
"""
import argparse
import csv
import datetime as dt
import math
import os
import statistics
import sys
from bisect import bisect_left
from collections import defaultdict
from concurrent.futures import ThreadPoolExecutor

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liq_survey_multi as m  # noqa: E402

# ---------------------------------------------------------------- constants (keccak-verified)
T_V2_SWAP = "0xd78ad95fa46c994b6551d0da85fc275fe613ce37657fb8d5e3d130840159d822"   # Uniswap V2 (+forks)
T_V2_SYNC = "0x1c411e9a96e071241c2f21f7726b17ae89e3cab4c78be50e062b03a9fffbbad1"   # Sync(uint112,uint112)
T_AERO_SWAP = "0xb3e2773606abfd36b5bd91394b3a54d1398336c65005baf7bf7a05efeffaf75b"  # Aerodrome/Velodrome V2
T_AERO_SYNC = "0xcf2aa50876cdfbb541206f89af0ee78d44a2abf8d328e37fa4917f982149848a"  # Sync(uint256,uint256)
T_V3_SWAP = "0xc42079f94a6350d7e6235f29174924f928cc2ac818eb64fed8004e115fbcca67"   # Uniswap V3, Slipstream
T_PCS_SWAP = "0x19b47279256b2a23a1665c810c8d55a1758940ee09377d4f8d26497a3577dc83"  # PancakeSwap V3
T_V4_SWAP = "0x40e9cecb9f5f1f1c5b9c97dec2917b7ee92e57ba5563708daca94dd84ad7112f"   # Uniswap V4 (not priced)
SWAPS = {T_V2_SWAP: "v2", T_AERO_SWAP: "aero", T_V3_SWAP: "v3", T_PCS_SWAP: "v3", T_V4_SWAP: "v4"}
SYNCS = {T_V2_SYNC: "v2", T_AERO_SYNC: "aero"}
SEL = {"token0": "0x0dfe1681", "token1": "0xd21220a7", "fee": "0xddca3f43", "stable": "0x22be3de1"}
Q96 = 2 ** 96
DEFAULT_FEE = 0.003  # ASSUMED for V2-style pools without fee()


# ======================================================================== pure helpers
def signed(v, bits=256):
    return v - (1 << bits) if v >= 1 << (bits - 1) else v


def words(h):
    return m.words(h or "0x")


def v3_price(sqrt_x96, coll_is_0, dec_coll, dec_loan):
    """Collateral price in loan-token units from a V3 sqrtPriceX96 (raw price = token1/token0)."""
    raw = (sqrt_x96 / Q96) ** 2
    if raw <= 0:
        return None
    if coll_is_0:
        return raw * 10 ** (dec_coll - dec_loan)
    return 10 ** (dec_coll - dec_loan) / raw


def reserves_price(r_coll, r_loan, dec_coll, dec_loan):
    if r_coll <= 0:
        return None
    return (r_loan / 10 ** dec_loan) / (r_coll / 10 ** dec_coll)


def v3_virtual_reserves(sqrt_x96, liquidity, coll_is_0):
    """Raw virtual reserves (coll, loan) of the current tick: x = L/sqrtP, y = L*sqrtP."""
    s = sqrt_x96 / Q96
    if s <= 0:
        return 0, 0
    r0, r1 = liquidity / s, liquidity * s
    return (r0, r1) if coll_is_0 else (r1, r0)


def best_backrun(r_coll, r_loan, ext_price_raw, fee):
    """Optimal profit (raw loan units) of buying collateral from a constant-product pool and
    valuing it at ext_price_raw (loan raw per coll raw). 0 if the pool is not cheap enough.
    Buy with dy:  out = x*g*dy/(y+g*dy), profit = p*out - dy  ->  y+g*dy* = sqrt(p*x*g*y)."""
    g = 1 - fee
    if r_coll <= 0 or r_loan <= 0 or ext_price_raw <= 0:
        return 0.0, 0.0
    root = math.sqrt(ext_price_raw * r_coll * g * r_loan)
    dy = (root - r_loan) / g
    if dy <= 0:
        return 0.0, 0.0
    out = r_coll * g * dy / (r_loan + g * dy)
    return max(ext_price_raw * out - dy, 0.0), dy


def decode_event(lg, pool):
    """Raw log -> dict(kind, coll_delta (+ = pool received coll), loan_delta, state...) or None.
    pool: dict(kind, coll_is_0, ...)."""
    t0 = (lg.get("topic0") or "").lower()
    w = words(lg.get("data"))
    c0 = pool["coll_is_0"]
    if t0 in (T_V3_SWAP, T_PCS_SWAP):
        if len(w) < 4:
            return None
        a0, a1 = signed(w[0]), signed(w[1])
        return dict(ev="swap", coll=a0 if c0 else a1, loan=a1 if c0 else a0, sqrt=w[2], liq=w[3])
    if t0 in (T_V2_SWAP, T_AERO_SWAP):  # both: amount0In, amount1In, amount0Out, amount1Out
        if len(w) < 4:
            return None
        d0, d1 = w[0] - w[2], w[1] - w[3]
        return dict(ev="swap", coll=d0 if c0 else d1, loan=d1 if c0 else d0)
    if t0 in (T_V2_SYNC, T_AERO_SYNC):
        if len(w) < 2:
            return None
        return dict(ev="sync", r_coll=w[0] if c0 else w[1], r_loan=w[1] if c0 else w[0])
    return None


class OracleRef:
    """Collateral price in loan units from Chainlink answers: prod(base feeds) / prod(quote feeds)."""

    def __init__(self, feeds, updates):
        self.series = []  # [(role_sign, decimals, keys, answers)]
        for f in feeds:
            ups = sorted((u["block"], u["log"], u["answer"]) for u in updates if u["agg"] in f["sources"])
            if not ups:
                continue
            sign = 1 if f["role"].startswith("BASE") else -1
            self.series.append((sign, f["decimals"], [(b, lg) for b, lg, _ in ups], [a for _, _, a in ups]))
        self.ok = any(s[0] == 1 for s in self.series)

    def at(self, block, log):
        if not self.ok:
            return None
        p = 1.0
        for sign, dec, keys, answers in self.series:
            i = bisect_left(keys, (block, log)) - 1
            if i < 0 or answers[i] <= 0:
                return None
            v = answers[i] / 10 ** dec
            p = p * v if sign > 0 else p / v
        return p


def waves_of(liqs, gap):
    out, cur = [], []
    for l in sorted(liqs, key=lambda x: (x["block"], x["txi"])):
        if cur and l["block"] - cur[-1]["block"] > gap:
            out.append(cur)
            cur = []
        cur.append(l)
    if cur:
        out.append(cur)
    return out


def dump_impact(swaps, dec_coll, dec_loan, window):
    """Oracle-free backrun measure, per pool.
    A DUMP EPISODE starts at a liquidation-tx sale of collateral; ref = pool price just BEFORE it (P0).
    Next sales in liquidation txs extend it. Backrun = a non-liquidation buy of collateral within
    `window` blocks of the last dump while the pool was below P0 x (1 - fee); its profit is valued at P0.
    Recovered = first swap after which the pool is back at >= P0 x (1 - fee).
    Marks swaps with impact_backrun/impact_profit; returns a list of episodes."""
    eps, cur = [], {}
    for sw in swaps:
        sw["impact_backrun"], sw["impact_profit"] = False, None
        pool = sw["pool"]
        ep = cur.get(pool)
        if ep and sw["block"] > ep["last_block"] + window:
            cur.pop(pool)
            ep = None
        if sw["in_liq_tx"] and sw["coll"] > 0 and sw["pre"] and sw["post"]:
            if ep is None or ep["recovered"] is not None:
                ep = dict(pool=pool, ref=sw["pre"], fee=sw["fee"], start=(sw["block"], sw["log"]), ts=sw["ts"],
                          last_block=sw["block"], worst=sw["post"], dumped=0.0, best=0.0, profit=0.0,
                          buys=0, bots=defaultdict(float), recovered=None, rec_blocks=None, rec_s=None)
                eps.append(ep)
                cur[pool] = ep
            ep["dumped"] += sw["coll"]
            ep["last_block"] = sw["block"]
            ep["worst"] = min(ep["worst"], sw["post"])
            if sw["rc"]:
                ext_raw = ep["ref"] * 10 ** dec_loan / 10 ** dec_coll
                prof, _ = best_backrun(sw["rc"], sw["rl"], ext_raw, sw["fee"])
                ep["best"] = max(ep["best"], prof / 10 ** dec_loan)
            continue
        if ep is None or ep["recovered"] is not None:
            continue
        floor = ep["ref"] * (1 - ep["fee"])
        if sw["coll"] < 0 and not sw["in_liq_tx"] and sw["pre"] is not None and sw["pre"] < floor:
            sw["impact_backrun"] = True
            sw["impact_profit"] = -sw["coll"] * ep["ref"] - sw["loan"]   # bought at pool, valued at P0
            ep["profit"] += sw["impact_profit"]
            ep["buys"] += 1
            ep["bots"][sw["actor"]] += sw["impact_profit"]
        if sw["post"] is not None and sw["post"] >= floor:
            ep["recovered"] = (sw["block"], sw["log"])
            ep["rec_blocks"] = sw["block"] - ep["start"][0]
            ep["rec_s"] = (sw["ts"] - ep["ts"]) if sw["ts"] and ep["ts"] else None
    for ep in eps:
        ep["impact_pct"] = 100 * (ep["worst"] / ep["ref"] - 1)
    return eps


def analyse_wave(wave, events, pools, oracle, dec_coll, dec_loan, liq_txs, recover_eps, window=2):
    """events: list of dict(pool, block, log, txi, tx, actor, ts, + decode_event fields), sorted.
    Returns (wave_row, swap_rows)."""
    state = {}            # pool -> dict(price, rc, rl) after the latest event
    before_sync = {}      # pool -> state before the latest Sync
    last_sync = {}        # pool -> tx hash of the latest Sync
    swaps, min_d, min_at, worst_pool = [], None, None, ""
    dumped_coll = dumped_usd = 0.0
    best_single = 0.0
    start_block = wave[0]["block"]
    for e in events:
        p = pools[e["pool"]]
        o = oracle.at(e["block"], e["log"])
        if e["ev"] == "sync":
            # Uniswap V2 and Aerodrome emit Sync BEFORE Swap in the same tx: remember the state before it
            before_sync[e["pool"]] = state.get(e["pool"])
            last_sync[e["pool"]] = e["tx"]
            state[e["pool"]] = dict(price=reserves_price(e["r_coll"], e["r_loan"], dec_coll, dec_loan),
                                    rc=e["r_coll"], rl=e["r_loan"])
            continue
        if p["kind"] == "v3":
            pre = state.get(e["pool"])
            rc, rl = v3_virtual_reserves(e["sqrt"], e["liq"], p["coll_is_0"])
            post = dict(price=v3_price(e["sqrt"], p["coll_is_0"], dec_coll, dec_loan), rc=rc, rl=rl)
            state[e["pool"]] = post
        elif last_sync.get(e["pool"]) == e["tx"]:
            pre, post = before_sync.get(e["pool"]), state.get(e["pool"])
        else:  # swap without its Sync in the window: amounts are known, prices are not
            pre, post = None, None
        coll_h, loan_h = e["coll"] / 10 ** dec_coll, e["loan"] / 10 ** dec_loan
        in_liq = e["tx"] in liq_txs
        swaps.append(dict(pool=e["pool"], kind=p["kind"], block=e["block"], log=e["log"], ts=e["ts"], tx=e["tx"],
                          txi=e["txi"], actor=e["actor"], in_liq_tx=in_liq, coll=coll_h, loan=loan_h,
                          pre=pre["price"] if pre else None, post=post["price"] if post else None,
                          rc=post["rc"] if post else None, rl=post["rl"] if post else None,
                          oracle=o, fee=p["fee"], profit=None, backrun=False))
        if in_liq and coll_h > 0:  # liquidator sold collateral into the pool
            dumped_coll += coll_h
            if o:
                dumped_usd += coll_h * o
    for s in swaps:
        ref = s["oracle"]
        if s["post"] is not None and ref:
            d = s["post"] / ref - 1
            if s["block"] >= start_block and (min_d is None or d < min_d):
                min_d, min_at, worst_pool = d, (s["block"], s["log"], s["ts"]), s["pool"]
        # backrun = a buy of collateral (pool paid it out) while the pool was cheaper than oracle - fee
        if s["coll"] < 0 and not s["in_liq_tx"] and ref and s["pre"] is not None \
                and s["pre"] < ref * (1 - s["fee"]):
            s["backrun"] = True
            s["profit"] = -s["coll"] * ref - s["loan"]   # collateral bought at oracle value - loan paid [EST.]
        # best single backrun right after each liquidation dump
        if s["in_liq_tx"] and s["coll"] > 0 and ref and s["rc"]:
            ext_raw = ref * 10 ** dec_loan / 10 ** dec_coll
            prof, _ = best_backrun(s["rc"], s["rl"], ext_raw, s["fee"])
            best_single = max(best_single, prof / 10 ** dec_loan)
    # recovery: first priced swap after the worst point back within recover_eps of the oracle
    rec_blocks = rec_s = None
    if min_at and min_d is not None and min_d < -recover_eps:
        for s in swaps:
            if (s["block"], s["log"]) > min_at[:2] and s["pool"] == worst_pool and s["post"] and s["oracle"] \
                    and s["post"] / s["oracle"] - 1 >= -recover_eps:
                rec_blocks, rec_s = s["block"] - min_at[0], (s["ts"] - min_at[2]) if s["ts"] and min_at[2] else None
                break
    br = [s for s in swaps if s["backrun"]]
    by = defaultdict(float)
    for s in br:
        by[s["actor"]] += s["profit"]
    top = max(by.items(), key=lambda x: x[1]) if by else ("", 0.0)
    total = sum(by.values())
    row = dict(start_block=start_block, end_block=wave[-1]["block"], ts=wave[0]["ts"], liqs=len(wave),
               liq_bonus_usd=sum(l["bonus_usd"] for l in wave),
               seized_coll=sum(l["seized_h"] for l in wave), dumped_coll=dumped_coll, dumped_usd=dumped_usd,
               dumped_share=dumped_coll / max(sum(l["seized_h"] for l in wave), 1e-18),
               worst_gap_pct=None if min_d is None else 100 * min_d, worst_pool=worst_pool,
               recovery_blocks=rec_blocks, recovery_s=rec_s, backrun_swaps=len(br), backrunners=len(by),
               backrun_profit_usd=total, top_backrunner=top[0], top_share=(top[1] / total) if total > 0 else None,
               best_single_usd=best_single, swaps=len(swaps))
    # oracle-free: impact of the liquidators' own dumps and who bought it back
    eps = [e for e in dump_impact(swaps, dec_coll, dec_loan, window) if e["start"][0] >= start_block - 1]
    ibots = defaultdict(float)
    for e in eps:
        for k, v in e["bots"].items():
            ibots[k] += v
    itotal = sum(ibots.values())
    itop = max(ibots.items(), key=lambda x: x[1]) if ibots else ("", 0.0)
    recs = [e["rec_s"] for e in eps if e["rec_s"] is not None]
    row.update(dumps=len(eps), impact_pct=min((e["impact_pct"] for e in eps), default=None),
               impact_backrun_usd=itotal, impact_buys=sum(e["buys"] for e in eps), impact_bots=len(ibots),
               impact_top=itop[0], impact_top_share=(itop[1] / itotal) if itotal > 0 else None,
               impact_best_usd=sum(e["best"] for e in eps),
               impact_recovered=sum(1 for e in eps if e["recovered"] is not None),
               impact_rec_s=statistics.median(recs) if recs else None)
    return row, swaps


# ======================================================================== chain I/O
def load_liqs(path, markets, dec_coll_of):
    liqs = defaultdict(list)
    with open(path) as f:
        for r in csv.DictReader(f):
            mk = r["market"].lower()
            if markets and mk not in markets:
                continue
            liqs[mk].append(dict(block=int(r["block"]), ts=int(r["ts"] or 0), tx=r["tx"].lower(),
                                 txi=int(r["txi"] or 0), bot=r["bot"], seized=int(r["seized"]),
                                 bonus_usd=float(r["bonus_usd"] or 0)))
    for mk, ls in liqs.items():
        for l in ls:
            l["seized_h"] = l["seized"] / 10 ** dec_coll_of(mk)
    return liqs


def load_oracle_csv(path):
    ups = []
    with open(path) as f:
        for r in csv.DictReader(f):
            ups.append(dict(block=int(r["block"]), log=int(r["log"]), agg=r["agg"].lower(), answer=int(r["answer"])))
    return ups


def discover_pools(rpc, txs, coll, loan, say):
    """Pools that appear in liquidation receipts. Returns (pools, counters)."""
    seen = defaultdict(int)
    v4 = [0]

    def rec(h):
        try:
            return rpc.call("eth_getTransactionReceipt", [h])
        except Exception:
            return None

    with ThreadPoolExecutor(max_workers=4) as ex:
        for r in ex.map(rec, txs):
            for lg in (r or {}).get("logs") or []:
                t0 = (lg["topics"] or [""])[0].lower()
                if t0 == T_V4_SWAP:
                    v4[0] += 1
                elif t0 in SWAPS:
                    seen[(lg["address"].lower(), SWAPS[t0])] += 1
    pools, other = {}, 0
    for (addr, kind), n in sorted(seen.items(), key=lambda x: -x[1]):
        t0 = call_addr(rpc, addr, SEL["token0"])
        t1 = call_addr(rpc, addr, SEL["token1"])
        if {t0, t1} != {coll, loan}:
            other += n
            continue
        if kind == "aero" and call_word(rpc, addr, SEL["stable"]) == 1:
            other += n  # stable-curve pool: x3y+y3x, not constant product
            continue
        fee_raw = call_word(rpc, addr, SEL["fee"])
        if kind == "v3":
            fee = (fee_raw or 3000) / 1e6
        else:  # Aerodrome fee() does not exist on pools; Uniswap V2 is fixed 0.3%
            fee = DEFAULT_FEE
        pools[addr] = dict(kind=kind, coll_is_0=(t0 == coll), fee=fee, used=n)
    say(f"   dump pools priced: {len(pools)}  (swaps in liquidation txs: priced pools "
        f"{sum(p['used'] for p in pools.values())}, other pairs {other}, Uniswap V4 {v4[0]})")
    return pools, dict(other=other, v4=v4[0])


def call_word(rpc, to, data):
    try:
        w = words(rpc.call("eth_call", [{"to": to, "data": data}, "latest"]))
        return w[0] if w else None
    except Exception:
        return None


def call_addr(rpc, to, data):
    v = call_word(rpc, to, data)
    return ("0x" + f"{v:064x}"[-40:]) if v is not None else None


def fetch_events(token, pools, ranges, say):
    q = {"logs": [{"address": sorted(pools), "topics": [list(SWAPS) + list(SYNCS)]}],
         "field_selection": {"log": ["block_number", "log_index", "transaction_hash", "address", "topic0", "data"],
                             "transaction": ["hash", "from", "to", "transaction_index"],
                             "block": ["number", "timestamp"]}}
    evs = []
    for i, (a, b) in enumerate(ranges):
        txs, ts = {}, {}
        raw = []
        for bt in deep.hs_all(token, q, a, b):
            for blk in bt.get("blocks") or []:
                ts[m.ih(blk["number"])] = m.ih(blk.get("timestamp") or 0)
            for t in bt.get("transactions") or []:
                txs[t["hash"].lower()] = t
            raw.extend(bt.get("logs") or [])
        for lg in raw:
            addr = lg["address"].lower()
            if addr not in pools:
                continue
            d = decode_event(lg, pools[addr])
            if d is None:
                continue
            h = lg["transaction_hash"].lower()
            t = txs.get(h, {})
            blk = m.ih(lg["block_number"])
            d.update(pool=addr, block=blk, log=m.ih(lg["log_index"]), tx=h, ts=ts.get(blk, 0),
                     txi=m.ih(t.get("transaction_index") or 0),
                     actor=((t.get("to") or t.get("from") or "")).lower())
            evs.append(d)
        if (i + 1) % 25 == 0:
            say(f"   swaps: {i + 1}/{len(ranges)} windows, {len(evs)} events")
    evs.sort(key=lambda e: (e["block"], e["log"]))
    return evs


def merge_ranges(rs):
    out = []
    for a, b in sorted(rs):
        if out and a <= out[-1][1] + 1:
            out[-1][1] = max(out[-1][1], b)
        else:
            out.append([a, b])
    return [tuple(r) for r in out]


# ======================================================================== main
deep = None  # base_morpho_deep, imported in main (needs its HyperSync helpers)


def fmt(x, d=0, pct=False):
    if x is None:
        return "-"
    return f"{x:.{d}f}%" if pct else f"{x:,.{d}f}"


OUT_DIR = "."


def first_existing(*paths):
    return next((p for p in paths if os.path.exists(p)), paths[0])


def main():
    global deep, OUT_DIR
    ap = argparse.ArgumentParser()
    ap.add_argument("--liqs", default=first_existing("results/02-base-morpho-deep/deep_liqs.csv", "deep_liqs.csv"))
    ap.add_argument("--oracle", default=first_existing("results/02-base-morpho-deep/deep_oracle.csv", "deep_oracle.csv"),
                    help="Chainlink updates (from base_morpho_deep.py)")
    ap.add_argument("--markets", default="", help="Morpho market ids (default: all in --liqs)")
    ap.add_argument("--wave-gap", type=int, default=150)
    ap.add_argument("--min-wave-usd", type=float, default=500, help="only waves with liquidation bonus >= this")
    ap.add_argument("--pre", type=int, default=30, help="blocks before the wave")
    ap.add_argument("--post", type=int, default=300, help="blocks after the wave (2s blocks -> 10 min)")
    ap.add_argument("--max-receipts", type=int, default=800, help="liquidation txs read to find dump pools")
    ap.add_argument("--recover-pct", type=float, default=0.3, help="recovered when DEX within this %% of oracle")
    ap.add_argument("--window", type=int, default=2, help="blocks after a dump in which a buy counts as its backrun")
    ap.add_argument("--out-dir", default=os.path.join("results", "05-backrun"), help="where results are written")
    ap.add_argument("--key", default=os.environ.get("ALCHEMY_KEY"))
    ap.add_argument("--envio-token", default=os.environ.get("ENVIO_API_TOKEN"))
    a = ap.parse_args()
    OUT_DIR = a.out_dir
    os.makedirs(OUT_DIR, exist_ok=True)
    if not a.key or not a.envio_token:
        sys.exit("need ALCHEMY_KEY and ENVIO_API_TOKEN")
    if not os.path.exists(a.liqs):
        sys.exit(f"{a.liqs} not found: run tools/base_morpho_deep.py first")
    import base_morpho_deep as deep_mod
    deep = deep_mod
    out_lines = []

    def say(s=""):
        print(s, flush=True)
        out_lines.append(s)

    rpc = m.RPC(os.environ.get("BASE_RPC") or f"https://base-mainnet.g.alchemy.com/v2/{a.key}", 10)
    tok = m.Tokens(rpc, "base", None, {})
    want = {x.strip().lower() for x in a.markets.split(",") if x.strip()}
    ids = sorted(want) if want else sorted({r["market"].lower() for r in csv.DictReader(open(a.liqs))})
    infos = {}
    for mid in ids:
        i = deep.market_info(rpc, mid)
        i["loan_sym"], i["loan_dec"] = tok.info(i["loan"])
        i["coll_sym"], i["coll_dec"] = tok.info(i["coll"])
        if i["loan_dec"] is None or i["coll_dec"] is None:
            sys.exit(f"{mid}: token decimals unavailable")
        infos[mid] = i
    liqs = load_liqs(a.liqs, set(ids), lambda mk: infos[mk]["coll_dec"])

    if os.path.exists(a.oracle):
        updates = load_oracle_csv(a.oracle)
        say(f"oracle updates: {len(updates)} from {a.oracle}")
    else:
        lo = min(l["block"] for ls in liqs.values() for l in ls)
        hi = max(l["block"] for ls in liqs.values() for l in ls)
        aggs = {x for i in infos.values() for f in i["feeds"] for x in f["sources"]}
        updates = deep.collect_oracle(a.envio_token, aggs, lo - 50_000, hi)
        say(f"oracle updates: {len(updates)} (HyperSync)")

    all_waves, all_swaps, bots = [], [], defaultdict(lambda: [0, 0.0, set()])
    for mid in ids:
        i = infos[mid]
        name = f"{i['coll_sym']}/{i['loan_sym']}"
        oracle = OracleRef(i["feeds"], updates)
        if not oracle.ok:
            say(f"\n{name}: no oracle updates for its feeds, skipped")
            continue
        ws = [w for w in waves_of(liqs[mid], a.wave_gap) if sum(l["bonus_usd"] for l in w) >= a.min_wave_usd]
        say(f"\n{name}: {len(ws)} waves with bonus >= ${a.min_wave_usd:,.0f}")
        if not ws:
            continue
        txs = []  # biggest waves first: those are the dumps that matter
        for w in sorted(ws, key=lambda x: -sum(l["bonus_usd"] for l in x)):
            for l in sorted(w, key=lambda x: -x["bonus_usd"]):
                if l["tx"] not in txs:
                    txs.append(l["tx"])
        txs = txs[: a.max_receipts]
        say(f"   reading {len(txs)} liquidation receipts to find dump pools...")
        pools, _ = discover_pools(rpc, txs, i["coll"], i["loan"], say)
        if not pools:
            say("   no direct collateral/loan pools used by liquidators -> nothing to measure")
            continue
        for addr, p in sorted(pools.items(), key=lambda x: -x[1]["used"]):
            say(f"     {addr}  {p['kind']:4} fee {100 * p['fee']:.2f}%  used in {p['used']} liquidation swaps")
        ranges = merge_ranges([(w[0]["block"] - a.pre, w[-1]["block"] + a.post) for w in ws])
        say(f"   fetching swaps in {len(ranges)} windows (HyperSync)...")
        evs = fetch_events(a.envio_token, pools, ranges, say)
        say(f"   {len(evs)} pool events")
        liq_txs = {l["tx"] for l in liqs[mid]}
        keys = [(e["block"], e["log"]) for e in evs]
        for w in ws:
            lo, hi = bisect_left(keys, (w[0]["block"] - a.pre, -1)), bisect_left(keys, (w[-1]["block"] + a.post + 1, -1))
            row, swaps = analyse_wave(w, evs[lo:hi], pools, oracle, i["coll_dec"], i["loan_dec"], liq_txs,
                                      a.recover_pct / 100, a.window)
            row.update(market=name, date=utc(row["ts"]))
            all_waves.append(row)
            for s in swaps:
                s["market"] = name
                all_swaps.append(s)
                if s.get("impact_backrun"):  # leaderboard = oracle-free backruns of the dumps
                    b = bots[s["actor"]]
                    b[0] += 1
                    b[1] += s["impact_profit"]
                    b[2].add(name)
    if not all_waves:
        sys.exit("nothing measured")
    report(all_waves, bots, a, say)
    write_csvs(all_waves, all_swaps, bots, out_lines)


def utc(ts, f="%Y-%m-%d %H:%M"):
    return dt.datetime.fromtimestamp(ts, dt.timezone.utc).strftime(f) if ts else ""


def report(waves, bots, a, say):
    say("\n" + "=" * 118)
    say(f"BACKRUN AFTER LIQUIDATION DUMPS  (Base, Morpho)   oracle-free: fair price = pool price just BEFORE "
        f"the dump, backrun window {a.window} blocks")
    say("=" * 118)
    for mk in sorted({w["market"] for w in waves}):
        ws = [w for w in waves if w["market"] == mk]
        bon = sum(w["liq_bonus_usd"] for w in ws)
        ib = sum(w["impact_backrun_usd"] for w in ws)
        imp = [w["impact_pct"] for w in ws if w["impact_pct"] is not None]
        recs = [w["impact_rec_s"] for w in ws if w["impact_rec_s"] is not None]
        say(f"\n{mk}: {len(ws)} waves   liquidation bonus ${bon:,.0f}   backrun of the dumps ${ib:,.0f} "
            f"({100 * ib / max(bon, 1e-9):.1f}% of the bonus)")
        say(f"   collateral sold inside liquidation txs: median {fmt(pct_med([w['dumped_share'] for w in ws]), 0, True)} "
            f"of seized   dump price impact: median {fmt(med(imp), 2, True)}, worst {fmt(min(imp) if imp else None, 2, True)}"
            f"   recovered: median {fmt(med(recs))}s")
        say(f"   {'start (UTC)':16} {'liqs':>4} {'bonus $':>9} {'dumped $':>10} {'dump%':>6} {'dumps':>5} {'impact':>7} "
            f"{'recov':>6} {'buys':>5} {'bots':>4} {'backrun $':>10} {'top%':>5} {'best $':>8} | {'vs oracle':>9}")
        for w in sorted(ws, key=lambda x: -x["liq_bonus_usd"])[:15]:
            rec = "-" if w["impact_rec_s"] is None else f"{w['impact_rec_s']:.0f}s"
            say(f"   {w['date']:16} {w['liqs']:4d} {w['liq_bonus_usd']:9,.0f} {w['dumped_usd']:10,.0f} "
                f"{fmt(100 * w['dumped_share'], 0, True):>6} {w['dumps']:5d} {fmt(w['impact_pct'], 2, True):>7} "
                f"{rec:>6} {w['impact_buys']:5d} {w['impact_bots']:4d} {w['impact_backrun_usd']:10,.0f} "
                f"{fmt(None if w['impact_top_share'] is None else 100 * w['impact_top_share'], 0, True):>5} "
                f"{w['impact_best_usd']:8,.0f} | {fmt(w['worst_gap_pct'], 2, True):>9}")
    months = defaultdict(lambda: [0.0, 0.0])
    for w in waves:
        k = utc(w["ts"], "%Y-%m")
        months[k][0] += w["liq_bonus_usd"]
        months[k][1] += w["impact_backrun_usd"]
    say("\nMONTH BY MONTH (all markets)")
    say(f"   {'month':8} {'liq bonus $':>12} {'backrun of dumps $':>19}")
    for k in sorted(months):
        say(f"   {k:8} {months[k][0]:12,.0f} {months[k][1]:19,.0f}")
    ranked = sorted(bots.items(), key=lambda x: -x[1][1])
    total = sum(v[1] for _, v in ranked)
    say(f"\nBACKRUNNERS OF THE DUMPS: {len(ranked)} addresses, est. profit ${total:,.0f}")
    for addr, (n, prof, mks) in ranked[:10]:
        say(f"   {addr}  {n:5d} buys  ${prof:10,.0f}  ({100 * prof / max(total, 1e-9):4.0f}%)  {','.join(sorted(mks))}")
    say(f"""
dumped $   = collateral the liquidators sold into the priced pools inside the liquidation tx (x oracle)
impact     = worst pool price during a dump episode vs the price just BEFORE the first dump      [OBSERVED]
backrun $  = non-liquidation buys within {a.window} blocks while the pool was below that price x (1 - fee),
             valued at that pre-dump price: collateral x P0 - paid                               [ESTIMATED, gross]
best $     = most one optimal buy could make after each dump (sum over dumps)  [ESTIMATED, V3 single-tick]
recov      = seconds until the pool is back at the pre-dump price x (1 - fee)
vs oracle  = old measure (DEX vs Chainlink): in fast crashes Chainlink LAGS, so this overstates -> ignore
Not counted: Uniswap V4 swaps, pools not paired with the loan token, dumps in a separate tx.""")


def med(xs):
    xs = [x for x in xs if x is not None]
    return statistics.median(xs) if xs else None


def pct_med(xs):
    v = med(xs)
    return None if v is None else 100 * v


def write_csvs(waves, swaps, bots, out_lines):
    with open(os.path.join(OUT_DIR, "backrun_waves.csv"), "w", newline="") as f:
        wr = csv.DictWriter(f, fieldnames=["market", "date"] + [k for k in waves[0] if k not in ("market", "date")])
        wr.writeheader()
        wr.writerows(waves)
    cols = ["market", "pool", "kind", "block", "log", "ts", "tx", "txi", "actor", "in_liq_tx", "coll", "loan", "pre",
            "post", "oracle", "fee", "backrun", "profit", "impact_backrun", "impact_profit"]  # + = pool received
    with open(os.path.join(OUT_DIR, "backrun_swaps.csv"), "w", newline="") as f:
        wr = csv.DictWriter(f, fieldnames=cols, extrasaction="ignore")
        wr.writeheader()
        wr.writerows(swaps)
    with open(os.path.join(OUT_DIR, "backrun_bots.csv"), "w", newline="") as f:
        wr = csv.writer(f)
        wr.writerow(["actor", "buys", "profit_usd", "markets"])
        for addr, (n, prof, mks) in sorted(bots.items(), key=lambda x: -x[1][1]):
            wr.writerow([addr, n, round(prof, 2), ",".join(sorted(mks))])
    with open(os.path.join(OUT_DIR, "backrun_report.txt"), "w") as f:
        f.write("\n".join(out_lines) + "\n")
    print(f"\nsaved in {OUT_DIR}/: backrun_report.txt backrun_waves.csv backrun_swaps.csv backrun_bots.csv")


if __name__ == "__main__":
    main()
