#!/usr/bin/env python3
"""
R2 - ORACLE CHECK for the top Morpho markets on Base: is each market a SPEED race, an AUCTION, or a PULL oracle?

Why: if a market's price updates are auctioned (Chainlink SVR via Atlas), being fastest does not win anymore -
the highest bid wins and most of the bonus goes to the protocol. If the oracle is PULL (Pyth / RedStone), the
liquidator can push the price itself (possible edge). Build only after knowing which kind each market is.

Per market (top --top by liquidation count over --days):
  1. params       loan, collateral, oracle, LLTV, incentive (Morpho idToMarketParams)        [OBSERVED]
  2. oracle kind  Morpho ChainlinkOracleV2 feeds (BASE/QUOTE_FEED_1/2) -> each feed:
                  pull adapter? (Pyth priceId() / RedStone getDataFeedId() answer)          [OBSERVED]
                  no feeds at all -> CUSTOM oracle, check by hand
  3. updates      every AnswerUpdated of each feed's aggregators (HyperSync) + the tx that made it:
                  transmit()           = normal Chainlink push (OCR2)
                  transmitSecondary()  = Chainlink SVR update (OEV auction, docs.chain.link SVR searcher docs)
                  other selector       = something else (shown)                                  [OBSERVED]
                  median gap, heartbeat (p95 gap), deviation step (p10 of |change| on non-heartbeat
                  updates) -> input for W6.2 oracle anticipation                                [ESTIMATED]
  4. same tx      share of liquidations inside the SAME tx as an oracle update of that market
                  (Atlas bundles update + winning liquidation; pull liquidators do the same)    [OBSERVED]
  5. verdict      PUSH (speed race) / AUCTION signs / PULL (we can push) / CUSTOM (check by hand)

Needs:  ALCHEMY_KEY (eth_call), ENVIO_API_TOKEN (HyperSync).
Run:    python3 tools/market_oracle_check.py                 # top 8 markets, last 30 days
        python3 tools/market_oracle_check.py --days 90 --top 12
Output: results/08-market-checks/ oracle_report.txt, oracle_markets.csv, oracle_feeds.csv
"""
import argparse
import csv
import datetime as dt
import os
import statistics
import sys
from collections import Counter, defaultdict

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liq_survey_multi as m  # noqa: E402
import base_morpho_deep as deep  # noqa: E402  (HyperSync client + market_info, same as study 02)

# keccak-verified (test_market_oracle_check.py::TestSelectors)
SEL_TRANSMIT = "0xb1dc65a4"      # transmit(bytes32[3],bytes,bytes32[],bytes32[],bytes32)          Chainlink OCR2
SEL_SECONDARY = "0xba0cb29e"     # transmitSecondary(bytes32[3],bytes,bytes32[],bytes32[],bytes32) Chainlink SVR
SEL_PYTH_ID = "0x31189334"       # priceId()        Pyth Chainlink-compatible adapter
SEL_REDSTONE_ID = "0xc8337760"   # getDataFeedId()  RedStone Chainlink-compatible adapter
SEL_FORWARD = "0x6fadcf72"       # forward(address,bytes)  Chainlink AuthorizedForwarder: real call is inside
SAME_TX_AUCTION = 0.20           # >= 20% of liquidations bundled with the oracle update -> auction / pull signs
OUT = []


def say(s=""):
    print(s, flush=True)
    OUT.append(s)


# ======================================================================== pure helpers (tested offline)
def inner_call(inp):
    """forward(address to, bytes data) calldata -> data (hex with 0x), or None.
    Layout: selector | to | offset (0x40) | length | data..."""
    h = (inp or "").lower()
    if not h.startswith(SEL_FORWARD) or len(h) < 10 + 64 * 3:
        return None
    body = h[10:]
    off = int(body[64:128], 16) * 2
    if off + 64 > len(body):
        return None
    n = int(body[off:off + 64], 16) * 2
    return "0x" + body[off + 64:off + 64 + n]


def tx_kind(inp):
    """How an oracle update tx was sent, from its input selector (unwraps Chainlink forward())."""
    h = (inp or "").lower()
    via = ""
    if h.startswith(SEL_FORWARD):
        inner = inner_call(h)
        if inner is None:
            return "forward:?"
        h, via = inner, " (via forwarder)"
    sel = h[:10]
    if sel == SEL_TRANSMIT:
        return "transmit" + via
    if sel == SEL_SECONDARY:
        return "transmitSecondary" + via
    return "other:" + (sel or "none") + via


