#!/usr/bin/env python3
"""
M4 (F1 + F2) - REALIZED rate arbitrage: how much do bots really make between an exact-rate venue and DEXes?

An exact-rate venue converts at a known on-chain rate, instantly, both ways (flash-loanable):
  ERC-4626 vaults   sDAI, sUSDS, sfrxETH, scrvUSD (deposit / redeem at convertToAssets)   - F1 vault <-> DEX
  Maker LitePSM     USDC <-> DAI 1:1, fee 0 (tin = tout = 0, read on-chain 2026-10-22)    - F2 depeg
  Spark PSM3 (L2)   USDC <-> USDS <-> sUSDS at the rate provider's rate                    - F1 + F2
  (sUSDe left out: redeem has a cooldown -> not flash-loanable, one direction only)

Method (OBSERVED amounts, ESTIMATED USD):
  1 every venue event (Deposit / Withdraw / SellGem / BuyGem / Swap) of the last --days, from HyperSync with
    join_mode JoinAll = the tx AND all its logs (hypersync-net-types query.rs). A tx that comes back with only
    its venue logs (JoinAll not applied) gets its receipt by RPC instead (bounded by --max-receipts)
  2 a tx is an ARB if it also has a DEX swap (the l2_arb_scan swap topics) and the bot's net token flow
    (ERC-20 Transfers in/out of tx.from + tx.to) is worth more than its gas
  3 net flow x DefiLlama price now - gas (+ L1 fee). Ethereum: builder payments in ETH (coinbase transfers)
    are not Transfer logs -> profit is BEFORE them (too high there; see results/01: bots pay 58-82 %)
Output per venue: arbs, profit $/30d, bots, leader share, p10 / median / p90, best-day share (depeg waves).

Venue addresses: read on-chain + the protocols' own sources (Sky dss-lite-psm, spark-address-registry), and
each run checks them again (asset() / gem() / usdc()) before it uses them.
Needs: ENVIO_API_TOKEN (HyperSync), ALCHEMY_KEY (block range, receipts, checks).
Run:   python3 tools/rate_arb_scan.py --chains ethereum,base,arbitrum --days 30
"""
import argparse
import csv
import datetime as dt
import os
import statistics
import sys
import time
from collections import defaultdict

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liq_survey_multi as m  # noqa: E402
import l2_arb_scan as l2  # noqa: E402
import svr_multi as sm  # noqa: E402
from liq_stage1 import HyperSync  # noqa: E402

# topics = keccak of the signatures (pinned in test_rate_arb_scan.py)
T_DEPOSIT = "0xdcbc1c05240f31ff3ad067ef1ee35ce4997762752e3a095284754544f4c709d7"   # Deposit(address,address,uint256,uint256) EIP-4626
T_WITHDRAW = "0xfbde797d201c681b91056529119e0b02407c7bb96a4a2c75c01fc9667232c8db"  # Withdraw(address,address,address,uint256,uint256)
T_SELLGEM = "0xef75f5a47cc9a929968796ceb84f19e7541617b4577f2c228ea95200e1572081"   # SellGem(address,uint256,uint256) dss-lite-psm
T_BUYGEM = "0x085d06ecf4c34b237767a31c0888e121d89546a77f186f1987c6b8715e1a8caa"    # BuyGem(address,uint256,uint256)
T_PSM3_SWAP = "0xdba43ee9916cb156cc32a5d3406e87341e568126a46815294073ba25c9400246"  # Swap(a,a,a,a,u,u,u) spark-psm IPSM3
T_TRANSFER = "0xddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef"   # Transfer(address,address,uint256)
# WETH9 wrap / unwrap emit NO Transfer (smoke test 2026-10-22: a filler unwrapped $13k WETH to pay a user in ETH
# -> looked like a 99.9 % profit). Withdrawal(src) = WETH leaves src, Deposit(dst) = WETH arrives at dst
T_WETH_DEPOSIT = "0xe1fffcc4923d04b559f4d29a8bfc6cda04eb5b0d3c460751c2402c5c5cc9109c"     # Deposit(address,uint256)
T_WETH_WITHDRAWAL = "0x7fcf532c15f0a6db0bd6d0e038bea71d30d808c7d98cb3bf7268a95bf5081b65"  # Withdrawal(address,uint256)
T_UNIX_FILL = "0x78ad7ec0e9f89e74012afa58738b6b661c024cb0fd185ee2f616c0a28924bd66"  # Fill(bytes32,address,address,uint256) UniswapX ReactorEvents.sol
KIND_TOPICS = {"4626": [T_DEPOSIT, T_WITHDRAW], "litepsm": [T_SELLGEM, T_BUYGEM], "psm3": [T_PSM3_SWAP],
               "uniswapx": [T_UNIX_FILL]}   # uniswapx: used by tools/intent_scan.py (same fetch)
