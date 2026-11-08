#!/usr/bin/env python3
"""
Arb token check (2026-11-08): are the long-tail tokens that carry most of the arb $ REAL?

The R9 re-run (1 day to Nov 7) put ~2/3 of Base's arb profit on 3 unknown tokens on Uniswap V4 (0x1223…, GULD,
0x9566…). Study 06 prices every profit token with DefiLlama. If that price is wrong, or the token cannot be sold
for that much, the $ is not real. Per top long-tail token:

  1  DefiLlama   price, symbol, confidence                         (what study 06 used)
  2  GeckoTerminal  DEX price, liquidity (all pools), 24 h volume   (a second, independent source; free, no key)
  3  profit/day paid IN that token (arbs.csv profit_raw) vs its liquidity
  verdict  SUSPECT if: no DEX price · prices differ > --max-diff · DefiLlama confidence < --min-conf ·
           profit/day > --max-profit-share of its liquidity (selling it would crash the price)
           THIN (warning only): liquidity < --min-liq
  then     all-bot NET/day and R9 "our share" (2/5/10 %) WITHOUT arbs whose profit is paid in a SUSPECT token

Labels: prices, liquidity OBSERVED now (not at the arb's block) · thresholds ASSUMED (flags) · $/30 d ESTIMATED (x30)
Input:  newest results/06-l2-arbitrage/base_*/{arbs.csv,tokens.csv} + results/12-arb-validity/arbs_r9.csv
Run:    python3 tools/arb_token_check.py [--top 15]      Out: results/53-arb-tokens/ report.txt tokens.csv
No keys, no RPC.
"""
import argparse
import csv
import glob
import json
import os
import sys
import time
import urllib.request
from collections import defaultdict

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import arb_validity_study as r9  # noqa: E402

LLAMA = "https://coins.llama.fi"
GECKO = "https://api.geckoterminal.com/api/v2/networks/{net}/tokens/{addr}"
GECKO_NET = {"base": "base", "ethereum": "eth", "arbitrum": "arbitrum", "optimism": "optimism"}
UA = {"User-Agent": "mev-forge-research/1.0", "Accept": "application/json"}


def num(x):
    try:
        return float(x)
    except (TypeError, ValueError):
        return 0.0


def get_json(url, opener=None, tries=3, wait=2.0):
    """GET url -> JSON (None after `tries` failures). opener: tests pass a fake."""
    for i in range(tries):
        try:
            if opener:
                return opener(url)
            with urllib.request.urlopen(urllib.request.Request(url, headers=UA), timeout=30) as r:
                return json.load(r)
        except Exception:
            time.sleep(wait * (i + 1))
    return None


def llama(chain, tokens, opener=None):
    """token -> dict(price, decimals, symbol, confidence) from DefiLlama (missing tokens absent)"""
    out = {}
    keys = [f"{chain}:{t}" for t in sorted(tokens)]
    for i in range(0, len(keys), 60):
        d = get_json(f"{LLAMA}/prices/current/{','.join(keys[i:i + 60])}", opener) or {}
        for k, v in (d.get("coins") or {}).items():
            if v.get("price") is not None:
                out[k.split(":", 1)[1].lower()] = dict(price=float(v["price"]), decimals=int(v.get("decimals") or 18),
                                                       symbol=v.get("symbol") or "?",
                                                       confidence=(float(v["confidence"]) if v.get("confidence") is not None
                                                                   else None))  # None = DefiLlama sent none: not flagged
    return out


def gecko(chain, token, opener=None):
    """GeckoTerminal token -> dict(price, liq, vol24, symbol, name) or None"""
    d = get_json(GECKO.format(net=GECKO_NET.get(chain, chain), addr=token), opener)
    a = ((d or {}).get("data") or {}).get("attributes") or {}
    if not a:
        return None
    return dict(price=num(a.get("price_usd")), liq=num(a.get("total_reserve_in_usd")),
                vol24=num((a.get("volume_usd") or {}).get("h24")), symbol=a.get("symbol") or "?", name=a.get("name") or "")


def profit_per_token(arbs, decimals):
    """arbs.csv rows -> token -> (amount paid in that token, arbs). profit_raw = JSON {token: raw int as str}"""
    amt, n = defaultdict(float), defaultdict(int)
    for r in arbs:
        try:
            raw = json.loads(r.get("profit_raw") or "{}")
        except ValueError:
            continue
        for t, v in raw.items():
            t = t.lower()
            q = num(v)
            if q <= 0:
                continue
            amt[t] += q / 10 ** decimals.get(t, 18)
            n[t] += 1
    return amt, n