def pctl(xs, p):
    xs = sorted(xs)
    if not xs:
        return None
    return xs[min(len(xs) - 1, int(p / 100 * len(xs)))]


def feed_stats(ups):
    """ups: [(ts, answer, kind)] sorted by time. Returns update statistics.
    heartbeat ~ p95 of gaps (the longest normal wait); deviation step ~ p10 of |relative change| among
    updates that came much sooner than the heartbeat (those are price-triggered)."""
    out = dict(n=len(ups), gap_med=None, heartbeat=None, dev_step=None, kinds=Counter(k for _, _, k in ups))
    if len(ups) < 3:
        return out
    gaps = [b[0] - a[0] for a, b in zip(ups, ups[1:]) if b[0] >= a[0]]
    out["gap_med"] = statistics.median(gaps)
    out["heartbeat"] = pctl(gaps, 95)
    moves = []
    for (t0, a0, _), (t1, a1, _) in zip(ups, ups[1:]):
        if a0 and t1 - t0 < 0.5 * out["heartbeat"]:
            moves.append(abs(a1 / a0 - 1))
    out["dev_step"] = pctl(moves, 10) if moves else None
    return out


def count_kind(kinds, name):
    """Updates of one kind, with or without the ' (via forwarder)' suffix."""
    return sum(v for k, v in kinds.items() if k == name or k.startswith(name + " "))


def same_tx_share(liq_txs, update_txs):
    """Share of liquidation txs that also contain an oracle update of the market."""
    if not liq_txs:
        return None
    return sum(1 for t in liq_txs if t in update_txs) / len(liq_txs)


def verdict(feeds, kinds, same_share):
    """feeds: [dict(kind='push'|'pull-pyth'|'pull-redstone')], kinds: Counter of update tx kinds."""
    if not feeds:
        return "CUSTOM oracle -> check by hand (not a standard Morpho Chainlink oracle)"
    if any(k.startswith("transmitSecondary") for k in kinds):
        return "AUCTION: Chainlink SVR updates seen -> bidding game, most bonus goes to the protocol"
    if any(f["kind"].startswith("pull") for f in feeds):
        return "PULL oracle: a liquidator can push the price itself -> possible edge (verify the adapter)"
    if same_share is not None and same_share >= SAME_TX_AUCTION:
        return "AUCTION signs: liquidations often in the same tx as the oracle update -> check who sends it"
    return "PUSH (Chainlink): speed race after each update -> OK to build; oracle anticipation possible"


# ======================================================================== chain reads
def top_markets(token, start, end, top):
    q = {"logs": [{"address": [deep.MORPHO], "topics": [[deep.T_LIQ]]}],
         "field_selection": {"log": ["topic1", "transaction_hash", "block_number"]}}
    cnt, txs = Counter(), defaultdict(set)
    for bt in deep.hs_all(token, q, start, end, "liquidations"):
        for lg in bt.get("logs") or []:
            mid = lg["topic1"].lower()
            cnt[mid] += 1
            txs[mid].add(lg["transaction_hash"].lower())
    return [mid for mid, _ in cnt.most_common(top)], cnt, txs


def feed_kind(rpc, proxy):
    if deep.call(rpc, proxy, SEL_PYTH_ID) not in (None, "0x"):
        return "pull-pyth"
    if deep.call(rpc, proxy, SEL_REDSTONE_ID) not in (None, "0x"):
        return "pull-redstone"
    return "push"


def probe_oracle(rpc, oracle):
    """For CUSTOM oracles: which standard getters answer (helps reading it by hand)."""
    out = []
    for name, sel in (("price()", deep.SEL["price"]), ("BASE_FEED_1()", deep.SEL["BASE_FEED_1"]),
                      ("BASE_VAULT()", "0xeaa2d7b4"), ("priceId()", SEL_PYTH_ID), ("getDataFeedId()", SEL_REDSTONE_ID)):
        r = deep.call(rpc, oracle, sel)
        out.append(f"{name}={'revert' if r in (None, '0x') else ('0' if int(r, 16) == 0 else 'yes')}")
    return " ".join(out)


