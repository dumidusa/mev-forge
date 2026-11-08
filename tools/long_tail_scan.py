#!/usr/bin/env python3
"""
R15 long-tail forks: which Aave / Compound / other lending DEPLOYMENTS (one fork = one pool or comptroller) pay
liquidators well, with few bots - the niches big teams ignore (CLAUDE.md §9 STRATEGY).

Stage 1 (liq_stage1.py) already decodes every fork that uses the same event, but reports per protocol and per
market. This study regroups the same rows per DEPLOYMENT:
  aave      venue = the Pool            -> one deployment (name: Pool.ADDRESSES_PROVIDER().getMarketId())
  compv2    venue = the borrowed cToken -> grouped by cToken.comptroller() (one comptroller = one fork)
  comet / morpho / euler / fluid / silo / dolomite / liquity2   venue as Stage 1 wrote it
and ranks them by "est. you" (= average of bots #2-#10, the Stage 1 heuristic), then applies the decision rules:
  est. you >= $2k/30d focus · $500-2k cheap add-on only · < $500 no extra work · leader > 80 % no extra work
  adapter:  OURS  (address already in config/<chain>.json) · SAME  (aave / morpho fork = our Go adapter, new address)
            NEW   (protocol the bot has no adapter for -> new code, costs more)

Input: Stage 1 liqs.csv files already on disk (default results/04-stage1-lending/**/liqs.csv; verified rows only).
Names / comptrollers: eth_call at latest via <CHAIN>_RPC_URL or ALCHEMY_KEY (liq_survey_multi.rpc_url); --no-rpc
= offline (cTokens stay separate, no names).
Labels: bonus EXACT per liq (Stage 1, protocol oracle at the block) · liqs, bots OBSERVED · $/30d, est. you ESTIMATED
(scaled by each chain's covered days = first to last liquidation of that chain in the files).
Run:  python3 tools/long_tail_scan.py                  Out: results/18-long-tail/ report.txt deployments.csv
"""
import argparse
import csv
import glob
import json
import os
import re
import statistics
import sys
from collections import defaultdict

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liq_survey_multi as m  # noqa: E402
import svr_multi as sm  # noqa: E402  (load_liqs: verified Stage 1 rows, de-duplicated)

CONFIG_DIR = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "config")
SEL_PROVIDER = "0x0542975c"     # ADDRESSES_PROVIDER()            (keccak-verified in the test)
SEL_MARKET_ID = "0x568ef470"    # getMarketId() -> string
SEL_COMPTROLLER = "0x5fe3b567"  # comptroller()
SEL_SYMBOL = "0x95d89b41"       # symbol()
ADAPTER_PROTOCOLS = {"aave", "morpho"}   # internal/protocols/ in the Go bot
# Morpho Blue has no name(): its singletons by address (Base/Ethereum = same CREATE2 address; HyperEVM =
# config/hyperevm.json). 2026-11-08 Mac run: unnamed, they showed up as "long tail" at the top of that list.
KNOWN_NAMES = {"0xbbbbbbbbbb9cc5e90e3b3af64bdaf62c37eeffcb": "Morpho Blue",
               "0x68e37de8d93d3496ae143f2e900490f6280c57cd": "Morpho Blue (HyperEVM)"}
# big names everybody's bot already watches (a fork with one of these names is not "long tail")
BIG = re.compile(r"aave|spark|compound|venus|moonwell|morpho|radiant|seamless|euler|fluid|silo|dolomite", re.I)
FOCUS, ADDON, LEADER_MAX, ONE_MONTH = 2000.0, 500.0, 0.80, 0.50


def month(ts):
    import time
    return time.strftime("%Y-%m", time.gmtime(int(ts)))


def chain_days(rows):
    """covered days per chain = first to last liquidation in the files (>= 1 day)"""
    lo, hi = {}, {}
    for r in rows:
        c, t = r["chain"], r["ts"]
        lo[c], hi[c] = min(lo.get(c, t), t), max(hi.get(c, t), t)
    return {c: max((hi[c] - lo[c]) / 86400, 1.0) for c in lo}


def deployment_of(r, comptroller):
    """(chain, protocol, deployment address) for one Stage 1 row"""
    v = (r.get("venue") or "").lower()
    if r["protocol"] == "compv2":
        v = comptroller.get((r["chain"], v), v)
    return r["chain"], r["protocol"], v


def our_addresses():
    """chain -> addresses the bot is configured for (config/<chain>.json contracts.*.address)"""
    out = {}
    for p in glob.glob(os.path.join(CONFIG_DIR, "*.json")):
        try:
            with open(p) as f:
                cfg = json.load(f)
        except ValueError:
            continue
        if "chain" in cfg:
            out[cfg["chain"]] = {(v.get("address") or "").lower() for v in cfg.get("contracts", {}).values()
                                 if isinstance(v, dict)}
    return out


