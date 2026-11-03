#!/usr/bin/env python3
"""
I12 profit-door scan: which contract pays the CALLER, and how much? (public RPC, no keys)

A "door" = a public function some contract pays its caller for: harvest / compound fees, reward claims for others,
fee auctions (buy protocol fees cheap), Dutch-auction takes, keeper rewards, liquidations on protocols we do not know.
Big bots know the famous doors (Morpho, Aave, DEX arb). Small unknown doors = fewer bots = our niche (CLAUDE.md §9).

  eth_getBlockReceipts (1 call / block, every log, from / to / gas) ──► per tx, caller set C = {tx.from, tx.to}
      GROSS = Σ tokens IN to C − tokens OUT of C (ERC-20 Transfer logs) x DefiLlama price AT the window
      payer = the address that sent C the most $ (from 0x0 = a mint by that token)
      kind  = DEX arb (>= 2 swap logs: known, study 47) · liquidation (Morpho / Aave events: known, M1) ·
              own funds (LP burn / withdraw / unstake / bridge-in: the caller's own money) ·
              1-swap trade (CEX-DEX / inventory: needs a CEX or capital, RULE 4) ·
              wallet transfer (payer has no code / the caller called the token / a bare 1-2 log payout) ·
              trade (unknown DEX) (the caller also paid the payer: a swap we do not decode) · door?
      native ETH sent in (tx value, from the full block) counts as paid
  group by (kind, payer, the payer's own event) ──► txs · GROSS · NET (− gas + L1) · callers · top caller share
      ⭐ door candidate = kind "door?", >= 3 txs, <= 5 callers (a few bots, not many users)
      users? = almost one caller per tx (users claiming THEIR OWN rewards / withdrawals: not a door for us)

Labels: amounts, gas, callers OBSERVED · USD ESTIMATED (DefiLlama at the window; any unpriced token in a tx -> the tx is
left out) · per day = the window scaled (ESTIMATED).
NOT seen: profit paid in native ETH (internal transfers are not in receipts) · who may call (whitelists) · capital
needed → check every ⭐ by hand before building (docs/DEFI_CONTRACT_GUIDELINES.md).
Run:  python3 tools/door_scan.py --blocks 900 [--end B] [--chain base]     Out: results/48-doors/<dir>/ report doors.csv
"""
import argparse
import csv
import gzip
import os
import pickle
import statistics
import sys
import time
from collections import Counter, defaultdict

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import arb_anatomy as aa  # noqa: E402  (chains, receipts helpers, historical prices)
import l2_arb_scan as la  # noqa: E402
import liq_survey_multi as m  # noqa: E402

