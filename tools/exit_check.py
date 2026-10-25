#!/usr/bin/env python3
"""
R23 - EXIT CHECK for the liquidation gaps R21 / R22 found: can a no-capital bot turn the seized collateral back
into the debt token INSIDE the liquidation tx (to repay the flash loan / Morpho callback)?

  markets   from the files on disk, three sources (a market = chain x protocol x venue x collateral x debt):
              GAP     results/31-teardown/gaps_m1.csv: open >= 3 blocks AND bonus > 2 x gas AND >= $5
              NICHE   Stage 1 markets >= --min-usd/30d where none of the chain's top bots (bots.csv) took anything
              HARD    collateral is a Pendle PT (symbol "PT-") or an ERC-4626 vault (asset() answers), >= --min-usd/30d
  sizes     median and p90 seized amount of that market (Stage 1, raw units, OBSERVED)
  exits     at the latest block (TODAY's state, not the liquidation day's):
              REDEEM   ERC-4626 redeem(shares, holder, holder) simulated by eth_call FROM the protocol contract that
                       holds the collateral (Morpho Blue itself / the Aave aToken) -> assets out, or the revert
                       (cooldown, paused, no liquidity)                                            (EXACT)
              SWAP     Uniswap V3 QuoterV2 (fee tiers 100/500/3000/10000, direct pool) + KyberSwap aggregator
                       (optional, network) collateral -> debt, and underlying -> debt after a redeem
            discount = 1 - $ out / $ in (DefiLlama prices now; in = seized x collateral price)   (ESTIMATED)
  verdict   ✅ in-tx exit (best path <= 3 %) · ⚠️ thin (3-15 %) · ❌ no exit = needs capital (hold / redeem later)
  money     GROSS $/30d all bots (EXACT bonus) and what is KEPT after the exit discount (ESTIMATED)

Needs: ALCHEMY_KEY (RPC_<CHAIN> overrides). Network: coins.llama.fi; aggregator-api.kyberswap.com optional.
Run:   python3 tools/exit_check.py
Out:   results/32-exit/report.txt + markets.csv
"""
import argparse
import csv
import glob
import json
import os
import statistics
import sys
import time
import urllib.parse
import urllib.request
from collections import defaultdict

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liq_survey_multi as m  # noqa: E402
import liq_stage1 as s1  # noqa: E402
import svr_multi as sm  # noqa: E402
import bot_teardown as bt  # noqa: E402

OUT_DIR = "results/32-exit"
# selectors: keccak-verified (pinned in test_exit_check.py)
SEL_REDEEM = "0xba087652"        # redeem(uint256,address,address)        ERC-4626
SEL_BALANCE = "0x70a08231"       # balanceOf(address)
SEL_DECIMALS = "0x313ce567"      # decimals()
SEL_ASSET = "0x38d52e0f"         # asset()                                 ERC-4626
SEL_RESERVE = "0x35ea6a75"       # getReserveData(address)                 Aave V3 Pool (word 8 = aTokenAddress)
SEL_QUOTE = "0xc6a5026a"         # quoteExactInputSingle((address,address,uint256,uint24,uint160))  QuoterV2
QUOTER_V2 = {   # Uniswap V3 QuoterV2, docs.uniswap.org/contracts/v3/reference/deployments
    "ethereum": "0x61ffe014ba17989e743c5f6cb21bf9697530b21e",
    "arbitrum": "0x61ffe014ba17989e743c5f6cb21bf9697530b21e",
    "base": "0x3d4e44eb1374240ce5f1b871ab261cd16335b76a",
    "avalanche": "0xbe0f5544ec67e9b3b2d979aaa43f18fd87e6257f",
}
FEES = (100, 500, 3000, 10000)
SEL_QUOTE_PATH = "0xcdca1753"    # quoteExactInput(bytes,uint256)          QuoterV2 (multi-hop)
HOP_FEES = (100, 500, 3000)
HUBS = {   # 2-hop routes go through these (canonical WETH / USDC / USDT / WAVAX of each chain)
    "ethereum": ["0xc02aaa39b223fe8d0a0e5c4f27ead9083c756cc2", "0xa0b86991c6218b36c1d19d4a2e9eb0ce3606eb48",
                 "0xdac17f958d2ee523a2206206994597c13d831ec7"],
    "base": ["0x4200000000000000000000000000000000000006", "0x833589fcd6edb6e08f4c7c32d4f71b54bda02913"],
    "arbitrum": ["0x82af49447d8a07e3bd95bd0d56f35241523fbab1", "0xaf88d065e77c8cc2239327c5edb3a432268e5831"],
    "avalanche": ["0xb31f66aa3c1e785363f0875a1b74e27b85fd66c7", "0xb97ef9ef8734c71904d8002f8b6bc66dd9c48a6e"],
}
KYBER = {"ethereum": "ethereum", "base": "base", "arbitrum": "arbitrum", "avalanche": "avalanche",
         "polygon": "polygon", "optimism": "optimism", "bsc": "bsc", "hyperevm": "hyperevm"}
