#!/usr/bin/env python3
"""
STAGE 2 - NET liquidation profit on Base: what is left AFTER selling the seized collateral.

Stage 1 measured the GROSS bonus (collateral at the protocol's oracle price - debt repaid).
A real bot must sell the collateral on a DEX. In a crash the DEX price can be far below the
oracle, so part (or all) of the bonus disappears. This script replays every past liquidation:

  1. input        Stage 1 liqs.csv (one row per liquidation, already priced and checked)
  2. routes       per pair, find the best DEX routes once (direct + 2 hops via WETH / USDC)
                  on Uniswap V3, Aerodrome Slipstream (3 deployments) and Aerodrome V2
  3. sell now     quote selling the FULL seized amount at block - 1 (archive eth_call on the
                  DEX quoter contracts = the real swap math, ticks included)
  4. best size    also quote smaller parts (75%, 50%, 25%, 10% of the liquidation; Morpho and
                  Aave allow partial liquidation) -> the size with the highest net profit
  5. hold         quote the same sale N blocks later (selling slowly / waiting = lever 1)
  6. report       per pair: gross vs net $/30d, DEX discount vs oracle, months, net ratio

Labels:
  EXACT      gross bonus, repaid_usd, seized_usd: from Stage 1 (protocol oracle at that block)
  OBSERVED   DEX quotes: the quoter contracts' answer at that block (archive)
             gas: the WINNER's tx cost from Stage 1 (proxy for our own cost)
  ASSUMED    sale happens at the end of block - 1 (real txs earlier in the same block are ignored)
             one route per sale (real bots may split across pools -> slightly better than this)
             partial size uses the route that was best for the full size
             loan-token USD price = Stage 1 px_d (stable for USDC, fixed for WETH)
             a quote that drains a pool counts only the output; unsold rest is ignored (too bad)
Not priced:  Uniswap V4, PancakeSwap, Balancer, Curve, routes mixing 2 DEXes, CEX exits.
             -> on the SELL side numbers here are a LOWER bound of what a smart seller can get.
Bid:         only what the winner paid as gas (priority fee + L1 fee) is subtracted. OEV auction
             payments (Chainlink SVR on Aave Base) are NOT -> see R2 before trusting Aave net.

Needs:  Python 3.8+, ALCHEMY_KEY (archive eth_call on Base).
Run:    python3 tools/liq_net_stage2.py --check                 # 1 min: do all quoters answer?
        python3 tools/liq_net_stage2.py --pairs cbXRP/USDC --max-liqs 100   # quick first look (~5 min)
        python3 tools/liq_net_stage2.py                         # top 8 Base pairs, all liqs >= $25 bonus
        (input = Stage 1 liqs.csv, found in results/04-stage1-lending/{base,base_arbitrum,core_base_arbitrum}/)
Output: results/07-stage2-net/ stage2_report.txt, stage2_liqs.csv, stage2_pairs.csv
        quote cache results/07-stage2-net/_cache/quotes.tsv (Ctrl-C + rerun = resume; not in git)
"""
import argparse
import csv
import datetime as dt
import os
import statistics
import sys
import threading
import time
from collections import defaultdict
from concurrent.futures import ThreadPoolExecutor
from fractions import Fraction

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liq_survey_multi as m  # noqa: E402

# ---------------------------------------------------------------- Base constants
USDC = "0x833589fcd6edb6e08f4c7c32d4f71b54bda02913"   # same as tools/base_morpho_check.py
WETH = "0x4200000000000000000000000000000000000006"   # Base WETH (docs.uniswap.org base deployments)

# selectors: keccak-verified (see test_liq_net_stage2.py::TestSelectors)
SEL_V3_SINGLE = "0xc6a5026a"   # quoteExactInputSingle((address,address,uint256,uint24,uint160))  Uniswap QuoterV2
SEL_CL_SINGLE = "0x9e7defe6"   # quoteExactInputSingle((address,address,uint256,int24,uint160))   Slipstream QuoterV2
SEL_PATH = "0xcdca1753"        # quoteExactInput(bytes,uint256)                                    both
SEL_SOLIDLY = "0x5509a1ac"     # getAmountsOut(uint256,(address,address,bool,address)[])           Aerodrome Router

