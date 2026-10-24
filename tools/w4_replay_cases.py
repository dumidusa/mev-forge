#!/usr/bin/env python3
"""
W4 / W3.3 - pick real past Morpho liquidations on Base and write them as fork-test cases for
contracts/test/ReplayMorpho.t.sol (our contract replays each one right where the winner did it).

  1. input     deep_liqs.csv (tools/base_morpho_deep.py: results/11-same-block/deep_recent or results/02-...)
  2. pick      the N biggest liquidations by GROSS bonus (one per tx log)
  3. receipt   eth_getTransactionReceipt -> Morpho Liquidate log: market id, borrower, seizedAssets,
               repaidAssets (EXACT), the winner's gasUsed (OBSERVED; shared if one tx liquidated several)
  4. routes    best 3 sale routes at block - 1 (liq_net_stage2 discover: Uniswap V3, Slipstream x3, Aerodrome V2)
               -> each hop resolved to a POOL address via the venue factory (quoter.factory() / config)
               -> encoded for Liquidator.sol: pool(20) | flags(1) | tokenOut(20) per hop
  5. output    contracts/test/fixtures/replays.json  (no keys inside)

Needs:  ALCHEMY_KEY (archive). Run:  python3 tools/w4_replay_cases.py --n 25
Then:   cd contracts && forge test --match-contract ReplayMorpho -vv
"""
import argparse
import csv
import json
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liq_survey_multi as m  # noqa: E402
import liq_net_stage2 as s2  # noqa: E402

MORPHO = "0xbbbbbbbbbb9cc5e90e3b3af64bdaf62c37eeffcb"   # config/base.json contracts.morpho_blue
# keccak-verified (pycryptodome, 2026-10-20; pinned in test_w4_replay_cases.py)
TOPIC_LIQUIDATE = "0xa4946ede45d0c6f06a0f5ce92c9ad3b4751452d2fe0e25010783bcab57a67e41"
TOPIC_ANSWER_UPDATED = "0x0559884fd3a460db3073b7fc896cc77986f16e378210ded43186175bf646fc5f"  # AnswerUpdated(int256,uint256,uint256)
SEL_ID_TO_PARAMS = "0x2c3c9157"   # idToMarketParams(bytes32)
SEL_FACTORY = "0xc45a0155"        # factory()                       Uniswap / Slipstream QuoterV2
SEL_GETPOOL_FEE = "0x1698ee82"    # getPool(address,address,uint24)  UniswapV3Factory
SEL_GETPOOL_TICK = "0x28af8d0b"   # getPool(address,address,int24)   Slipstream CLFactory
SEL_GETPOOL_STABLE = "0x79bc57d5"  # getPool(address,address,bool)   Aerodrome PoolFactory
FLAG_AERO_V2 = 2   # Liquidator.sol (the swap direction is derived on-chain from the token order)
DEFAULT_IN = ["results/11-same-block/deep_recent/deep_liqs.csv", "results/02-base-morpho-deep/deep_liqs.csv"]
OUT = "contracts/test/fixtures/replays.json"


def parse_liquidations(receipt):
    """Every Morpho Liquidate log of a receipt -> list of dicts (EXACT values from the event)."""
    out = []
    logs = [lg for lg in receipt.get("logs", [])
            if lg["address"].lower() == MORPHO and lg["topics"] and lg["topics"][0].lower() == TOPIC_LIQUIDATE]
    for lg in logs:
        w = m.words(lg["data"])   # repaidAssets, repaidShares, seizedAssets, badDebtAssets, badDebtShares
        out.append(dict(id=lg["topics"][1].lower(), borrower=m.addr_from_topic(lg["topics"][3]),
                        caller=m.addr_from_topic(lg["topics"][2]), repaid=w[0], seized=w[2], badDebt=w[3],
                        logIndex=m.ih(lg["logIndex"]), liqsInTx=len(logs)))
    return out


def pre_updates(logs, before_txi):
    """Tx hashes of the Chainlink price updates in the winner's block BEFORE the winner, in block order:
    the fork test runs them first (fork at block - 1 + these = the price the winner saw)."""
    out = []
    for lg in sorted(logs, key=lambda l: (m.ih(l["transactionIndex"]), m.ih(l["logIndex"]))):
        if lg["topics"] and lg["topics"][0].lower() == TOPIC_ANSWER_UPDATED and m.ih(lg["transactionIndex"]) < before_txi:
            h = lg["transactionHash"].lower()
            if h not in out:
                out.append(h)
    return out


def hop_hex(pool, tout, aero):
    """One route hop for Liquidator.sol: pool (20) | flags (1) | tokenOut (20)."""
    return pool[2:].lower() + f"{FLAG_AERO_V2 if aero else 0:02x}" + tout[2:].lower()


def word(v):
    if isinstance(v, bool):
        v = int(v)
    if isinstance(v, str):
        v = int(v, 16)
    return f"{v % (1 << 256):064x}"


def pick(rows, n):
    rows = [r for r in rows if r.get("tx")]
    rows.sort(key=lambda r: -float(r.get("bonus_usd") or 0))
    seen, out = set(), []
    for r in rows:   # one entry per tx: the receipt gives every liquidation in it
        if r["tx"] not in seen:
            seen.add(r["tx"])
            out.append(r)
        if len(out) >= n:
            break
    return out