# check call per kind (selector, must return a non-zero address): asset() / gem() / usdc()
KIND_CHECK = {"4626": "0x38d52e0f", "litepsm": "0x7bd2bea7", "psm3": "0x3e413bee"}

VENUES = {
    "ethereum": [  # read on-chain 2026-10-22: symbol, asset(), convertToAssets / gem(), tin, tout
        ("sDAI", "0x83f20f44975d03b1b09e64809b757c47f942beea", "4626"),
        ("sUSDS", "0xa3931d71877c0e7a3148cb7eb4463524fec27fbd", "4626"),
        ("sfrxETH", "0xac3e018457b222d93114458476f3e3416abbe38f", "4626"),
        ("scrvUSD", "0x0655977feb2f289a4ab78af67bab0d17aab84367", "4626"),
        ("LitePSM-USDC", "0xf6e72db5454dd049d0788e411b06cfaf16853042", "litepsm"),
    ],
    "base": [("PSM3", "0x1601843c5e9bc251a3272907010afa41fa18347e", "psm3")],      # usdc/usds/susds read on-chain
    "arbitrum": [("PSM3", "0x2b05f8e1cacc6974fd79a673a341fe1f58d27266", "psm3")],  # spark-address-registry Arbitrum.sol
}
OUT_DIR = "results/26-rate-arb"


def topic_addr(t):
    return "0x" + t[-40:].lower() if t else ""


def flows(logs, actors, gross_out=None, weth=None):
    """Net ERC-20 flow per token for the actor set (tx.from + tx.to): + in, - out, internal moves cancel.
    gross_out (dict, optional) collects everything sent OUT per token (before netting).
    weth: the chain's WETH9 - its unwrap (Withdrawal) / wrap (Deposit) by an actor count as out / in."""
    net = defaultdict(int)
    for lg in logs:
        t0, addr = (lg.get("topic0") or "").lower(), (lg.get("address") or "").lower()
        if weth and addr == weth and t0 in (T_WETH_DEPOSIT, T_WETH_WITHDRAWAL) and lg.get("topic1"):
            who = topic_addr(lg["topic1"])
            try:
                v = int(lg.get("data") or "0x0", 16)
            except ValueError:
                continue
            if who in actors:
                if t0 == T_WETH_WITHDRAWAL:
                    net[weth] -= v
                    if gross_out is not None:
                        gross_out[weth] = gross_out.get(weth, 0) + v
                else:
                    net[weth] += v
            continue
        if t0 != T_TRANSFER or not lg.get("topic2"):
            continue
        tok = (lg.get("address") or "").lower()
        src, dst = topic_addr(lg.get("topic1")), topic_addr(lg["topic2"])
        try:
            v = int(lg.get("data") or "0x0", 16)
        except ValueError:
            continue
        if dst in actors and src not in actors:
            net[tok] += v
        elif src in actors and dst not in actors:
            net[tok] -= v
            if gross_out is not None:
                gross_out[tok] = gross_out.get(tok, 0) + v
    return {k: v for k, v in net.items() if v}