def oracle_updates(token, sources, start, end):
    """AnswerUpdated logs of all sources + the input of the tx that emitted them."""
    q = {"logs": [{"address": sorted(sources), "topics": [[deep.T_ANSWER]]}],
         "field_selection": {"log": ["block_number", "log_index", "address", "topic1", "transaction_hash"],
                             "transaction": ["hash", "input"],
                             "block": ["number", "timestamp"]}}
    logs, tx_in, ts = [], {}, {}
    for bt in deep.hs_all(token, q, start, end, "oracle updates"):
        for b in bt.get("blocks") or []:
            ts[m.ih(b["number"])] = m.ih(b.get("timestamp") or 0)
        for t in bt.get("transactions") or []:
            tx_in[t["hash"].lower()] = (t.get("input") or "")[:10 + 64 * 4 + 8]   # enough to unwrap forward()
        for lg in bt.get("logs") or []:
            raw = int(lg["topic1"], 16)
            if raw >= 2 ** 255:
                raw -= 2 ** 256
            logs.append(dict(block=m.ih(lg["block_number"]), log=m.ih(lg["log_index"]), agg=lg["address"].lower(),
                             answer=raw, tx=lg["transaction_hash"].lower()))
    for u in logs:
        u["ts"] = ts.get(u["block"], 0)
        u["kind"] = tx_kind(tx_in.get(u["tx"]))
    logs.sort(key=lambda u: (u["block"], u["log"]))
    return logs