class Resolver:
    """Venue + hop -> pool address at a block (factory lookups, cached)."""

    def __init__(self, rpc):
        self.rpc, self.factory, self.cache = rpc, {}, {}

    def call(self, to, data, block):
        return self.rpc.call("eth_call", [{"to": to, "data": data}, m.hx(block)])

    def pool(self, venue, tin, tout, param, block):
        key = (venue, tin, tout, str(param))
        if key in self.cache:
            return self.cache[key]
        v = s2.VENUE[venue]
        if v["kind"] == "solidly":
            f, sel = v["factory"], SEL_GETPOOL_STABLE
        else:
            if venue not in self.factory:
                self.factory[venue] = "0x" + self.call(v["quoter"], SEL_FACTORY, block)[-40:]
            f, sel = self.factory[venue], SEL_GETPOOL_FEE if v["kind"] == "v3" else SEL_GETPOOL_TICK
        raw = self.call(f, sel + word(tin) + word(tout) + word(param), block)
        p = "0x" + raw[-40:]
        p = None if int(p, 16) == 0 else p.lower()
        self.cache[key] = p
        return p

    def route_hex(self, route, block):
        out = ""
        for tin, tout, param in route["hops"]:
            p = self.pool(route["venue"], tin, tout, param, block)
            if not p:
                return None
            out += hop_hex(p, tout, s2.VENUE[route["venue"]]["kind"] == "solidly")
        return "0x" + out


def build_cases(rpc, q, res, r, rc, block, pre, nroutes, extra=None):
    """Every Morpho liquidation of one winner's receipt -> fork-test cases (routes resolved at block - 1)."""
    cases = []
    for lq in parse_liquidations(rc):
        raw = rpc.call("eth_call", [{"to": MORPHO, "data": SEL_ID_TO_PARAMS + lq["id"][2:]}, m.hx(block - 1)])
        loan, coll = "0x" + raw[2:66][-40:], "0x" + raw[66:130][-40:]
        routes = s2.discover(q, coll, loan, [(block - 1, lq["seized"])], nroutes)
        hexes = [h for h in (res.route_hex(rt, block - 1) for rt in routes) if h]
        if not hexes:
            print(f"  {r['tx'][:12]} log {lq['logIndex']}: no route resolved, skipped")
            continue
        cases.append(dict(tx=r["tx"], block=block, id=lq["id"], borrower=lq["borrower"], seized=str(lq["seized"]),
                          repaid=str(lq["repaid"]), badDebt=str(lq["badDebt"]),
                          winnerGas=m.ih(rc["gasUsed"]) // lq["liqsInTx"], liqsInTx=lq["liqsInTx"],
                          bonusCents=int(round(float(r.get("bonus_usd") or 0) * 100)), market=r.get("market", ""),
                          routes=hexes, pre=pre, **(extra or {})))
        print(f"  {r['tx'][:12]} block {block} {r.get('market', '')}: seized {lq['seized']} repaid {lq['repaid']}"
              f" · {len(hexes)} routes · {len(pre)} price updates before it in the block")
    return cases


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--liqs", default=next((p for p in DEFAULT_IN if os.path.exists(p)), DEFAULT_IN[0]))
    ap.add_argument("--n", type=int, default=25, help="number of txs (biggest GROSS bonus first)")
    ap.add_argument("--routes", type=int, default=3, help="candidate routes per case (the test picks the best)")
    ap.add_argument("--out", default=OUT)
    ap.add_argument("--rps", type=float, default=10)
    a = ap.parse_args()
    key = os.environ.get("ALCHEMY_KEY")
    if not key and not os.environ.get("BASE_RPC"):
        sys.exit("need ALCHEMY_KEY (archive) or BASE_RPC")
    rpc = m.RPC(os.environ.get("BASE_RPC") or f"https://base-mainnet.g.alchemy.com/v2/{key}", a.rps)
    with open(a.liqs) as fh:
        rows = pick(list(csv.DictReader(fh)), a.n)
    print(f"input {a.liqs}: {len(rows)} txs (biggest GROSS bonus first)")
    q, res = s2.Quoter(rpc), Resolver(rpc)
    cases = []
    for r in rows:
        rc = rpc.call("eth_getTransactionReceipt", [r["tx"]])
        block = m.ih(rc["blockNumber"])
        blogs = rpc.call("eth_getLogs", [{"fromBlock": m.hx(block), "toBlock": m.hx(block), "topics": [TOPIC_ANSWER_UPDATED]}])
        pre = pre_updates(blogs, m.ih(rc["transactionIndex"]))
        cases += build_cases(rpc, q, res, r, rc, block, pre, a.routes)
    os.makedirs(os.path.dirname(a.out), exist_ok=True)
    with open(a.out, "w") as fh:
        json.dump(dict(source=a.liqs, n=len(cases), cases=cases), fh, indent=1)
    print(f"saved {a.out}: {len(cases)} cases ({rpc.calls} RPC calls)")


if __name__ == "__main__":
    main()