# kind: v3 = Uniswap fee tiers, cl = Slipstream tick spacings, solidly = Aerodrome V2 (stable flag)
VENUES = [
    dict(name="univ3", kind="v3", quoter="0x3d4e44eb1374240ce5f1b871ab261cd16335b76a",
         params=[100, 500, 3000, 10000],
         source="docs.uniswap.org/contracts/v3/reference/deployments/base-deployments QuoterV2"),
    dict(name="slip", kind="cl", quoter="0x254cf9e1e6e233aa1ac962cb9b05b2cfeaae15b0",
         params=[1, 10, 50, 100, 200, 2000],
         source="github.com/aerodrome-finance/slipstream README, Initial Deployment QuoterV2"),
    dict(name="slip-caps", kind="cl", quoter="0x3d4c22254f86f64b7ec90ab8f7aec1fbfd271c6c",
         params=[1, 10, 50, 100, 200, 2000],
         source="github.com/aerodrome-finance/slipstream README, Gauge Caps Deployment Quoter"),
    dict(name="slip-g3", kind="cl", quoter="0x514c8b5f54112481e28028f1166bd78501089259",
         params=[1, 10, 50, 100, 200, 2000],
         source="github.com/aerodrome-finance/slipstream README, Gauges V3 Deployment Quoter"),
    dict(name="aero-v2", kind="solidly", quoter="0xcf77a3ba9a5ca399b7c97c74d54e5b1beb874e43",
         factory="0x420dd381b31aef6683db6b902084cb0ffece40da", params=[False, True],
         source="github.com/aerodrome-finance/contracts README Router + PoolFactory"),
]
VENUE = {v["name"]: v for v in VENUES}
FRACTIONS = "0.75,0.5,0.25,0.1"
INPUTS = [os.path.join("results", "04-stage1-lending", d, "liqs.csv")
          for d in ("base", "base_arbitrum", "core_base_arbitrum")]
NEED_COLS = ["chain", "protocol", "pair", "block", "ts", "tx", "seized", "seized_usd", "repaid_usd", "bonus_usd",
             "gas_usd", "tok_c", "tok_d", "px_d", "verified"]
STAGE1_HINT = ("  -> make it (needs ENVIO_API_TOKEN + ALCHEMY_KEY, writes results/04-stage1-lending/base/liqs.csv):\n"
               "     python3 tools/liq_stage1.py --chains base --days 90 --protocols morpho,aave")
ARCHIVE_BACK = 3_900_000   # blocks (~90 days at 2 s) for the archive test in --check
OUT = []


def say(s=""):
    print(s, flush=True)
    OUT.append(s)


# ======================================================================== ABI encoding (pure)
def w32(v):
    """One ABI word: ints (two's complement for negatives), bools, addresses."""
    if isinstance(v, bool):
        v = int(v)
    if isinstance(v, str):
        v = int(v, 16)
    return f"{v % (1 << 256):064x}"


def enc_path(hops):
    """Uniswap/Slipstream path bytes: tokenA(20) | param(3) | tokenB(20) | param(3) | tokenC ..."""
    out = hops[0][0][2:].lower()
    for tin, tout, p in hops:
        out += f"{int(p) % (1 << 24):06x}" + tout[2:].lower()
    return out


def encode(route, amount):
    """Calldata for quoting `amount` of hops[0].tokenIn along route = dict(venue, hops)."""
    v, hops = VENUE[route["venue"]], route["hops"]
    if v["kind"] == "solidly":
        n = len(hops)
        body = w32(amount) + w32(0x40) + w32(n)
        for tin, tout, stable in hops:
            body += w32(tin) + w32(tout) + w32(bool(stable)) + w32(v["factory"])
        return SEL_SOLIDLY + body
    if len(hops) == 1:
        tin, tout, p = hops[0]
        sel = SEL_V3_SINGLE if v["kind"] == "v3" else SEL_CL_SINGLE
        return sel + w32(tin) + w32(tout) + w32(amount) + w32(p) + w32(0)
    path = enc_path(hops)
    nbytes = len(path) // 2
    padded = path + "0" * ((-len(path)) % 64)
    return SEL_PATH + w32(0x40) + w32(amount) + w32(nbytes) + padded


def decode_out(route, raw):
    """amountOut from the quoter's return data, or None."""
    if not raw or raw == "0x":
        return None
    w = m.words(raw)
    if VENUE[route["venue"]]["kind"] == "solidly":
        # (offset, length, amounts[0..n]) -> last amount is the output
        if len(w) < 3 or w[1] < 2 or len(w) < 2 + w[1]:
            return None
        return w[1 + w[1]]
    return w[0] if w else None


def route_id(route):
    """Unique key of a route (full addresses: also used as the quote cache key)."""
    return route["venue"] + ":" + ">".join(f"{h[0]}-{h[2]}" for h in route["hops"]) + ">" + route["hops"][-1][1]


def route_label(route, sym):
    """Short readable route, e.g. 'univ3: cbXRP -3000-> WETH -500-> USDC'."""
    s = sym(route["hops"][0][0])
    for tin, tout, p in route["hops"]:
        s += f" -{p}-> {sym(tout)}"
    return f"{route['venue']}: {s}"


# ======================================================================== profit math (pure)
def net_usd(out_raw, dec_loan, px_loan, repaid_usd, frac, gas_usd):
    """USD kept when a `frac` part of the liquidation is done and its collateral sold for out_raw."""
    return out_raw / 10 ** dec_loan * px_loan - float(frac) * repaid_usd - gas_usd