# keccak-verified (tools/test_door_scan.py)
T_TRANSFER = "0xddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef"
T_WETH_DEPOSIT = "0xe1fffcc4923d04b559f4d29a8bfc6cda04eb5b0d3c460751c2402c5c5cc9109c"     # Deposit(address,uint256)
T_WETH_WITHDRAWAL = "0x7fcf532c15f0a6db0bd6d0e038bea71d30d808c7d98cb3bf7268a95bf5081b65"  # Withdrawal(address,uint256)
T_MORPHO_LIQ = "0xa4946ede45d0c6f06a0f5ce92c9ad3b4751452d2fe0e25010783bcab57a67e41"
T_AAVE_LIQ = "0xe413a321e8681d831f4dbccbca790d2952b56f977908e45be37335533e005286"
EVENTS = {   # payer events worth a name (others: the short topic)
    "0x8c5be1e5ebec7d5bd14f71427d1e84f3dd0314c0f7b2291e5b200ac8c7c3b925": "Approval",
    T_WETH_DEPOSIT: "Deposit", T_WETH_WITHDRAWAL: "Withdrawal",
    "0xe2403640ba68fed3a2f88b7557551d1993f84b99bb10ff833f0cf8db0c5e0486": "RewardPaid",
    "0x540798df468d7b23d11f156fdb954cb19ad414d150722a7b6d55ba369dea792e": "RewardPaid",
    "0xc9695243a805adb74c91f28311176c65b417e842d5699893cef56d18bfa48cba": "Harvest",
    "0x121c5042302bae5fc561fbc64368f297ca60a880878e1e3a7f7e9380377260bf": "Harvested",
    "0xd8138f8a3f377c5259ca548e70e4c2de94f129f5a11036a15b69513cba2b426a": "Claimed",
    "0x7d231b2ebd30173128e8273949bfd52e30e73bec0687a8129b895d6f18197d38": "Take (Dutch auction)",
    T_AAVE_LIQ: "LiquidationCall", T_MORPHO_LIQ: "Liquidate",
    "0xefefaba5e921573100900a3ad9cf29f222d995fb3b6045797eaea7521bd8d6f0": "FlashLoan",
    "0x6c3d189b7a95ae365285257ef32e0de76bd323317501d6720d92b5a9b8ec2064": "FlashLoan",
    "0xdcbc1c05240f31ff3ad067ef1ee35ce4997762752e3a095284754544f4c709d7": "Deposit (4626)",
    "0xfbde797d201c681b91056529119e0b02407c7bb96a4a2c75c01fc9667232c8db": "Withdraw (4626)",
}
# a tx with any of these = the caller takes back ITS OWN funds (LP burn / collect, vault / lending withdraw, unstake,
# bridge deposit arriving, CCTP mint) -> kind "own funds", never a door (first live run: V3 Burn + Collect looked
# like $9M of "doors" in 1 minute, 2026-11-01)
OWN_FUNDS = {
    "0x0c396cd989a39f4459b5fa1aed6a9a8dcdbc45908acfd67e028cd568da98982c",  # Burn(address,int24,int24,uint128,uint256,uint256) V3 / Slipstream
    "0x70935338e69775456a85ddef226c395fb668b63fa0115f5f20610b388e6ca9c0",  # Collect(address,address,int24,int24,uint128,uint128)
    "0x26f6a048ee9138f2c0ce266f322cb99228e8d619ae2bff30c67f8dcf9d2377b4",  # DecreaseLiquidity(uint256,uint128,uint256,uint256) NPM
    "0x40d0efd1a53d60ecbf40971b9daf7dc90178c3aadc7aab1765632738fa8b8f01",  # Collect(uint256,address,uint256,uint256) NPM
    "0xdccd412f0b1252819cb1fd330b93224ca42612892bb3f4f789976e6d81936496",  # Burn(address,uint256,uint256,address) V2
    "0x5d624aa9c148153ab3446c1b154f660ee7701e549fe9b62dab7171b1c80e6fa2",  # Burn(address,address,uint256,uint256) Aerodrome V2
    "0xf208f4912782fd25c7f114ca3723a2d5dd6f3bcc3ac8db5af63baa85f711d5ec",  # ModifyLiquidity(bytes32,address,int24,int24,int256,bytes32) V4
    "0xfbde797d201c681b91056529119e0b02407c7bb96a4a2c75c01fc9667232c8db",  # Withdraw(address,address,address,uint256,uint256) ERC-4626
    "0x3115d1449a7b732c986cba18244e897a450f61e1bb8d589cd2e69e6c8924f9f7",  # Withdraw(address,address,address,uint256) Aave V3
    "0xa56fc0ad5702ec05ce63666221f796fb62437c32db1aa1aa075fc6484cf58fbf",  # Withdraw(bytes32,address,address,address,uint256,uint256) Morpho
    "0xe80ebd7cc9223d7382aab2e0d1d6155c65651f83d53c8b9b06901d167e321142",  # WithdrawCollateral(bytes32,...) Morpho
    "0x9b1bfa7fa9ee420a16e124f794c35ac9f90472acc99140eb2f6447c714cad8eb",  # Withdraw(address,address,uint256) Compound V3
    "0xd6d480d5b3068db003533b170d67561494d72e3bf9fa40a266471351ebba9e16",  # WithdrawCollateral(address,address,address,uint256) Compound V3
    "0xb0444523268717a02698be47d0803aa7468c00acbed2f8bd93a0459cde61dd89",  # DepositFinalized(...) OP-stack bridge
    "0xd59c65b35445225835c83f50b6ede06a7be047d22e357073e250d9af537518cd",  # ERC20BridgeFinalized(...)
    "0x31b2166ff604fc5672ea5df08a78081d2bc6d746cadce880747f3643d819e83d",  # ETHBridgeFinalized(...)
    "0x1b2a7ff080b8cb6ff436ce0372e399692bbfb6d4ae5766fd8d58a7b8cc6142e6",  # MintAndWithdraw(address,uint256,address) CCTP
    "0x50c55e915134d457debfa58eb6f4342956f8b0616d51a89a3659360178e1ab63",  # MintAndWithdraw(address,uint256,address,uint256) CCTP v2
    "0xe5ce249087ce04f05a957192435400fd97868dba0e6a4b4c049abf8af80dae78",  # PoolBalanceChanged(...) Balancer V2 join / exit
    "0x7084f5476618d8e60b11ef0d7d3f06914655adb8793e28ff7f018d4c76d505d5",  # Withdrawn(address,uint256) staking
    "0x0f5bb82176feb1b5e747e28471aa92156a04d9f3ab9f45f28e2d704232b93f75",  # Unstaked(address,uint256)
    "0xff4494cb68401397847e45d9cf6cb31930677fa2eed0d838e35267e1d7bcec06",  # RemoveLiquidity(address,uint256[],uint256[],uint256,uint256) Curve
    "0x5ad056f2e28a8cec232015406b843668c1e36cda598127ec3b8c59b8c72773a0",  # RemoveLiquidityOne(address,uint256,uint256,uint256) Curve
    "0x6f48129db1f37ccb9cc5dd7e119cb32750cabdf75b48375d730d26ce3659bbe1",  # RemoveLiquidityOne(address,int128,uint256,uint256,uint256) Curve
    # deposits: the receipt token (aToken / vault share / LP token) minted back looks like a gain at DefiLlama prices
    "0x2b627736bca15cd5381dcf80b0bf11fd197d01a037c52b927a881a10fb73ba61",  # Supply(address,address,address,uint256,uint16) Aave V3
    "0x458f5fa412d0f69b08dd84872b0215675cc67bc1d5b6fd93300a1c3878b86196",  # Mint(address,address,uint256,uint256,uint256) aToken
    "0xdcbc1c05240f31ff3ad067ef1ee35ce4997762752e3a095284754544f4c709d7",  # Deposit(address,address,uint256,uint256) ERC-4626
    "0x4c209b5fc8ad50758f13e2e1088ba56a560dff690a1c6fef26394f4c03821c4f",  # Mint(address,uint256,uint256) Uniswap V2 add liquidity
    # loans: borrowed tokens arrive with no outflow but are debt, not profit (weekday run: Morpho Blue "doors")
    "0x570954540bed6b1304a87dfe815a5eda4a648f7097a16240dcd85c9b5fd42a43",  # Borrow(bytes32,address,address,address,uint256,uint256) Morpho
    "0xb3d084820fb1a9decffb176436bd02558d15fac9b0ddfed8c465bc7359d7dce0",  # Borrow(address,address,address,uint256,uint8,uint256,uint16) Aave V3
    "0x13ed6866d4e1ee6da46f845c46d7e54120883d75c5ea9a2dacc1c4ca8984ab80",  # Borrow(address,uint256,uint256,uint256) Compound V2 forks
}
ZERO = "0x" + "0" * 40
# a MINT of these = issuance / bridge-in (Circle, Coinbase), never a reward (run 1: "mint:USDC" = $332k in 30 min)
ISSUED = {"0x833589fcd6edb6e08f4c7c32d4f71b54bda02913",   # USDC (Base)
          "0x60a3e35cc302bfa44cb288bc5a4f316fdb1adb42",   # EURC (Base)
          "0xcbb7c0000ab88b473b1f5afd9ef808440eed33bf",   # cbBTC
          "0xa0b86991c6218b36c1d19d4a2e9eb0ce3606eb48",   # USDC (Ethereum)
          "0xdac17f958d2ee523a2206206994597c13d831ec7",   # USDT (Ethereum)
          "0x4c9edd5852cd905f086c759e8383e09bff1e68b3",   # USDe (Ethereum, Ethena minting)
          "0x6c3ea9036406852006290770bedfcaba0e23a0e8",   # PYUSD (Ethereum)
          "0xaf88d065e77c8cc2239327c5edb3a432268e5831",   # USDC (Arbitrum, native)
          "0xfd086bc7cd5c481dcc9c85ebe478a1c0b69fcbb9",   # USDT0 (Arbitrum)
          "0x0b2c639c533813f4aa9d7837caf62653d097ff85"}   # USDC (Optimism, native)
