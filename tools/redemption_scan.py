#!/usr/bin/env python3
"""
R14 - Liquity v2 redemptions (BOLD and its forks: Felix on HyperEVM, Nerite, ...): is redemption arbitrage worth it?

How the trade works (liquity/bold contracts): when the stablecoin trades BELOW $1, a bot buys it on a DEX, calls
CollateralRegistry.redeemCollateral and gets $1 of collateral per coin (at the branch oracle price) minus the
redemption fee, then sells the collateral. Flash-loanable = no capital. Edge = (1 - fee) - DEX price of the coin.

  1 HyperSync, topic only: every Redemption(_attemptedBoldAmount, _actualBoldAmount, _ETHSent, _ETHFee, _price,
    _redemptionPrice) log (contracts/src/Interfaces/ITroveEvents.sol, read 2026-11-03), any emitter = every fork
  2 group by tx (one redeemCollateral call touches several branches) -> redeemed $ (the coin at $1), fee rate
    (ETHFee / (ETHSent + ETHFee), no decimals needed), redeemer (tx.from), contract (tx.to)
  3 the biggest --top txs: receipt -> atomic? (a DEX swap in the same tx = buy coin + redeem + sell, a real arb)
    + the redeemer's NET gain (token flows in/out of {from, to} at DefiLlama prices of that hour - gas)

Output (results/52-redemptions/<chain>/): report.txt, redemptions.csv (one row per tx), sampled.csv (profit rows).
Needs ALCHEMY_KEY + ENVIO_API_TOKEN (env). Topic keccak-verified in tools/test_redemption_scan.py.
Run:  python3 tools/redemption_scan.py --chains hyperevm,ethereum --days 90
"""
import argparse
import csv
import os
import statistics
import sys
import time
from collections import Counter, defaultdict

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import arb_anatomy as aa  # noqa: E402  (receipt log shape, historical DefiLlama prices)
import door_scan as ds  # noqa: E402    (token flows of a caller set)
import l2_arb_scan as la  # noqa: E402  (DEX swap topics)
import liq_stage1 as s1  # noqa: E402   (HyperSync client)
import liq_survey_multi as m  # noqa: E402

T_REDEMPTION = "0x84ec8e1674d62e3a8ff294b1a7f53527d2d10291765fadf94e0ce431b2334334"
# Redemption(uint256,uint256,uint256,uint256,uint256,uint256)
DEFAULT_CHAINS = "hyperevm,ethereum,arbitrum,base,optimism,sonic,avalanche,berachain"   # = idea C Liquity v2 chains
ZERO = "0x" + "0" * 40
# wrapped native per chain (gas in USD) where arb_anatomy / l2_arb_scan have none (token lists of each chain's docs)
WRAPPED = {"sonic": "0x039e2fb66102314ce7b64ce5ce3e5183bc94ad38",       # wS
           "avalanche": "0xb31f66aa3c1e785363f0875a1b74e27b85fd66c7",   # WAVAX
           "berachain": "0x6969696969696969696969696969696969696969"}   # WBERA


def decode(data_hex):
    """Redemption log data -> dict (raw integers). None if the data is not 6 words."""
    d = (data_hex or "0x")[2:]
    if len(d) < 6 * 64:
        return None
    w = [int(d[i * 64:(i + 1) * 64], 16) for i in range(6)]
    return dict(attempted=w[0], actual=w[1], coll_sent=w[2], coll_fee=w[3], price=w[4], redemption_price=w[5])


def fee_rate(r):
    """share of the redeemed collateral the protocol kept (decimals cancel out)"""
    tot = r["coll_sent"] + r["coll_fee"]
    return r["coll_fee"] / tot if tot else 0.0


