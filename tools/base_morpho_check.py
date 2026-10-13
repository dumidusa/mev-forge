#!/usr/bin/env python3
"""
Deep check of Morpho Blue markets on Base before building a liquidation bot.

For each market (default: USDC/cbXRP and USDC/WETH):
  1. market params from chain (LLTV -> real liquidation incentive)              OBSERVED
  2. every liquidation: repaid, seized collateral, REAL bonus in USD             OBSERVED (+current prices)
  3. winners: which bots, how many wins, how much each earned                    OBSERVED
  4. competition cost: transactions sent by known liquidator bots around each
     liquidation (block-1 .. block+2): failed attempts and the gas they burned   OBSERVED (proxy window)
  5. cost to win: gas + L1 data fee of the winning tx                            OBSERVED
  6. can the collateral be sold? DEX quotes at several sizes (KyberSwap)         OBSERVED now
  -> net pool = bonus - winners' costs - losers' costs, and what a new bot could get

Needs: ALCHEMY_KEY (eth_call, block lookup) and ENVIO_API_TOKEN (HyperSync).
Run:   python3 tools/base_morpho_check.py --days 30
"""
import argparse
import json
import os
import statistics
import sys
import time
import urllib.request
from collections import defaultdict
from concurrent.futures import ThreadPoolExecutor

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liq_survey_multi as m  # noqa: E402  (RPC, block search, helpers)

MORPHO = "0xbbbbbbbbbb9cc5e90e3b3af64bdaf62c37eeffcb"
T_LIQ = "0xa4946ede45d0c6f06a0f5ce92c9ad3b4751452d2fe0e25010783bcab57a67e41"
USDC = "0x833589fcd6edb6e08f4c7c32d4f71b54bda02913"
DEFAULT_MARKETS = {
    "0xd4a903dc6d949519060c7707f9604fdc9772c046e05c2e3a8fce0bd7196e4109": "USDC/cbXRP",
    "0x8793cf302b8ffd655ab97bd1c695dbd967807e8367a65cb2f4edaf1380ba1bda": "USDC/WETH",
}
HS = os.environ.get("HYPERSYNC_URL_BASE") or "https://8453.hypersync.xyz/query"


_pace = m.RPC("unused", 3)  # reuse its global rate limiter: max ~3 HyperSync requests/second


def hs_query(token, q):
    req = urllib.request.Request(HS, data=json.dumps(q).encode(),
                                 headers={**m.UA, "Authorization": f"Bearer {token}"})
    for attempt in range(10):
        with _pace.lock:
            wait = _pace.last + _pace.gap - time.time()
            if wait > 0:
                time.sleep(wait)
            _pace.last = time.time()
        try:
            with urllib.request.urlopen(req, timeout=120) as r:
                return json.load(r)
        except urllib.error.HTTPError as e:
            if attempt == 9:
                raise
            ra = e.headers.get("Retry-After") if e.headers else None
            time.sleep(float(ra) if ra and ra.replace(".", "").isdigit() else min(2 ** attempt, 60))
        except Exception:
            if attempt == 9:
                raise
            time.sleep(min(2 ** attempt, 60))


def batches(res):
    d = res.get("data") or []
    return d if isinstance(d, list) else [d]


def tx_cost_wei(t):
    return m.ih(t.get("gas_used") or 0) * m.ih(t.get("effective_gas_price") or 0) + m.ih(t.get("l1_fee") or 0)


# ---------------------------------------------------------------- data collection
def market_params(rpc, mid):
    raw = rpc.call("eth_call", [{"to": MORPHO, "data": "0x2c3c9157" + mid[2:]}, "latest"])
    w = m.words(raw)
    loan, coll = "0x" + f"{w[0]:064x}"[-40:], "0x" + f"{w[1]:064x}"[-40:]
    lltv = w[4] / 1e18
    lif = min(1.15, 1 / (0.3 * lltv + 0.7))  # Morpho Blue liquidation incentive factor
    return loan, coll, lltv, lif