# block explorer per chain (the report's links; 2026-11-03: was basescan for every chain)
EXPLORER = {"base": "basescan.org", "ethereum": "etherscan.io", "arbitrum": "arbiscan.io",
            "optimism": "optimistic.etherscan.io", "unichain": "uniscan.xyz", "hyperevm": "hyperevmscan.io"}
SEL_NAME, SEL_SYMBOL = "0x06fdde03", "0x95d89b41"    # name(), symbol()


def word_addr(t):
    return ("0x" + t[-40:]).lower() if t else None


def sent_to(logs, callers):
    """addresses the caller set sent tokens to (a payer in this set = a trade with that payer, not a door)"""
    out = set()
    for lg in logs:
        if lg.get("topic0") == T_TRANSFER and lg.get("topic1") and lg.get("topic2") and len(lg.get("data") or "") >= 66:
            frm, to = word_addr(lg["topic1"]), word_addr(lg["topic2"])
            if frm in callers and to not in callers:
                out.add(to)
    return out


def tx_flows(logs, callers):
    """-> (inflow {token: amt}, outflow {token: amt}, paid {(payer, token): amt}).
    Only ERC-20 Transfer logs between the caller set and the outside count. WETH Deposit / Withdrawal (ETH <-> WETH
    with no Transfer) are a swap with native ETH, which receipts cannot see -> ignored (net 0)."""
    inflow, outflow, paid = defaultdict(int), defaultdict(int), defaultdict(int)
    for lg in logs:
        if lg.get("topic0") != T_TRANSFER or not lg.get("topic1") or not lg.get("topic2"):
            continue
        data = lg.get("data") or "0x"
        if len(data) < 66:
            continue                                    # ERC-721 Transfer (id in topic3) or malformed
        frm, to, tok = word_addr(lg["topic1"]), word_addr(lg["topic2"]), lg["address"]
        v = int(data[2:66], 16)
        if to in callers and frm not in callers:
            inflow[tok] += v
            paid[(frm, tok)] += v
        elif frm in callers and to not in callers:
            outflow[tok] += v
    return inflow, outflow, paid