def group(logs, txs, ts_of_block):
    """Redemption logs + their txs -> one row per tx (a redemption touches several branches = several logs)"""
    rows = {}
    for lg in logs:
        r = decode(lg.get("data"))
        if not r or r["actual"] == 0:
            continue
        h = lg["transaction_hash"].lower()
        t = txs.get(h, {})
        row = rows.setdefault(h, dict(tx=h, block=lg["block_number"], ts=ts_of_block.get(lg["block_number"], 0),
                                      redeemer=(t.get("from") or "").lower(), contract=(t.get("to") or "").lower(),
                                      branches=0, redeemed_usd=0.0, fee_usd=0.0, emitters=set()))
        usd = r["actual"] / 1e18                 # the coin has 18 decimals in Liquity v2; valued at $1 (its peg)
        row["redeemed_usd"] += usd
        row["fee_usd"] += usd * fee_rate(r)
        row["branches"] += 1
        row["emitters"].add(lg["address"].lower())
    out = sorted(rows.values(), key=lambda x: -x["redeemed_usd"])
    for x in out:
        x["fee_rate"] = x["fee_usd"] / x["redeemed_usd"] if x["redeemed_usd"] else 0.0
        x["emitters"] = ";".join(sorted(x["emitters"]))
    return out


def burned_coin(logs, callers):
    """the token the caller set burned (Transfer to 0x0) = the redeemed stablecoin -> address or None"""
    best, amt = None, 0
    for lg in logs:
        if lg.get("topic0") != ds.T_TRANSFER or not lg.get("topic1") or not lg.get("topic2"):
            continue
        if ds.word_addr(lg["topic2"]) == ZERO and ds.word_addr(lg["topic1"]) in callers and len(lg.get("data") or "") >= 66:
            v = int(lg["data"][2:66], 16)
            if v > amt:
                best, amt = lg["address"].lower(), v
    return best


def atomic(logs):
    """a DEX swap in the redemption tx = the coin was bought (or the collateral sold) in the same tx"""
    return sum(1 for lg in logs if (lg.get("topic0") or "") in la.SWAPS)


def pct(xs, q):
    xs = sorted(xs)
    if not xs:
        return 0.0
    return xs[min(len(xs) - 1, int(q * (len(xs) - 1) + 0.5))]


