#!/usr/bin/env python3
"""
R21 + R13 - two "hidden" liquidation niches, measured on the Stage 1 data already on disk (no new download).

  A  HARD-EXIT COLLATERAL (R13)   every verified liquidation, grouped by collateral class:
       PT     Pendle principal token (collateral symbol starts with "PT-")              (OBSERVED symbol)
       VAULT  ERC-4626 share: asset() returns a token address                           (OBSERVED, 1 eth_call per token)
       PLAIN  everything else
     per chain x class: GROSS $/30d (all bots, EXACT bonus), liqs, bots, leader share, median, best-month share
     -> real $ + few bots = bots skip it (hard exit). Exit cost itself is NOT measured here (Stage 2 does that).

  B  INTEREST-DRIVEN (R21)   the --top biggest Morpho + Aave liquidations per chain:
       AUCTION       an OEV auction won it (svr_multi.classify: SVR / SVR_BUNDLE / ATLAS / API3_OEV)
       PULL          the winner pushed a pull price itself (PULL_SELF)
       PRICE_NOW     the oracle ratio changed inside the liquidation's block (price update -> race)
       PRICE_RECENT  it changed in the --window-s seconds before (price-driven, slower bots)
       INTEREST      flat over the window and the block -> debt growth (or a user action) crossed the line:
                     no oracle update = no SVR auction, and the block is computable in advance
     oracle ratio  Morpho oracle price() · Aave getAssetPrice(collateral) / getAssetPrice(debt)   (EXACT, archive eth_call)
     flat          |change| < --tol (default 0.02 %, ASSUMED: far below the smallest Chainlink deviation step we
                   saw, 0.15 %; an ERC-4626 rate drifts much less than that in minutes)
     per chain: $ share per class; for INTEREST also bots, leader share, median

  output   results/30-triggers/report.txt + collateral.csv + triggers.csv

Needs: ALCHEMY_KEY (archive eth_call + receipts; RPC_<CHAIN> overrides a chain's URL).
Run:   python3 tools/trigger_scan.py --top 100        (part A only, cheap: --no-triggers)
"""
import argparse
import csv
import datetime as dt
import glob
import os
import statistics
import sys
from collections import defaultdict

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liq_survey_multi as m  # noqa: E402
import liq_stage1 as s1  # noqa: E402
import svr_check as svr  # noqa: E402
import svr_multi as sm  # noqa: E402

# selectors / topics: keccak-verified, pinned in test_trigger_scan.py
SEL_ASSET = "0x38d52e0f"                    # asset()  (ERC-4626)
SEL = s1.SEL                                # price(), idToMarketParams(bytes32), ADDRESSES_PROVIDER(), ...
T_MORPHO_LIQ = svr.TOPIC_LIQUIDATE          # Morpho Liquidate(bytes32,address,address,uint256,uint256,uint256,uint256,uint256)

TOL = 0.0002          # 0.02 % (ASSUMED, see docstring)
WINDOW_S = 600        # look-back for a recent price move (ASSUMED: 10 min)
OUT_DIR = "results/30-triggers"
FOCUS, ADDON = 2000.0, 500.0   # CLAUDE.md §6


# ---------------------------------------------------------------- pure logic (offline-tested)
def coll_symbol(row):
    return (row.get("pair") or "").split("/")[0].strip()


def collateral_class(symbol, asset_word):
    """PT / VAULT / PLAIN. asset_word = asset() return as int (None = call failed / not a vault)."""
    if (symbol or "").upper().startswith("PT-"):
        return "PT"
    if asset_word:
        return "VAULT"
    return "PLAIN"


def changed(a, b, tol):
    """True / False, or None if a value is missing."""
    if a is None or b is None:
        return None
    ref = max(abs(a), abs(b))
    return ref > 0 and abs(a - b) > tol * ref


def trigger_class(auction_cls, r_window, r_prev, r_block, tol=TOL):
    """r_* = oracle ratio at (block - window), (block - 1), (block)."""
    if auction_cls in sm.AUCTION:
        return "AUCTION"
    if auction_cls == "PULL_SELF":
        return "PULL"
    now, recent = changed(r_prev, r_block, tol), changed(r_window, r_prev, tol)
    if now is None or recent is None:
        return "UNKNOWN"
    if now:
        return "PRICE_NOW"
    if recent:
        return "PRICE_RECENT"
    return "INTEREST"