# ======================================================================== report
def fmt_t(s):
    if s is None:
        return "-"
    return f"{s:.0f}s" if s < 120 else (f"{s / 60:.0f}m" if s < 7200 else f"{s / 3600:.1f}h")


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--days", type=float, default=30)
    ap.add_argument("--top", type=int, default=8, help="markets with the most liquidations")
    ap.add_argument("--markets", default="", help="explicit Morpho market ids, comma separated (instead of --top)")
    ap.add_argument("--key", default=os.environ.get("ALCHEMY_KEY"))
    ap.add_argument("--envio-token", default=os.environ.get("ENVIO_API_TOKEN"))
    ap.add_argument("--out-dir", default=os.path.join("results", "08-market-checks"))
    a = ap.parse_args()
    if not a.key or not a.envio_token:
        sys.exit("need ALCHEMY_KEY and ENVIO_API_TOKEN")
    os.makedirs(a.out_dir, exist_ok=True)
    rpc = m.RPC(os.environ.get("BASE_RPC") or f"https://base-mainnet.g.alchemy.com/v2/{a.key}", 10)
    latest = m.ih(rpc.call("eth_blockNumber", []))
    now = m.ih(rpc.call("eth_getBlockByNumber", [m.hx(latest), False])["timestamp"])
    start = m.block_at(rpc, now - int(a.days * 86400), 0, latest)
    say(f"Base last {a.days:g} days: blocks {start:,} .. {latest:,}")

    say("finding the markets with the most liquidations (HyperSync)...")
    ids, counts, liq_txs = top_markets(a.envio_token, start, latest, a.top)
    if a.markets:
        ids = [x.strip().lower() for x in a.markets.split(",") if x.strip()]
    tok = m.Tokens(rpc, "base", None, {})

    markets = []
    for mid in ids:
        info = deep.market_info(rpc, mid)
        sym_l, _ = tok.info(info["loan"])
        sym_c, _ = tok.info(info["coll"])
        for f in info["feeds"]:
            f["kind"] = feed_kind(rpc, f["proxy"])
        mk = dict(id=mid, pair=f"{sym_c}/{sym_l}", info=info)
        if not info["feeds"]:
            mk["probe"] = probe_oracle(rpc, info["oracle"])
        markets.append(mk)

    sources = {s for mk in markets for f in mk["info"]["feeds"] for s in f["sources"]}
    say(f"reading oracle updates of {len(sources)} feed contracts...")
    ups = oracle_updates(a.envio_token, sources, start, latest) if sources else []
    say(f"  {len(ups):,} updates")

    say("\n" + "=" * 100)
    say(f"R2 ORACLE CHECK - top Morpho markets on Base, last {a.days:g} days")
    say("=" * 100)
    mrows, frows = [], []
    for mk in markets:
        info, feeds = mk["info"], mk["info"]["feeds"]
        say(f"\n{mk['pair']:18} liqs {counts.get(mk['id'], 0):5d}   LLTV {100 * info['lltv']:.1f}%   "
            f"incentive {100 * (info['lif'] - 1):.2f}%   oracle {info['oracle']}")
        say(f"   market id {mk['id']}")
        all_kinds, upd_txs = Counter(), set()
        for f in feeds:
            fu = [u for u in ups if u["agg"] in f["sources"]]
            st = feed_stats([(u["ts"], u["answer"], u["kind"]) for u in fu])
            all_kinds += st["kinds"]
            upd_txs |= {u["tx"] for u in fu}
            kinds = ", ".join(f"{k} {v}" for k, v in st["kinds"].most_common())
            dev = "-" if st["dev_step"] is None else f"{100 * st['dev_step']:.2f}%"
            say(f"   feed {f['role']:12} {f['desc'] or '?':16} {f['kind']:13} updates {st['n']:6,}  "
                f"gap med {fmt_t(st['gap_med']):>5}  heartbeat ~{fmt_t(st['heartbeat']):>5}  dev step ~{dev:>6}")
            say(f"        via: {kinds or 'no AnswerUpdated seen (pull adapter / custom / no updates)'}")
            frows.append(dict(market=mk["id"], pair=mk["pair"], role=f["role"], desc=f["desc"], proxy=f["proxy"],
                              aggregator=f["aggregator"], kind=f["kind"], updates=st["n"], gap_med_s=st["gap_med"],
                              heartbeat_s=st["heartbeat"], dev_step=st["dev_step"],
                              transmit=count_kind(st["kinds"], "transmit"),
                              transmit_secondary=count_kind(st["kinds"], "transmitSecondary"),
                              other=sum(v for k, v in st["kinds"].items()
                                        if not k.startswith(("transmit", "transmitSecondary")))))
        if mk.get("probe"):
            say(f"   oracle probe: {mk['probe']}   (read the contract on basescan: {info['oracle']})")
        share = same_tx_share(liq_txs.get(mk["id"], set()), upd_txs)
        v = verdict(feeds, all_kinds, share)
        say(f"   liquidations in the same tx as an oracle update: "
            f"{'-' if share is None else f'{100 * share:.0f}%'}   [OBSERVED]")
        say(f"   VERDICT: {v}")
        mrows.append(dict(market=mk["id"], pair=mk["pair"], liqs=counts.get(mk["id"], 0), lltv=info["lltv"],
                          incentive=info["lif"] - 1, oracle=info["oracle"], feeds=len(feeds),
                          secondary_updates=count_kind(all_kinds, "transmitSecondary"), same_tx_share=share,
                          probe=mk.get("probe", ""), verdict=v))

    say("\nHOW TO READ")
    say("  PUSH      Chainlink pushes the price; bots race to liquidate after it  -> our plan works as designed")
    say("  AUCTION   SVR / bundled updates: the right to liquidate is sold          -> speed alone does not win")
    say("  PULL      price is pushed by whoever liquidates (Pyth / RedStone)       -> we can push it too (edge?)")
    say("  CUSTOM    not a standard Morpho Chainlink oracle                         -> read the oracle contract by hand")
    say("  heartbeat / dev step are ESTIMATED from update history; Chainlink's real settings are off-chain")
    say("  (data.chain.link shows them) -> use them as the trigger for W6.2 oracle anticipation")

    for name, rows in (("oracle_markets.csv", mrows), ("oracle_feeds.csv", frows)):
        if rows:
            with open(os.path.join(a.out_dir, name), "w", newline="") as fh:
                w = csv.DictWriter(fh, fieldnames=list(rows[0].keys()))
                w.writeheader()
                w.writerows(rows)
    with open(os.path.join(a.out_dir, "oracle_report.txt"), "w") as fh:
        fh.write("\n".join(OUT) + "\n")
    say(f"\nsaved in {a.out_dir}/: oracle_report.txt oracle_markets.csv oracle_feeds.csv   "
        f"({dt.datetime.now(dt.timezone.utc):%Y-%m-%d %H:%M} UTC)")


if __name__ == "__main__":
    main()