def best_size(quotes, dec_loan, px_loan, repaid_usd, gas_usd):
    """quotes: {Fraction: out_raw or None}. Returns (best fraction, best net) - the size a smart
    bot picks. (None, None) if no size could be quoted."""
    best = (None, None)
    for f, out in sorted(quotes.items(), reverse=True):
        if out is None:
            continue
        n = net_usd(out, dec_loan, px_loan, repaid_usd, f, gas_usd)
        if best[1] is None or n > best[1]:
            best = (f, n)
    return best


def pctl(xs, p):
    xs = sorted(x for x in xs if x is not None)
    if not xs:
        return None
    return xs[min(len(xs) - 1, int(p / 100 * len(xs)))]


def summarize(rows, days, holds):
    """Per-pair totals from evaluated rows. Money per 30 days. Pure (tested offline)."""
    k = 30.0 / max(days, 1e-9)
    g = defaultdict(list)
    for r in rows:
        g[(r["protocol"], r["pair"])].append(r)
    out = []
    for (proto, pair), rs in g.items():
        priced = [r for r in rs if r["net_full"] is not None]
        gross_all = sum(r["bonus_usd"] for r in rs)
        gross_p = sum(r["bonus_usd"] for r in priced)
        net_full = sum(r["net_full"] for r in priced)
        net_skip = sum(max(r["net_full"], 0.0) for r in priced)
        net_best = sum(max(r["net_best"], 0.0) for r in priced if r["net_best"] is not None)
        row = dict(protocol=proto, pair=pair, liqs=len(rs), priced=len(priced),
                   no_route=sum(1 for r in rs if r["net_full"] is None),
                   priced_bonus_share=gross_p / gross_all if gross_all else 0.0,
                   gross=gross_p * k, net_full=net_full * k, net_skip=net_skip * k, net_best=net_best * k,
                   net_ratio=net_best / gross_p if gross_p > 0 else None,
                   losers=sum(1 for r in priced if r["net_full"] < 0),
                   partial=sum(1 for r in priced if r["best_frac"] is not None and r["best_frac"] < 1
                               and r["net_best"] is not None and r["net_best"] > 0),
                   disc_med=pctl([r["discount"] for r in priced], 50),
                   disc_p90=pctl([r["discount"] for r in priced], 90),
                   months=defaultdict(lambda: [0.0, 0.0]))
        for r in priced:
            mo = row["months"][r["month"]]
            mo[0] += r["bonus_usd"]
            mo[1] += max(r["net_best"] or 0.0, 0.0)
        # heavy tails: per-liq spread (skipped losers = 0) and concentration in one month / one liq
        kept = [max(r["net_best"] or 0.0, 0.0) for r in priced]
        row.update(net_p10=pctl(kept, 10), net_med=pctl(kept, 50), net_p90=pctl(kept, 90),
                   no_route_bonus_share=(sum(r["bonus_usd"] for r in rs if r["net_full"] is None) / gross_all
                                         if gross_all else 0.0),
                   top_month_share=(max(v[1] for v in row["months"].values()) / net_best
                                    if net_best > 0 and row["months"] else None),
                   top_liq_share=max(kept) / net_best if net_best > 0 else None)
        for h in holds:
            # compare on the SAME liquidations: sell N blocks later vs sell at once
            both = [r for r in priced if r.get(f"net_hold_{h}") is not None]
            row[f"hold_{h}_n"] = len(both)
            row[f"hold_{h}"] = (sum(r[f"net_hold_{h}"] - r["net_full"] for r in both) * k) if both else None
        out.append(row)
    out.sort(key=lambda x: -x["gross"])
    return out


# ======================================================================== chain access
def is_revert(err):
    """True if an eth_call error means 'the quoter reverted' (no pool / no liquidity on this route).
    Anything else (pruned state, block not found, bad request) is an RPC problem, not an answer."""
    return "revert" in str(err).lower()


class Quoter:
    """Quotes routes with archive eth_call. Caches answers (memory + optional file, so a stopped run
    resumes without paying the same calls again); counts ok / no answer / RPC errors per venue."""

    def __init__(self, rpc, cache_path=None):
        self.rpc, self.cache, self.cache_path = rpc, {}, cache_path
        self.ok, self.fail, self.err = defaultdict(int), defaultdict(int), defaultdict(int)
        self.lock = threading.Lock()
        self.loaded = 0
        if cache_path and os.path.exists(cache_path):
            with open(cache_path) as fh:
                for line in fh:
                    parts = line.rstrip("\n").split("\t")
                    if len(parts) == 4:   # route_id, amount, block, out ('' = no answer)
                        self.cache[(parts[0], int(parts[1]), int(parts[2]))] = int(parts[3]) if parts[3] else None
            self.loaded = len(self.cache)

    def quote(self, route, amount, block):
        if amount <= 0:
            return None
        key = (route_id(route), amount, block)
        if key in self.cache:
            return self.cache[key]
        v = VENUE[route["venue"]]
        out = None
        try:
            raw = self.rpc.call("eth_call", [{"to": v["quoter"], "data": encode(route, amount)}, m.hx(block)])
            out = decode_out(route, raw)
        except m.RPCError as e:
            if not is_revert(e):
                # e.g. 'missing trie node' (no archive), 'header not found': NOT a "no route" answer
                with self.lock:
                    self.err[v["name"]] += 1
                return None
            out = None   # execution reverted = no pool / not enough liquidity on this route
        except Exception:
            # network / HTTP / too many retries: NOT a "no route" answer -> not cached, counted apart
            with self.lock:
                self.err[v["name"]] += 1
            return None
        out = out or None
        with self.lock:
            (self.ok if out else self.fail)[v["name"]] += 1
            self.cache[key] = out
            if self.cache_path:
                with open(self.cache_path, "a") as fh:
                    fh.write(f"{key[0]}\t{amount}\t{block}\t{out or ''}\n")
        return out


