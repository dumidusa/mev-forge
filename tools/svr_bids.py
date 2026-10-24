#!/usr/bin/env python3
"""
R20 - the Chainlink SVR auction on Base (Atlas): how much do winners BID, and what do they keep?

Facts (Chainlink docs source, github.com/smartcontractkit/documentation svr-feeds/searcher-onboarding-atlas.mdx,
read 2026-10-21): Base SVR auctions run on Atlas 0x583dcFef0D240DC80753F0F0B26513feE27D9B77 (= the `to` of the
winner txs we inspected); permissionless; up to 2 solver bids per tx; bond ~0.1 ETH; gas paid from the bond.
Every settled tx logs Atlas SolverTxResult(solverTo, solverFrom, dAppControl, bidToken, bidAmount, executed,
success, result) (github.com/FastLane-Labs/atlas src/contracts/types/AtlasEvents.sol) -> the bid is ON-CHAIN.

  input    liquidations csv (deep_liqs.csv or Stage 1 liqs.csv, verified prices only)
  per tx   receipt -> SolverTxResult logs (bids, executed, success) + Liquidate; bid in USD (ETH = Chainlink
           ETH/USD at that block; USDC = 1)
  output   bid / GROSS bonus (median, p10, p90), what the winner keeps, solvers and their share -> results/24-svr-auction/

Run:  python3 tools/svr_bids.py --top 300
"""
import argparse
import csv
import os
import statistics
import sys
from collections import Counter, defaultdict

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liq_survey_multi as m  # noqa: E402
import svr_check as sc  # noqa: E402

ATLAS = "0x583dcfef0d240dc80753f0f0b26513fee27d9b77"
# keccak-verified (pycryptodome 2026-10-21; pinned in test_svr_bids.py)
TOPIC_SOLVER_TX_RESULT = "0x94e79da376f3bc5202c947c2466a329832d3e9af2f4e094a18c160868453273c"
SEL_LATEST_ROUND = "0xfeaf968c"   # latestRoundData()
ETH_USD_PROXY = "0x71041dddad3595f9ced3dccfbe3d1f4b0a16bb70"   # R3 deep study: ETH/USD proxy on Base (8 decimals)
WETH = "0x4200000000000000000000000000000000000006"
USDC = "0x833589fcd6edb6e08f4c7c32d4f71b54bda02913"
OUT = []


def say(s=""):
    print(s)
    OUT.append(s)


def solver_results(receipt):
    """Atlas SolverTxResult logs of a tx -> [dict(solver, eoa, bid_token, bid, executed, success)]."""
    out = []
    for lg in receipt.get("logs", []):
        if lg["address"].lower() != ATLAS or not lg["topics"] or lg["topics"][0].lower() != TOPIC_SOLVER_TX_RESULT:
            continue
        w = m.words(lg["data"])   # bidToken, bidAmount, executed, success, result
        out.append(dict(solver=m.addr_from_topic(lg["topics"][1]), eoa=m.addr_from_topic(lg["topics"][2]),
                        bid_token="0x" + f"{w[0]:040x}", bid=w[1], executed=bool(w[2]), success=bool(w[3])))
    return out


def bid_usd(token, amount, eth_usd):
    if token in ("0x" + "0" * 40, WETH):
        return amount / 1e18 * eth_usd
    if token == USDC:
        return amount / 1e6
    return None   # other token: not priced (counted apart)


