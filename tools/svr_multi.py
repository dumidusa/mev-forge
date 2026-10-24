#!/usr/bin/env python3
"""
Strategy sprint 1+2 (M1, I4) - per chain: how much liquidation money is won through an OEV AUCTION
(Chainlink SVR, FastLane Atlas = RedStone Atom, API3 OEV) vs an OPEN race (push oracle, or a Pyth pull price
the winner pushes itself)?

R2b (svr_check.py) answered this for Base Morpho only: 88 % of $ in Oct = SVR. This does the same for
every chain and protocol in the Stage 1 data (Aave + forks, Compound V2/V3, Morpho, Euler, Fluid).

  input    every results/04-stage1-lending/*/liqs.csv already on disk (verified prices only, CLAUDE.md §6);
           _superseded/ only for chains found nowhere else (Optimism)
  sample   per chain the --top biggest liquidations by GROSS bonus (one receipt per tx)
  rule     SVR        a SecondaryRoundIdUpdated log comes before the first liquidation log IN the tx
                      (Base / Atlas: the auction winner writes the price itself)                       (OBSERVED)
           SVR_BUNDLE a SecondaryRoundIdUpdated log in one of the 3 txs right BEFORE it (Ethereum: the SVR
                      update is its own tx, backrun by the winner in one Flashbots bundle)            (OBSERVED)
           Only Chainlink SVR is detected; other OEV designs (API3, RedStone) count as PUBLIC (flagged in the report)
  bribe    what the winner paid the block builder (OBSERVED, native token): priority fee
           (effectiveGasPrice - baseFee) x gasUsed + direct ETH transfers to the block's coinbase
           (debug_traceTransaction callTracer; if the RPC refuses traces: priority fee only, flagged)
           -> USD at today's native price (ESTIMATED: the bonus is at the liquidation day's prices)
  output   results/25-strategies/svr_multi.csv (chain, protocol, pair, tx, bonus_usd, cls, bribe_usd, traced)
           + svr_multi.txt

Needs: ALCHEMY_KEY (receipts; RPC_<CHAIN> env overrides a chain's URL).
Run:   python3 tools/svr_multi.py --top 150
"""
import argparse
import csv
import glob
import json
import os
import sys
import urllib.request
from collections import defaultdict

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liq_survey_multi as m  # noqa: E402
import liq_stage1 as s1  # noqa: E402
import svr_check as svr  # noqa: E402

LIQ_TOPICS = set(s1.TOPICS)   # every liquidation event Stage 1 knows (incl. Silo v2, Dolomite)
# OEV auctions + pull oracles (I4, 2026-10-22). Signatures read from the primary sources, topics = keccak
# (internal/keccak, pinned in tools/test_strategy_sprint.py):
#   FastLane Atlas  src/contracts/types/AtlasEvents.sol: settles Chainlink SVR on Base AND RedStone Atom
T_ATLAS = {"0x1c8af9222013876e762969f616bf76d9bd3a356e39ce598256dd515b6cb7f82b",   # MetacallResult(address,address,bool,uint256,uint256)
           "0x94e79da376f3bc5202c947c2466a329832d3e9af2f4e094a18c160868453273c"}   # SolverTxResult(address,address,address,address,uint256,bool,bool,uint256)
#   API3 api3-server-v1/interfaces/IApi3ServerV1OevExtension.sol (v2) + IOevDataFeedServer.sol (v1)
T_API3_OEV = {"0x39b24cbe33ddb28dc22abcbaf14bf7f5544cc9c886c49dbb2f0d30e9dd144894",   # PaidOevBid(uint256,address,uint256,uint256,address)
              "0xf775a9e1e1719e1dfecea2021e4b9861ac4d02846df440c4cba17e3ce855f913",   # UpdatedDappOevDataFeed(uint256,address,bytes32,int224,uint32)
              "0xc856aaa4e639403f366ad68f07eb69bad4c044a35b0369c4ef1ea3a427a6a0ee",   # UpdatedOevProxyBeaconWithSignedData(bytes32,address,bytes32,int224,uint32)
              "0xdd29860e0772a39dea2ff0520d79f8efdffe48c903d6bbbc0c2cc65dc6568a7f"}   # UpdatedOevProxyBeaconSetWithSignedData(...)