def classify(logs):
    return classify_topics([lg.get("topic0") for lg in logs])


def classify_topics(topics):
    """kind from the tx's event topics (cached per tx, so a rule change needs no new download)"""
    swaps = sum(1 for t in topics if (t or "") in la.SWAPS)
    t0s = set(topics)
    if T_MORPHO_LIQ in t0s or T_AAVE_LIQ in t0s:
        return "liquidation"
    if t0s & OWN_FUNDS:
        return "own funds"
    if swaps >= 2:
        return "DEX arb"
    if swaps == 1:
        return "1-swap trade"     # CEX-DEX arb / inventory trade: a gain only at DefiLlama prices, needs CEX or capital
    return "door?"


def payer_event(logs, payer):
    """the payer's first own event that is not a plain Transfer (the door's 'name')"""
    for lg in logs:
        if lg["address"] == payer and lg.get("topic0") not in (T_TRANSFER, None):
            return EVENTS.get(lg["topic0"], lg["topic0"][:10])
    return "Transfer only"


def value(flows, prices):
    """USD of a {token: amount} map; None if any token has no price"""
    usd = 0.0
    for tok, amt in flows.items():
        p = prices.get(tok)
        if not p:
            return None
        usd += amt / 10 ** p[1] * p[0]
    return usd