def adapter_tag(chain, protocol, addr, ours):
    if addr in ours.get(chain, set()):
        return "OURS"
    return "SAME" if protocol in ADAPTER_PROTOCOLS else "NEW"


def verdict(est, leader, one_month, adapter):
    if leader is not None and leader > LEADER_MAX:
        v = "❌ leader > 80 %"
    elif est >= FOCUS:
        v = "✅ focus"
    elif est >= ADDON:
        v = "⚠️ add-on" if adapter != "NEW" else "⚠️ add-on needs NEW adapter"
    else:
        v = "❌ < $500"
    return v + (" · ⚠ one month > 50 %" if one_month and one_month > ONE_MONTH else "")


def summarize(rows, days, comptroller, names, ours):
    by = defaultdict(list)
    for r in rows:
        by[deployment_of(r, comptroller)].append(r)
    out = []
    for (chain, proto, dep), es in by.items():
        scale = 30 / days.get(chain, 30)
        bot_usd, months = defaultdict(float), defaultdict(float)
        for e in es:
            bot_usd[e.get("bot", "").lower()] += e["bonus_usd"]
            months[month(e["ts"])] += e["bonus_usd"]
        ranked = sorted(bot_usd.values(), reverse=True)
        total = sum(ranked)
        rest = ranked[1:10]
        est = sum(rest) / len(rest) * scale if rest else 0.0
        leader = ranked[0] / total if total > 0 else None
        one = max(months.values()) / total if total > 0 and months else None
        gas = [sm.num(e.get("gas_usd"), None) for e in es if e.get("gas_usd") not in (None, "")]
        name = names.get((chain, dep), "") or (KNOWN_NAMES.get(dep.lower(), "") if proto == "morpho" else "")
        tag = adapter_tag(chain, proto, dep, ours)
        out.append(dict(chain=chain, protocol=proto, deployment=dep, name=name,
                        big_name=bool(BIG.search(name)) if name else "", adapter=tag,
                        liqs=len(es), bonus_30d=round(total * scale, 2), est_you_30d=round(est, 2),
                        bots=len(bot_usd), leader_share=None if leader is None else round(leader, 3),
                        best_month_share=None if one is None else round(one, 3), months=len(months),
                        median_bonus=round(statistics.median(e["bonus_usd"] for e in es), 2),
                        median_gas_usd=round(statistics.median(gas), 4) if gas else None,
                        verdict=verdict(est, leader, one, tag)))
    out.sort(key=lambda d: -d["est_you_30d"])
    return out


# ---------------------------------------------------------------- RPC (names, comptrollers)
def abi_string(hexdata):
    """decode an ABI `string` return (or a bytes32 one)"""
    b = bytes.fromhex((hexdata or "0x")[2:])
    if len(b) >= 64:
        n = int.from_bytes(b[32:64], "big")
        return b[64:64 + n].decode(errors="ignore").strip()
    return b.rstrip(b"\0").decode(errors="ignore").strip()


def word_addr(hexdata):
    h = (hexdata or "0x")[2:]
    return ("0x" + h[24:64]).lower() if len(h) >= 64 else None


def resolve(rows, key, no_rpc, say):
    """{(chain, cToken): comptroller}, {(chain, deployment): name}; failures leave the key out"""
    comptroller, names = {}, {}
    if no_rpc:
        return comptroller, names
    by_chain = defaultdict(set)
    for r in rows:
        by_chain[r["chain"]].add((r["protocol"], (r.get("venue") or "").lower()))
    for chain, venues in sorted(by_chain.items()):
        url = m.rpc_url(chain, key)
        if not url:
            say(f"  [{chain}] no RPC (set {chain.upper()}_RPC_URL or ALCHEMY_KEY): names skipped")
            continue
        rpc = m.RPC(url, 10)
        call = lambda to, data: rpc.call("eth_call", [{"to": to, "data": data}, "latest"], retries=3)  # noqa: E731
        fails = 0
        for proto, v in sorted(venues):
            try:
                if proto == "aave":
                    prov = word_addr(call(v, SEL_PROVIDER))
                    names[(chain, v)] = abi_string(call(prov, SEL_MARKET_ID)) if prov else ""
                elif proto == "compv2":
                    c = word_addr(call(v, SEL_COMPTROLLER))
                    if c:
                        comptroller[(chain, v)] = c
                        sym = abi_string(call(v, SEL_SYMBOL))
                        old = names.get((chain, c), "")
                        if sym and sym not in old.split(","):
                            names[(chain, c)] = (old + "," + sym).strip(",")[:60]
                elif proto in ("comet", "euler", "silo"):
                    names[(chain, v)] = abi_string(call(v, SEL_SYMBOL))
            except Exception:
                fails += 1
        say(f"  [{chain}] {len(venues)} venues named via {m.provider_of(url)} ({fails} calls failed)")
    return comptroller, names