#   Pyth pyth-sdk-solidity/IPythEvents.sol: a pull price pushed inside the liquidation tx = open speed race
T_PYTH_UPDATE = "0xd06a6b7f4918494b3719217d1802786c1f5112a6c1d88fe2cfec00b4584f6aec"  # PriceFeedUpdate(bytes32,uint64,int64,uint64)
#   RedStone core (pull): no event - the signed packages ride at the END of the calldata, which ends with this
#   marker (redstone-oracles-monorepo evm-connector/contracts/core/RedstoneConstants.sol: REDSTONE_MARKER).
#   A bot contract forwards the payload, so the tx input contains it (substring check, 9 fixed bytes)
REDSTONE_MARKER = "000002ed57011e0000"
AUCTION = ("SVR", "SVR_BUNDLE", "ATLAS", "API3_OEV")   # the bonus is bid away in an OEV auction
OPEN = ("PUBLIC", "PULL_SELF")                        # a race a new bot can enter
BUNDLE_GAP = 3   # SVR_BUNDLE: the update must be at most this many txs before the liquidation (ASSUMED)
DEFAULT_GLOB = "results/04-stage1-lending/**/liqs.csv"   # recursive: sprint 2 runs sit one level deeper
OUT_DIR = "results/25-strategies"


def num(v, default=0.0):
    try:
        return float(v)
    except (TypeError, ValueError):
        return default


def load_liqs(paths):
    """All verified Stage 1 rows, one per (chain, tx, borrower, block). A chain found in a normal folder is
    not taken from _superseded/ (older numbers)."""
    normal = [p for p in paths if "_superseded" not in p]
    old = [p for p in paths if "_superseded" in p]
    rows, seen, chains_normal = [], set(), set()
    for group, is_old in ((normal, False), (old, True)):
        for p in sorted(group):
            with open(p) as fh:
                for r in csv.DictReader(fh):
                    c = r.get("chain", "")
                    if is_old and c in chains_normal:
                        continue
                    if str(r.get("verified", "True")).lower() != "true" or not r.get("tx"):
                        continue
                    k = (c, r["tx"].lower(), r.get("borrower", "").lower(), r.get("block"))
                    if k in seen:
                        continue
                    seen.add(k)
                    r["bonus_usd"] = num(r.get("bonus_usd"))
                    r["ts"] = int(num(r.get("ts")))
                    rows.append(r)
                    if not is_old:
                        chains_normal.add(c)
    return rows


def classify(receipt, block_svr_txis=(), tx_input=None):
    """How the winner got this liquidation (evidence in its own receipt, OBSERVED):
      SVR        Chainlink SecondaryRoundIdUpdated before the first liquidation log in the tx
      SVR_BUNDLE the same in one of the BUNDLE_GAP txs right before it (Ethereum: separate bundle tx)
      ATLAS      an Atlas metacall in the tx without Chainlink SVR (RedStone Atom, other Atlas auctions)
      API3_OEV   an API3 OEV bid payment / OEV feed update in the tx
      PULL_SELF  a Pyth price update before the liquidation in the same tx, or (tx_input given) a RedStone
                 payload in the calldata: the winner pushed a pull price itself (open race)
      PUBLIC     none of these (push oracle, open race)"""
    first_liq, svr_seen, atlas, api3, pyth = None, False, False, False, False
    for lg in sorted(receipt.get("logs", []), key=lambda l: m.ih(l["logIndex"])):
        t0 = lg["topics"][0].lower() if lg.get("topics") else ""
        if t0 in LIQ_TOPICS and first_liq is None:
            first_liq = m.ih(lg["logIndex"])
        if t0 == svr.TOPIC_SECONDARY and first_liq is None:
            svr_seen = True
        atlas |= t0 in T_ATLAS            # Atlas logs its result AFTER the solver call: anywhere in the tx
        api3 |= t0 in T_API3_OEV
        if t0 == T_PYTH_UPDATE and first_liq is None:
            pyth = True
    if svr_seen:
        return "SVR"
    if atlas:
        return "ATLAS"
    if api3:
        return "API3_OEV"
    txi = m.ih(receipt["transactionIndex"]) if receipt.get("transactionIndex") is not None else None
    # the bundle puts the SVR update right before its backrun; any feed's update 50 txs earlier is not this one
    if txi is not None and any(txi - BUNDLE_GAP <= i < txi for i in block_svr_txis):
        return "SVR_BUNDLE"
    if pyth or (tx_input and REDSTONE_MARKER in tx_input.lower()):
        return "PULL_SELF"
    return "PUBLIC"