def block_time(rows):
    """Seconds per block per chain from the (block, ts) pairs in the data (no RPC)."""
    span = {}
    for r in rows:
        b, t = int(sm.num(r.get("block"))), r["ts"]
        if not b or not t:
            continue
        lo, hi = span.get(r["chain"], ((b, t), (b, t)))
        span[r["chain"]] = (min(lo, (b, t)), max(hi, (b, t)))
    out = {}
    for c, ((b0, t0), (b1, t1)) in span.items():
        out[c] = (t1 - t0) / (b1 - b0) if b1 > b0 and t1 > t0 else None
    return out


def stats(rows):
    """GROSS, liqs, bots, leader share, median, best-month share for a group of liquidations."""
    if not rows:
        return dict(gross=0.0, n=0, bots=0, leader=0.0, median=0.0, best_month=0.0)
    gross = sum(r["bonus_usd"] for r in rows)
    by_bot, by_month = defaultdict(float), defaultdict(float)
    for r in rows:
        by_bot[(r.get("bot") or "?").lower()] += r["bonus_usd"]
        by_month[dt.datetime.fromtimestamp(r["ts"], dt.timezone.utc).strftime("%Y-%m") if r["ts"] else "?"] += r["bonus_usd"]
    return dict(gross=gross, n=len(rows), bots=len(by_bot),
                leader=max(by_bot.values()) / gross if gross > 0 else 0.0,
                median=statistics.median(r["bonus_usd"] for r in rows),
                best_month=max(by_month.values()) / gross if gross > 0 else 0.0)


def days_per_chain(rows):
    """Period per chain = first to last liquidation (ASSUMED, same rule as strategy_report.py)."""
    lo, hi = {}, {}
    for r in rows:
        if r["ts"]:
            lo[r["chain"]] = min(lo.get(r["chain"], r["ts"]), r["ts"])
            hi[r["chain"]] = max(hi.get(r["chain"], r["ts"]), r["ts"])
    return {c: max(1.0, (hi[c] - lo[c]) / 86400) for c in lo}


def verdict(per30):
    return "✅ focus" if per30 >= FOCUS else ("⚠️ add-on" if per30 >= ADDON else "❌ park")


# ---------------------------------------------------------------- RPC helpers
def eth_call(rpc, to, data, blk="latest"):
    try:
        raw = rpc.call("eth_call", [{"to": to, "data": data}, blk], retries=4)
    except (m.RPCError, RuntimeError):
        return None
    w = m.words(raw) if raw and raw != "0x" else []
    return w


def first_word(rpc, to, data, blk="latest"):
    w = eth_call(rpc, to, data, blk)
    return w[0] if w else None


class Oracles:
    """Oracle ratio of one liquidation's market at a given block (EXACT), with per-market caches."""

    def __init__(self, rpc):
        self.rpc, self.morpho, self.aave = rpc, {}, {}

    def morpho_oracle(self, venue, market_id):
        k = (venue, market_id)
        if k not in self.morpho:
            w = eth_call(self.rpc, venue, SEL["idToMarketParams"] + market_id[2:])
            self.morpho[k] = s1.word_addr(w[2]) if w and len(w) >= 5 else None
        return self.morpho[k]

    def aave_oracle(self, pool):
        if pool not in self.aave:
            prov = first_word(self.rpc, pool, SEL["ADDRESSES_PROVIDER"])
            orc = first_word(self.rpc, s1.word_addr(prov), SEL["getPriceOracle"]) if prov else None
            self.aave[pool] = s1.word_addr(orc) if orc else None
        return self.aave[pool]

    def ratio(self, row, ctx, blk):
        if ctx["kind"] == "morpho":
            return first_word(self.rpc, ctx["oracle"], SEL["price"], m.hx(blk))
        pc = first_word(self.rpc, ctx["oracle"], SEL["getAssetPrice"] + s1.w32(row["tok_c"]), m.hx(blk))
        pd = first_word(self.rpc, ctx["oracle"], SEL["getAssetPrice"] + s1.w32(row["tok_d"]), m.hx(blk))
        return pc / pd if pc and pd else None


def morpho_market_id(receipt, venue, borrower):
    """Market id of THIS borrower's Liquidate log (a tx can batch several)."""
    for lg in receipt.get("logs", []):
        t = lg.get("topics") or []
        if len(t) >= 4 and t[0].lower() == T_MORPHO_LIQ and (lg.get("address") or "").lower() == venue \
                and m.addr_from_topic(t[3]) == borrower:
            return t[1].lower()
    return None


# ---------------------------------------------------------------- main
def rpc_for(c, key, rps, cache):
    if c not in cache:
        url = os.environ.get(f"RPC_{c.upper()}") or (f"https://{m.CHAINS[c][0]}.g.alchemy.com/v2/{key}" if c in m.CHAINS else None)
        cache[c] = m.RPC(url, rps) if url else None
    return cache[c]