def direct_routes(tin, tout):
    return [dict(venue=v["name"], hops=[(tin, tout, p)]) for v in VENUES for p in v["params"]]


def best_leg(q, venue, tin, tout, amount, block):
    best = (None, None)
    for p in VENUE[venue]["params"]:
        out = q.quote(dict(venue=venue, hops=[(tin, tout, p)]), amount, block)
        if out and (best[1] is None or out > best[1]):
            best = (p, out)
    return best


def discover(q, coll, loan, samples, keep):
    """Best routes for coll -> loan. samples = [(block, amount)], usually the biggest liquidations.
    Score = sum over samples of out / best out at that sample. Returns the top `keep` routes."""
    score, routes = defaultdict(float), {}
    for block, amount in samples:
        outs = {}
        for r in direct_routes(coll, loan):
            o = q.quote(r, amount, block)
            if o:
                outs[route_id(r)] = o
                routes[route_id(r)] = r
        for mid in (WETH, USDC):
            if mid in (coll, loan):
                continue
            for v in VENUES:
                p1, o1 = best_leg(q, v["name"], coll, mid, amount, block)
                if not o1:
                    continue
                p2, _ = best_leg(q, v["name"], mid, loan, o1, block)
                if p2 is None:
                    continue
                r = dict(venue=v["name"], hops=[(coll, mid, p1), (mid, loan, p2)])
                o = q.quote(r, amount, block)   # the real 2-hop quote (exact)
                if o:
                    outs[route_id(r)] = o
                    routes[route_id(r)] = r
        if outs:
            top = max(outs.values())
            for rid, o in outs.items():
                score[rid] += o / top
    ranked = sorted(score, key=lambda rid: -score[rid])
    return [routes[rid] for rid in ranked[:keep]]