def analyse(tx, logs, venue_by_addr, prices, nat_px, weth=None):
    """One tx -> dict(venues, swap, net_usd, gas_usd, profit_usd, priced) or None if it touches no venue."""
    touched = sorted({venue_by_addr[(lg.get("address") or "").lower()] for lg in logs
                      if (lg.get("address") or "").lower() in venue_by_addr})
    if not touched:
        return None
    swap = any((lg.get("topic0") or "").lower() in l2.SWAPS for lg in logs)
    actors = {(tx.get("from") or "").lower(), (tx.get("to") or "").lower()} - {""}
    sent = {}
    net, usd, out_usd, priced = flows(logs, actors, sent, weth), 0.0, 0.0, True
    for tok, v in net.items():
        p = prices.get(tok)
        if not p:
            priced = False
            continue
        usd += v / 10 ** p[1] * p[0]
    for tok, v in sent.items():   # gross value sent out (an arb nets ~0 per token, so the net cannot be the size)
        p = prices.get(tok)
        if p:
            out_usd += v / 10 ** p[1] * p[0]
    # native coin sent with the tx (msg.value) leaves no Transfer log: an ETH -> sDAI user zap would look like pure
    # profit without it (test_native_eth_zap_is_not_an_arb)
    token_usd = usd
    native_in = m.ih(tx.get("value") or 0) / 1e18 * (nat_px or 0.0)
    usd -= native_in
    out_usd += native_in
    gas_wei = m.ih(tx.get("gas_used") or 0) * m.ih(tx.get("effective_gas_price") or 0) + m.ih(tx.get("l1_fee") or 0)
    gas_usd = gas_wei / 1e18 * nat_px if nat_px else 0.0
    return dict(venues=touched, swap=swap, net_usd=usd, gas_usd=gas_usd, profit_usd=usd - gas_usd, priced=priced,
                out_usd=out_usd, token_usd=token_usd, tokens=sorted(net), actors=sorted(actors))


NATIVE_CHECK_EDGE = 0.01   # profit above 1 % of what went out: check native ETH moves (invisible in logs)


def native_delta_usd(rpc, actors, block, nat_px):
    """Native-coin balance change of the actors over the tx's block (archive eth_getBalance at block-1 and block).
    Catches what logs cannot show: ETH paid to a user / builder, ETH from unwrapped WETH, and the gas (paid by
    tx.from). ASSUMED: no other tx of these actors in the same block."""
    d = 0
    for a in actors:
        d += m.ih(rpc.call("eth_getBalance", [a, m.hx(block)])) - m.ih(rpc.call("eth_getBalance", [a, m.hx(block - 1)]))
    return d / 1e18 * (nat_px or 0.0)


def correct_native(r, rpc, block, nat_px):
    """Suspicious edge -> profit = token flow + native balance change (gas inside it). Returns r (updated)."""
    if not (r and r["swap"] and r["priced"] and r["out_usd"] > 0 and r["profit_usd"] > NATIVE_CHECK_EDGE * r["out_usd"]):
        return r
    nd = native_delta_usd(rpc, r["actors"], block, nat_px)
    return dict(r, profit_usd=r["token_usd"] + nd, native_usd=nd, native_checked=True)


MAX_EDGE = 0.05   # an arb sends value out and gets a little more back (smoke test 2026-10-22: real ones 0.001-0.2 %);
                  # more than 5 % = an input we cannot see or a user trade, not an arb (ASSUMED; a depeg wave can
                  # beat it -> the run lists the biggest edges so a human can check)
MAX_SENDERS = 5   # a bot contract is called by its own 1-3 EOAs; a router / aggregator / wallet by many (ASSUMED)


def is_arb(r, min_usd=0.5):
    return (r is not None and r["swap"] and r["priced"] and r["profit_usd"] > min_usd
            and r["out_usd"] > 0 and r["profit_usd"] <= MAX_EDGE * r["out_usd"])


def bot_filter(arbs, txs_by_bot_senders):
    """Drop arbs whose tx.to is not a bot: called by > MAX_SENDERS distinct EOAs over the period (router,
    aggregator: smoke test found the Pendle router) or tx.to == tx.from (EIP-7702 self-batch of a user wallet).
    -> (kept, dropped counts)."""
    kept, drop = [], dict(router=0, self_call=0)
    for a in arbs:
        if a["bot"] == a["eoa"]:
            drop["self_call"] += 1
        elif len(txs_by_bot_senders.get(a["bot"], ())) > MAX_SENDERS:
            drop["router"] += 1
        else:
            kept.append(a)
    return kept, drop