KYBER_URL = "https://aggregator-api.kyberswap.com"
OK_DISC, THIN_DISC = 0.03, 0.15
CHAINS = "base,hyperevm,avalanche,ethereum"


# ================================================================ pure logic (offline-tested)
def discount(usd_in, usd_out):
    if not usd_in or usd_out is None:
        return None
    return 1 - usd_out / usd_in


def verdict(best):
    if best is None:
        return "❌ no exit (needs capital)"
    if best <= OK_DISC:
        return "✅ in-tx exit"
    if best <= THIN_DISC:
        return "⚠️ thin exit"
    return "❌ no exit (needs capital)"


def kept(gross30, seized30, disc):
    """GROSS bonus minus the exit loss on the seized collateral (a negative discount = gain, capped at 0)."""
    if disc is None:
        return None
    return gross30 - max(disc, 0.0) * seized30


def raw_int(v):
    try:
        return int(str(v).split(".")[0]) if v not in (None, "") else None
    except ValueError:
        return None


def market_key(r):
    return (r["chain"], r.get("protocol") or "", (r.get("venue") or "").lower(),
            (r.get("tok_c") or "").lower(), (r.get("tok_d") or "").lower())


def market_stats(rows, days):
    """GROSS/30d, bots, leader, median bonus, median / p90 seized (raw), seized $/30d, $ per raw unit."""
    gross = sum(r["bonus_usd"] for r in rows)
    by_bot = defaultdict(float)
    for r in rows:
        by_bot[(r.get("bot") or "?").lower()] += r["bonus_usd"]
    seized = sorted(x for x in (raw_int(r.get("seized")) for r in rows) if x)
    s_usd = sum(sm.num(r.get("seized_usd")) for r in rows)
    s_raw = sum(seized)
    return dict(liqs=len(rows), gross30=gross / days * 30, bots=len(by_bot),
                leader=max(by_bot.values()) / gross if gross > 0 else None,
                med_bonus=statistics.median(r["bonus_usd"] for r in rows),
                seized_med=seized[len(seized) // 2] if seized else None,
                seized_p90=seized[min(len(seized) - 1, int(0.9 * len(seized)))] if seized else None,
                seized30=s_usd / days * 30, usd_per_raw=(s_usd / s_raw) if s_raw else None,
                seized_usd_med=statistics.median(sm.num(r.get("seized_usd")) for r in rows))


def pick_markets(rows, gaps, top_bots, min_usd, days_of):
    """{market key: set of sources} from the three sources (see docstring)."""
    by_tx = {(r["chain"], r["tx"].lower()): r for r in rows}
    out = defaultdict(set)
    for g in gaps:
        ob, bonus, gas = sm.sm_num(g.get("open_blocks")), sm.num(g.get("bonus_usd")), sm.num(g.get("gas_usd"))
        if ob is not None and ob >= 3 and bonus > 2 * gas and bonus >= 5:
            r = by_tx.get((g.get("chain"), (g.get("tx") or "").lower()))
            if r:
                out[market_key(r)].add("GAP")
    groups = defaultdict(list)
    for r in rows:
        groups[market_key(r)].append(r)
    for k, rs in groups.items():
        per30 = sum(r["bonus_usd"] for r in rs) / days_of[k[0]] * 30
        if per30 < min_usd:
            continue
        if not ({(r.get("bot") or "").lower() for r in rs} & top_bots.get(k[0], set())):
            out[k].add("NICHE")
        if ((rs[0].get("pair") or "").upper().startswith("PT-")):
            out[k].add("HARD")
    return out, groups


# ================================================================ RPC helpers
def call(ch, to, data, frm=None):
    p = {"to": to, "data": data}
    if frm:
        p["from"] = frm
    try:
        raw = ch.rpc.call("eth_call", [p, "latest"], retries=3)
        return ("ok", raw)
    except m.RPCError as e:   # a revert: keep its data (e.g. 0xf50a3b52 = sUSDe OperationNotAllowed, cooldown on)
        txt = str(e)
        i = txt.find("0x", txt.find("data"))
        return ("revert", txt[i:i + 10] if i >= 0 else txt[:60])
    except Exception as e:
        return ("error", str(e)[:60])


def word0(res):
    st, raw = res
    if st != "ok" or not raw or raw == "0x":
        return None
    w = m.words(raw)
    return w[0] if w else None


def holder_of(ch, protocol, venue, tok_c, cache):
    """The contract that holds the collateral (it can 'redeem' in an eth_call)."""
    k = (protocol, venue, tok_c)
    if k not in cache:
        h = None
        if protocol == "morpho":
            h = venue
        elif protocol == "aave":
            st, raw = call(ch, venue, SEL_RESERVE + s1.w32(tok_c))
            w = m.words(raw) if st == "ok" and raw else []
            h = s1.word_addr(w[8]) if len(w) > 8 and w[8] else None
        cache[k] = h
    return cache[k]


def v3_path(tokens, fees):
    """Uniswap V3 packed path: token (20 bytes) | fee (3 bytes) | token ..."""
    out = tokens[0][2:]
    for f, t in zip(fees, tokens[1:]):
        out += f"{f:06x}" + t[2:]
    return out


def path_calldata(path_hex, amount):
    """quoteExactInput(bytes path, uint256 amountIn): head (offset 0x40, amount) + length + padded bytes."""
    n = len(path_hex) // 2
    return (SEL_QUOTE_PATH + s1.w32(64) + s1.w32(amount) + s1.w32(n)
            + path_hex + "0" * (-len(path_hex) % 64))


def uni_quote(ch, chain, tin, tout, amount):
    """Best Uniswap V3 output (raw): direct pool over the fee tiers, then 2 hops through the chain's hubs."""
    q = QUOTER_V2.get(chain)
    if not q or not amount:
        return None
    best = None
    for fee in FEES:
        out = word0(call(ch, q, SEL_QUOTE + s1.w32(tin) + s1.w32(tout) + s1.w32(amount) + s1.w32(fee) + s1.w32(0)))
        if out and (best is None or out > best):
            best = out
    for hub in HUBS.get(chain, []):
        if hub in (tin, tout):
            continue
        for f1 in HOP_FEES:
            for f2 in HOP_FEES:
                out = word0(call(ch, q, path_calldata(v3_path([tin, hub, tout], [f1, f2]), amount)))
                if out and (best is None or out > best):
                    best = out
    return best


def kyber_quote(chain, tin, tout, amount, state):
    """KyberSwap aggregator amountOut (raw) or None.
    HTTP 4xx = no route for this pair (normal for thin tokens), 429 / 5xx = wait + retry; only 5 NETWORK failures
    in a row switch it off (2026-10-26 run: 3 'no route' answers switched it off -> HyperEVM all 'no exit')."""
    slug = KYBER.get(chain)
    if not slug or not amount or state["fails"] >= 5:
        return None
    url = f"{KYBER_URL}/{slug}/api/v1/routes?" + urllib.parse.urlencode(dict(tokenIn=tin, tokenOut=tout, amountIn=str(amount)))
    req = urllib.request.Request(url, headers={"x-client-id": "mev-forge", "User-Agent": "mev-forge/1.0"})
    for attempt in range(4):
        try:
            with urllib.request.urlopen(req, timeout=15) as r:
                d = json.load(r)
            state["fails"] = 0
            state["ok"] = state.get("ok", 0) + 1
            time.sleep(0.4)   # public API: be gentle
            out = ((d.get("data") or {}).get("routeSummary") or {}).get("amountOut")
            return int(out) if out else None
        except urllib.error.HTTPError as e:
            if e.code == 429 or e.code >= 500:
                time.sleep(2 * (attempt + 1))
                continue
            state["no_route"] = state.get("no_route", 0) + 1   # 4xx: no route / unsupported token
            return None
        except Exception:
            time.sleep(2 * (attempt + 1))
    state["fails"] += 1
    return None


def llama_prices(chain, tokens):
    """{token: (usd, decimals)} now, from DefiLlama."""
    lc = s1.LLAMA_CHAIN.get(chain)
    toks = sorted(t for t in tokens if t)
    out = {}
    for i in range(0, len(toks), 60):
        part = toks[i:i + 60]
        url = f"{s1.LLAMA}/prices/current/" + ",".join(f"{lc}:{t}" for t in part)
        try:
            with urllib.request.urlopen(urllib.request.Request(url, headers=m.UA), timeout=20) as r:
                coins = json.load(r).get("coins", {})
            for k, v in coins.items():
                out[k.split(":", 1)[1].lower()] = (float(v["price"]), int(v.get("decimals") or 18))
        except Exception as e:
            print(f"  DefiLlama prices unavailable for {chain} ({str(e)[:60]})")
    return out


# ================================================================ one market
def check_market(ch, chain, key, st, px, holders, kyber_state, decimals):
    _, protocol, venue, tok_c, tok_d = key
    res = dict(vault="", underlying="", holder="", redeem="-", paths={})

    def dec(t):
        if t not in decimals:
            decimals[t] = (px.get(t) or (None, None))[1] or word0(call(ch, t, SEL_DECIMALS)) or 18
        return decimals[t]

    def usd(t, raw):
        if t not in px:   # e.g. a vault's underlying: priced on demand
            px.update(llama_prices(chain, {t}))
            px.setdefault(t, None)
        p = (px.get(t) or (None,))[0]
        return raw / 10 ** dec(t) * p if (p and raw is not None) else None

    if not tok_c.startswith("0x") or len(tok_c) != 42 or tok_c == s1.NATIVE_EEE:
        res["redeem"] = "native collateral (wrap first)"
        return res
    # Stage 1 'seized' is in collateral units for Morpho / Aave only (Compound V2: cToken units, Euler: vault
    # shares) -> elsewhere the size comes from the seized $ at today's price
    if protocol in ("morpho", "aave") and st["seized_med"]:
        size = st["seized_med"]
    else:
        p = (px.get(tok_c) or (None,))[0] if tok_c in px else None
        size = int(st["seized_usd_med"] / p * 10 ** dec(tok_c)) if p and st["seized_usd_med"] else None
    if not size:
        res["redeem"] = "no size (no price)"
        return res
    res["size"] = size
    if tok_c == tok_d:   # collateral = debt token (e-mode / same-asset market): the seized tokens repay the debt as is
        res["paths"]["same token"], res["best"], res["best_path"] = 0.0, 0.0, "same token"
        return res
    usd_in = usd(tok_c, size) or (size * st["usd_per_raw"] if st["usd_per_raw"] and protocol in ("morpho", "aave") else None)
    res["usd_in"] = usd_in
    a = word0(call(ch, tok_c, SEL_ASSET))
    under = s1.word_addr(a) if a and 0 < a < 2 ** 160 else None
    if under:
        res["vault"], res["underlying"] = "ERC-4626", under
        h = holder_of(ch, protocol, venue, tok_c, holders)
        res["holder"] = h or ""
        if h:
            bal = word0(call(ch, tok_c, SEL_BALANCE + s1.w32(h))) or 0
            amt = min(size, bal)
            if amt:
                r = call(ch, tok_c, SEL_REDEEM + s1.w32(amt) + s1.w32(h) + s1.w32(h), frm=h)
                got = word0(r)
                if got:
                    res["redeem"] = "ok" + ("" if amt == size else f" (holder has only {amt / size:.0%} of the size)")
                    got = got * size // amt
                    if under == tok_d:
                        res["paths"]["redeem"] = discount(usd_in, usd(tok_d, got))
                    else:
                        out = max(filter(None, (uni_quote(ch, chain, under, tok_d, got),
                                                kyber_quote(chain, under, tok_d, got, kyber_state))), default=None)
                        res["paths"]["redeem+swap"] = discount(usd_in, usd(tok_d, out)) if out else None
                else:
                    res["redeem"] = f"reverts {r[1]}" if r[0] == "revert" else f"error {r[1]}"
            else:
                res["redeem"] = "holder has no balance"
        else:
            res["redeem"] = "no holder known"
    for name, fn in (("uniswap v3", lambda: uni_quote(ch, chain, tok_c, tok_d, size)),
                     ("aggregator", lambda: kyber_quote(chain, tok_c, tok_d, size, kyber_state))):
        out = fn()
        if out:
            res["paths"][name] = discount(usd_in, usd(tok_d, out))
    ok = [d for d in res["paths"].values() if d is not None]
    res["best"] = min(ok) if ok else None
    res["best_path"] = min((k for k, d in res["paths"].items() if d is not None), key=lambda k: res["paths"][k]) if ok else "-"
    return res


# ================================================================ main
def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--liqs", default=sm.DEFAULT_GLOB)
    ap.add_argument("--chains", default=CHAINS)
    ap.add_argument("--gaps", default="results/31-teardown/gaps_m1.csv")
    ap.add_argument("--bots", default="results/31-teardown/bots.csv")
    ap.add_argument("--min-usd", type=float, default=500, help="NICHE / HARD markets >= this GROSS $/30d")
    ap.add_argument("--max-markets", type=int, default=40)
    ap.add_argument("--only-sources", default="", help="e.g. GAP,HARD: check only markets from these sources")
    ap.add_argument("--rps", type=float, default=10)
    ap.add_argument("--out-dir", default=OUT_DIR)
    a = ap.parse_args()
    key = os.environ.get("ALCHEMY_KEY")
    chains = [c.strip() for c in a.chains.split(",") if c.strip()]
    rows = [r for r in sm.load_liqs(glob.glob(a.liqs, recursive=True)) if r["chain"] in chains]
    if not rows:
        sys.exit(f"no Stage 1 rows for {chains} at {a.liqs}")
    days_of = {}
    for c in chains:
        tss = [r["ts"] for r in rows if r["chain"] == c and r["ts"]]
        days_of[c] = max(1.0, (max(tss) - min(tss)) / 86400) if tss else 90.0
    gaps = bt.load_csv(a.gaps) if os.path.exists(a.gaps) else []
    top = defaultdict(set)
    if os.path.exists(a.bots):
        for b in bt.load_csv(a.bots):
            if b.get("strategy") == "M1":
                top[b["chain"]].add(b["bot"].lower())
    if not gaps or not top:
        print(f"  ⚠ {a.gaps if not gaps else a.bots} missing: run tools/bot_teardown.py first (GAP / NICHE sources empty)")
    picked, groups = pick_markets(rows, gaps, top, a.min_usd, days_of)
    # HARD (vaults) needs one asset() call per collateral: only for markets >= min_usd not picked yet
    say = lambda s: print(s, flush=True)  # noqa: E731
    chs, results = {}, []
    for c in chains:
        ch = bt.Chain(c, key, a.rps)
        if ch.rpc:
            chs[c] = ch
        else:
            say(f"  {c}: no RPC (ALCHEMY_KEY / RPC_{c.upper()}) - skipped")
    for k, rs in groups.items():
        if k in picked or k[0] not in chs:
            continue
        if sum(r["bonus_usd"] for r in rs) / days_of[k[0]] * 30 >= a.min_usd:
            w = word0(call(chs[k[0]], k[3], SEL_ASSET))
            if w and 0 < w < 2 ** 160:
                picked[k].add("HARD")
    want = {x.strip().upper() for x in a.only_sources.split(",") if x.strip()}
    todo = sorted((k for k in picked if not want or picked[k] & want),
                  key=lambda k: -sum(r["bonus_usd"] for r in groups[k]))[: a.max_markets]
    say(f"R23: {len(rows)} liquidations on {', '.join(chains)} -> {len(picked)} markets "
        f"(GAP {sum('GAP' in v for v in picked.values())}, NICHE {sum('NICHE' in v for v in picked.values())}, "
        f"HARD {sum('HARD' in v for v in picked.values())}); checking the top {len(todo)} by $")
    kyber_state, holders, decimals = dict(fails=0), {}, {}
    prices = {}
    for c in chains:
        toks = {t for k in todo if k[0] == c for t in (k[3], k[4])}
        prices[c] = llama_prices(c, toks) if toks else {}
    for i, k in enumerate(todo):
        c = k[0]
        if c not in chs:
            continue
        st = market_stats(groups[k], days_of[c])
        r = check_market(chs[c], c, k, st, prices[c], holders, kyber_state, decimals)
        r.update(st, chain=c, protocol=k[1], venue=k[2], tok_c=k[3], tok_d=k[4], pair=groups[k][0].get("pair"),
                 sources="+".join(sorted(picked[k])), verdict=verdict(r.get("best")))
        b = r.get("best")
        r["kept30"] = kept(st["gross30"], st["seized30"], b) if b is not None and b <= THIN_DISC else None   # no exit = none kept
        results.append(r)
        say(f"  {i + 1}/{len(todo)} {c} {r['pair']}: {r['verdict']}")
    say(f"  KyberSwap: {kyber_state.get('ok', 0)} quotes, {kyber_state.get('no_route', 0)} 'no route' answers")
    if kyber_state["fails"] >= 5:
        say("  ⚠ KyberSwap aggregator unreachable -> Uniswap V3 direct pools + redeem only (exits may be UNDER-found)")
    L = [f"R23 EXIT CHECK  {time.strftime('%Y-%m-%d %H:%M')}  (today's state; sizes = median seized of each market)",
         "can the seized collateral become the debt token INSIDE the tx? (no capital = it must)", "",
         f"{'chain':9} {'protocol':7} {'pair':28} {'src':14} {'GROSS/30d':>9} {'bots':>4} {'leader':>6} "
         f"{'med $':>8} {'redeem':24} {'best path':12} {'disc':>6} {'kept/30d':>9}  verdict"]
    for r in sorted(results, key=lambda r: -r["gross30"]):
        L.append(f"{r['chain']:9} {r['protocol']:7} {(r['pair'] or '?')[:28]:28} {r['sources']:14} {r['gross30']:9,.0f} "
                 f"{r['bots']:4d} {bt.f_pct(r['leader']):>6} {r['med_bonus']:8,.2f} {(r['redeem'] or '-')[:24]:24} "
                 f"{r.get('best_path', '-'):12} {bt.f_pct(r.get('best')):>6} {bt.f_num(r['kept30']):>9}  {r['verdict']}")
    ok = [r for r in results if r["verdict"].startswith("✅")]
    thin = [r for r in results if r["verdict"].startswith("⚠")]
    no = [r for r in results if r["verdict"].startswith("❌")]
    L.append("")
    L.append(f"SUMMARY  ✅ {len(ok)} markets, kept ${sum(r['kept30'] or 0 for r in ok):,.0f}/30d all bots · "
             f"⚠️ {len(thin)} thin, kept ${sum(r['kept30'] or 0 for r in thin):,.0f} · "
             f"❌ {len(no)} need capital, GROSS ${sum(r['gross30'] for r in no):,.0f}/30d")
    L.append("  kept = GROSS - exit discount x seized $ (all bots together; our share is lower: see bots / leader)")
    L.append("  src: GAP = slow + worth it (R22 G1) · NICHE = no top bot (R22) · HARD = PT / ERC-4626 collateral (R13)")
    L.append("  redeem = ERC-4626 redeem simulated from the protocol contract that holds the collateral (EXACT, today)")
    L.append("  disc = 1 - $ out / $ in at DefiLlama prices now (ESTIMATED); negative = the route pays more than the price")
    os.makedirs(a.out_dir, exist_ok=True)
    with open(os.path.join(a.out_dir, "report.txt"), "w") as fh:
        fh.write("\n".join(L) + "\n")
    cols = ["chain", "protocol", "pair", "sources", "venue", "tok_c", "tok_d", "liqs", "gross30", "bots", "leader",
            "med_bonus", "seized_med", "seized_p90", "seized30", "vault", "underlying", "holder", "redeem", "best_path",
            "best", "kept30", "verdict"]
    with open(os.path.join(a.out_dir, "markets.csv"), "w", newline="") as fh:
        w = csv.DictWriter(fh, fieldnames=cols + ["paths"], extrasaction="ignore")
        w.writeheader()
        for r in results:
            w.writerow(dict(r, paths=json.dumps({k: (round(v, 4) if v is not None else None) for k, v in r["paths"].items()})))
    print("\n".join(L))
    print(f"saved {a.out_dir}/report.txt + markets.csv")


if __name__ == "__main__":
    main()