def svr_txis(rpc, blk):
    """Tx indexes of the block's SecondaryRoundIdUpdated logs. Topic-only eth_getLogs (Alchemy); public
    RPCs refuse it without an address (2026-10-21 smoke test) -> all receipts of the block instead."""
    try:
        logs = rpc.call("eth_getLogs", [{"fromBlock": blk, "toBlock": blk, "topics": [svr.TOPIC_SECONDARY]}]) or []
        return [m.ih(lg["transactionIndex"]) for lg in logs]
    except m.RPCError:
        out = []
        for r in rpc.call("eth_getBlockReceipts", [blk]) or []:
            if any(lg.get("topics") and lg["topics"][0].lower() == svr.TOPIC_SECONDARY for lg in r.get("logs", [])):
                out.append(m.ih(r["transactionIndex"]))
        return out


def native_prices(ids):
    """{coingecko id: USD now} from DefiLlama (same source as Stage 1); {} if unreachable."""
    if not ids:
        return {}
    url = f"{s1.LLAMA}/prices/current/" + ",".join(f"coingecko:{i}" for i in sorted(ids))
    try:
        with urllib.request.urlopen(urllib.request.Request(url, headers=m.UA), timeout=20) as r:
            coins = json.load(r).get("coins", {})
        return {k.split(":", 1)[1]: float(v["price"]) for k, v in coins.items()}
    except Exception as e:
        print(f"  native prices unavailable ({e}): bribes not converted to USD")
        return {}


def coinbase_paid(call, coinbase):
    """Sum of value sent to the coinbase anywhere in a callTracer tree (wei)."""
    total = 0
    if (call.get("to") or "").lower() == coinbase and call.get("value"):
        total += int(call["value"], 16)
    for c in call.get("calls") or []:
        total += coinbase_paid(c, coinbase)
    return total


def bribe_wei(receipt, header, trace):
    """Priority fee + direct coinbase transfers (wei). trace None = priority fee only."""
    base = int(header.get("baseFeePerGas") or "0x0", 16)
    prio = max(int(receipt.get("effectiveGasPrice") or "0x0", 16) - base, 0) * int(receipt.get("gasUsed") or "0x0", 16)
    direct = coinbase_paid(trace, (header.get("miner") or "").lower()) if trace else 0
    return prio + direct


def sm_num(v):
    try:
        return None if v in (None, "") else float(v)
    except (TypeError, ValueError):
        return None


def sample(rows, top):
    """Per chain: the `top` biggest txs by GROSS bonus (a tx's bonus = sum of its liquidations)."""
    by = defaultdict(lambda: defaultdict(float))
    meta = {}
    for r in rows:
        k = (r["chain"], r["tx"].lower())
        by[r["chain"]][k] += r["bonus_usd"]
        meta.setdefault(k, (r.get("protocol", ""), r.get("pair", "")))
    out = []
    for chain, txs in by.items():
        for k, b in sorted(txs.items(), key=lambda x: -x[1])[:top]:
            out.append(dict(chain=chain, tx=k[1], protocol=meta[k][0], pair=meta[k][1], bonus_usd=round(b, 2)))
    return out