def evaluate(q, r, routes, fracs, holds, latest):
    """Fill net numbers for one liquidation row (in place) and return it."""
    blk = r["block"] - 1
    best_route, best_out = None, None
    for rt in routes:
        o = q.quote(rt, r["seized"], blk)
        if o and (best_out is None or o > best_out):
            best_route, best_out = rt, o
    r.update(route=route_id(best_route) if best_route else "", net_full=None, net_best=None,
             best_frac=None, discount=None)
    if best_out is None:
        return r
    sell_usd = best_out / 10 ** r["dec_d"] * r["px_d"]
    r["sell_usd"] = sell_usd
    r["discount"] = 1 - sell_usd / r["seized_usd"] if r["seized_usd"] > 0 else None
    r["net_full"] = net_usd(best_out, r["dec_d"], r["px_d"], r["repaid_usd"], 1, r["gas_usd"])
    quotes = {Fraction(1): best_out}
    for f in fracs:
        quotes[f] = q.quote(best_route, r["seized"] * f.numerator // f.denominator, blk)
    r["best_frac"], r["net_best"] = best_size(quotes, r["dec_d"], r["px_d"], r["repaid_usd"], r["gas_usd"])
    for h in holds:
        hb = r["block"] + h
        o = q.quote(best_route, r["seized"], hb) if hb <= latest else None
        r[f"net_hold_{h}"] = net_usd(o, r["dec_d"], r["px_d"], r["repaid_usd"], 1, r["gas_usd"]) if o else None
    return r


# ======================================================================== input
def load_rows(path, protocols, min_bonus):
    """Stage 1 liqs.csv -> rows on Base that can be sold (collateral = underlying token)."""
    rows, skipped = [], defaultdict(int)
    with open(path, newline="") as fh:
        for x in csv.DictReader(fh):
            if (x.get("chain") or "") != "base":
                continue
            if x.get("protocol") not in protocols:
                skipped["protocol not supported (seized is a share/cToken)"] += 1
                continue
            if str(x.get("verified")).lower() != "true":
                skipped["price not verified in Stage 1"] += 1
                continue
            try:
                r = dict(protocol=x["protocol"], pair=x["pair"], block=int(x["block"]), ts=int(x["ts"] or 0),
                         tx=x["tx"], bot=x.get("bot", ""), seized=int(x["seized"]),
                         seized_usd=float(x["seized_usd"]), repaid_usd=float(x["repaid_usd"]),
                         bonus_usd=float(x["bonus_usd"]), gas_usd=float(x.get("gas_usd") or 0),
                         coll=x["tok_c"].lower(), loan=x["tok_d"].lower(), px_d=float(x["px_d"]))
            except (KeyError, ValueError, TypeError):
                skipped["missing columns"] += 1
                continue
            if r["seized"] <= 0 or not r["coll"] or not r["loan"]:
                skipped["empty"] += 1
                continue
            if r["bonus_usd"] < min_bonus:
                skipped[f"bonus < ${min_bonus:g}"] += 1
                r["small"] = True
            r["month"] = dt.datetime.fromtimestamp(r["ts"], dt.timezone.utc).strftime("%Y-%m") if r["ts"] else "?"
            rows.append(r)
    return rows, skipped


# ======================================================================== check mode
def check(q, latest):
    """Health check like `liqbot doctor`: quote 1,000 USDC -> WETH on every venue and fee tier."""
    say(f"QUOTER CHECK at block {latest:,}: sell 1,000 USDC for WETH on every venue")
    must = {"univ3": False, "aero-v2": False}   # the two big venues must answer; Slipstream may miss a pool
    for v in VENUES:
        best = None
        for p in v["params"]:
            o = q.quote(dict(venue=v["name"], hops=[(USDC, WETH, p)]), 1000 * 10 ** 6, latest)
            if o:
                best = max(best or 0, o)
        status = "PASS" if best else "FAIL"
        if v["name"] in must:
            must[v["name"]] = bool(best)
        got = f"{best / 1e18:.5f} WETH" if best else "no answer (wrong address/interface, or no pool)"
        say(f"  {status}  {v['name']:10} {v['quoter']}  {got}")
        say(f"        source: {v['source']}")
    old = max(latest - ARCHIVE_BACK, 1)
    o = q.quote(dict(venue="aero-v2", hops=[(USDC, WETH, False)]), 1000 * 10 ** 6, old)
    errs = sum(q.err.values())
    say(f"  {'PASS' if o else 'FAIL'}  archive    quote at block {old:,} (~90 days ago): "
        + (f"{o / 1e18:.5f} WETH" if o else f"no answer ({errs} RPC errors; errors > 0 = the RPC has no archive state)"))
    ok_all = all(must.values()) and bool(o)
    say("Each PASS venue should show about the same WETH amount. FAIL on one Slipstream deployment can be normal\n"
        "(no WETH/USDC pool there); FAIL on univ3 or aero-v2 means something is wrong -> fix before a full run.")
    return ok_all


def check_input(path, protocols, min_bonus):
    """Is the Stage 1 liqs.csv there, with the columns this script needs and Base rows in it?"""
    say(f"\nINPUT CHECK: {path}")
    if not os.path.exists(path):
        say(f"  FAIL  not found (looked in: {', '.join(INPUTS)})\n{STAGE1_HINT}")
        return False
    with open(path, newline="") as fh:
        have = set(next(csv.reader(fh), []))
    missing = [c for c in NEED_COLS if c not in have]
    if missing:
        say(f"  FAIL  old Stage 1 file: missing columns {missing}\n{STAGE1_HINT}")
        return False
    rows, skipped = load_rows(path, protocols, min_bonus)
    if not rows:
        say(f"  FAIL  no usable Base rows: {dict(skipped)}\n{STAGE1_HINT}")
        return False
    ts = [r["ts"] for r in rows if r["ts"]]
    days = max((max(ts) - min(ts)) / 86400, 1) if ts else 0
    by_pair = defaultdict(float)
    for r in rows:
        by_pair[(r["protocol"], r["pair"])] += r["bonus_usd"]
    big = sum(1 for r in rows if not r.get("small"))
    say(f"  PASS  {len(rows)} Base rows ({big} with bonus >= ${min_bonus:g}), {days:.0f} days, "
        f"{len(by_pair)} pairs. Biggest gross bonus (whole period):")
    for (proto, pair), b in sorted(by_pair.items(), key=lambda x: -x[1])[:10]:
        say(f"        {pair:20} {proto:7} ${b:12,.0f}")
    if skipped:
        say("  not used: " + "; ".join(f"{k}: {n}" for k, n in sorted(skipped.items())))
    return True


# ======================================================================== report
def money(x):
    return "-" if x is None else f"{x:,.0f}"


def money2(x):
    return "-" if x is None else f"{x:,.2f}"


def pct_s(x):
    return "-" if x is None else f"{100 * x:.1f}%"


def report(summary, holds, days, q, skipped, small_bonus):
    say("\n" + "=" * 104)
    say(f"STAGE 2 - NET PROFIT AFTER SELLING THE COLLATERAL   ({days:.0f} days, money per 30 days, all bots together)")
    say("=" * 104)
    hold_cols = "".join(f" {'hold ' + str(h) + 'b':>11}" for h in holds)
    say(f"{'pair':22} {'liqs':>5} {'gross':>9} {'net all':>9} {'net skip-':>9} {'net best':>9} {'net/':>6} "
        f"{'disc med':>8} {'disc p90':>8} {'no rt':>5}{hold_cols}")
    hold_sub = "".join(f" {'vs now':>11}" for _ in holds)
    say(f"{'':22} {'':>5} {'EXACT':>9} {'sell now':>9} {'losers':>9} {'size':>9} {'gross':>6} {'':>8} {'':>8} {'':>5}"
        f"{hold_sub}")
    tot = defaultdict(float)
    for s in summary:
        hv = "".join(f" {money(s.get(f'hold_{h}')):>11}" for h in holds)
        name = f"{s['pair']} ({s['protocol'][:2]})"
        say(f"{name:22} {s['liqs']:5d} {money(s['gross']):>9} {money(s['net_full']):>9} {money(s['net_skip']):>9} "
            f"{money(s['net_best']):>9} {pct_s(s['net_ratio']):>6} {pct_s(s['disc_med']):>8} {pct_s(s['disc_p90']):>8} "
            f"{s['no_route']:5d}{hv}")
        for key in ("gross", "net_full", "net_skip", "net_best"):
            tot[key] += s[key]
    say(f"{'TOTAL':22} {'':5} {money(tot['gross']):>9} {money(tot['net_full']):>9} {money(tot['net_skip']):>9} "
        f"{money(tot['net_best']):>9} {pct_s(tot['net_best'] / tot['gross'] if tot['gross'] else None):>6}")

    say("\nWHAT THE COLUMNS MEAN")
    say("  gross        Stage 1 bonus of the liquidations we could price [EXACT]")
    say("  net all      sell 100% on the DEX at once, take EVERY liquidation (losers included)")
    say("  net skip-    same, but a smart bot skips liquidations that would lose money")
    say("  net best     smart bot also picks the best size (100/75/50/25/10%)   <- the realistic number")
    say("  net/gross    use this to correct Stage 1:  est. you (Stage 2) = est. you (Stage 1) x net/gross")
    say("  disc         DEX sale vs oracle value: 1 - DEX dollars / collateral at oracle price")
    say("               (part of a big discount can be oracle LAG in a crash, not DEX depth; net is real cash either way)")
    say("  hold Nb      extra $ (or loss) from selling 100% N blocks later instead of at once, same liqs")
    say("               (2 s blocks: 1800 = 1 h, 43200 = 1 day). Price risk included: + is not guaranteed")

    for s in summary:
        cover = s["gross"] / s["all_bonus"] if s.get("all_bonus") else None
        say(f"\n--- {s['pair']} ({s['protocol']})   priced {s['priced']}/{s['liqs']} liqs   "
            f"gross covered: {pct_s(cover)} of the pair's ${money(s.get('all_bonus'))}/30d   "
            f"losers if sold at once: {s['losers']}   best size < 100%: {s['partial']}")
        say(f"    net best per liq (losers skipped = $0): p10 ${money2(s.get('net_p10'))}  "
            f"median ${money2(s.get('net_med'))}  p90 ${money2(s.get('net_p90'))}")
        flags = []
        if (s.get("no_route_bonus_share") or 0) > 0.2:
            flags.append(f"{pct_s(s['no_route_bonus_share'])} of the pair's quoted bonus had NO DEX route -> net/gross "
                         "covers only the priced part (unpriced net is unknown, not $0)")
        if (s.get("top_month_share") or 0) > 0.5:
            flags.append(f"one month = {pct_s(s['top_month_share'])} of net (crash wave, not steady income)")
        if (s.get("top_liq_share") or 0) > 0.5:
            flags.append(f"one liquidation = {pct_s(s['top_liq_share'])} of net")
        for f in flags:
            say(f"    WARNING: {f}")
        for h in holds:
            say(f"    hold {h} blocks vs sell now: {money(s.get(f'hold_{h}'))} $/30d on {s.get(f'hold_{h}_n', 0)} liqs")
        say(f"    {'month':8} {'gross $':>10} {'net best $':>11} {'kept':>6}")
        for mo in sorted(s["months"]):
            g, n = s["months"][mo]
            say(f"    {mo:8} {g:10,.0f} {n:11,.0f} {pct_s(n / g if g else None):>6}")

    say("\nQUOTER CALLS (ok / no answer) - many 'no answer' is normal (fee tiers without a pool)")
    for v in VENUES:
        say(f"  {v['name']:10} ok {q.ok[v['name']]:7,}   no answer {q.fail[v['name']]:7,}   "
            f"RPC errors {q.err[v['name']]:5,}")
    if sum(q.err.values()):
        say(f"  WARNING: {sum(q.err.values()):,} quotes failed on RPC errors (not reverts). Those liqs may show as "
            "'no route' -> rerun with a lower --rps")
    if skipped:
        say("\nNOT INCLUDED: " + "; ".join(f"{k}: {n}" for k, n in sorted(skipped.items())))
    if small_bonus:
        say(f"  small liquidations below the bonus cut were not quoted: {small_bonus} "
            f"(listed in stage2_liqs.csv without net numbers)")


# ======================================================================== main
def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--input", default="",
                    help="Stage 1 liqs.csv with Base rows (default: first found of " + ", ".join(INPUTS) + ")")
    ap.add_argument("--pairs", default="", help="only these pairs, e.g. cbXRP/USDC,WETH/USDC (default: --top)")
    ap.add_argument("--top", type=int, default=8, help="pairs with the biggest gross bonus")
    ap.add_argument("--protocols", default="morpho,aave", help="seized must be the underlying token")
    ap.add_argument("--min-bonus-usd", type=float, default=25, help="smaller liquidations are not quoted")
    ap.add_argument("--max-liqs", type=int, default=0, help="per pair, biggest first (0 = all); for quick runs")
    ap.add_argument("--fractions", default=FRACTIONS, help="partial sizes to test besides 100%%")
    ap.add_argument("--hold-blocks", default="1800,43200", help="also sell N blocks later ('' = off)")
    ap.add_argument("--routes", type=int, default=4, help="routes kept per pair after discovery")
    ap.add_argument("--samples", type=int, default=6, help="liquidations used to discover routes per pair")
    ap.add_argument("--days", type=float, default=0, help="period length (default: from the input timestamps)")
    ap.add_argument("--rps", type=float, default=10)
    ap.add_argument("--workers", type=int, default=4)
    ap.add_argument("--check", action="store_true",
                    help="only test quoters, archive access and the input file, then stop")
    ap.add_argument("--no-cache", dest="cache", action="store_false",
                    help="do not keep quotes in <out-dir>/_cache/quotes.tsv (default: keep, so a stopped run resumes)")
    ap.add_argument("--key", default=os.environ.get("ALCHEMY_KEY"))
    ap.add_argument("--out-dir", default=os.path.join("results", "07-stage2-net"))
    a = ap.parse_args()
    if not a.key and not os.environ.get("BASE_RPC"):
        sys.exit("need ALCHEMY_KEY (archive) or BASE_RPC")
    rpc = m.RPC(os.environ.get("BASE_RPC") or f"https://base-mainnet.g.alchemy.com/v2/{a.key}", a.rps)
    os.makedirs(a.out_dir, exist_ok=True)
    cache = os.path.join(a.out_dir, "_cache", "quotes.tsv") if a.cache else None
    if cache:
        os.makedirs(os.path.dirname(cache), exist_ok=True)
    q = Quoter(rpc, cache)
    latest = m.ih(rpc.call("eth_blockNumber", []))
    a.input = a.input or next((p for p in INPUTS if os.path.exists(p)), INPUTS[0])
    protocols = {p.strip() for p in a.protocols.split(",") if p.strip()}

    if a.check:
        ok = check(q, latest)
        ok = check_input(a.input, protocols, a.min_bonus_usd) and ok
        with open(os.path.join(a.out_dir, "stage2_check.txt"), "w") as fh:
            fh.write("\n".join(OUT) + "\n")
        sys.exit(0 if ok else 1)

    if not os.path.exists(a.input):
        sys.exit(f"{a.input} not found.\n{STAGE1_HINT}")
    fracs = sorted({Fraction(x.strip()).limit_denominator(1000) for x in a.fractions.split(",") if x.strip()},
                   reverse=True)
    fracs = [f for f in fracs if 0 < f < 1]
    holds = [int(x) for x in a.hold_blocks.split(",") if x.strip()]

    rows, skipped = load_rows(a.input, protocols, a.min_bonus_usd)
    if not rows:
        sys.exit(f"no usable Base rows in {a.input}: "
                 + ("; ".join(f"{k}: {n}" for k, n in sorted(skipped.items())) or "no Base rows") + f"\n{STAGE1_HINT}")
    if q.loaded:
        say(f"quote cache: {q.loaded:,} answers loaded from {cache} (delete it to re-quote from scratch)")
    ts = [r["ts"] for r in rows if r["ts"]]
    days = a.days or max((max(ts) - min(ts)) / 86400, 1)

    by_pair = defaultdict(list)
    for r in rows:
        by_pair[(r["protocol"], r["pair"])].append(r)
    if a.pairs:
        want = {p.strip() for p in a.pairs.split(",") if p.strip()}
        keys = [k for k in by_pair if k[1] in want]
    else:
        keys = sorted(by_pair, key=lambda k: -sum(r["bonus_usd"] for r in by_pair[k]))[:a.top]
    say(f"input {a.input}: {len(rows)} Base rows, {days:.0f} days; pairs: {', '.join(f'{p} ({pr})' for pr, p in keys)}")

    if not keys:
        sys.exit(f"no pair matched --pairs {a.pairs!r}; pairs in the input: "
                 + ", ".join(sorted({k[1] for k in by_pair})))
    tok = m.Tokens(rpc, "base", None, {})
    todo, small, names = [], 0, {}
    for key in keys:
        rs = sorted(by_pair[key], key=lambda r: -r["bonus_usd"])
        quoted = [r for r in rs if not r.get("small")]
        small += len(rs) - len(quoted)
        if a.max_liqs:
            quoted = quoted[:a.max_liqs]
        if not quoted:
            continue
        coll, loan = quoted[0]["coll"], quoted[0]["loan"]
        _, dec_d = tok.info(loan)
        if dec_d is None:
            say(f"  {key[1]}: decimals() of {loan} failed -> skipped")
            continue
        # discovery samples: the biggest liquidations, spread over time
        by_month = defaultdict(list)
        for r in quoted:
            by_month[r["month"]].append(r)
        samples = [mo_rs[0] for mo_rs in sorted(by_month.values(), key=lambda v: -v[0]["bonus_usd"])][:a.samples]
        t0 = time.time()
        routes = discover(q, coll, loan, [(r["block"] - 1, r["seized"]) for r in samples], a.routes)
        say(f"  {key[1]} ({key[0]}): {len(quoted)} liqs to price; routes found in {time.time() - t0:.0f}s:")
        for rt in routes:
            names[route_id(rt)] = route_label(rt, lambda t: tok.info(t)[0])
            say(f"      {names[route_id(rt)]}")
        if not routes:
            say("      NONE -> collateral cannot be sold on the priced DEXes (every liq counts as 'no route')")
        for r in rs:
            r["dec_d"] = dec_d
            r["routes"] = routes
        todo.extend(quoted)

    say(f"pricing {len(todo)} liquidations (~{len(todo) * (a.routes + len(fracs) + len(holds)) / a.rps / 60:.0f} min "
        f"at {a.rps:g} calls/s)...")
    done = []
    with ThreadPoolExecutor(max_workers=a.workers) as ex:
        futs = ex.map(lambda r: evaluate(q, r, r["routes"], fracs, holds, latest), todo)
        for n, r in enumerate(futs, 1):
            done.append(r)
            if n % 100 == 0:
                say(f"  {n}/{len(todo)}  ({rpc.calls:,} RPC calls)")
    for key in keys:   # small (unquoted) liquidations stay in the CSV, without net numbers
        for r in by_pair[key]:
            if r.get("small"):
                r.update(net_full=None, net_best=None, best_frac=None, discount=None, route="")

    summary = summarize(done, days, holds)
    for s in summary:   # whole pair bonus (incl. small / not quoted) -> coverage line
        s["all_bonus"] = sum(r["bonus_usd"] for r in by_pair[(s["protocol"], s["pair"])]) * 30 / days
    report(summary, holds, days, q, skipped, small)

    P = lambda name: os.path.join(a.out_dir, name)  # noqa: E731
    cols = ["protocol", "pair", "month", "block", "tx", "bot", "bonus_usd", "seized_usd", "repaid_usd", "gas_usd",
            "sell_usd", "discount", "net_full", "best_frac", "net_best", "route"] + [f"net_hold_{h}" for h in holds]
    with open(P("stage2_liqs.csv"), "w", newline="") as fh:
        w = csv.DictWriter(fh, fieldnames=cols, extrasaction="ignore")
        w.writeheader()
        for key in keys:
            for r in by_pair[key]:
                out = {k: (float(v) if isinstance(v, Fraction) else v) for k, v in r.items()}
                out["route"] = names.get(r.get("route", ""), r.get("route", ""))
                w.writerow(out)
    pcols = ["protocol", "pair", "liqs", "priced", "no_route", "priced_bonus_share", "gross", "net_full", "net_skip",
             "net_best", "net_ratio", "losers", "partial", "disc_med", "disc_p90", "net_p10", "net_med", "net_p90",
             "no_route_bonus_share", "top_month_share", "top_liq_share"] + [f"hold_{h}" for h in holds]
    with open(P("stage2_pairs.csv"), "w", newline="") as fh:
        w = csv.DictWriter(fh, fieldnames=pcols, extrasaction="ignore")
        w.writeheader()
        w.writerows(summary)
    with open(P("stage2_report.txt"), "w") as fh:
        fh.write("\n".join(OUT) + "\n")
    say(f"\nsaved in {a.out_dir}/: stage2_report.txt stage2_liqs.csv stage2_pairs.csv   ({rpc.calls:,} RPC calls)")


if __name__ == "__main__":
    main()