def pct(v, p):
    if not v:
        return 0.0
    v = sorted(v)
    return v[min(len(v) - 1, max(0, int(round(p / 100 * (len(v) - 1)))))]


def summarize(arbs, days):
    """Per venue: count, profit/30d, bots, leader share, p10 / median / p90, best-day share."""
    by = defaultdict(list)
    for a in arbs:
        for v in a["venues"]:
            by[v].append(a)
    out = []
    for v, xs in by.items():
        prof = [x["profit_usd"] for x in xs]
        tot = sum(prof)
        bots, day = defaultdict(float), defaultdict(float)
        for x in xs:
            bots[x["bot"]] += x["profit_usd"]
            day[dt.datetime.fromtimestamp(x["ts"], dt.timezone.utc).strftime("%Y-%m-%d")] += x["profit_usd"]
        out.append(dict(venue=v, arbs=len(xs), profit_30d=round(tot * 30 / max(days, 1e-9)), bots=len(bots),
                        leader=round(max(bots.values()) / tot, 3) if tot > 0 else 0.0,
                        p10=round(pct(prof, 10), 2), median=round(statistics.median(prof), 2), p90=round(pct(prof, 90), 2),
                        best_day=round(max(day.values()) / tot, 3) if tot > 0 else 0.0,
                        top=sorted(bots.items(), key=lambda kv: -kv[1])[:3]))
    return sorted(out, key=lambda r: -r["profit_30d"])


def check_venues(rpc, venues, say):
    ok = []
    for name, addr, kind in venues:
        try:
            w = rpc.call("eth_call", [{"to": addr, "data": KIND_CHECK[kind]}, "latest"])
            good = w and len(w) >= 66 and int(w[-40:], 16) != 0
        except Exception:
            good = False
        say(f"   venue {name:13} {addr} {'ok' if good else 'FAILED the on-chain check -> skipped'}")
        if good:
            ok.append((name, addr, kind))
    return ok


def fetch(hs, venues, start, end):
    """{tx hash: (tx, [logs])} for every tx with a venue event; JoinAll asks for all logs of those txs."""
    q = {"logs": [{"address": [a for _, a, _ in venues], "topics": [sorted({t for _, _, k in venues for t in KIND_TOPICS[k]})]}],
         "join_mode": "JoinAll",
         "field_selection": {"log": ["block_number", "log_index", "transaction_hash", "address", "topic0", "topic1",
                                     "topic2", "topic3", "data"],
                             "transaction": ["hash", "from", "to", "value", "gas_used", "effective_gas_price", "l1_fee", "status"],
                             "block": ["number", "timestamp"]}}
    txs, logs, ts = {}, defaultdict(dict), {}
    for bt in hs.all(q, start, end, "venue txs", min_span=2, skip_failed=True):
        for b in bt.get("blocks") or []:
            ts[m.ih(b["number"])] = m.ih(b.get("timestamp") or 0)
        for t in bt.get("transactions") or []:
            txs[t["hash"].lower()] = t
        for lg in bt.get("logs") or []:
            logs[lg["transaction_hash"].lower()][m.ih(lg["log_index"])] = lg
    out = {}
    for h, ls in logs.items():
        ls = [ls[i] for i in sorted(ls)]
        out[h] = (txs.get(h, {}), ls, ts.get(m.ih(ls[0]["block_number"]), 0))
    return out


def receipt_logs(rc):
    """eth_getTransactionReceipt logs -> the HyperSync log shape analyse() reads."""
    out = []
    for lg in rc.get("logs") or []:
        t = lg.get("topics") or []
        out.append(dict(address=lg["address"], data=lg.get("data"), log_index=lg["logIndex"],
                        block_number=lg["blockNumber"], transaction_hash=lg["transactionHash"],
                        topic0=t[0] if t else None, topic1=t[1] if len(t) > 1 else None,
                        topic2=t[2] if len(t) > 2 else None, topic3=t[3] if len(t) > 3 else None))
    return out


