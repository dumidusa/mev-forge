#!/usr/bin/env python3
"""
I11 - other OEV auctions (API3 OEV, Atlas = RedStone Atom and Chainlink SVR off Base): what do winners BID,
and what do they keep? R20 answered this for Chainlink SVR on Base (bid ~99 % of GROSS -> ❌). Same question,
every chain and every auction kind that svr_multi.py found.

  input   results/25-strategies/svr_multi.csv (tools/svr_multi.py: one row per big liquidation tx, cls = how it was won)
  per tx  receipt (Alchemy) of every AUCTION row (SVR, ATLAS, API3_OEV):
            Atlas SolverTxResult(solverTo, solverFrom, dAppControl, bidToken, bidAmount, executed, success, result)
              (FastLane-Labs/atlas src/contracts/types/AtlasEvents.sol) -> bids of every solver, the winner = success
            API3 PaidOevBid(dappId, updater, bidAmount, signedDataTimestampCutoff, auctioneer)
              (api3dao/contracts api3-server-v1/interfaces/IApi3ServerV1OevExtension.sol) -> the paid bid, in the
              chain's native coin (ASSUMED: payOevBid is payable; check one tx's value by hand)
            API3 v1 UpdatedOevProxyBeacon* -> the bid was paid on the OEV network: not visible here
  output  per chain x kind: bid / GROSS bonus (p10 p50 p90), what the winner keeps, solvers per auction, winners'
          share -> results/51-oev-bids/report.txt + bids.csv

Prices: CURRENT native / token USD (CoinGecko, DefiLlama) = ESTIMATED; bid / GROSS is a ratio of two USD values
(GROSS from Stage 1 at its own block) -> read the ratio, not the dollars, when prices moved a lot.
Needs ALCHEMY_KEY (env). Topics keccak-verified in tools/test_oev_bids.py.
Run:  python3 tools/oev_bids.py
"""
import argparse
import csv
import os
import statistics
import sys
from collections import Counter, defaultdict

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import l2_arb_scan as la  # noqa: E402
import liq_survey_multi as m  # noqa: E402

T_SOLVER_TX_RESULT = "0x94e79da376f3bc5202c947c2466a329832d3e9af2f4e094a18c160868453273c"
T_PAID_OEV_BID = "0x39b24cbe33ddb28dc22abcbaf14bf7f5544cc9c886c49dbb2f0d30e9dd144894"
T_API3_V1 = {"0xc856aaa4e639403f366ad68f07eb69bad4c044a35b0369c4ef1ea3a427a6a0ee",   # UpdatedOevProxyBeaconWithSignedData
             "0xdd29860e0772a39dea2ff0520d79f8efdffe48c903d6bbbc0c2cc65dc6568a7f"}   # UpdatedOevProxyBeaconSetWithSignedData
AUCTION = ("SVR", "ATLAS", "API3_OEV")
ZERO = "0x" + "0" * 40
DEFAULT_IN = "results/25-strategies/svr_multi.csv"


def words(data_hex):
    d = (data_hex or "0x")[2:]
    return [int(d[i:i + 64], 16) for i in range(0, len(d) - len(d) % 64, 64)]


def solver_result(lg):
    """Atlas SolverTxResult log -> dict(token, amount, executed, success, solver) or None"""
    w = words(lg.get("data"))
    t = lg.get("topics") or []
    if len(w) < 5 or len(t) < 3:
        return None
    return dict(token="0x" + f"{w[0]:064x}"[-40:], amount=w[1], executed=bool(w[2]), success=bool(w[3]),
                solver=("0x" + t[2][-40:]).lower())


def paid_oev_bid(lg):
    """API3 PaidOevBid log -> dict(token=ZERO (native), amount, solver=updater) or None"""
    w = words(lg.get("data"))
    t = lg.get("topics") or []
    if len(w) < 1 or len(t) < 3:
        return None
    return dict(token=ZERO, amount=w[0], executed=True, success=True, solver=("0x" + t[2][-40:]).lower())


def bids_of(receipt):
    """receipt -> (kind, [bids], api3_v1_seen). kind = 'atlas' | 'api3' | 'none'"""
    atlas, api3, v1 = [], [], False
    for lg in receipt.get("logs") or []:
        t0 = (lg.get("topics") or [""])[0].lower()
        if t0 == T_SOLVER_TX_RESULT:
            b = solver_result(lg)
            if b:
                atlas.append(b)
        elif t0 == T_PAID_OEV_BID:
            b = paid_oev_bid(lg)
            if b:
                api3.append(b)
        elif t0 in T_API3_V1:
            v1 = True
    if atlas:
        return "atlas", atlas, v1
    if api3:
        return "api3", api3, v1
    return "none", [], v1


def winning_bid(bids):
    """the bid that was paid: the successful, executed one (Atlas: the first such; others failed or were not run)"""
    for b in bids:
        if b["executed"] and b["success"]:
            return b
    return None


def usd(bid, prices, native_usd):
    """bid -> USD (None if its token has no price)"""
    if bid["token"] == ZERO:
        return bid["amount"] / 1e18 * native_usd if native_usd else None
    p = prices.get(bid["token"])
    if not p:
        return None
    return bid["amount"] / 10 ** p[1] * p[0]


def pct(xs, q):
    xs = sorted(xs)
    return xs[min(len(xs) - 1, int(q * (len(xs) - 1) + 0.5))] if xs else 0.0