def verdict(ll, gk, profit_day_usd, a, dex_checked=True):
    """-> (flags list, suspect bool). Pure: tested by hand. dex_checked=False: GeckoTerminal was down for every
    token, so a missing DEX price says nothing about the token."""
    flags = []
    if gk is None or gk["price"] <= 0:
        if dex_checked:
            flags.append("NO_DEX_PRICE")
    elif ll and ll["price"] > 0:
        diff = abs(ll["price"] / gk["price"] - 1)
        if diff > a.max_diff:
            flags.append(f"PRICE_DIFF {100 * diff:.0f}%")
    if ll is None:
        # 2026-11-08 Mac run: GROW / GIVE / CDXR have no DefiLlama price but $0.5-3.8M DEX liquidity: study 06
        # valued them at $0 (under-counts, never inflates). Suspect only when there is no DEX price either.
        flags.append("UNPRICED (valued $0 in study 06)" if gk and gk["price"] > 0 else "NO_LLAMA_PRICE")
    elif ll.get("confidence") is not None and ll["confidence"] < a.min_conf:
        flags.append(f"LOW_CONF {ll['confidence']:.2f}")
    if gk and gk["liq"] > 0 and profit_day_usd > a.max_profit_share * gk["liq"]:
        flags.append(f"PROFIT {100 * profit_day_usd / gk['liq']:.0f}% OF LIQ")
    suspect = any(not f.startswith("UNPRICED") for f in flags)
    if gk and 0 < gk["liq"] < a.min_liq:
        flags.append("THIN")  # warning only
    return flags, suspect


def without(arbs, suspect):
    """arbs.csv rows -> (net $ all, net $ without arbs PAID in a suspect token, net $ without arbs TOUCHING one)"""
    tot = paid = touch = 0.0
    for r in arbs:
        net = num(r.get("net_usd"))
        try:
            pt = {t.lower() for t in json.loads(r.get("profit_raw") or "{}")}
        except ValueError:
            pt = set()
        tk = set((r.get("tokens") or "").lower().split())
        tot += net
        if not pt & suspect:
            paid += net
        if not tk & suspect:
            touch += net
    return tot, paid, touch


def r9_without(r9_rows, tokens_of_tx, suspect, days):
    """R9 rows -> {share: keep $/30 d} with and without arbs paid in a suspect token"""
    def keep(rows):
        s = r9.summarize(rows, days)
        return {sh: r9.keep(s, sh) for sh in (0.02, 0.05, 0.10)}
    clean = [r for r in r9_rows if not (tokens_of_tx.get(r["tx"].lower(), set()) & suspect)]
    return keep(r9_rows), keep(clean), len(r9_rows) - len(clean)