def liquidations(token, ids, start, end):
    out, frm = [], start
    tx_fields = ["hash", "from", "to", "status", "gas_used", "effective_gas_price", "l1_fee", "transaction_index"]
    while frm <= end:
        res = hs_query(token, {
            "from_block": frm, "to_block": end + 1,
            "logs": [{"address": [MORPHO], "topics": [[T_LIQ], list(ids)]}],
            "field_selection": {"log": ["block_number", "transaction_hash", "log_index", "topic1", "topic2", "data"],
                                "transaction": tx_fields}})
        txs = {}
        for bt in batches(res):
            for t in (bt.get("transactions") or []):
                txs[t["hash"].lower()] = t
        for bt in batches(res):
            for lg in (bt.get("logs") or []):
                w = m.words(lg.get("data") or "0x")
                t = txs.get(lg["transaction_hash"].lower(), {})
                out.append(dict(block=m.ih(lg["block_number"]), tx=lg["transaction_hash"].lower(),
                                market=lg["topic1"].lower(), caller=m.addr_from_topic(lg["topic2"]),
                                repaid=w[0] if w else 0, seized=w[2] if len(w) > 2 else 0,
                                bad_debt=w[3] if len(w) > 3 else 0,
                                eoa=(t.get("from") or "").lower(), to=(t.get("to") or "").lower(),
                                cost_wei=tx_cost_wei(t) if t else None, txi=m.ih(t.get("transaction_index") or 0)))
        nxt = res.get("next_block")
        if nxt is None or nxt <= frm:
            break
        frm = nxt
    return out


def attempts_near(token, block, bots):
    """All txs sent to known liquidator bot contracts in [block-1, block+2]."""
    try:
        res = _attempts_query(token, block, bots)
    except Exception as e:
        print(f"  block {block}: attempts not available ({str(e)[:60]})")
        return block, None
    return block, _attempt_rows(res)


def _attempts_query(token, block, bots):
    return hs_query(token, {
        "from_block": block - 1, "to_block": block + 3,
        "transactions": [{"to": sorted(bots)}],
        "field_selection": {"transaction": ["hash", "block_number", "from", "to", "status", "gas_used",
                                            "effective_gas_price", "l1_fee"]}})


def _attempt_rows(res):
    rows = []
    for bt in batches(res):
        for t in (bt.get("transactions") or []):
            rows.append(dict(tx=t["hash"].lower(), to=(t.get("to") or "").lower(),
                             ok=m.ih(t.get("status", 1)) == 1, cost_wei=tx_cost_wei(t)))
    return rows


def kyber_quote(token_in, token_out, amount_in):
    url = (f"https://aggregator-api.kyberswap.com/base/api/v1/routes?tokenIn={token_in}&tokenOut={token_out}"
           f"&amountIn={amount_in}")
    try:
        with urllib.request.urlopen(urllib.request.Request(url, headers={**m.UA, "x-client-id": "liq-check"}),
                                    timeout=20) as r:
            s = json.load(r)["data"]["routeSummary"]
        return float(s.get("amountInUsd") or 0), float(s.get("amountOutUsd") or 0)
    except Exception as e:
        return None, str(e)[:80]