def evaluate(tx, prices, native_usd):
    """one candidate tx -> row dict or None (unpriced / no gain)"""
    gin, gout = value(tx["in"], prices), value(tx["out"], prices)
    if gin is None or gout is None:
        return None
    gross = gin - gout
    if gross <= 0.01:
        return None
    best, best_usd = None, -1.0
    for (payer, tok), amt in tx["paid"].items():
        p = prices.get(tok)
        u = amt / 10 ** p[1] * p[0] if p else 0.0
        if u > best_usd:
            best, best_usd = (payer, tok), u
    payer = best[0] if best else ZERO
    kind = tx["kind"]
    if payer == ZERO and best:
        payer = "mint:" + best[1]
        if best[1] in ISSUED:
            kind = "own funds"                     # stablecoin / cbBTC issuance or bridge-in
    if kind == "door?" and tx["to"] in tx["in"]:
        kind = "wallet transfer"                   # the caller called the token itself (transfer / transferFrom)
    if kind == "door?" and payer in tx.get("sent", ()):
        kind = "trade (unknown DEX)"               # the caller paid the payer too: a swap on a venue we do not decode
    ev_name = tx["events"].get(best[0] if best else ZERO, "?")
    if kind == "door?" and ev_name == "Transfer only" and tx.get("n_logs", 99) <= 2:
        kind = "wallet transfer"                   # a bare payout (custody / treasury / payment), no work done
    cost = (tx["gas"] * tx["price"] + tx["l1"]) / 1e18 * native_usd
    return dict(block=tx["block"], tx=tx["hash"], caller=tx["frm"], to=tx["to"], call=f'{tx["to"][:10]}.{tx.get("sel", "0x")}',
                kind=kind, payer=payer,
                event=tx["events"].get(best[0] if best else ZERO, "?"), gross_usd=gross, cost_usd=cost, net_usd=gross - cost)


def doors(rows, scale):
    """group rows by (kind, payer, event) -> stats + hint"""
    by = defaultdict(list)
    for r in rows:
        by[(r["kind"], r["payer"], r["event"])].append(r)
    out = []
    for (kind, payer, ev), rs in by.items():
        g = sum(r["gross_usd"] for r in rs)
        callers = Counter()
        for r in rs:
            callers[r["caller"]] += r["gross_usd"]
        n, nc = len(rs), len(callers)
        # recipients: tx.to. A relayer (few senders) can pay the gas for MANY user wallets (EIP-7702 / smart accounts,
        # tx.to = the user's own account): a door is called by few bots, not paid to a new wallet each time
        # (2026-11-01: 0xf101 = a B3 reward distributor, 18 txs to 18 user accounts via 7 relayers)
        nr = len({r.get("to", "") for r in rs})
        if nc >= max(3, 0.8 * n) or (n >= 3 and nr >= 0.8 * n):
            hint = "users? (own claims)"           # a new sender or a new recipient almost every tx
        elif kind == "door?" and n >= 3 and nc <= 5:
            hint = "⭐ door candidate"
        else:
            hint = ""
        calls = Counter(r.get("call", "") for r in rs)
        out.append(dict(kind=kind, payer=payer, event=ev, txs=n, callers=nc, recipients=nr, gross_usd=g, top_call=calls.most_common(1)[0][0],
                        net_usd=sum(r["net_usd"] for r in rs), gross_day=g * scale,
                        median_usd=statistics.median(r["gross_usd"] for r in rs),
                        top_caller_share=callers.most_common(1)[0][1] / g if g > 0 else 0, hint=hint, name=""))
    return sorted(out, key=lambda d: -d["gross_usd"])