def summarize(rows):
    """rows (one per auction tx) -> per (chain, cls) stats"""
    g = defaultdict(list)
    for r in rows:
        g[(r["chain"], r["cls"])].append(r)
    out = []
    for (chain, cls), rs in sorted(g.items(), key=lambda kv: -sum(x["bonus_usd"] for x in kv[1])):
        with_bid = [r for r in rs if r["bid_usd"] is not None and r["bonus_usd"] > 0]
        ratio = [r["bid_usd"] / r["bonus_usd"] for r in with_bid]
        wins = Counter(r["winner"] for r in with_bid)
        out.append(dict(chain=chain, cls=cls, txs=len(rs), gross_usd=sum(r["bonus_usd"] for r in rs),
                        bid_seen=len(with_bid), v1_hidden=sum(1 for r in rs if r["api3_v1"] and r["bid_usd"] is None),
                        bid_p10=pct(ratio, .1), bid_p50=pct(ratio, .5), bid_p90=pct(ratio, .9),
                        keep_p50=1 - pct(ratio, .5) if ratio else None,
                        solvers_p50=statistics.median([r["solvers"] for r in with_bid]) if with_bid else 0,
                        winners=len(wins), top_winner=(wins.most_common(1)[0][1] / len(with_bid)) if with_bid else 0.0))
    return out


def report(stats, say):
    L = ["I11 OEV AUCTIONS · what winners bid vs the GROSS liquidation bonus (OBSERVED bids, ESTIMATED USD)",
         f"{'chain':10} {'kind':9} {'txs':>4} {'GROSS $':>10} {'bids':>5} {'bid/GROSS p10':>13} {'p50':>6} {'p90':>6} "
         f"{'keep p50':>8} {'solvers':>7} {'winners':>7} {'top':>5}"]
    for s in stats:
        keep = "-" if s["keep_p50"] is None else f"{100 * s['keep_p50']:.0f} %"
        L.append(f"{s['chain']:10} {s['cls']:9} {s['txs']:4d} {s['gross_usd']:10,.0f} {s['bid_seen']:5d} "
                 f"{100 * s['bid_p10']:12.0f} % {100 * s['bid_p50']:5.0f} % {100 * s['bid_p90']:5.0f} % {keep:>8} "
                 f"{s['solvers_p50']:7.1f} {s['winners']:7d} {100 * s['top_winner']:4.0f} %"
                 + (f"  ({s['v1_hidden']} API3 v1: bid paid on the OEV network, not visible)" if s["v1_hidden"] else ""))
    L.append("READ: keep p50 = 1 - bid/GROSS, BEFORE the collateral sale and gas · R20 Base SVR: keep ~7 % -> ❌ · "
             "keep > 30 % with several solvers = a bidding game worth a look (I11) · 1 winner > 80 % = no extra work")
    say("\n".join(L))
    return L


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--multi", default=DEFAULT_IN, help="svr_multi.csv from tools/svr_multi.py")
    ap.add_argument("--rps", type=float, default=8)
    ap.add_argument("--out-dir", default="results/51-oev-bids")
    a = ap.parse_args()
    key = os.environ.get("ALCHEMY_KEY")
    # RPC per chain: any provider (rpc_url: env URL, RPC_PUBLIC_ONLY=1 publicnode, Alchemy); none = that chain fails
    # its receipts and is reported, the others go on
    if not os.path.exists(a.multi):
        sys.exit(f"{a.multi} missing: run `make research-strategies` (tools/svr_multi.py) first")
    with open(a.multi) as f:
        src = [r for r in csv.DictReader(f) if r.get("cls") in AUCTION]
    print(f"{len(src)} auction-won liquidation txs in {a.multi}")
    natives = m.simple_prices({m.CHAINS[r["chain"]][2] for r in src if r["chain"] in m.CHAINS})
    rpcs, rows, token_px = {}, [], {}
    for i, r in enumerate(src):
        c = r["chain"]
        if c not in m.CHAINS:
            continue
        rpc = rpcs.setdefault(c, m.RPC(m.rpc_url(c, key), a.rps))
        try:
            rc = rpc.call("eth_getTransactionReceipt", [r["tx"]]) or {}
        except Exception as e:
            print(f"  {c} {r['tx'][:12]}…: receipt failed ({str(e)[:60]})")
            continue
        kind, bids, v1 = bids_of(rc)
        win = winning_bid(bids)
        if win and win["token"] != ZERO and (c, win["token"]) not in token_px:
            px, _ = la.llama_prices(c, {win["token"]}, m.CHAINS[c][2])
            token_px[(c, win["token"])] = px.get(win["token"])
        prices = {win["token"]: token_px.get((c, win["token"]))} if win and win["token"] != ZERO else {}
        bid_usd = usd(win, {k: v for k, v in prices.items() if v}, natives.get(m.CHAINS[c][2])) if win else None
        rows.append(dict(chain=c, cls=r["cls"], tx=r["tx"], bonus_usd=float(r.get("bonus_usd") or 0), kind=kind,
                         solvers=len(bids), bid_usd=bid_usd, winner=(win or {}).get("solver", ""), api3_v1=v1))
        if (i + 1) % 50 == 0:
            print(f"  {i + 1}/{len(src)}")
    stats = summarize(rows)
    os.makedirs(a.out_dir, exist_ok=True)
    L = report(stats, print)
    with open(os.path.join(a.out_dir, "report.txt"), "w") as f:
        f.write("\n".join(L) + "\n")
    with open(os.path.join(a.out_dir, "bids.csv"), "w", newline="") as f:
        w = csv.DictWriter(f, fieldnames=list(rows[0].keys()) if rows else ["tx"])
        w.writeheader()
        w.writerows(rows)
    print(f"out: {a.out_dir}/report.txt · bids.csv")


if __name__ == "__main__":
    main()