# ---------------------------------------------------------------- analysis (pure, testable)
def analyse(name, liqs, attempts, dec_loan, dec_coll, px_loan, px_coll, eth_px, lif, days):
    won = [l for l in liqs if l["repaid"] > 0]
    by_bot = defaultdict(lambda: [0, 0.0, 0.0])  # wins, bonus usd, cost usd
    total_repaid = total_bonus = total_win_cost = 0.0
    bonus_list = []
    for l in won:
        repaid_usd = l["repaid"] / 10 ** dec_loan * px_loan
        seized_usd = l["seized"] / 10 ** dec_coll * px_coll
        bonus = seized_usd - repaid_usd
        cost = (l["cost_wei"] or 0) / 1e18 * eth_px
        total_repaid += repaid_usd
        total_bonus += bonus
        total_win_cost += cost
        bonus_list.append(bonus)
        b = by_bot[l["caller"]]
        b[0] += 1
        b[1] += bonus
        b[2] += cost
    win_tx = {l["tx"] for l in liqs}
    fails, lose_cost = [], 0.0
    missing = sum(1 for r in attempts.values() if r is None)
    for blk, rows in attempts.items():
        if rows is None:
            continue
        f = [r for r in rows if not r["ok"] and r["tx"] not in win_tx]
        fails.append(len(f))
        lose_cost += sum(r["cost_wei"] for r in f) / 1e18 * eth_px
    scale = 30 / days
    net = total_bonus - total_win_cost - lose_cost
    print(f"\n=== {name} ===")
    print(f"real liquidation incentive (from LLTV): {100 * (lif - 1):.2f}%")
    print(f"liquidations: {len(won)}  ({len(won) / days:.1f}/day) in {len({l['block'] for l in won})} blocks "
          f"and {len({l['tx'] for l in won})} txs   bots that won: {len(by_bot)}")
    print(f"repaid:  ${total_repaid * scale:,.0f} / 30d")
    print(f"BONUS (seized value - repaid, OBSERVED): ${total_bonus * scale:,.0f} / 30d   "
          f"median per liquidation ${statistics.median(bonus_list) if bonus_list else 0:,.2f}")
    print(f"winners' tx costs:   ${total_win_cost * scale:,.0f} / 30d")
    print(f"failed attempts near liquidations: median {statistics.median(fails) if fails else 0:.0f} per event, "
          f"total {sum(fails)}  burned ${lose_cost * scale:,.0f} / 30d   [proxy window]"
          + (f"  ({missing} blocks unavailable)" if missing else ""))
    print(f"NET POOL after all bots' costs: ${net * scale:,.0f} / 30d")
    print("top winners:")
    print(f"  {'bot':44} {'wins':>5} {'share':>6} {'bonus $':>10} {'cost $':>8}")
    for bot, (w, bon, c) in sorted(by_bot.items(), key=lambda x: -x[1][1])[:10]:
        print(f"  {bot:44} {w:5d} {100 * w / max(len(won), 1):5.0f}% {bon * scale:10,.0f} {c * scale:8,.0f}")
    return dict(name=name, bonus=total_bonus * scale, net=net * scale, n=len(won), bots=len(by_bot))


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--days", type=int, default=30)
    ap.add_argument("--markets", default=",".join(DEFAULT_MARKETS), help="comma list of Morpho market ids")
    ap.add_argument("--key", default=os.environ.get("ALCHEMY_KEY"))
    ap.add_argument("--envio-token", default=os.environ.get("ENVIO_API_TOKEN"))
    ap.add_argument("--workers", type=int, default=2)
    ap.add_argument("--eth-usd", type=float)
    a = ap.parse_args()
    if not a.key or not a.envio_token:
        sys.exit("need ALCHEMY_KEY and ENVIO_API_TOKEN")
    ids = [x.strip().lower() for x in a.markets.split(",") if x.strip()]

    rpc = m.RPC(os.environ.get("BASE_RPC") or f"https://base-mainnet.g.alchemy.com/v2/{a.key}", 10)
    latest = m.ih(rpc.call("eth_blockNumber", []))
    now = m.ih(rpc.call("eth_getBlockByNumber", [m.hx(latest), False])["timestamp"])
    start = m.block_at(rpc, now - a.days * 86400, max(latest - 5_000_000, 0), latest)
    print(f"Base blocks {start:,} .. {latest:,} ({a.days} days)")

    params = {mid: market_params(rpc, mid) for mid in ids}
    tokens = {t for p in params.values() for t in p[:2]}
    tok = m.Tokens(rpc, "base", None, {})
    for t in tokens:
        tok.info(t)
    tok.price_batch(sorted(tokens))
    px = m.simple_prices(["ethereum"])
    eth_px = px.get("ethereum") or a.eth_usd
    if not eth_px:
        sys.exit("no ETH price: pass --eth-usd")

    print("reading liquidations via HyperSync...")
    liqs = liquidations(a.envio_token, ids, start, latest)
    print(f"  {len(liqs)} liquidation events")
    bots = {l["to"] for l in liqs if l["to"] and l["to"] != MORPHO} | {l["caller"] for l in liqs if l["caller"] != MORPHO}
    blocks = sorted({l["block"] for l in liqs})
    print(f"  {len(bots)} liquidator contracts; scanning competing attempts around {len(blocks)} blocks...")
    attempts_by_block = {}
    with ThreadPoolExecutor(max_workers=a.workers) as ex:
        for i, (b, rows) in enumerate(ex.map(lambda b: attempts_near(a.envio_token, b, bots), blocks)):
            attempts_by_block[b] = rows
            if i and i % 200 == 0:
                print(f"  attempts {i}/{len(blocks)}")

    results = []
    for mid in ids:
        loan, coll, lltv, lif = params[mid]
        sym_l, dec_l = tok.info(loan)
        sym_c, dec_c = tok.info(coll)
        p_loan = tok.px.get(("base", loan)) or (1.0 if (sym_l or "").upper() in m.STABLE else None)
        p_coll = tok.px.get(("base", coll)) or (eth_px if (sym_c or "").upper() in m.ETHLIKE else None)
        if p_coll is None:  # wrapped assets: use the underlying coin price (CoinGecko id)
            gid = {"CBXRP": "ripple", "CBBTC": "bitcoin", "CBETH": "ethereum", "CBDOGE": "dogecoin",
                   "CBLTC": "litecoin", "CBADA": "cardano", "CBSOL": "solana"}.get((sym_c or "").upper())
            if gid:
                p_coll = m.simple_prices([gid]).get(gid)
                print(f"  {sym_c} price from CoinGecko '{gid}': {p_coll}")
        name = f"{DEFAULT_MARKETS.get(mid, sym_l + '/' + sym_c)}  LLTV {lltv * 100:.1f}%  ({mid[:10]}…)"
        if p_loan is None or p_coll is None or dec_l is None or dec_c is None:
            print(f"\n=== {name} === price/decimals missing for {sym_l}/{sym_c}, skipped")
            continue
        ml = [l for l in liqs if l["market"] == mid]
        mblocks = {l["block"] for l in ml}
        results.append(analyse(name, ml, {b: attempts_by_block.get(b, []) for b in mblocks},
                               dec_l, dec_c, p_loan, p_coll, eth_px, lif, a.days))

        # can the collateral be sold?
        print(f"  selling {sym_c} -> {sym_l} now (KyberSwap):")
        for usd in (250, 1_000, 10_000, 50_000):
            amt = int(usd / p_coll * 10 ** dec_c)
            ins, outs = kyber_quote(coll, loan, amt)
            if ins is None:
                print(f"    ${usd:>7,}: quote failed ({outs})")
            else:
                print(f"    ${usd:>7,}: get ${outs:,.2f}  -> price impact {100 * (1 - outs / ins):.2f}%")
        time.sleep(1)

    if results:
        print("\nSUMMARY (per 30 days)")
        print(f"{'market':60} {'liqs':>5} {'bots':>5} {'bonus $':>10} {'net $':>10}")
        for r in results:
            print(f"{r['name'][:60]:60} {r['n']:5d} {r['bots']:5d} {r['bonus']:10,.0f} {r['net']:10,.0f}")
        print("""
bonus  = seized collateral value - repaid debt, at CURRENT prices          [OBSERVED amounts]
net    = bonus - winners' tx costs - failed attempts by liquidator bots   [attempt window = proxy]
A new bot competes for 'net': its realistic share depends on speed and on how it bids.""")


if __name__ == "__main__":
    main()
