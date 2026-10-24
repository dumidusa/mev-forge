#!/usr/bin/env python3
"""
I1 - intent solving: what do fillers / relayers really earn, how many are there, who leads? (last --days)

  ACROSS    permissionless relayers (fill on the destination chain, repaid later from the origin deposit)
            SpokePool FilledRelay (across-protocol/contracts V3SpokePoolInterface.sol; addresses from
            broadcast/deployed-addresses.json). Gross fee = input $ (origin token, DefiLlama) - output $ paid
            (updatedOutputAmount). The LP fee is NOT subtracted -> an upper bound. Minus the fill tx gas.
            exclusive = the deposit named an exclusive relayer and it filled (= RFQ-style, not open)
  UNISWAPX  fillers (Ethereum Dutch V2/V3/Exclusive reactors, Base Priority reactor: README deployments)
            realized filler P&L = net ERC-20 flow of the filler (Fill topic) + tx.from + tx.to - msg.value - gas
            (same method as M4, tools/rate_arb_scan.py), edge cap 5 %
  not measured (barrier): CoW Protocol solvers (bonded, paid off-chain in COW), 1inch Fusion resolvers (staked)

Output: results/27-intents/report.txt (+ fills.csv): fills, $ per 30 days, actors, leader share, p10/median/p90.
Needs: ENVIO_API_TOKEN, ALCHEMY_KEY.   Run: python3 tools/intent_scan.py --days 30
"""
import argparse
import csv
import os
import statistics
import sys
import time
from collections import defaultdict

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liq_survey_multi as m  # noqa: E402
import l2_arb_scan as l2  # noqa: E402
import rate_arb_scan as ra  # noqa: E402
import svr_multi as sm  # noqa: E402
from liq_stage1 import HyperSync  # noqa: E402

# FilledRelay(bytes32,bytes32,uint256,uint256,uint256,uint256 idx,uint256 idx,uint32,uint32,bytes32,bytes32 idx,
#             bytes32,bytes32,bytes32,(bytes32,bytes32,uint256,uint8))   keccak, pinned in test_intent_scan.py
T_FILLED_RELAY = "0x44b559f101f8fbcc8a0ea43fa91a05a729a5ea6e14a7c75aa750374690137208"
SPOKE = {"ethereum": "0x5c7bcd6e7de5423a257d81b442095a1a6ced35c5", "base": "0x09aea4b2242abc8bb4bb78d537a67a245a7bec64",
         "arbitrum": "0xe35e9842fceaca96570b734083f4a58e8f7c5f2a", "optimism": "0x6f26bf09b1c792e3228e5467807a900a503c0281"}
REACTORS = {"ethereum": [("UniX-V2Dutch", "0x00000011f84b9aa48e5f8aa8b9897600006289be", "uniswapx"),
                         ("UniX-V3Dutch", "0x0000000015757c461808ea25eb309638b62681cf", "uniswapx"),
                         ("UniX-ExclDutch", "0x6000da47483062a0d734ba3dc7576ce6a0b645c4", "uniswapx")],
            "base": [("UniX-Priority", "0x000000001ec5656dcdb24d90dfa42742738de729", "uniswapx")]}
OUT_DIR = "results/27-intents"
ID_TO_CHAIN = {v: k for k, v in m.CHAIN_ID.items()}


def decode_fill(lg):
    """FilledRelay log -> dict (amounts raw). Layout: 15 data words, topics = sig, origin, depositId, relayer."""
    w = m.words(lg.get("data") or "0x")
    if len(w) < 15 or not lg.get("topic3"):
        return None
    out_amt = w[13] or w[3]           # relayExecutionInfo.updatedOutputAmount (0 = not updated)
    return dict(origin=m.ih(lg["topic1"]), in_token="0x" + f"{w[0]:064x}"[-40:], out_token="0x" + f"{w[1]:064x}"[-40:],
                in_amt=w[2], out_amt=out_amt, exclusive=w[7] != 0 and w[7] == int(lg["topic3"], 16),
                relayer="0x" + lg["topic3"][-40:].lower(), fill_type=w[14])


def pct(v, p):
    if not v:
        return 0.0
    v = sorted(v)
    return v[min(len(v) - 1, max(0, int(round(p / 100 * (len(v) - 1)))))]


def summarize(rows, key, days):
    """rows: dicts with `actor`, `usd` (net), `vol` -> totals per 30 days, actors, leader, p10/median/p90."""
    by = defaultdict(float)
    for r in rows:
        by[r[key]] += r["usd"]
    tot = sum(by.values())
    u = [r["usd"] for r in rows]
    return dict(n=len(rows), usd_30d=round(tot * 30 / max(days, 1e-9)), vol_30d=round(sum(r["vol"] for r in rows) * 30 / max(days, 1e-9)),
                actors=len(by), leader=round(max(by.values()) / tot, 3) if tot > 0 and by else 0.0,
                p10=round(pct(u, 10), 2), median=round(statistics.median(u), 2) if u else 0.0, p90=round(pct(u, 90), 2),
                top=sorted(by.items(), key=lambda kv: -kv[1])[:3])