def scan_chain(chain, a, say):
    rpc = m.RPC(m.rpc_url(chain, a.key), a.rps)
    venues = check_venues(rpc, VENUES[chain], say)
    if not venues:
        return None
    latest = m.ih(rpc.call("eth_blockNumber", []))
    now = m.ih(rpc.call("eth_getBlockByNumber", [m.hx(latest), False])["timestamp"])
    start = m.block_at(rpc, now - int(a.days * 86400), 0, latest)
    say(f"[{chain}] blocks {start:,} .. {latest:,} ({a.days:g} days)")
    hs = HyperSync(chain, a.envio_token, rps=a.hs_rps)
    data = fetch(hs, venues, start, latest)
    cov = 1 - getattr(hs, "skipped_blocks", 0) / max(latest - start, 1)
    if cov < 1:
        say(f"[{chain}] ⚠ coverage {100 * cov:.1f} % of the blocks (rest skipped: responses too big) -> $/30d is scaled by 1/coverage")
    venue_by_addr = {addr: name for name, addr, _ in venues}
    # JoinAll check: a tx whose logs are ONLY venue logs was not joined -> receipt by RPC (bounded)
    thin = [h for h, (_, ls, _) in data.items() if all((lg.get("address") or "").lower() in venue_by_addr for lg in ls)]
    say(f"[{chain}] {len(data):,} venue txs; {len(thin):,} without their other logs"
        + (f" -> receipts for {min(len(thin), a.max_receipts):,}" if thin else " (JoinAll worked)"))
    for h in thin[: a.max_receipts]:
        try:
            rc = rpc.call("eth_getTransactionReceipt", [h])
            tx, _, ts = data[h]
            data[h] = (dict(tx, gas_used=rc.get("gasUsed"), effective_gas_price=rc.get("effectiveGasPrice"),
                            l1_fee=rc.get("l1Fee"), status=rc.get("status"), **{"from": rc.get("from"), "to": rc.get("to")}),
                       receipt_logs(rc), ts)
        except Exception as e:
            say(f"   receipt {h[:12]} failed ({str(e)[:50]})")
    toks = {(lg.get("address") or "").lower() for _, ls, _ in data.values() for lg in ls
            if (lg.get("topic0") or "").lower() == T_TRANSFER}
    prices, _ = l2.llama_prices(chain, toks, m.CHAINS[chain][2])
    nat = sm.native_prices({m.CHAINS[chain][2]}).get(m.CHAINS[chain][2])   # DefiLlama, like Stage 1
    arbs, seen, senders, checked = [], 0, defaultdict(set), 0
    for i, (h, (tx, ls, ts)) in enumerate(data.items()):
        if i and i % 5000 == 0:
            say(f"   {i:,} / {len(data):,} txs analysed, {checked:,} native checks so far")
        senders[(tx.get("to") or "").lower()].add((tx.get("from") or "").lower())
        if m.ih(tx.get("status", 1)) != 1:
            continue
        r = analyse(tx, ls, venue_by_addr, prices, nat, l2.WRAPPED_NATIVE.get(chain))
        seen += r is not None
        if checked < a.max_native_checks:
            before = r
            try:
                r = correct_native(r, rpc, m.ih(ls[0]["block_number"]), nat)
            except Exception:
                r = before
            checked += r is not before
        if is_arb(r):
            arbs.append(dict(r, tx=h, ts=ts, bot=(tx.get("to") or "").lower(), eoa=(tx.get("from") or "").lower(),
                             chain=chain))
    arbs, drop = bot_filter(arbs, senders)
    say(f"[{chain}] native ETH checked on {checked:,} suspicious txs (edge > {100 * NATIVE_CHECK_EDGE:.0f} %, archive balances)")
    say(f"[{chain}] {seen:,} txs analysed, {len(arbs):,} arbitrage txs (DEX swap + venue + profit > $0.50 after gas, "
        f"edge <= {100 * MAX_EDGE:.0f} %); not bots, dropped: {drop['router']} router/aggregator, {drop['self_call']} wallet self-calls")
    for x in sorted(arbs, key=lambda x: -x["profit_usd"] / max(x["out_usd"], 1e-9))[:5]:
        say(f"   check by hand (biggest edge): {x['tx']} {100 * x['profit_usd'] / x['out_usd']:.2f} % "
            f"${x['profit_usd']:,.2f} on ${x['out_usd']:,.0f} via {x['bot']}")
    return dict(chain=chain, arbs=arbs, rows=summarize(arbs, a.days * cov), txs=len(data), thin=len(thin))


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--chains", default="ethereum,base,arbitrum")
    ap.add_argument("--days", type=float, default=30)
    ap.add_argument("--max-receipts", type=int, default=3000)
    ap.add_argument("--max-native-checks", type=int, default=3000, help="txs whose native ETH move is read (2 calls / actor)")
    ap.add_argument("--rps", type=float, default=10)
    ap.add_argument("--hs-rps", type=float, default=3)
    ap.add_argument("--key", default=os.environ.get("ALCHEMY_KEY"))
    ap.add_argument("--envio-token", default=os.environ.get("ENVIO_API_TOKEN"))
    ap.add_argument("--out-dir", default=OUT_DIR)
    a = ap.parse_args()
    if not a.envio_token:
        sys.exit("need ENVIO_API_TOKEN")
    m.need_rpcs(a.chains.split(","), a.key)  # any RPC: <CHAIN>_RPC_URL, RPC_PUBLIC_ONLY=1 (publicnode), or ALCHEMY_KEY
    L = []

    def say(s=""):
        print(s, flush=True)
        L.append(s)

    say(f"M4 RATE ARB (realized, last {a.days:g} days) {time.strftime('%Y-%m-%d %H:%M')}")
    allarbs = []
    for c in [x.strip() for x in a.chains.split(",") if x.strip()]:
        if c not in VENUES:
            say(f"[{c}] no venues configured, skipped")
            continue
        try:
            r = scan_chain(c, a, say)
        except Exception as e:   # one chain must not stop the others
            say(f"[{c}] FAILED: {str(e)[:120]}")
            continue
        if not r:
            continue
        allarbs += r["arbs"]
        say(f"\n[{c}] venue            arbs  profit $/30d  bots leader      p10   median       p90  best day")
        for v in r["rows"]:
            flag = " ⚠" if v["best_day"] > 0.5 else ""
            say(f"[{c}] {v['venue']:14} {v['arbs']:6,d} {v['profit_30d']:13,d} {v['bots']:5d} {100 * v['leader']:5.0f}% "
                f"{v['p10']:8,.2f} {v['median']:8,.2f} {v['p90']:9,.2f} {100 * v['best_day']:8.0f}%{flag}")
            for b, usd in v["top"]:
                say(f"[{c}]      top bot {b} ${usd:,.0f}")
        if c == "ethereum":
            say("[ethereum] ⚠ profit is BEFORE builder payments in ETH (coinbase transfers are not Transfer logs)")
    say("\nprofit = net ERC-20 flow of tx.from + tx.to x DefiLlama price now - gas (+ L1 fee)   [OBSERVED amounts, ESTIMATED USD]")
    say("best day = share of the profit made on the single best day (> 50 % = depeg / crash wave, not steady income)")
    os.makedirs(a.out_dir, exist_ok=True)
    with open(os.path.join(a.out_dir, "report.txt"), "w") as fh:
        fh.write("\n".join(L) + "\n")
    with open(os.path.join(a.out_dir, "arbs.csv"), "w", newline="") as fh:
        w = csv.DictWriter(fh, fieldnames=["chain", "tx", "ts", "bot", "venues", "net_usd", "gas_usd", "profit_usd"],
                           extrasaction="ignore")
        w.writeheader()
        w.writerows(dict(x, venues="+".join(x["venues"])) for x in allarbs)
    say(f"saved {a.out_dir}/report.txt + arbs.csv")


if __name__ == "__main__":
    main()