def newest(pattern):
    xs = sorted(glob.glob(pattern), key=os.path.getmtime)
    return xs[-1] if xs else None


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--dir", default=None, help="study 06 folder (default: newest results/06-l2-arbitrage/base_*)")
    ap.add_argument("--r9", default="results/12-arb-validity/arbs_r9.csv")
    ap.add_argument("--chain", default="base")
    ap.add_argument("--days", type=float, default=1.0, help="days covered by the study 06 folder")
    ap.add_argument("--top", type=int, default=15, help="long-tail tokens to check (by arb net $)")
    ap.add_argument("--max-diff", type=float, default=0.25)
    ap.add_argument("--min-conf", type=float, default=0.9)
    ap.add_argument("--max-profit-share", type=float, default=0.10)
    ap.add_argument("--min-liq", type=float, default=50_000)
    ap.add_argument("--out-dir", default="results/53-arb-tokens")
    a = ap.parse_args()
    d = a.dir or (os.path.dirname(newest(f"results/06-l2-arbitrage/{a.chain}_*/arbs.csv") or "") or None)
    if not d or not os.path.exists(os.path.join(d, "arbs.csv")):
        sys.exit("no study 06 folder: run `PUBLIC=1 make research-arb` first")
    with open(os.path.join(d, "arbs.csv")) as f:
        arbs = list(csv.DictReader(f))
    with open(os.path.join(d, "tokens.csv")) as f:
        toks = [t for t in csv.DictReader(f) if t.get("major") not in ("True", "true", "1")]
    toks.sort(key=lambda t: -num(t.get("net_usd")))
    pick = [t["token"].lower() for t in toks[:a.top]]
    print(f"{len(arbs):,} arbs in {d} · checking the top {len(pick)} long-tail tokens (DefiLlama + GeckoTerminal)")
    ll = llama(a.chain, pick)
    amt, n_paid = profit_per_token(arbs, {t: v["decimals"] for t, v in ll.items()})
    gks = {}
    for i, t in enumerate(pick):
        if i:
            time.sleep(2.2)  # GeckoTerminal free API: ~30 calls per minute
        gks[t] = gecko(a.chain, t)
    dex_down = bool(pick) and all(v is None for v in gks.values())
    if dex_down:
        print("WARNING: GeckoTerminal answered for NO token (down / blocked): the DEX check is skipped, not failed")
    rows, suspect = [], set()
    for i, t in enumerate(pick):
        gk = gks[t]
        lt = ll.get(t)
        pday = amt.get(t, 0.0) * (lt["price"] if lt else 0.0) / a.days
        flags, sus = verdict(lt, gk, pday, a, dex_checked=not dex_down)
        if sus:
            suspect.add(t)
        tk = next(x for x in toks if x["token"].lower() == t)
        rows.append(dict(token=t, symbol=(gk or {}).get("symbol") or (lt or {}).get("symbol") or "?",
                         name=(gk or {}).get("name", ""), arb_net_usd=round(num(tk.get("net_usd")), 2),
                         paid_arbs=n_paid.get(t, 0), profit_day_usd=round(pday, 2),
                         llama_px=(lt or {}).get("price"), llama_conf=(lt or {}).get("confidence"),
                         dex_px=(gk or {}).get("price"), liq_usd=round((gk or {}).get("liq", 0.0)),
                         vol24_usd=round((gk or {}).get("vol24", 0.0)), verdict="SUSPECT" if sus else "OK",
                         flags="; ".join(flags)))
        print(f"  {i + 1}/{len(pick)} {rows[-1]['symbol']:10s} {rows[-1]['verdict']:8s} {rows[-1]['flags']}")
    tot, paid, touch = without(arbs, suspect)
    L = [f"ARB TOKEN CHECK · {a.chain} · {d} ({a.days:g} d) · prices + liquidity NOW (OBSERVED), thresholds ASSUMED"
         + ("  ⚠ GeckoTerminal unreachable: DEX price + liquidity NOT checked" if dex_down else ""),
         f"{'symbol':10s} {'token':12s} {'arb net $':>10s} {'paid in':>7s} {'profit/d $':>10s} {'llama $':>12s} {'conf':>5s} "
         f"{'DEX $':>12s} {'liquidity $':>12s} {'vol 24h $':>11s}  verdict"]
    for r in rows:
        f = lambda x: "-" if x is None else f"{x:.6g}"  # noqa: E731
        L.append(f"{r['symbol'][:10]:10s} {r['token'][:12]:12s} {r['arb_net_usd']:10,.0f} {r['paid_arbs']:7d} "
                 f"{r['profit_day_usd']:10,.0f} {f(r['llama_px']):>12s} {f(r['llama_conf']):>5s} {f(r['dex_px']):>12s} "
                 f"{r['liq_usd']:12,.0f} {r['vol24_usd']:11,.0f}  {r['verdict']} {r['flags']}")
    L.append("")
    L.append(f"all-bot NET: ${tot:,.0f}/d (${tot / a.days * 30:,.0f}/30 d) · without arbs PAID in a SUSPECT token "
             f"${paid:,.0f}/d (${paid / a.days * 30:,.0f}/30 d, {100 * paid / tot if tot else 0:.0f} %) · without arbs "
             f"TOUCHING one ${touch:,.0f}/d ({100 * touch / tot if tot else 0:.0f} %)   (ESTIMATED)")
    if os.path.exists(a.r9):
        with open(a.r9) as f:
            rr = []
            for x in csv.DictReader(f):
                rr.append(dict(x, profit_usd=num(x.get("profit_usd")), tip_usd=num(x.get("tip_usd")),
                               prio_gwei=num(x.get("prio_gwei"))))
        tok_of = {}
        for r in arbs:
            try:
                tok_of[r["tx"].lower()] = {t.lower() for t in json.loads(r.get("profit_raw") or "{}")}
            except ValueError:
                pass
        k_all, k_clean, dropped = r9_without(rr, tok_of, suspect, a.days)
        L.append(f"R9 our share (validity bot paying the winners' p50 tip, ESTIMATED; {dropped} of {len(rr)} R9 arbs "
                 f"dropped):  " + " · ".join(f"{100 * s:.0f} % ${k_all[s]:,.0f} -> ${k_clean[s]:,.0f}/30 d" for s in k_all))
    else:
        L.append(f"R9: {a.r9} missing (run `PUBLIC=1 make research-arb`)")
    L.append("READ: SUSPECT = its $ is likely not real (no / different DEX price, low DefiLlama confidence, or profit "
             "too big for its pools) · UNPRICED = trades on a DEX but study 06 valued it at $0 (the $ is under-counted) · "
             "OK + THIN = real but small · 'TOUCHING' share = concentration on these tokens")
    print("\n".join(L))
    os.makedirs(a.out_dir, exist_ok=True)
    with open(os.path.join(a.out_dir, "report.txt"), "w") as f:
        f.write("\n".join(L) + "\n")
    if rows:
        with open(os.path.join(a.out_dir, "tokens.csv"), "w", newline="") as f:
            w = csv.DictWriter(f, fieldnames=list(rows[0]))
            w.writeheader()
            w.writerows(rows)
    print(f"out: {a.out_dir}/report.txt · tokens.csv")


if __name__ == "__main__":
    main()