def names(rpc, addrs):
    """name() or symbol() of each address (one multicall); '' if none"""
    out = {}
    real = [a for a in addrs if a.startswith("0x") and len(a) == 42]
    for part in la.chunks(real, 100):
        calls = [(a, s) for a in part for s in (SEL_NAME, SEL_SYMBOL)]
        try:
            res = la.mc_decode(rpc.call("eth_call", [{"to": la.MULTICALL3, "data": la.mc_encode(calls)}, "latest"]))
        except Exception:
            continue
        for i, a in enumerate(part):
            for ok, ret in res[2 * i:2 * i + 2]:
                n = abi_str(ret) if ok else ""
                if n:
                    out[a] = n
                    break
    return out


def abi_str(b):
    try:
        if len(b) >= 96:
            off = int.from_bytes(b[:32], "big")
            ln = int.from_bytes(b[off:off + 32], "big")
            s = b[off + 32:off + 32 + ln].decode("utf-8", "ignore")
        elif len(b) == 32:
            s = b.rstrip(b"\0").decode("utf-8", "ignore")
        else:
            return ""
        return "".join(c for c in s if c.isprintable())[:30]
    except Exception:
        return ""


def collect(rpc, start, end, say, cache, native):
    """receipts -> candidate txs (some Transfer into the caller set, success). Cached on disk."""
    if cache and os.path.exists(cache):
        with gzip.open(cache, "rb") as f:
            say(f"  cache: {cache}")
            return pickle.load(f)
    txs, ts = [], {}
    t0 = time.time()
    for b in range(start, end + 1):
        blk = rpc.call("eth_getBlockByNumber", [hex(b), True])   # full txs: native ETH value + function selector
        ts[b] = aa.hx(blk.get("timestamp"))
        meta = {t["hash"].lower(): (aa.hx(t.get("value")), (t.get("input") or "0x")[:10]) for t in blk.get("transactions") or []}
        for rc in rpc.call("eth_getBlockReceipts", [hex(b)]) or []:
            if aa.hx(rc.get("status")) != 1:
                continue
            frm, to = (rc.get("from") or "").lower(), (rc.get("to") or "").lower()
            callers = {frm, to} - {""}
            logs = [aa.to_log(x) for x in rc.get("logs") or []]
            fin, fout, paid = tx_flows(logs, callers)
            if not fin:
                continue
            val, sel = meta.get(rc["transactionHash"].lower(), (0, "0x"))
            if val:
                fout[native] += val                  # ETH the caller paid in = an outflow (priced as wrapped native)
            ev = {}
            for (payer, _tok) in paid:
                ev[payer] = payer_event(logs, payer)
            topics = [lg.get("topic0") for lg in logs]
            sent = sorted(sent_to(logs, callers))
            txs.append(dict(block=b, hash=rc["transactionHash"].lower(), frm=frm, to=to, kind=classify_topics(topics), sel=sel,
                            topics=sorted({t for t in topics if t}), sent=sent, n_logs=len(logs),
                            gas=aa.hx(rc.get("gasUsed")), price=aa.hx(rc.get("effectiveGasPrice")), l1=aa.hx(rc.get("l1Fee")),
                            **{"in": dict(fin), "out": dict(fout), "paid": dict(paid), "events": ev}))
        if (b - start + 1) % 50 == 0:
            say(f"  {b - start + 1}/{end - start + 1} blocks · {len(txs):,} txs with a token in · {time.time() - t0:.0f} s")
    out = (txs, (ts[start], ts[end]))
    if cache:
        os.makedirs(os.path.dirname(cache), exist_ok=True)
        with gzip.open(cache + ".tmp", "wb") as f:
            pickle.dump(out, f)
        os.replace(cache + ".tmp", cache)
    return out