def sample_profit(rpc, chain, rows, top, say):
    """receipts of the biggest txs -> atomic swaps, burned coin, redeemer NET gain (ESTIMATED USD)"""
    picked, toks, raw = rows[:top], set(), []
    for i, r in enumerate(picked):
        try:
            rc = rpc.call("eth_getTransactionReceipt", [r["tx"]])
        except Exception as e:
            say(f"    receipt {r['tx'][:12]}… failed: {str(e)[:60]}")
            continue
        logs = [aa.to_log(x) for x in rc.get("logs") or []]
        callers = {r["redeemer"], r["contract"]} - {""}
        fin, fout, _ = ds.tx_flows(logs, callers)
        toks |= set(fin) | set(fout)
        raw.append((r, logs, fin, fout, aa.hx(rc.get("gasUsed")) * aa.hx(rc.get("effectiveGasPrice")) + aa.hx(rc.get("l1Fee"))))
        if (i + 1) % 20 == 0:
            say(f"    receipts {i + 1}/{len(picked)}")
    wrapped = aa.CHAINS.get(chain, {}).get("wrapped") or la.WRAPPED_NATIVE.get(chain) or WRAPPED.get(chain)
    out = []
    by_day = defaultdict(list)
    for item in raw:
        by_day[item[0]["ts"] // 86400].append(item)
    for day, items in sorted(by_day.items()):
        need = set(toks) | ({wrapped} if wrapped else set())
        prices = aa.llama_hist(chain, need, day * 86400 + 43200)
        native = prices.get(wrapped, (0.0, 18, "?"))[0] if wrapped else 0.0
        for r, logs, fin, fout, gas_wei in items:
            gin, gout = ds.value(fin, prices), ds.value(fout, prices)
            coin = burned_coin(logs, {r["redeemer"], r["contract"]} - {""})
            cp = prices.get(coin) if coin else None
            gross = None if gin is None or gout is None else gin - gout
            gas = gas_wei / 1e18 * native
            out.append(dict(tx=r["tx"], ts=r["ts"], redeemer=r["redeemer"], redeemed_usd=round(r["redeemed_usd"], 2),
                            fee_rate=round(r["fee_rate"], 5), swaps=atomic(logs), coin=coin or "",
                            coin_price=round(cp[0], 5) if cp else "", gross_usd="" if gross is None else round(gross, 2),
                            gas_usd=round(gas, 2), net_usd="" if gross is None else round(gross - gas, 2)))
    return out


def report(chain, days, rows, sampled, say):
    span_days = max((max(r["ts"] for r in rows) - min(r["ts"] for r in rows)) / 86400, 1.0) if rows else days
    scale = 30.0 / max(min(span_days, days), 1.0)
    tot = sum(r["redeemed_usd"] for r in rows)
    fees = sum(r["fee_usd"] for r in rows)
    who = Counter()
    for r in rows:
        who[r["redeemer"]] += r["redeemed_usd"]
    day = Counter()
    for r in rows:
        day[r["ts"] // 86400] += r["redeemed_usd"]
    top_day = max(day.values()) / tot if tot else 0.0
    L = [f"R14 REDEMPTIONS · {chain} · last {days} days · OBSERVED unless marked",
         f"  redemption txs: {len(rows):,} · redeemed ${tot:,.0f} (≈ ${tot * scale:,.0f}/30 d) · fees ${fees:,.0f} · "
         f"distinct redeemers {len(who)}"]
    if not rows:
        L.append("  no Redemption logs: no Liquity v2 fork on this chain, or the topic differs (check one fork by hand)")
        say("\n".join(L))
        return L
    lead, lead_usd = who.most_common(1)[0]
    L.append(f"  fee rate p50 {100 * pct([r['fee_rate'] for r in rows], .5):.2f} % · redeemed per tx p50 "
             f"${pct([r['redeemed_usd'] for r in rows], .5):,.0f} p90 ${pct([r['redeemed_usd'] for r in rows], .9):,.0f}")
    L.append(f"  leader {lead} = {100 * lead_usd / tot:.0f} % of redeemed $ · top-5 = "
             f"{100 * sum(v for _, v in who.most_common(5)) / tot:.0f} % · biggest day = {100 * top_day:.0f} % of all"
             + ("  ⚠ one day > 50 %" if top_day > 0.5 else ""))
    if sampled:
        net = [s["net_usd"] for s in sampled if s["net_usd"] != ""]
        cov = sum(s["redeemed_usd"] for s in sampled) / tot
        atom = sum(1 for s in sampled if s["swaps"]) / len(sampled)
        pos = sum(x for x in net if x > 0)
        L.append(f"  sampled {len(sampled)} biggest txs ({100 * cov:.0f} % of redeemed $): atomic (DEX swap in the tx) "
                 f"{100 * atom:.0f} % · priced {len(net)}")
        if net:
            L.append(f"  redeemer NET per tx (ESTIMATED, DefiLlama hour prices - gas): p10 ${pct(net, .1):,.2f} "
                     f"p50 ${pct(net, .5):,.2f} p90 ${pct(net, .9):,.2f} · positive sum ${pos:,.0f}")
            est = pos / max(cov, 1e-9) * scale
            L.append(f"  ≈ all redeemers NET ${est:,.0f}/30 d (ESTIMATED: sampled positive NET / sample coverage)")
            L.append(f"  for us (ESTIMATED): 5 % share ≈ ${0.05 * est:,.0f}/30 d · 20 % ≈ ${0.2 * est:,.0f}/30 d "
                     f"(CLAUDE.md: < $500 = no extra work)")
        cp = [s["coin_price"] for s in sampled if s["coin_price"] != ""]
        if cp:
            L.append(f"  coin price at those hours (DefiLlama): p50 ${statistics.median(cp):.4f} · min ${min(cp):.4f}")
    L.append("  READ: atomic + positive NET = a no-capital arb (flash loan) · non-atomic = the redeemer held the coin "
             "(capital, or a protocol / peg keeper) · NET is a lower bound when gains are paid in native coin")
    say("\n".join(L))
    return L


def scan(chain, a, key, token, say):
    rpc = m.RPC(f"https://{m.CHAINS[chain][0]}.g.alchemy.com/v2/{key}", a.rps)
    head = int(rpc.call("eth_blockNumber", []), 16)
    now = int(rpc.call("eth_getBlockByNumber", [hex(head), False])["timestamp"], 16)
    start = m.block_at(rpc, now - a.days * 86400, m.FIRST_EVM_BLOCK.get(chain, 1), head)
    say(f"\n{chain}: blocks {start:,}-{head:,} ({a.days} days)")
    hs = s1.HyperSync(chain, token)
    q = {"logs": [{"topics": [[T_REDEMPTION]]}],
         "field_selection": {"log": ["address", "data", "transaction_hash", "block_number"],
                             "transaction": ["hash", "from", "to"], "block": ["number", "timestamp"]}}
    logs, txs, ts = [], {}, {}
    for bt in hs.all(q, start, head, f"{chain} Redemption logs", skip_failed=True):
        for b in bt.get("blocks") or []:
            ts[aa.hx(b.get("number"))] = aa.hx(b.get("timestamp"))
        for t in bt.get("transactions") or []:
            txs[t["hash"].lower()] = t
        for lg in bt.get("logs") or []:
            lg["block_number"] = aa.hx(lg.get("block_number"))
            logs.append(lg)
    rows = group(logs, txs, ts)
    say(f"  {len(logs):,} Redemption logs in {len(rows):,} txs")
    sampled = sample_profit(rpc, chain, rows, a.top, say) if rows else []
    out = os.path.join(a.out_dir, chain)
    os.makedirs(out, exist_ok=True)
    L = report(chain, a.days, rows, sampled, say)
    with open(os.path.join(out, "report.txt"), "w") as f:
        f.write("\n".join(L) + "\n")
    for name, data in (("redemptions.csv", rows), ("sampled.csv", sampled)):
        with open(os.path.join(out, name), "w", newline="") as f:
            w = csv.DictWriter(f, fieldnames=list(data[0].keys()) if data else ["tx"])
            w.writeheader()
            w.writerows(data)
    return L


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--chains", default=DEFAULT_CHAINS)
    ap.add_argument("--days", type=int, default=90)
    ap.add_argument("--top", type=int, default=60, help="biggest txs whose receipt + profit is checked")
    ap.add_argument("--rps", type=float, default=8)
    ap.add_argument("--out-dir", default="results/52-redemptions")
    a = ap.parse_args()
    key, token = os.environ.get("ALCHEMY_KEY"), os.environ.get("ENVIO_API_TOKEN")
    if not key or not token:
        sys.exit("needs ALCHEMY_KEY and ENVIO_API_TOKEN in the environment")
    allL = []
    for ch in [c.strip() for c in a.chains.split(",") if c.strip()]:
        if ch not in m.CHAINS:
            print(f"{ch}: unknown chain, skipped")
            continue
        try:
            allL += scan(ch, a, key, token, print) + [""]
        except Exception as e:          # one chain failing (RPC / HyperSync) must not stop the others
            print(f"{ch}: FAILED {str(e)[:120]}")
            allL += [f"{ch}: FAILED {str(e)[:120]}", ""]
    os.makedirs(a.out_dir, exist_ok=True)
    with open(os.path.join(a.out_dir, "report.txt"), "w") as f:
        f.write(f"R14 redemptions · {time.strftime('%Y-%m-%d %H:%M', time.gmtime())} UTC\n" + "\n".join(allL) + "\n")
    print(f"out: {a.out_dir}/report.txt (+ one folder per chain)")


if __name__ == "__main__":
    main()