def pct(xs, p):
    xs = sorted(xs)
    return xs[min(len(xs) - 1, int(p / 100 * len(xs)))] if xs else None


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--liqs", default=next((p for p in sc.DEFAULT_IN if os.path.exists(p)), sc.DEFAULT_IN[0]))
    ap.add_argument("--top", type=int, default=300)
    ap.add_argument("--out-dir", default="results/24-svr-auction")
    ap.add_argument("--rps", type=float, default=10)
    a = ap.parse_args()
    key = os.environ.get("ALCHEMY_KEY")
    if not key and not os.environ.get("BASE_RPC"):
        sys.exit("need ALCHEMY_KEY or BASE_RPC")
    rpc = m.RPC(os.environ.get("BASE_RPC") or f"https://base-mainnet.g.alchemy.com/v2/{key}", a.rps)
    with open(a.liqs) as fh:
        rows = [r for r in csv.DictReader(fh) if r.get("tx") and r.get("chain", "base") == "base"
                and str(r.get("verified", "true")).lower() == "true"]
    rows.sort(key=lambda r: -float(r.get("bonus_usd") or 0))
    rows = rows[:a.top]
    bonus_by_tx = defaultdict(float)
    for r in rows:
        bonus_by_tx[r["tx"]] += float(r.get("bonus_usd") or 0)
    ratios, kept, bids_all, unpriced, n_svr = [], [], [], 0, 0
    wins, bidders, per_tx_bids = Counter(), Counter(), []
    win_bonus = Counter()
    for i, tx in enumerate(bonus_by_tx):
        rc = rpc.call("eth_getTransactionReceipt", [tx])
        cls, _ = sc.classify(rc)
        if cls != "SVR":
            continue
        n_svr += 1
        res = solver_results(rc)
        per_tx_bids.append(len(res))
        for s in res:
            bidders[s["solver"]] += 1
        won = [s for s in res if s["executed"] and s["success"]]
        if not won:
            continue
        w = won[0]
        raw = rpc.call("eth_call", [{"to": ETH_USD_PROXY, "data": SEL_LATEST_ROUND}, m.hx(m.ih(rc["blockNumber"]))])
        eth_usd = m.words(raw)[1] / 1e8
        usd = bid_usd(w["bid_token"], w["bid"], eth_usd)
        if usd is None:
            unpriced += 1
            continue
        b = bonus_by_tx[tx]
        bids_all.append(usd)
        if b > 0:
            ratios.append(usd / b)
            kept.append(b - usd)
        wins[w["solver"]] += 1
        win_bonus[w["solver"]] += b
        if (i + 1) % 50 == 0:
            print(f"  {i + 1} txs checked")
    say(f"R20 SVR AUCTION (Atlas, Base) - {len(bonus_by_tx)} txs of the {len(rows)} biggest liquidations ({a.liqs})")
    say(f"SVR txs {n_svr} · winning bid priced {len(ratios)} · bid in another token {unpriced}   [OBSERVED]")
    if ratios:
        say(f"winning bid / GROSS bonus: median {100 * statistics.median(ratios):.0f}%  p10 {100 * pct(ratios, 10):.0f}%  "
            f"p90 {100 * pct(ratios, 90):.0f}%")
        say(f"sum: bonus ${sum(bonus_by_tx[t] for t in bonus_by_tx):,.0f} (all sampled) · bids ${sum(bids_all):,.0f} · "
            f"winners kept (bonus - bid, before DEX sale + gas) ${sum(kept):,.0f}")
    if per_tx_bids:
        say(f"solver ops settled per tx: median {statistics.median(per_tx_bids):.0f}, max {max(per_tx_bids)}")
    say("\nwinning solvers (contract): wins · GROSS bonus won · share")
    tot = sum(win_bonus.values()) or 1
    for s, n in wins.most_common(10):
        say(f"   {s}  {n:4d}  ${win_bonus[s]:>11,.0f}  {100 * win_bonus[s] / tot:5.1f}%")
    say(f"distinct solvers seen bidding on-chain: {len(bidders)}")
    say("\nREAD: bid/bonus high (> 80%) -> the auction gives the money away to the protocol: little for any bot.")
    say("      bid/bonus low + few solvers -> room for us: an exact NET bidder (bonus - DEX sale - gas) can outbid.")
    os.makedirs(a.out_dir, exist_ok=True)
    path = os.path.join(a.out_dir, "svr_bids_report.txt")
    with open(path, "w") as fh:
        fh.write("\n".join(OUT) + "\n")
    print(f"saved {path} ({rpc.calls} RPC calls)")


if __name__ == "__main__":
    main()