def part_a(rows, key, rps, rpcs, say):
    """Collateral class per row (1 asset() call per unique collateral token)."""
    asset_of, dead = {}, set()
    for r in rows:
        c, tok = r["chain"], (r.get("tok_c") or "").lower()
        k = (c, tok)
        if k not in asset_of:
            asset_of[k] = None
            rpc = rpc_for(c, key, rps, rpcs) if key and c not in dead else None
            if rpc and tok.startswith("0x") and len(tok) == 42:
                try:
                    a = first_word(rpc, tok, SEL_ASSET)
                    asset_of[k] = a if a and a < 2 ** 160 else None   # a token address, not garbage
                except Exception as e:  # one chain's RPC down must not stop the others
                    say(f"  {c}: asset() unavailable ({str(e)[:60]}) - chain counted as PLAIN/PT only")
                    dead.add(c)
        r["coll_class"] = collateral_class(coll_symbol(r), asset_of[k])


def part_b(rows, top, window_s, tol, key, rps, rpcs, bt, say):
    picked = []
    by_chain = defaultdict(list)
    for r in rows:
        if r.get("protocol") in ("morpho", "aave"):
            by_chain[r["chain"]].append(r)
    for c, rs in by_chain.items():
        picked += sorted(rs, key=lambda r: -r["bonus_usd"])[:top]
    say(f"part B: {len(picked)} liquidations to classify (Morpho + Aave, top {top} per chain)")
    oracles, dead = {}, set()
    for i, r in enumerate(picked):
        if i and i % 50 == 0:
            say(f"  {i} / {len(picked)}")
        c = r["chain"]
        r["trigger"] = "NO_RPC"
        rpc = rpc_for(c, key, rps, rpcs) if c not in dead else None
        if not rpc or not bt.get(c):
            continue
        try:
            rc = rpc.call("eth_getTransactionReceipt", [r["tx"]])
            if not rc:
                r["trigger"] = "NO_RECEIPT"
                continue
            blk = m.ih(rc["blockNumber"])
            auction = sm.classify(rc, sm.svr_txis(rpc, m.hx(blk)))
            if auction == "PUBLIC":   # RedStone pull leaves no log: its payload is in the calldata (as svr_multi.py)
                tx = rpc.call("eth_getTransactionByHash", [r["tx"]]) or {}
                auction = sm.classify(rc, (), tx.get("input") or "")
            if auction in sm.AUCTION or auction == "PULL_SELF":
                r["trigger"] = trigger_class(auction, None, None, None, tol)
                continue
            o = oracles.setdefault(c, Oracles(rpc))
            venue = (r.get("venue") or "").lower()
            if r["protocol"] == "morpho":
                mid = morpho_market_id(rc, venue, (r.get("borrower") or "").lower())
                ctx = dict(kind="morpho", oracle=o.morpho_oracle(venue, mid) if mid else None)
            else:
                ctx = dict(kind="aave", oracle=o.aave_oracle(venue))
            if not ctx["oracle"]:
                r["trigger"] = "UNKNOWN"
                continue
            back = max(1, int(round(window_s / bt[c])))
            rw, rp, rb = (o.ratio(r, ctx, b) for b in (blk - back, blk - 1, blk))
            r["trigger"] = trigger_class(auction, rw, rp, rb, tol)
        except Exception as e:  # one chain's RPC down must not stop the others
            say(f"  {c}: RPC failed ({str(e)[:70]}) - chain skipped")
            dead.add(c)
    return picked