def report(deps, rows, days, files, top):
    L = [f"R15 LONG-TAIL FORKS · {len(rows):,} verified Stage 1 liquidations from {len(files)} files · "
         f"{len(deps)} deployments · $ per 30 days",
         "bonus GROSS (EXACT per liq, protocol oracle) · $/30d + est. you ESTIMATED (scaled per chain) · "
         "est. you = average of bots #2-#10",
         "covered days per chain: " + ", ".join(f"{c} {d:.0f}" for c, d in sorted(days.items()))]

    def table(title, ds):
        L.append(f"\n{title}")
        L.append(f"  {'est.you':>8s} {'bonus':>9s} {'chain':9s} {'proto':8s} {'name':24s} {'liqs':>5s} {'bots':>4s} "
                 f"{'lead':>5s} {'1-mon':>5s} {'med $':>7s} {'adapt':5s} verdict")
        for d in ds[:top]:
            lead = "-" if d["leader_share"] is None else f"{100 * d['leader_share']:.0f}%"
            one = "-" if d["best_month_share"] is None else f"{100 * d['best_month_share']:.0f}%"
            nm = (d["name"] or d["deployment"][:12])[:24]
            L.append(f"  ${d['est_you_30d']:7,.0f} ${d['bonus_30d']:8,.0f} {d['chain']:9s} {d['protocol']:8s} {nm:24s} "
                     f"{d['liqs']:5d} {d['bots']:4d} {lead:>5s} {one:>5s} ${d['median_bonus']:6,.0f} {d['adapter']:5s} "
                     f"{d['verdict']}")

    L.append("⚠ est. you is BEFORE the OEV-auction share: Chainlink SVR takes most of Base (76 %) and Ethereum Aave (92 %)"
             " price-driven liquidations (R2b / Sprint 1): read those rows as upper bounds")
    long_tail = [d for d in deps if d["big_name"] is not True]
    table("LONG TAIL (no big name, or name unknown) - sorted by est. you", long_tail)
    table("ALL DEPLOYMENTS - sorted by est. you", deps)
    ok = [d for d in long_tail if d["verdict"].startswith(("✅", "⚠️"))]
    tot = sum(d["est_you_30d"] for d in ok)
    L.append(f"\nlong-tail deployments that pass the rules: {len(ok)} · est. you together ≈ ${tot:,.0f}/30d (ESTIMATED)")
    same = [d for d in ok if d["adapter"] in ("SAME", "OURS")]
    L.append(f"  of these on our existing adapters (aave / morpho = new address only): {len(same)} · "
             f"${sum(d['est_you_30d'] for d in same):,.0f}/30d")
    if tot and ok and max(d["est_you_30d"] for d in ok) / tot > 0.5:
        L.append("⚠ concentration: one deployment > 50 % of the long-tail total")
    L.append("\nNOT in this study: forks with a different event (they are not in Stage 1 at all) -> make research-doors (I12)")
    return L


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--glob", default=sm.DEFAULT_GLOB)
    ap.add_argument("--key", default=os.environ.get("ALCHEMY_KEY"))
    ap.add_argument("--no-rpc", action="store_true", help="offline: no names, cTokens not grouped by comptroller")
    ap.add_argument("--top", type=int, default=30)
    ap.add_argument("--out-dir", default="results/18-long-tail")
    a = ap.parse_args()
    files = sorted(glob.glob(a.glob, recursive=True))
    if not files:
        sys.exit(f"no Stage 1 files match {a.glob} (run make research-strategies / liq_stage1.py first)")
    rows = sm.load_liqs(files)
    if not rows:
        sys.exit("no verified rows in the Stage 1 files")
    print(f"R15: {len(rows):,} verified liquidations from {len(files)} files")
    days = chain_days(rows)
    comptroller, names = resolve(rows, a.key, a.no_rpc, print)
    deps = summarize(rows, days, comptroller, names, our_addresses())
    L = report(deps, rows, days, files, a.top)
    print("\n".join(L))
    os.makedirs(a.out_dir, exist_ok=True)
    with open(os.path.join(a.out_dir, "report.txt"), "w") as f:
        f.write("\n".join(L) + "\n")
    with open(os.path.join(a.out_dir, "deployments.csv"), "w", newline="") as f:
        w = csv.DictWriter(f, fieldnames=list(deps[0].keys()))
        w.writeheader()
        w.writerows(deps)
    print(f"out: {a.out_dir}/report.txt · deployments.csv")


if __name__ == "__main__":
    main()