def merge(dirs, say):
    """which door? payers come back in several windows (a real door repeats; a one-off is noise)"""
    import glob
    names, seen = [], defaultdict(dict)
    for d in dirs:
        for path in sorted(glob.glob(os.path.join(d, "doors_*.csv"))):
            n = os.path.basename(os.path.dirname(path.rstrip("/")))
            names.append(n)
            with open(path) as f:
                for r in csv.DictReader(f):
                    if r["kind"] == "door?":
                        seen[r["payer"]][n] = r
    L = [f"DOOR MERGE · {len(names)} windows: {', '.join(names)}",
         f"{'payer':44s} {'in':>3s} {'≈ $/day per window (order above, ESTIMATED)':44s} txs · callers · ⭐"]
    rows = []
    for payer, per in seen.items():
        g = [float(per[n]["gross_day"]) if n in per else 0.0 for n in names]
        rows.append((len(per), sum(g), payer, per, g))
    for n_in, _, payer, per, g in sorted(rows, key=lambda x: (-x[0], -x[1]))[:25]:
        txs = "/".join(per[n]["txs"] if n in per else "-" for n in names)
        cl = "/".join(per[n]["callers"] if n in per else "-" for n in names)
        stars = sum(1 for r in per.values() if r["hint"].startswith("⭐"))
        L.append(f"{payer:44s} {n_in:3d} {' '.join(f'${x:8,.0f}' for x in g):44s} {txs} · {cl} · {stars}")
    say("\n".join(L))
    return L


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--chain", default="base", choices=sorted(aa.CHAINS))
    ap.add_argument("--rpc", default="")
    ap.add_argument("--blocks", type=int, default=900, help="last N blocks (Base 900 = 30 min)")
    ap.add_argument("--end", type=int, default=0)
    ap.add_argument("--rps", type=float, default=5)
    ap.add_argument("--out-dir", default="results/48-doors/run")
    ap.add_argument("--merge", nargs="*", help="only merge the doors_*.csv of these output dirs (no network)")
    a = ap.parse_args()
    if a.merge is not None:
        merge(a.merge or [a.out_dir], print)
        return
    ch = aa.CHAINS[a.chain]
    rpc = m.RPC(a.rpc or ch["rpc"], a.rps)
    end = a.end or aa.hx(rpc.call("eth_blockNumber", [])) - 2
    start = end - a.blocks + 1
    say = print
    say(f"door scan: {a.chain} blocks {start:,}-{end:,} ({a.blocks} blocks)")
    txs, (ts0, ts1) = collect(rpc, start, end, say, os.path.join(a.out_dir, "_cache", f"{a.chain}_{start}_{end}.pkl.gz"),
                           ch["wrapped"])
    secs = max(ts1 - ts0, 1) * a.blocks / max(a.blocks - 1, 1)
    scale = 86400 / secs
    toks = {t for tx in txs for t in list(tx["in"]) + list(tx["out"])} | {ch["wrapped"]}
    hist = time.time() - ts1 > 3600
    say(f"  {len(txs):,} txs where the caller got a token · pricing {len(toks):,} tokens (DefiLlama {'at the window' if hist else 'now'})")
    prices = aa.llama_hist(a.chain, toks, (ts0 + ts1) / 2) if hist else la.llama_prices(a.chain, toks, "ethereum")[0]
    native = prices.get(ch["wrapped"], (0, 18, "WETH"))[0]
    for tx in txs:                         # re-classify from the cached topics (rules may be newer than the cache)
        if "topics" in tx:
            tx["kind"] = classify_topics(tx["topics"])
    rows = [r for r in (evaluate(tx, prices, native) for tx in txs) if r]
    # a payer with no code = a wallet (payments, exchange withdrawals), not a door: check the door? payers
    pay = sorted({r["payer"] for r in rows if r["kind"] == "door?" and r["payer"].startswith("0x")})
    eoa = set()
    for p_ in pay:
        try:
            code = rpc.call("eth_getCode", [p_, "latest"]) or "0x"
            if code in ("0x", "0x0") or code.lower().startswith("0xef0100"):   # EOA, or an EIP-7702 delegated EOA
                eoa.add(p_)
        except Exception:
            pass
    for r in rows:
        if r["kind"] == "door?" and r["payer"] in eoa:
            r["kind"] = "wallet transfer"
    say(f"  {len(eoa)} of {len(pay)} door? payers are wallets (no code / EIP-7702) -> wallet transfer")
    ds = doors(rows, scale)
    nm = names(rpc, {d["payer"].removeprefix("mint:") for d in ds[:80]})
    for d in ds:
        d["name"] = nm.get(d["payer"].removeprefix("mint:"), "")
    tot = defaultdict(float)
    for r in rows:
        tot[r["kind"]] += r["gross_usd"]
    L = [f"DOOR SCAN · {a.chain} blocks {start:,}-{end:,} ({secs / 60:.0f} min, {time.strftime('%Y-%m-%d %H:%M', time.gmtime(ts0))} UTC) · "
         f"OBSERVED unless marked",
         f"txs where the caller gained > $0.01 (priced): {len(rows):,} · GROSS by kind (per day ESTIMATED x{scale:.0f}): " +
         " · ".join(f"{k} ${v:,.2f} (≈ ${v * scale:,.0f}/day)" for k, v in sorted(tot.items(), key=lambda kv: -kv[1])),
         "⚠ gains paid in native ETH are not seen · a ⭐ must be checked by hand: who may call, capital, how it pays",
         "", f"{'':2s}{'kind':12s} {'payer (name)':44s} {'event':22s} {'txs':>5s} {'callers':>7s} {'GROSS':>9s} {'≈/day':>8s} {'NET':>8s} top caller"]
    for d in [x for x in ds if x["kind"] not in ("own funds", "wallet transfer", "trade (unknown DEX)")][:40]:  # totals only
        star = "⭐" if d["hint"].startswith("⭐") else "  "
        L.append(f"{star}{d['kind']:12s} {(d['payer'][:20] + ' ' + d['name'])[:44]:44s} {d['event'][:22]:22s} {d['txs']:5d} {d['callers']:7d} "
                 f"${d['gross_usd']:8,.2f} ${d['gross_day']:7,.0f} ${d['net_usd']:7,.2f} {100 * d['top_caller_share']:3.0f} %  {d['hint'] if not star.strip() else ''}")
    cand = [d for d in ds if d["hint"].startswith("⭐")]
    cg = sum(d["gross_usd"] for d in cand)
    L.append(f"\n⭐ door candidates: {len(cand)} · GROSS ${cg:,.2f} ≈ ${cg * scale:,.0f}/day all callers (ESTIMATED)")
    for d in cand[:15]:
        L.append(f"  ⭐ https://{EXPLORER.get(a.chain, 'basescan.org')}/address/{d['payer'].removeprefix('mint:')} {d['name']:24s} {d['event']:22s} {d['txs']} txs · {d['callers']} callers · ≈ ${d['gross_day']:,.0f}/day · "
                 f"median ${d['median_usd']:.2f} · top caller {100 * d['top_caller_share']:.0f} % · call {d['top_call']}")
    say("\n".join(L))
    os.makedirs(a.out_dir, exist_ok=True)
    with open(os.path.join(a.out_dir, f"report_{start}.txt"), "w") as f:
        f.write("\n".join(L) + "\n")
    for name, data in ((f"doors_{start}.csv", ds), (f"txs_{start}.csv", rows)):
        with open(os.path.join(a.out_dir, name), "w", newline="") as f:
            w = csv.DictWriter(f, fieldnames=list(data[0].keys()) if data else ["tx"])
            w.writeheader()
            w.writerows(data)
    say(f"out: {a.out_dir}/report_{start}.txt · doors_{start}.csv · txs_{start}.csv")


if __name__ == "__main__":
    main()