def report(rows, picked, days, out_dir, window_s, tol):
    L = ["R13 HARD-EXIT COLLATERAL - GROSS $ per 30 days, ALL bots (EXACT bonus, verified prices only)",
         f"{'chain':10} {'class':6} {'liqs':>6} {'GROSS/30d':>11} {'bots':>5} {'leader':>7} {'median':>9} {'best mo':>8}  verdict"]
    groups = defaultdict(list)
    for r in rows:
        groups[(r["chain"], r["coll_class"])].append(r)
    csv_a = []
    for (c, k), rs in sorted(groups.items(), key=lambda x: (x[0][0], x[0][1])):
        s = stats(rs)
        per30 = s["gross"] / days.get(c, 90) * 30
        flag = " ⚠ one month" if s["best_month"] > 0.5 else ""
        L.append(f"{c:10} {k:6} {s['n']:6d} {per30:11,.0f} {s['bots']:5d} {100 * s['leader']:6.0f}% "
                 f"{s['median']:9,.2f} {100 * s['best_month']:7.0f}%  {verdict(per30) if k != 'PLAIN' else '-'}{flag}")
        csv_a.append(dict(chain=c, cls=k, liqs=s["n"], gross_30d=round(per30, 2), bots=s["bots"],
                          leader=round(s["leader"], 3), median=round(s["median"], 2), best_month=round(s["best_month"], 3)))
    L.append("  verdict on PT / VAULT only = the ALL-bots pie; our share is lower. Few bots + real $ = worth an exit study.")
    L.append("")
    L.append(f"R21 TRIGGERS - share of sampled GROSS $ (Morpho + Aave, biggest per chain; window {window_s}s, flat < {100 * tol:.2f}%)")
    classes = ["AUCTION", "PULL", "PRICE_NOW", "PRICE_RECENT", "INTEREST", "UNKNOWN", "NO_RPC", "NO_RECEIPT"]
    L.append(f"{'chain':10} {'txs':>5} {'sampled $':>11} " + " ".join(f"{k[:9]:>9}" for k in classes[:6]))
    by_c = defaultdict(list)
    for r in picked:
        by_c[r["chain"]].append(r)
    for c, rs in sorted(by_c.items()):
        tot = sum(r["bonus_usd"] for r in rs) or 1.0
        share = {k: sum(r["bonus_usd"] for r in rs if r.get("trigger") == k) / tot for k in classes}
        L.append(f"{c:10} {len(rs):5d} {tot:11,.0f} " + " ".join(f"{100 * share[k]:8.0f}%" for k in classes[:6]))
        ir = [r for r in rs if r.get("trigger") == "INTEREST"]
        if ir:
            s = stats(ir)
            L.append(f"{'':10} INTEREST: {s['n']} liqs, ${s['gross']:,.0f} sampled, {s['bots']} bots, leader "
                     f"{100 * s['leader']:.0f}%, median ${s['median']:,.2f}, best month {100 * s['best_month']:.0f}%"
                     + (" ⚠ one month" if s["best_month"] > 0.5 else ""))
    L.append("  INTEREST = no oracle move in the window or the block: no SVR auction, block computable ahead (R21 edge)")
    L.append("  sampled = biggest liquidations only; small ones are not classified (assume the same split, ASSUMED)")
    os.makedirs(out_dir, exist_ok=True)
    with open(os.path.join(out_dir, "collateral.csv"), "w", newline="") as fh:
        w = csv.DictWriter(fh, fieldnames=list(csv_a[0]) if csv_a else ["chain"])
        w.writeheader()
        w.writerows(csv_a)
    with open(os.path.join(out_dir, "triggers.csv"), "w", newline="") as fh:
        w = csv.DictWriter(fh, fieldnames=["chain", "protocol", "pair", "coll_class", "tx", "block", "bot",
                                           "bonus_usd", "trigger"], extrasaction="ignore")
        w.writeheader()
        w.writerows(picked)
    with open(os.path.join(out_dir, "report.txt"), "w") as fh:
        fh.write("\n".join(L) + "\n")
    return L


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--liqs", default=sm.DEFAULT_GLOB, help="glob of Stage 1 liqs.csv files")
    ap.add_argument("--top", type=int, default=100, help="biggest Morpho + Aave liquidations per chain for part B")
    ap.add_argument("--window-s", type=int, default=WINDOW_S)
    ap.add_argument("--tol", type=float, default=TOL)
    ap.add_argument("--no-triggers", action="store_true", help="part A only")
    ap.add_argument("--out-dir", default=OUT_DIR)
    ap.add_argument("--rps", type=float, default=10)
    a = ap.parse_args()
    key = os.environ.get("ALCHEMY_KEY")
    paths = glob.glob(a.liqs, recursive=True)
    if not paths:
        sys.exit(f"no Stage 1 files at {a.liqs} (run tools/liq_stage1.py first)")
    rows = sm.load_liqs(paths)
    print(f"{len(paths)} Stage 1 files, {len(rows)} verified liquidations")
    if not key:
        print("  no ALCHEMY_KEY: part A uses symbols only (VAULT not detected), part B skipped")
    say = lambda s: print(s, flush=True)  # noqa: E731
    rpcs = {}
    part_a(rows, key, a.rps, rpcs, say)
    picked = [] if (a.no_triggers or not key) else part_b(rows, a.top, a.window_s, a.tol, key, a.rps, rpcs,
                                                          block_time(rows), say)
    lines = report(rows, picked, days_per_chain(rows), a.out_dir, a.window_s, a.tol)
    print("\n".join(lines))
    print(f"saved {a.out_dir}/report.txt + collateral.csv + triggers.csv")


if __name__ == "__main__":
    main()