def summarize(sampled, rows):
    """Per (chain, protocol): sampled $, SVR $, share of all its $ that the sample covers."""
    tot = defaultdict(float)
    for r in rows:
        tot[(r["chain"], r.get("protocol", ""))] += r["bonus_usd"]
    agg = defaultdict(lambda: dict(n=0, usd=0.0, svr_usd=0.0, svr_n=0, pub_usd=0.0, bribe_usd=0.0, bribed=0,
                                   by_cls=defaultdict(float)))
    for s in sampled:
        if s.get("cls") not in AUCTION + OPEN:
            continue
        a = agg[(s["chain"], s["protocol"])]
        a["n"] += 1
        a["usd"] += s["bonus_usd"]
        a["by_cls"][s["cls"]] += s["bonus_usd"]
        if s["cls"] in AUCTION:
            a["svr_n"] += 1
            a["svr_usd"] += s["bonus_usd"]
        elif sm_num(s.get("bribe_usd")) is not None:
            a["pub_usd"] += s["bonus_usd"]
            a["bribe_usd"] += sm_num(s.get("bribe_usd"))
            a["bribed"] += 1
    out = []
    for k, a in agg.items():
        sh = (lambda *cs: round(sum(a["by_cls"][c] for c in cs) / a["usd"], 3) if a["usd"] > 0 else 0.0)
        out.append(dict(chain=k[0], protocol=k[1], sampled=a["n"], sampled_usd=round(a["usd"], 2),
                        # svr_share = ALL OEV auctions (name kept for strategy_report); split below
                        svr_share=round(a["svr_usd"] / a["usd"], 3) if a["usd"] > 0 else 0.0,
                        chainlink_share=sh("SVR", "SVR_BUNDLE"), atlas_share=sh("ATLAS"), api3_share=sh("API3_OEV"),
                        pull_share=sh("PULL_SELF"),
                        coverage=round(a["usd"] / tot[k], 3) if tot[k] > 0 else 0.0,
                        # share of the PUBLIC winners' bonus paid to builders (None = not measured)
                        bribe_share=round(min(a["bribe_usd"] / a["pub_usd"], 1.0), 3) if a["pub_usd"] > 0 and a["bribed"] else None))
    return sorted(out, key=lambda x: -x["sampled_usd"])


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--liqs", default=DEFAULT_GLOB, help="glob of Stage 1 liqs.csv files")
    ap.add_argument("--top", type=int, default=150, help="biggest txs per chain to classify")
    ap.add_argument("--out-dir", default=OUT_DIR)
    ap.add_argument("--rps", type=float, default=10)
    a = ap.parse_args()
    key = os.environ.get("ALCHEMY_KEY")
    if not key:
        sys.exit("need ALCHEMY_KEY")
    paths = glob.glob(a.liqs, recursive=True)
    if not paths:
        sys.exit(f"no Stage 1 files at {a.liqs} (run tools/liq_stage1.py first)")
    rows = load_liqs(paths)
    picked = sample(rows, a.top)
    print(f"{len(paths)} Stage 1 files, {len(rows)} verified liquidations, {len(picked)} txs to classify")
    rpcs, dead, no_trace, trace_fail = {}, set(), set(), defaultdict(int)
    px = native_prices({m.CHAINS[c][2] for c in {s["chain"] for s in picked} if c in m.CHAINS})
    for i, s in enumerate(picked):
        if i and i % 100 == 0:
            print(f"  {i} / {len(picked)}", flush=True)
        c = s["chain"]
        s.update(bribe_usd="", traced="")
        if c in dead or c not in m.CHAINS:
            s["cls"] = "NO_RPC"
            continue
        if c not in rpcs:
            rpcs[c] = m.RPC(os.environ.get(f"RPC_{c.upper()}") or f"https://{m.CHAINS[c][0]}.g.alchemy.com/v2/{key}", a.rps)
        rpc = rpcs[c]
        try:
            rc = rpc.call("eth_getTransactionReceipt", [s["tx"]])
            if not rc:
                s["cls"] = "NO_RECEIPT"
                continue
            blk = rc["blockNumber"]
            s["cls"] = classify(rc, svr_txis(rpc, blk))
            if s["cls"] == "PUBLIC":   # RedStone pull leaves no log: look for its payload in the calldata
                tx = rpc.call("eth_getTransactionByHash", [s["tx"]]) or {}
                s["cls"] = classify(rc, (), tx.get("input") or "")
        except Exception as e:  # one chain's RPC down must not stop the others
            print(f"  {c}: receipts unavailable ({str(e)[:80]}) - chain skipped")
            dead.add(c)
            s["cls"] = "NO_RPC"
            continue
        if s["cls"] not in OPEN:
            continue
        try:
            header = rpc.call("eth_getBlockByNumber", [blk, False])
            trace = None
            if c not in no_trace:
                try:
                    trace = rpc.call("debug_traceTransaction", [s["tx"], {"tracer": "callTracer"}], retries=2)
                except m.RPCError:
                    no_trace.add(c)
                    print(f"  {c}: no debug_traceTransaction on this RPC -> priority fee only (coinbase transfers missed)")
                except Exception:  # slow / HTTP 403 / 429: priority fee only for this tx; 3 strikes = whole chain
                    trace_fail[c] += 1
                    if trace_fail[c] >= 3:
                        no_trace.add(c)
                        print(f"  {c}: traces keep failing -> priority fee only from now (bribe = lower bound)")
            p = px.get(m.CHAINS[c][2])
            if p:
                s["bribe_usd"] = round(bribe_wei(rc, header, trace) / 1e18 * p, 2)
                s["traced"] = trace is not None
        except Exception as e:
            print(f"  {c} {s['tx'][:12]}: bribe not measured ({str(e)[:60]})")
    os.makedirs(a.out_dir, exist_ok=True)
    with open(os.path.join(a.out_dir, "svr_multi.csv"), "w", newline="") as fh:
        w = csv.DictWriter(fh, fieldnames=["chain", "protocol", "pair", "tx", "bonus_usd", "cls", "bribe_usd", "traced"])
        w.writeheader()
        w.writerows(picked)
    lines = ["OEV-auction share of liquidation GROSS $ per chain x protocol (OBSERVED on the biggest txs)",
             "  AUCTION = Chainlink SVR + Atlas (RedStone Atom) + API3 OEV  ·  PULL = Pyth price pushed by the winner in its own tx",
             f"{'chain':10} {'protocol':8} {'txs':>5} {'sampled $':>12} {'AUCTION':>8} {'chainlk':>8} {'atlas':>6} {'api3':>6} "
             f"{'PULL':>6} {'coverage':>9} {'bribe/bonus':>12}"]
    pc = lambda v: f"{100 * v:.0f}%"
    for r in summarize(picked, rows):
        b = "-" if r["bribe_share"] is None else f"{100 * r['bribe_share']:.0f}%"
        lines.append(f"{r['chain']:10} {r['protocol']:8} {r['sampled']:5d} {r['sampled_usd']:12,.0f} {pc(r['svr_share']):>8} "
                     f"{pc(r['chainlink_share']):>8} {pc(r['atlas_share']):>6} {pc(r['api3_share']):>6} {pc(r['pull_share']):>6} "
                     f"{100 * r['coverage']:8.0f}% {b:>12}")
    n_cls = defaultdict(int)
    for s in picked:
        n_cls[s["cls"]] += 1
    lines.append("txs per class: " + " · ".join(f"{k} {v}" for k, v in sorted(n_cls.items(), key=lambda x: -x[1])))
    lines.append("coverage = sampled $ / all of that chain x protocol's $ (the rest = smaller liquidations, assumed same share)")
    lines.append("bribe/bonus = what PUBLIC winners paid the builder (priority fee + coinbase transfers) / their GROSS bonus")
    if no_trace:
        lines.append(f"  ⚠ no traces on {', '.join(sorted(no_trace))}: priority fee only -> bribe is a LOWER bound there")
    with open(os.path.join(a.out_dir, "svr_multi.txt"), "w") as fh:
        fh.write("\n".join(lines) + "\n")
    print("\n".join(lines))
    print(f"saved {a.out_dir}/svr_multi.csv + svr_multi.txt")


if __name__ == "__main__":
    main()