def across_chain(chain, a, rpc, start, end, say):
    q = {"logs": [{"address": [SPOKE[chain]], "topics": [[T_FILLED_RELAY]]}],
         "field_selection": {"log": ["block_number", "log_index", "transaction_hash", "address", "topic0", "topic1",
                                     "topic2", "topic3", "data"],
                             "transaction": ["hash", "gas_used", "effective_gas_price", "l1_fee"]}}
    fills, gas = [], {}
    for bt in HyperSync(chain, a.envio_token, rps=a.hs_rps).all(q, start, end, "across fills", min_span=20, skip_failed=True):
        for t in bt.get("transactions") or []:
            gas[t["hash"].lower()] = m.ih(t.get("gas_used") or 0) * m.ih(t.get("effective_gas_price") or 0) + m.ih(t.get("l1_fee") or 0)
        for lg in bt.get("logs") or []:
            f = decode_fill(lg)
            if f:
                fills.append(dict(f, tx=lg["transaction_hash"].lower()))
    by_origin = defaultdict(set)
    for f in fills:
        by_origin[f["origin"]].add(f["in_token"])
    px_in = {}
    for cid, toks in by_origin.items():
        oc = ID_TO_CHAIN.get(cid)
        if oc:
            px_in[cid] = l2.llama_prices(oc, toks, m.CHAINS[oc][2])[0]
    px_out = l2.llama_prices(chain, {f["out_token"] for f in fills}, m.CHAINS[chain][2])[0]
    nat = sm.native_prices({m.CHAINS[chain][2]}).get(m.CHAINS[chain][2]) or 0.0
    rows, unpriced = [], 0
    for f in fills:
        pi, po = px_in.get(f["origin"], {}).get(f["in_token"]), px_out.get(f["out_token"])
        if not pi or not po:
            unpriced += 1
            continue
        vin, vout = f["in_amt"] / 10 ** pi[1] * pi[0], f["out_amt"] / 10 ** po[1] * po[0]
        if vin <= 0 or abs(vin - vout) > 0.2 * vin:    # different assets / bad price: not a plain bridge fill
            unpriced += 1
            continue
        g = gas.get(f["tx"], 0) / 1e18 * nat
        rows.append(dict(actor=f["relayer"], usd=vin - vout - g, gross=vin - vout, vol=vout, exclusive=f["exclusive"],
                         origin=f["origin"], tx=f["tx"]))
    say(f"[{chain}] Across: {len(fills):,} fills, {len(rows):,} priced ({unpriced:,} skipped: unpriced / swap fills)")
    return rows


def uniswapx_chain(chain, a, rpc, start, end, say):
    venues = []
    for name, addr, kind in REACTORS.get(chain, []):
        code = rpc.call("eth_getCode", [addr, "latest"]) or "0x"
        say(f"   reactor {name:15} {addr} {'ok' if len(code) > 2 else 'NO CODE -> skipped'}")
        if len(code) > 2:
            venues.append((name, addr, kind))
    if not venues:
        return []
    data = ra.fetch(HyperSync(chain, a.envio_token, rps=a.hs_rps), venues, start, end)
    vba = {addr: name for name, addr, _ in venues}
    toks = {(lg.get("address") or "").lower() for _, ls, _ in data.values() for lg in ls
            if (lg.get("topic0") or "").lower() == ra.T_TRANSFER}
    prices = l2.llama_prices(chain, toks, m.CHAINS[chain][2])[0]
    nat = sm.native_prices({m.CHAINS[chain][2]}).get(m.CHAINS[chain][2]) or 0.0
    rows, thin, checked = [], 0, 0
    say(f"[{chain}] UniswapX: pricing {len(data):,} reactor txs (native-ETH check on at most {a.max_native_checks:,})")
    for i, (h, (tx, ls, ts)) in enumerate(data.items()):
        if i and i % 2000 == 0:
            say(f"   {i:,} / {len(data):,} txs, {checked:,} native checks so far")
        fills = [lg for lg in ls if (lg.get("topic0") or "").lower() == ra.T_UNIX_FILL]
        if not fills or m.ih(tx.get("status", 1)) != 1:
            continue
        if all((lg.get("address") or "").lower() in vba for lg in ls):
            thin += 1                    # JoinAll not applied: no Transfers to read
            continue
        filler = "0x" + (fills[0].get("topic2") or "")[-40:].lower()
        actors = {filler, (tx.get("from") or "").lower(), (tx.get("to") or "").lower()} - {""}
        weth = l2.WRAPPED_NATIVE.get(chain)
        r = ra.analyse(dict(tx, to=(tx.get("to") or "")), ls, vba, prices, nat, weth)
        if r is None:
            continue
        sent = {}
        net = ra.flows(ls, actors, sent, weth)
        usd = sum(v / 10 ** prices[t][1] * prices[t][0] for t, v in net.items() if t in prices)
        out = sum(v / 10 ** prices[t][1] * prices[t][0] for t, v in sent.items() if t in prices)
        token_usd = usd
        usd -= m.ih(tx.get("value") or 0) / 1e18 * nat
        profit = usd - r["gas_usd"]
        if out > 0 and profit > ra.NATIVE_CHECK_EDGE * out and checked < a.max_native_checks:
            # native ETH outputs / unwrapped WETH leave no log (smoke test 2026-10-22: 98 % "profits") -> balances
            try:
                profit = token_usd + ra.native_delta_usd(rpc, sorted(actors), m.ih(ls[0]["block_number"]), nat)
                checked += 1
            except Exception:
                pass
        if all(t in prices for t in net) and out > 0 and profit <= ra.MAX_EDGE * out:
            rows.append(dict(actor=filler, usd=profit, vol=out, reactor="+".join(r["venues"]), tx=h, fills=len(fills)))
    say(f"[{chain}] UniswapX: {len(data):,} reactor txs, {len(rows):,} priced fill txs, native ETH checked on {checked:,}"
        + (f", {thin} without Transfers (JoinAll?)" if thin else ""))
    return rows


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--across-chains", default="ethereum,base,arbitrum,optimism")
    ap.add_argument("--uniswapx-chains", default="ethereum,base")
    ap.add_argument("--days", type=float, default=30)
    ap.add_argument("--max-native-checks", type=int, default=500, help="6 RPC calls each on Ethereum: keep small")
    ap.add_argument("--rps", type=float, default=10)
    ap.add_argument("--hs-rps", type=float, default=3)
    ap.add_argument("--key", default=os.environ.get("ALCHEMY_KEY"))
    ap.add_argument("--envio-token", default=os.environ.get("ENVIO_API_TOKEN"))
    ap.add_argument("--out-dir", default=OUT_DIR)
    a = ap.parse_args()
    if not a.key or not a.envio_token:
        sys.exit("need ALCHEMY_KEY and ENVIO_API_TOKEN")
    L, allrows = [], []

    def say(s=""):
        print(s, flush=True)
        L.append(s)

    say(f"I1 INTENTS (realized, last {a.days:g} days) {time.strftime('%Y-%m-%d %H:%M')}")
    chains = sorted((set(a.across_chains.split(",")) | set(a.uniswapx_chains.split(","))) - {""})
    for c in chains:
        try:
            rpc = m.RPC(os.environ.get(f"RPC_{c.upper()}") or f"https://{m.CHAINS[c][0]}.g.alchemy.com/v2/{a.key}", a.rps)
            latest = m.ih(rpc.call("eth_blockNumber", []))
            now = m.ih(rpc.call("eth_getBlockByNumber", [m.hx(latest), False])["timestamp"])
            start = m.block_at(rpc, now - int(a.days * 86400), 0, latest)
            say(f"[{c}] blocks {start:,} .. {latest:,}")
            parts = []
            if c in a.across_chains.split(","):
                parts.append(("Across relayers", across_chain(c, a, rpc, start, latest, say)))
            if c in a.uniswapx_chains.split(","):
                parts.append(("UniswapX fillers", uniswapx_chain(c, a, rpc, start, latest, say)))
        except Exception as e:     # one chain must not stop the others
            say(f"[{c}] FAILED: {str(e)[:120]}")
            continue
        for label, rows in parts:
            if not rows:
                say(f"[{c}] {label}: none")
                continue
            s = summarize(rows, "actor", a.days)
            ex = sum(1 for r in rows if r.get("exclusive"))
            say(f"[{c}] {label:16} {s['n']:7,d} fills · NET $/30d {s['usd_30d']:9,d} (all {s['actors']} actors) · volume $/30d {s['vol_30d']:,} "
                f"· leader {100 * s['leader']:.0f}% · per fill p10 ${s['p10']:,.2f} median ${s['median']:,.2f} p90 ${s['p90']:,.2f}"
                + (f" · exclusive fills {100 * ex / len(rows):.0f}%" if label.startswith("Across") else ""))
            for actor, usd in s["top"]:
                say(f"[{c}]      top {actor} ${usd * 30 / max(a.days, 1e-9):,.0f}/30d")
            allrows += [dict(r, chain=c, kind=label) for r in rows]
    say("\nAcross NET = input $ - output $ - gas, LP fee NOT subtracted (upper bound) · UniswapX NET = filler's net token flow - gas")
    say("not measured: CoW solvers (bonded, paid off-chain), 1inch Fusion resolvers (staked) -> entry barrier, not a bot job")
    say("UniswapX fillers are often market makers hedging on a CEX: on-chain P&L ~ -gas (smoke test 2026-10-22) -> their real")
    say("  profit is off-chain; for us (no CEX hedge) the ON-chain number is the one that counts")
    os.makedirs(a.out_dir, exist_ok=True)
    with open(os.path.join(a.out_dir, "report.txt"), "w") as fh:
        fh.write("\n".join(L) + "\n")
    with open(os.path.join(a.out_dir, "fills.csv"), "w", newline="") as fh:
        w = csv.DictWriter(fh, fieldnames=["chain", "kind", "tx", "actor", "usd", "vol", "exclusive"], extrasaction="ignore")
        w.writeheader()
        w.writerows(allrows)
    say(f"saved {a.out_dir}/report.txt + fills.csv")


if __name__ == "__main__":
    main()
