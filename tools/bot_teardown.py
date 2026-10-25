#!/usr/bin/env python3
"""
R22 - BOT TEARDOWN + GAPS for the 3 chosen strategies (M1 liquidations, M3 Base L2 arb, M4 ETH rate arb).
Uses the study files already on disk; only the sampled txs are fetched again (RPC), nothing is re-scanned.

  PART 1  HOW the top bots win - per strategy x chain, the top --bots bots by $, --per-bot txs each
          (half the biggest, half the most recent):
            contract   eth_getCode: EOA / proxy / size / function table (PUSH4..EQ dispatcher) -> flash-loan
                       callbacks + DEX callbacks it can receive (Morpho, Balancer, Aave, Uni V2/V3/V4, Aerodrome,
                       ERC-3156) · verified source (Sourcify, optional network)
            each tx    gas used (per liquidation when batched), gas limit headroom, tx type, block position,
                       priority fee + its rank among the block's txs, route (swap hops, DEX kinds), flash source
                       M1 only: auction class (svr_multi.classify), txs after the block's oracle update,
                       competitors' txs in the same block (sent to any known liquidator) and how many reverted,
                       Morpho: full close or partial (position after the block)
            activity   (needs ENVIO_API_TOKEN) every tx sent to the bot contract in the last --activity-days:
                       txs/day, reverted %, spend $/day, EOAs                                       (OBSERVED)
  PART 2  WHERE nobody plays (gaps):
            G1 M1      blocks a position was ALREADY liquidatable before it was taken (archive eth_call):
                         Aave   Pool.getUserAccountData(user).healthFactor < 1e18                   (EXACT)
                         Morpho borrowed (interest accrued with irm.borrowRateView, Taylor like
                                Morpho) > collateral x price / 1e36 x lltv                         (EXACT)
                       search: gallop back from the block, then bisection -> upper bound if the price
                       bounced in between (ESTIMATED then). Sample = biggest + random small (gaps hide there)
            G2 M3 M4   lag = blocks since the last OTHER swap on the arb's pools (0 = backrun in the same
                       block; many blocks = nobody was watching that pool)                         (ESTIMATED)
            niches     offline: markets / pools / venues where none of the top bots of that chain play
  YOU      what we copy, what we beat, compared with our own numbers (fork replays, docs/ROADMAP.md W4.7)

Inputs (newest file wins; flags override):
  M1  results/04-stage1-lending/**/liqs.csv (+ results/25-strategies/svr_multi.csv, results/30-triggers/triggers.csv)
  M3  results/25-strategies/l2-arb/base_*/arbs.csv, else results/06-l2-arbitrage/base_*/arbs.csv
  M4  results/26-rate-arb/ethereum/arbs.csv, else results/26-rate-arb/arbs.csv
Needs: ALCHEMY_KEY (RPC_<CHAIN> overrides a chain's URL); ENVIO_API_TOKEN optional (activity).
Run:   python3 tools/bot_teardown.py               (python3 tools/bot_teardown.py --quick = small sample)
Out:   results/31-teardown/ report.txt bots.csv txs.csv contracts.csv gaps_m1.csv gaps_arb.csv
"""
import argparse
import csv
import glob
import json
import os
import random
import statistics
import sys
import threading
import time
import urllib.request
from collections import Counter, defaultdict
from concurrent.futures import ThreadPoolExecutor

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import liq_survey_multi as m  # noqa: E402
import liq_stage1 as s1  # noqa: E402
import l2_arb_scan as l2  # noqa: E402
import svr_check as svr  # noqa: E402
import svr_multi as sm  # noqa: E402
import trigger_scan as ts  # noqa: E402

OUT_DIR = "results/31-teardown"

# ---------------------------------------------------------------- topics / selectors (keccak, pinned in test_bot_teardown.py)
T_FLASH = {
    "0xc76f1b4fe4396ac07a9fa55a415d4ca430e72651d37d3401f3bed7cb13fc4f12": "morpho",    # FlashLoan(address,address,uint256)
    "0x0d7d75e01ab95780d3cd1c8ec0dd6c2ce19e3a20427eec8bf53283b6fb8e95f0": "balancer",  # FlashLoan(address,address,uint256,uint256)
    "0xefefaba5e921573100900a3ad9cf29f222d995fb3b6045797eaea7521bd8d6f0": "aave",      # FlashLoan(a,a,a,u256,u8,u256,u16)
    "0xbdbdb71d7860376ba52b25a5028beea23581364a40522f6bcfb86bb1f2dca633": "univ3",     # Flash(a,a,u256,u256,u256,u256)
}
T_ORACLE = [m.T_ANSWER, svr.TOPIC_SECONDARY, sm.T_PYTH_UPDATE]   # AnswerUpdated · SecondaryRoundIdUpdated · PriceFeedUpdate
SEL_MORPHO_LIQ = "0xd8eabcb8"       # liquidate((address,address,address,address,uint256),address,uint256,uint256,bytes)
SEL_AAVE_LIQ = "0x00a718a9"         # liquidationCall(address,address,address,uint256,bool)
SEL_ACCOUNT = "0xbf92857c"          # getUserAccountData(address)  (Aave V3 Pool)
SEL_MARKET = "0x5c60e39a"           # market(bytes32)              (Morpho Blue)
SEL_POSITION = "0x93c52062"         # position(bytes32,address)    (Morpho Blue)
SEL_RATE_VIEW = "0x8c00bf6b"        # borrowRateView((a,a,a,a,u256),(u128 x6))  (Morpho IRM)
SEL_TS = "0x0f28c97d"               # getCurrentBlockTimestamp()   (Multicall3)
# function table entries worth naming (what the contract can RECEIVE = how it gets capital / which DEX it calls)
KNOWN_SEL = {
    "0x31f57072": "onMorphoFlashLoan", "0xcf7ea196": "onMorphoLiquidate", "0x05b4591c": "onMorphoRepay",
    "0xf04f2707": "receiveFlashLoan (Balancer V2)", "0x1b11d0ff": "executeOperation (Aave simple)",
    "0x920f5c84": "executeOperation (Aave multi)", "0x23e30c8b": "onFlashLoan (ERC-3156: Maker flash mint)",
    "0xe9cbafb0": "uniswapV3FlashCallback", "0xfa461e33": "uniswapV3SwapCallback", "0x23a69e75": "pancakeV3SwapCallback",
    "0x2c8958f6": "algebraSwapCallback", "0x10d1e85c": "uniswapV2Call", "0x9a7bff79": "hook (Aerodrome V2 flash)",
    "0x91dd7346": "unlockCallback (Uniswap V4 / Balancer V3)", "0xd8eabcb8": "liquidate (Morpho ABI)",
    "0x00a718a9": "liquidationCall (Aave ABI)", "0xac9650d8": "multicall(bytes[])",
}
CAPITAL = {"onMorphoFlashLoan": "morpho flash", "onMorphoLiquidate": "morpho callback", "receiveFlashLoan (Balancer V2)": "balancer flash",
           "executeOperation (Aave simple)": "aave flash", "executeOperation (Aave multi)": "aave flash",
           "onFlashLoan (ERC-3156: Maker flash mint)": "erc3156 flash", "uniswapV3FlashCallback": "univ3 flash",
           "uniswapV2Call": "v2 flash swap", "hook (Aerodrome V2 flash)": "aero flash swap",
           "unlockCallback (Uniswap V4 / Balancer V3)": "v4/bal3 unlock"}
V4_POOL_MANAGER = {"base": "0x498581ff718922c3f8e6a244956af099b2652b2b",        # Uniswap v4 deployments docs
                   "ethereum": "0x000000000004444c5dc75cb358380d2e3de08a90",
                   "arbitrum": "0x360e68faccca8ca495c1b759fd9eee466db9fb32"}
BAL2_VAULT = "0xba12222222228d8ba445958a75a0704d566bf2c8"   # same on every chain
EIP1967_SLOT = "0x360894a13ba1a3210667c828492db98dca3e2076cc3735a920a3ca505d382bbc"   # keccak("eip1967.proxy.implementation") - 1
WAD, ORACLE_SCALE, VIRTUAL_SHARES, VIRTUAL_ASSETS = 10 ** 18, 10 ** 36, 10 ** 6, 1   # Morpho Blue ConstantsLib / SharesMathLib

# our own numbers (OBSERVED on the fork, docs/ROADMAP.md W3.3 / W3.5 / W4.7)
OUR_GAS_SINGLE = (575_000, 709_000)
M1_CHAINS = "base,hyperevm,avalanche,ethereum"
OPEN_BUCKETS = ((0, "0 (same block)"), (1, "1"), (5, "2-5"), (50, "6-50"), (10 ** 9, "> 50"))
LOGS_SPAN = 10   # blocks per eth_getLogs (Alchemy free tier limit)
LAG_BUCKETS = ((0, "0 (backrun)"), (1, "1"), (5, "2-5"), (10 ** 9, "> 5"))


# ================================================================ pure logic (offline-tested)
def opcodes(code_hex):
    """[(pc, op, push_arg_hex)] of EVM bytecode (PUSH data skipped, not decoded as ops)."""
    b = bytes.fromhex(code_hex[2:] if code_hex.startswith("0x") else code_hex)
    out, i = [], 0
    while i < len(b):
        op = b[i]
        n = op - 0x5f if 0x60 <= op <= 0x7f else 0
        out.append((i, op, b[i + 1:i + 1 + n].hex()))
        i += 1 + n
    return out


def dispatch_selectors(code_hex):
    """Function selectors of a Solidity / Vyper dispatcher: PUSH4 sel followed by EQ (directly or after one DUP).
    Hand-written bots (Huff, jump tables) have none -> empty set (itself a sign of a tuned bot)."""
    ops = opcodes(code_hex)
    out = set()
    for i, (_, op, arg) in enumerate(ops):
        if op != 0x63:
            continue
        nxt = [o[1] for o in ops[i + 1:i + 3]]
        if nxt[:1] == [0x14] or (len(nxt) == 2 and 0x80 <= nxt[0] <= 0x8f and nxt[1] == 0x14):
            out.add("0x" + arg)
    return out


def proxy_target(code_hex):
    """('7702' | '1167', implementation) for an EIP-7702 delegation or an EIP-1167 minimal proxy, else None."""
    c = (code_hex or "").lower().replace("0x", "")
    if c.startswith("ef0100") and len(c) == 46:
        return "7702", "0x" + c[6:46]
    if c.startswith("363d3d373d3d3d363d73") and len(c) >= 20 + 40:
        return "1167", "0x" + c[20:60]
    if EIP1967_SLOT[2:] in c and "f4" in c:   # slot constant pushed + DELEGATECALL somewhere: implementation in storage
        return "1967", None
    return None


def norm_log(lg):
    """RPC log -> the HyperSync field names l2_arb_scan uses (topic0..topic3)."""
    t = lg.get("topics") or []
    return dict(address=(lg.get("address") or "").lower(), data=lg.get("data") or "0x",
                **{f"topic{i}": (t[i].lower() if i < len(t) else None) for i in range(4)})


def tx_route(logs):
    """From a receipt's logs: swap hops, distinct pools, DEX kinds, flash-loan sources, liquidation count."""
    hops, pools, kinds, flash, liqs = 0, [], set(), set(), 0
    for lg in sorted(logs, key=lambda x: m.ih(x.get("logIndex") or 0)):
        t0 = ((lg.get("topics") or [""])[0] or "").lower()
        if t0 in l2.SWAPS:
            hops += 1
            kinds.add(l2.SWAPS[t0])
            k = l2.pool_key(norm_log(lg))
            if k not in pools:
                pools.append(k)
        elif t0 in T_FLASH:
            flash.add(T_FLASH[t0])
        if t0 in sm.LIQ_TOPICS:
            liqs += 1
    return dict(hops=hops, pools=pools, kinds=sorted(kinds), flash=sorted(flash), liqs=liqs)


def own_update(logs):
    """True if an oracle update log comes before the first liquidation log in the same tx."""
    for lg in sorted(logs, key=lambda x: m.ih(x.get("logIndex") or 0)):
        t0 = ((lg.get("topics") or [""])[0] or "").lower()
        if t0 in sm.LIQ_TOPICS:
            return False
        if t0 in T_ORACLE:
            return True
    return False


def prio_per_gas(tx, base_fee):
    """Priority fee per gas a tx paid (wei): EIP-1559 min(tip cap, fee cap - base fee), legacy gasPrice - base fee."""
    if tx.get("maxPriorityFeePerGas") is not None:
        return max(min(m.ih(tx["maxPriorityFeePerGas"]), m.ih(tx.get("maxFeePerGas") or 0) - base_fee), 0)
    return max(m.ih(tx.get("gasPrice") or 0) - base_fee, 0)


def fee_rank(mine, others):
    """Share of the block's other txs that paid a LOWER priority fee per gas (1.0 = top of the block)."""
    others = list(others)
    return sum(1 for o in others if o < mine) / len(others) if others else None


FEE_PCTS = [25, 50, 75, 90, 99]


def rank_from_pcts(mine, values):
    """Fee rank from eth_feeHistory reward percentiles (gas-weighted, FEE_PCTS): the highest percentile the tx
    beats (0.99 = above the block's p99). ESTIMATED, a lower bound between the points."""
    r = 0.0
    for p, v in zip(FEE_PCTS, values):
        if mine > v:
            r = p / 100
    return r


def w_taylor(x, n):
    """Morpho MathLib.wTaylorCompounded: e^(x n) - 1 in WAD, 3 Taylor terms, floor division like Solidity."""
    first = x * n
    second = first * first // (2 * WAD)
    third = second * first // (3 * WAD)
    return first + second + third


def morpho_liquidatable(collateral, borrow_shares, price, lltv, t_borrow_assets, t_borrow_shares,
                        rate=0, elapsed=0):
    """Morpho Blue _isHealthy negated, with the interest accrual liquidate() runs first (EXACT uint math)."""
    if borrow_shares == 0:
        return False
    if rate and elapsed > 0:
        t_borrow_assets += t_borrow_assets * w_taylor(rate, elapsed) // WAD
    num = borrow_shares * (t_borrow_assets + VIRTUAL_ASSETS)
    den = t_borrow_shares + VIRTUAL_SHARES
    borrowed = -(-num // den)                                   # toAssetsUp (mulDivUp)
    max_borrow = (collateral * price // ORACLE_SCALE) * lltv // WAD   # mulDivDown then wMulDown
    return borrowed > max_borrow


def find_open(probe, blk, max_back):
    """How many blocks before `blk` the position was ALREADY liquidatable (end-of-block state).
    probe(b) -> True liquidatable / False healthy / None unknown. Returns (blocks, exact, probes):
    blocks = 0 when healthy at blk-1 (taken in the block that made it liquidatable); exact False = it was
    still liquidatable at max_back (blocks = max_back = a lower bound) or a probe failed (blocks = None)."""
    n = [0]

    def p(b):
        n[0] += 1
        return probe(b)

    first = p(blk - 1)
    if first is None:
        return None, False, n[0]
    if not first:
        return 0, True, n[0]
    liq, k, healthy = blk - 1, 1, None
    while healthy is None:
        k = min(k * 2, max_back)
        r = p(blk - k)
        if r is None:
            return None, False, n[0]
        if r:
            liq = blk - k
            if k >= max_back:
                return max_back, False, n[0]
        else:
            healthy = blk - k
    h, lq = healthy, liq
    while lq - h > 1:
        mid = (h + lq) // 2
        r = p(mid)
        if r is None:
            break
        if r:
            lq = mid
        else:
            h = mid
    return blk - lq, True, n[0]


def lag_blocks(arb_block, arb_txi, arb_tx, logs):
    """Blocks since the last swap by ANOTHER tx on the same pools before the arb (0 = same block = backrun).
    None = no other swap in the fetched range (lag > range)."""
    best = None
    for lg in logs:
        if (lg.get("transactionHash") or "").lower() == arb_tx:
            continue
        b, i = m.ih(lg["blockNumber"]), m.ih(lg.get("transactionIndex") or 0)
        if (b, i) >= (arb_block, arb_txi):
            continue
        if best is None or (b, i) > best:
            best = (b, i)
    return None if best is None else arb_block - best[0]


def bucket(v, buckets):
    if v is None:
        return "unknown"
    for lim, name in buckets:
        if v <= lim:
            return name
    return buckets[-1][1]


def pick_sample(rows, n, usd_key, ts_key="ts"):
    """Half the biggest by $, half the most recent (no duplicates), at most n."""
    if len(rows) <= n:
        return list(rows)
    big = sorted(rows, key=lambda r: -r[usd_key])[: n - n // 2]
    seen = {id(r) for r in big}
    recent = [r for r in sorted(rows, key=lambda r: -r.get(ts_key, 0)) if id(r) not in seen][: n // 2]
    return big + recent


def gap_sample(rows, n_big, n_small, seed=7):
    """G1: the n_big biggest + n_small random others (small positions are where ignored liquidations hide)."""
    ranked = sorted(rows, key=lambda r: -r["bonus_usd"])
    big, rest = ranked[:n_big], ranked[n_big:]
    return big + random.Random(seed).sample(rest, min(n_small, len(rest)))


def med(xs):
    xs = [x for x in xs if x is not None]
    return statistics.median(xs) if xs else None


def pctl(xs, q):
    xs = sorted(x for x in xs if x is not None)
    return xs[min(len(xs) - 1, int(q * len(xs)))] if xs else None


def share(rows, pred):
    rows = list(rows)
    return sum(1 for r in rows if pred(r)) / len(rows) if rows else None


def top_bots(rows, n, bot_key, usd_key):
    by = defaultdict(float)
    for r in rows:
        by[(r.get(bot_key) or "?").lower()] += r[usd_key]
    tot = sum(v for v in by.values() if v > 0) or 1.0
    ranked = sorted(by.items(), key=lambda kv: -kv[1])
    return [(b, v, v / tot) for b, v in ranked[:n] if v > 0], tot


def niches(rows, group_key, bot_key, usd_key, top_set, min_usd):
    """Groups (market / pool / venue) with real $ where NONE of the chain's top bots took anything."""
    g = defaultdict(lambda: [0.0, 0, set()])
    for r in rows:
        for k in group_key(r):
            x = g[k]
            x[0] += r[usd_key]
            x[1] += 1
            x[2].add((r.get(bot_key) or "?").lower())
    out = [(k, usd, n, len(bs)) for k, (usd, n, bs) in g.items() if usd >= min_usd and not (bs & top_set)]
    return sorted(out, key=lambda x: -x[1])


# ================================================================ inputs
def newest(patterns):
    for pat in patterns:
        hits = sorted(glob.glob(pat, recursive=True), key=os.path.getmtime)
        if hits:
            return hits[-1]
    return None


def load_csv(path):
    with open(path) as fh:
        return list(csv.DictReader(fh))


def load_m1(liq_glob, chains):
    paths = glob.glob(liq_glob, recursive=True)
    rows = [r for r in sm.load_liqs(paths) if r["chain"] in chains] if paths else []
    cls = {}
    for p, col in (("results/25-strategies/svr_multi.csv", "cls"), ("results/30-triggers/triggers.csv", "trigger")):
        if os.path.exists(p):
            for r in load_csv(p):
                cls.setdefault((r.get("chain"), (r.get("tx") or "").lower()), {})[col] = r.get(col)
    for r in rows:
        c = cls.get((r["chain"], r["tx"].lower()), {})
        r["auction"] = c.get("cls") or ""
        r["trigger"] = c.get("trigger") or ""
        r["bot"] = (r.get("bot") or "").lower()
    return rows, len(paths)


def load_arbs(path, chain):
    rows = []
    for r in load_csv(path):
        if r.get("chain") and r["chain"] != chain:
            continue
        usd = sm.num(r.get("net_usd"), None)
        if usd is None or not r.get("tx"):
            continue
        rows.append(dict(r, usd=usd, ts=int(sm.num(r.get("ts"))), bot=(r.get("bot") or "").lower(),
                         tx=r["tx"].lower(), pools=(r.get("pools") or "").split()))
    return rows


# ================================================================ RPC side
class Chain:
    """One chain's RPC + caches. Every helper returns None on failure (a study never stops for one tx)."""

    def __init__(self, name, key, rps):
        url = os.environ.get(f"RPC_{name.upper()}") or (
            f"https://{m.CHAINS[name][0]}.g.alchemy.com/v2/{key}" if key and name in m.CHAINS else None)
        self.name, self.rpc = name, (m.RPC(url, rps) if url else None)
        self.blocks, self.codes, self.params, self.no_topic_logs, self.errors = {}, {}, {}, False, Counter()

    def call(self, method, params, retries=4):
        if not self.rpc:
            return None
        try:
            return self.rpc.call(method, params, retries=retries)
        except Exception as e:
            self.errors[f"{method}: {str(e)[:60]}"] += 1
            return None

    def block(self, b, full=True):
        k = (b, full)
        if k not in self.blocks:
            if len(self.blocks) > 3000:
                self.blocks.clear()
            self.blocks[k] = self.call("eth_getBlockByNumber", [m.hx(b), full])
        return self.blocks[k]

    def oracle_txis(self, b):
        """Tx indexes of the block's oracle updates {topic: [txi]}; None if the RPC refuses topic-only logs."""
        if self.no_topic_logs:
            return None
        try:
            logs = self.rpc.call("eth_getLogs", [{"fromBlock": m.hx(b), "toBlock": m.hx(b), "topics": [T_ORACLE]}],
                                 retries=3) or []
        except Exception:
            self.no_topic_logs = True
            return None
        out = defaultdict(list)
        for lg in logs:
            out[lg["topics"][0].lower()].append(m.ih(lg["transactionIndex"]))
        return out

    def code(self, addr):
        if addr not in self.codes:
            self.codes[addr] = self.call("eth_getCode", [addr, "latest"])
        return self.codes[addr]

    def eth_call(self, to, data, blk):
        raw = self.call("eth_call", [{"to": to, "data": data}, m.hx(blk) if isinstance(blk, int) else blk], retries=3)
        return raw if raw and raw != "0x" else None


def native_usd(chains):
    ids = {m.CHAINS[c][2] for c in chains if c in m.CHAINS}
    px = sm.native_prices(ids)
    return {c: px.get(m.CHAINS[c][2]) for c in chains if c in m.CHAINS}


# ---------------------------------------------------------------- contracts
def sourcify_verified(chain, addr):
    cid = m.CHAIN_ID.get(chain)
    if not cid:
        return None
    try:
        req = urllib.request.Request(f"https://sourcify.dev/server/v2/contract/{cid}/{addr}", headers=m.UA)
        with urllib.request.urlopen(req, timeout=8) as r:
            return bool((json.load(r) or {}).get("match"))
    except urllib.error.HTTPError as e:
        return False if e.code == 404 else None
    except Exception:
        return None


def contract_info(ch, addr, check_source):
    code = ch.code(addr)
    info = dict(chain=ch.name, bot=addr, kind="?", size=0, impl="", selectors=0, named="", capital="", verified="")
    if code is None:
        return info
    if code in ("0x", ""):
        info["kind"] = "EOA (calls the protocol directly)"
        return info
    px = proxy_target(code)
    if px:
        impl = px[1]
        if impl is None:   # EIP-1967: read the implementation slot
            w = ch.call("eth_getStorageAt", [addr, EIP1967_SLOT, "latest"])
            impl = s1.word_addr(int(w, 16)) if w and int(w, 16) else None
        info["kind"], info["impl"] = f"proxy {px[0]}", impl or ""
        code = (ch.code(impl) if impl else None) or "0x"
    else:
        info["kind"] = "contract"
    info["size"] = (len(code) - 2) // 2
    sels = dispatch_selectors(code) if len(code) > 2 else set()
    info["selectors"] = len(sels)
    named = sorted(KNOWN_SEL[s] for s in sels if s in KNOWN_SEL)
    info["named"] = "; ".join(named)
    info["capital"] = ", ".join(sorted({CAPITAL[n] for n in named if n in CAPITAL}))
    if not sels and info["size"] > 0:
        info["kind"] += " (custom dispatch: no Solidity function table = hand-tuned)"
    if check_source:
        v = sourcify_verified(ch.name, info["impl"] or addr)
        info["verified"] = "-" if v is None else ("yes" if v else "no")
    return info


# ---------------------------------------------------------------- one tx
def tx_facts(ch, txh, known_liq, m1, morpho_borrower=None):
    """Everything PART 1 measures for one winning tx (None if the RPC has no receipt)."""
    rc = ch.call("eth_getTransactionReceipt", [txh])
    if not rc:
        return None
    tx = ch.call("eth_getTransactionByHash", [txh]) or {}
    b, txi = m.ih(rc["blockNumber"]), m.ih(rc["transactionIndex"])
    # M1 needs every tx of the block (competitors); arbs only the fee percentiles (a Base block is ~2 MB in full)
    blk = ch.block(b, m1) or {}
    base_fee = m.ih(blk.get("baseFeePerGas") or 0)
    route = tx_route(rc.get("logs") or [])
    gas = m.ih(rc.get("gasUsed") or 0)
    mine = prio_per_gas(tx, base_fee) if tx else None
    btx = [t for t in (blk.get("transactions") or []) if isinstance(t, dict)]
    if m1:
        rank = fee_rank(mine, [prio_per_gas(t, base_fee) for t in btx if (t.get("hash") or "").lower() != txh]) \
            if mine is not None else None
    else:
        fh = ch.call("eth_feeHistory", [1, m.hx(b), FEE_PCTS], retries=3) or {}
        rew = (fh.get("reward") or [[]])[0]
        rank = rank_from_pcts(mine, [m.ih(x) for x in rew]) if mine is not None and len(rew) == len(FEE_PCTS) else None
        if rank is None and mine is not None:   # feeHistory refused (2026-10-25: Alchemy, old blocks) -> full block
            full = ch.block(b, True) or {}
            rank = fee_rank(mine, [prio_per_gas(t, base_fee) for t in (full.get("transactions") or [])
                                   if isinstance(t, dict) and (t.get("hash") or "").lower() != txh])
    f = dict(chain=ch.name, tx=txh, block=b, txi=txi, n_block=len(btx) or len(blk.get("transactions") or []), gas=gas,
             gas_limit=m.ih(tx.get("gas") or 0), type=m.ih(tx.get("type") or 0),
             prio_gwei=(mine / 1e9 if mine is not None else None), fee_rank=rank,
             hops=route["hops"], pools=len(route["pools"]), dex="+".join(route["kinds"]) or "-",
             flash="+".join(route["flash"]) or "-", liqs=route["liqs"], from_=(tx.get("from") or "").lower(),
             fee_wei=gas * m.ih(rc.get("effectiveGasPrice") or 0) + m.ih(rc.get("l1Fee") or 0),
             top3=txi <= 2)
    f["gas_per_liq"] = gas / route["liqs"] if route["liqs"] else None
    if not m1:
        return f
    upd = ch.oracle_txis(b)
    f["auction"] = sm.classify(rc, (upd or {}).get(svr.TOPIC_SECONDARY, []), tx.get("input") or "")
    own = own_update(rc.get("logs") or [])
    before = sorted(i for v in (upd or {}).values() for i in v if i < txi)
    # 0 = the price update is INSIDE the winner's own tx (SVR / pull) · n = n txs after the block's update · -1 = none
    f["after_update"] = 0 if own else ((txi - before[-1]) if before else (None if upd is None else -1))
    comp = [t for t in btx if (t.get("hash") or "").lower() != txh and (
        (t.get("to") or "").lower() in known_liq or (t.get("input") or "")[:10] in (SEL_MORPHO_LIQ, SEL_AAVE_LIQ))]
    f["competitors"], f["comp_reverted"] = len(comp), 0
    for t in comp[:8]:
        r = ch.call("eth_getTransactionReceipt", [t["hash"]])
        if r and m.ih(r.get("status") or 1) != 1:
            f["comp_reverted"] += 1
    f["full_close"] = None
    if morpho_borrower:
        venue, borrower = morpho_borrower
        mid = ts.morpho_market_id(rc, venue, borrower)
        raw = ch.eth_call(venue, SEL_POSITION + mid[2:] + s1.w32(borrower), b) if mid else None
        w = m.words(raw) if raw else []
        f["full_close"] = (w[1] == 0) if len(w) >= 3 else None
    return f


# ---------------------------------------------------------------- G1 probes
def aave_probe(ch, pool, user):
    def probe(b):
        raw = ch.eth_call(pool, SEL_ACCOUNT + s1.w32(user), b)
        w = m.words(raw) if raw else []
        return (w[5] < WAD) if len(w) >= 6 else None
    return probe


def morpho_params(ch, venue, mid):
    k = (venue, mid)
    if k not in ch.params:
        raw = ch.eth_call(venue, s1.SEL["idToMarketParams"] + mid[2:], "latest")
        w = m.words(raw) if raw else []
        ch.params[k] = w if len(w) >= 5 else None
    return ch.params[k]


def morpho_probe(ch, venue, mid, user):
    p = morpho_params(ch, venue, mid)
    if not p:
        return None
    oracle, irm, lltv = s1.word_addr(p[2]), s1.word_addr(p[3]), p[4]
    calls = [(venue, SEL_MARKET + mid[2:]), (venue, SEL_POSITION + mid[2:] + s1.w32(user)),
             (oracle, s1.SEL["price"]), (l2.MULTICALL3, SEL_TS)]
    data = l2.mc_encode(calls)

    def probe(b):
        raw = ch.eth_call(l2.MULTICALL3, data, b)
        try:
            res = l2.mc_decode(raw) if raw else None
        except Exception:
            res = None
        if not res or len(res) != 4 or not all(ok for ok, _ in res):
            return None
        mk = m.words("0x" + res[0][1].hex())
        pos = m.words("0x" + res[1][1].hex())
        price, now = int.from_bytes(res[2][1][:32], "big"), int.from_bytes(res[3][1][:32], "big")
        if len(mk) < 6 or len(pos) < 3:
            return None
        rate, elapsed = 0, now - mk[4]
        if elapsed > 0 and int(irm, 16) != 0 and pos[1] > 0:
            rv = ch.eth_call(irm, SEL_RATE_VIEW + "".join(s1.w32(x) for x in p[:5]) + "".join(s1.w32(x) for x in mk[:6]), b)
            if rv is None:
                return None
            rate = m.words(rv)[0]
        return morpho_liquidatable(pos[2], pos[1], price, lltv, mk[2], mk[3], rate, elapsed)
    return probe


def chain_block_time(ch):
    head = ch.block(m.ih(ch.call("eth_blockNumber", []) or "0x0"), False) or {}
    n = m.ih(head.get("number") or 0)
    old = ch.block(n - 10_000, False) if n > 10_000 else None
    if not head or not old:
        return None, n
    return (m.ih(head["timestamp"]) - m.ih(old["timestamp"])) / 10_000, n


# ================================================================ studies
def study_m1(chains, rows, a, say, nat):
    """PART 1 + G1 for liquidations. Returns (bot rows, tx rows, contract rows, gap rows)."""
    bots_out, txs_out, cons_out, gaps_out = [], [], [], []
    for c in chains:
        rs = [r for r in rows if r["chain"] == c]
        if not rs:
            say(f"[M1 {c}] no Stage 1 rows - skipped")
            continue
        ch = Chain(c, a.key, a.rps)
        if not ch.rpc:
            say(f"[M1 {c}] no RPC (ALCHEMY_KEY / RPC_{c.upper()}) - skipped")
            continue
        top, tot = top_bots(rs, a.bots, "bot", "bonus_usd")
        known = {(r.get("bot") or "").lower() for r in rs} | {(r.get("to") or "").lower() for r in rs}
        days = max(1.0, (max(r["ts"] for r in rs) - min(r["ts"] for r in rs)) / 86400)
        say(f"[M1 {c}] {len(rs)} liqs, {len(top)} top bots, {len(known)} known liquidator addresses, {days:.0f} days")
        jobs = []
        for b, usd, sh in top:
            mine = [r for r in rs if r["bot"] == b]
            per_tx = {}
            for r in mine:
                per_tx.setdefault(r["tx"].lower(), r)
            for r in pick_sample(list(per_tx.values()), a.per_bot, "bonus_usd"):
                mb = (r["venue"].lower(), (r.get("borrower") or "").lower()) if r.get("protocol") == "morpho" else None
                jobs.append((b, r, mb))
        if a.no_part1:
            jobs = []
        say(f"[M1 {c}] PART 1: {len(jobs)} winning txs to read")
        facts = run_jobs(lambda j: tx_facts(ch, j[1]["tx"].lower(), known, True, j[2]), jobs, a.workers, say, f"M1 {c} txs")
        for (b, r, _), f in zip(jobs, facts):
            if f:
                f.update(strategy="M1", bot=b, usd=r["bonus_usd"], protocol=r.get("protocol"), pair=r.get("pair"))
                txs_out.append(f)
        for b, usd, sh in top:
            mine = [r for r in rs if r["bot"] == b]
            ft = [f for f in txs_out if f["strategy"] == "M1" and f["chain"] == c and f["bot"] == b]
            info = {} if a.no_part1 else contract_info(ch, b, a.check_source)
            cons_out.append(dict(info, strategy="M1"))
            bots_out.append(bot_row("M1", c, b, usd * 30 / days, sh, mine, ft, info, nat.get(c), "bonus_usd"))
        # G1: blocks open
        cand = [] if a.no_g1 else [r for r in rs if r.get("protocol") in ("morpho", "aave") and r.get("borrower")]
        bt, _ = chain_block_time(ch)
        if not cand or not bt:
            say(f"[M1 {c}] G1 skipped ({'no Morpho/Aave rows' if not cand else 'no block time'})")
            continue
        max_back = max(10, int(a.gap_max_hours * 3600 / bt))
        sample = gap_sample(cand, a.gap_big, a.gap_small)
        say(f"[M1 {c}] G1: {len(sample)} liquidations, how long were they open? (block {bt:.2f} s, max {max_back:,} blocks back)")
        g = run_jobs(lambda r: open_one(ch, r, max_back), sample, a.workers, say, f"M1 {c} gaps")
        for r, res in zip(sample, g):
            blocks, exact, probes = res if res else (None, False, 0)
            gaps_out.append(dict(chain=c, protocol=r.get("protocol"), pair=r.get("pair"), tx=r["tx"], block=r.get("block"),
                                 bot=r["bot"], top_bot=r["bot"] in {x[0] for x in top}, bonus_usd=round(r["bonus_usd"], 2),
                                 gas_usd=sm.sm_num(r.get("gas_usd")),
                                 auction=r.get("auction"), trigger=r.get("trigger"), open_blocks=blocks,
                                 open_s=round(blocks * bt) if blocks is not None else None, exact=exact, probes=probes))
        if ch.errors:
            say(f"[M1 {c}] RPC errors: " + "; ".join(f"{k} x{v}" for k, v in ch.errors.most_common(3)))
    return bots_out, txs_out, cons_out, gaps_out


def open_one(ch, r, max_back):
    blk = int(sm.num(r.get("block")))
    if not blk:
        return None
    user = (r.get("borrower") or "").lower()
    if r["protocol"] == "aave":
        probe = aave_probe(ch, r["venue"].lower(), user)
    else:
        rc = ch.call("eth_getTransactionReceipt", [r["tx"]])
        mid = ts.morpho_market_id(rc, r["venue"].lower(), user) if rc else None
        probe = morpho_probe(ch, r["venue"].lower(), mid, user) if mid else None
    if not probe:
        return None
    return find_open(probe, blk, max_back)


def study_arb(tag, chain, rows, a, say, nat):
    """PART 1 + G2 for an arb strategy (M3 Base, M4 Ethereum)."""
    bots_out, txs_out, cons_out, gaps_out = [], [], [], []
    ch = Chain(chain, a.key, a.rps)
    if not ch.rpc:
        say(f"[{tag} {chain}] no RPC - skipped")
        return bots_out, txs_out, cons_out, gaps_out
    top, tot = top_bots(rows, a.bots, "bot", "usd")
    days = max(1 / 24, (max(r["ts"] for r in rows) - min(r["ts"] for r in rows)) / 86400) if rows else 1
    say(f"[{tag} {chain}] {len(rows)} arbs, {len(top)} top bots, {days:.1f} days of data")
    jobs = [(b, r) for b, _, _ in top for r in pick_sample([x for x in rows if x["bot"] == b], a.per_bot, "usd")]
    if a.no_part1:
        jobs = []
    say(f"[{tag} {chain}] PART 1: {len(jobs)} winning txs to read")
    facts = run_jobs(lambda j: tx_facts(ch, j[1]["tx"], set(), False), jobs, a.workers, say, f"{tag} txs")
    by_tx = {}
    for (b, r), f in zip(jobs, facts):
        if f:
            f.update(strategy=tag, bot=b, usd=r["usd"], protocol=r.get("venues") or r.get("cls") or "", pair=r.get("syms") or "")
            txs_out.append(f)
            by_tx[r["tx"]] = f
    for b, usd, sh in top:
        mine = [r for r in rows if r["bot"] == b]
        ft = [f for f in txs_out if f["bot"] == b]
        info = {} if a.no_part1 else contract_info(ch, b, a.check_source)
        cons_out.append(dict(info, strategy=tag))
        bots_out.append(bot_row(tag, chain, b, usd * 30 / days, sh, mine, ft, info, nat.get(chain), "usd"))
    # G2 lag: arbs of ALL bots (gaps are where the small ones win), stratified: top bots' + random others
    topset = {b for b, _, _ in top}
    others = [r for r in rows if r["bot"] not in topset]
    rnd = random.Random(11)
    sample = rnd.sample(others, min(a.gap_arbs // 2, len(others)))
    sample += rnd.sample([r for r in rows if r["bot"] in topset], min(a.gap_arbs - len(sample), len(rows) - len(others)))
    say(f"[{tag} {chain}] G2: lag of {len(sample)} arbs (last other swap on the same pools, up to {a.lag_max} blocks back)")
    res = run_jobs(lambda r: lag_one(ch, chain, r, by_tx, a.lag_max), sample, a.workers, say, f"{tag} lag")
    for r, lag in zip(sample, res):
        gaps_out.append(dict(strategy=tag, chain=chain, tx=r["tx"], bot=r["bot"], top_bot=r["bot"] in topset,
                             usd=round(r["usd"], 2), cls=r.get("cls") or r.get("venues") or "",
                             syms=r.get("syms") or (r.get("venues") or "").replace("+", ","),
                             lag=lag[0] if lag else None, pools=" ".join((lag[1] if lag else r["pools"])[:3])))
    if ch.errors:
        say(f"[{tag} {chain}] RPC errors: " + "; ".join(f"{k} x{v}" for k, v in ch.errors.most_common(3)))
    return bots_out, txs_out, cons_out, gaps_out


def lag_one(ch, chain, r, by_tx, lag_max):
    """(lag, pools) of one arb; the pools come from arbs.csv (M3) or its receipt (M4)."""
    pools, blk, txi = r["pools"], int(sm.num(r.get("block"))), int(sm.num(r.get("txi"), -1))
    if not pools or not blk or txi < 0:
        rc = ch.call("eth_getTransactionReceipt", [r["tx"]])
        if not rc:
            return None
        pools, blk, txi = tx_route(rc.get("logs") or [])["pools"], m.ih(rc["blockNumber"]), m.ih(rc["transactionIndex"])
    if not pools:
        return None
    flts = []
    for k in pools[:3]:
        if k.startswith("v4:"):
            if chain in V4_POOL_MANAGER:
                flts.append({"address": V4_POOL_MANAGER[chain], "topics": [l2.T_V4_SWAP, k[3:]]})
        elif k.startswith("bal2:"):
            flts.append({"address": BAL2_VAULT, "topics": [l2.T_BAL2_SWAP, k[5:]]})
        else:
            flts.append({"address": k, "topics": [sorted(l2.SWAPS)]})
    if not flts:
        return None
    # Alchemy free tier: eth_getLogs over at most LOGS_SPAN blocks (2026-10-25 run: -32600 on 30) -> walk back
    logs, hi = [], blk
    while hi > blk - lag_max:
        lo = max(hi - LOGS_SPAN + 1, blk - lag_max)
        for flt in flts:
            got = ch.call("eth_getLogs", [dict(flt, fromBlock=m.hx(lo), toBlock=m.hx(hi))], retries=3)
            if got is None:
                return None
            logs += got
        lag = lag_blocks(blk, txi, r["tx"], logs)
        if lag is not None:
            return lag, pools
        hi = lo - 1
    return None, pools


def run_jobs(fn, jobs, workers, say, label):
    out, done, t0, last = [None] * len(jobs), [0], time.time(), [time.time()]

    def one(i):
        try:
            out[i] = fn(jobs[i])
        except Exception as e:  # one bad tx never stops the study
            out[i] = None
            if done[0] < 3:
                say(f"    {label}: item failed ({str(e)[:80]})")
        done[0] += 1
        if time.time() - last[0] > 15:
            last[0] = time.time()
            say(f"    {label}: {done[0]}/{len(jobs)}  ({(time.time() - t0) / 60:.1f} min)")

    with ThreadPoolExecutor(max_workers=max(1, workers)) as ex:
        list(ex.map(one, range(len(jobs))))
    return out


def bot_row(tag, chain, b, usd30, sh, rows, ft, info, nat_px, usd_key):
    ok = [f for f in ft if f]
    eoas = {(r.get("eoa") or "").lower() for r in rows if r.get("eoa")} | {f["from_"] for f in ok if f.get("from_")}
    fee_usd = [f["fee_wei"] / 1e18 * nat_px for f in ok] if nat_px else []
    usd = [f["usd"] for f in ok]
    row = dict(strategy=tag, chain=chain, bot=b, usd_30d=round(usd30, 0), share=round(sh, 3), wins=len(rows),
               sampled=len(ok), eoas=len(eoas), kind=info.get("kind"), size=info.get("size"), capital=info.get("capital"),
               med_usd=med(r[usd_key] for r in rows), gas=med(f["gas"] for f in ok),
               gas_per_liq=med(f.get("gas_per_liq") for f in ok), gas_headroom=med(f["gas_limit"] / f["gas"] for f in ok if f["gas"]),
               txi=med(f["txi"] for f in ok), top3=share(ok, lambda f: f["top3"]),
               prio_gwei=med(f["prio_gwei"] for f in ok), fee_rank=med(f["fee_rank"] for f in ok),
               fee_of_profit=med(fu / u for fu, u in zip(fee_usd, usd) if u > 0) if fee_usd else None,
               hops=med(f["hops"] for f in ok), no_swap=share(ok, lambda f: f["hops"] == 0),
               dex=Counter(f["dex"] for f in ok).most_common(1)[0][0] if ok else "-",
               flash=Counter(f["flash"] for f in ok).most_common(1)[0][0] if ok else "-",
               types=",".join(f"{k}:{v}" for k, v in sorted(Counter(f["type"] for f in ok).items())))
    if tag == "M1":
        row.update(auction=share(ok, lambda f: f.get("auction") in sm.AUCTION),
                   pull=share(ok, lambda f: f.get("auction") == "PULL_SELF"),
                   after_update=med(f["after_update"] for f in ok if f.get("after_update") not in (None, -1)),
                   own_update=share([f for f in ok if f.get("after_update") is not None], lambda f: f["after_update"] == 0),
                   upd_in_block=share([f for f in ok if f.get("after_update") is not None], lambda f: f["after_update"] > 0),
                   competitors=med(f.get("competitors") for f in ok), comp_reverted=sum(f.get("comp_reverted") or 0 for f in ok),
                   full_close=share([f for f in ok if f.get("full_close") is not None], lambda f: f["full_close"]),
                   batched=share(ok, lambda f: (f.get("liqs") or 0) > 1))
    return row


# ---------------------------------------------------------------- activity (HyperSync, optional)
def activity(chain, bots, days, token, rpc_ch, nat_px, say, max_min=10):
    """Every tx sent to each bot contract in the last `days`: txs/day, reverted share, spend $/day, EOAs.
    Stops after max_min minutes (Base spam bots: millions of txs); the rates then use the blocks covered."""
    if not token or not bots:
        return {}
    bt, head = chain_block_time(rpc_ch)
    if not bt or not head:
        return {}
    start = int(head - days * 86400 / bt)
    hs = s1.HyperSync(chain, token)
    q = {"transactions": [{"to": sorted(bots)}],
         "field_selection": {"transaction": ["hash", "from", "to", "status", "gas_used", "effective_gas_price", "l1_fee",
                                             "block_number"]}}
    out = defaultdict(lambda: dict(txs=0, failed=0, wei=0, eoas=set()))
    st = dict(top=start, err=None, stop=False)

    def work():   # daemon thread: a HARD time cap even when HyperSync only retries / skips (2026-10-24 smoke test)
        try:
            for bt_ in hs.all(q, start, head, f"{chain} bot activity", min_span=5, skip_failed=True):
                if st["stop"]:
                    return
                for t in bt_.get("transactions") or []:
                    st["top"] = max(st["top"], m.ih(t.get("block_number") or 0))
                    b = (t.get("to") or "").lower()
                    if b not in bots:
                        continue
                    x = out[b]
                    x["txs"] += 1
                    x["failed"] += 1 if m.ih(t.get("status", 1)) != 1 else 0
                    x["wei"] += m.ih(t.get("gas_used") or 0) * m.ih(t.get("effective_gas_price") or 0) + m.ih(t.get("l1_fee") or 0)
                    x["eoas"].add((t.get("from") or "").lower())
        except BaseException as e:  # HyperSync down / auth (sys.exit) must not kill the report
            st["err"] = str(e)[:80] or type(e).__name__

    th = threading.Thread(target=work, daemon=True)
    th.start()
    th.join(max_min * 60)
    st["stop"] = True
    top = st["top"]
    if th.is_alive():
        say(f"   {chain} activity: time cap {max_min:g} min reached at {100 * (top - start) / max(head - start, 1):.0f}% "
            "of the window - rates use the part covered")
    elif st["err"]:
        say(f"   ⚠ {chain} activity not measured ({st['err']})")
        return {}
    done = not th.is_alive()
    if not done and top <= start:
        say(f"   ⚠ {chain} activity: no data within the time cap")
        return {}
    out = {k: dict(x, eoas=set(x["eoas"])) for k, x in list(out.items())}   # snapshot (the thread may still run)
    for b in bots:   # finished = a bot with no tx really sent 0 txs
        out.setdefault(b, dict(txs=0, failed=0, wei=0, eoas=set()))
    covered = days if done else max(days * (top - start) / max(head - start, 1), 1 / 24)
    return {b: dict(txs_day=x["txs"] / covered, failed=x["failed"] / x["txs"] if x["txs"] else None,
                    spend_day=(x["wei"] / 1e18 * nat_px / covered) if nat_px else None, eoas_seen=len(x["eoas"]))
            for b, x in out.items()}


# ================================================================ report
def f_pct(x):
    return "-" if x is None else f"{100 * x:.0f}%"


def f_num(x, fmt="{:,.0f}"):
    return "-" if x is None else fmt.format(x)


def short(a):
    return a[:6] + "…" + a[-4:] if a and len(a) > 12 else (a or "?")


def report(bots, txs, cons, g1, g2, rows_m1, rows_arb, a):
    L = [f"R22 BOT TEARDOWN + GAPS  {time.strftime('%Y-%m-%d %H:%M')}  ({a.bots} top bots x {a.per_bot} txs each)",
         "amounts / gas / positions OBSERVED · $ ESTIMATED (DefiLlama, native price now) · our numbers = fork replays", ""]
    L.append("PART 1 - HOW THE TOP BOTS WIN")
    for (tag, c), grp in group_by(bots, lambda r: (r["strategy"], r["chain"])):
        if not any(r["sampled"] for r in grp):
            continue   # --no-part1
        L.append(f"\n[{tag} {c}]")
        L.append(f"  {'bot':13} {'$/30d':>8} {'share':>5} {'wins':>5} {'EOAs':>4} {'gas':>8} {'gas/liq':>8} {'txi':>4} "
                 f"{'prio gwei':>9} {'fee rank':>8} {'fee/$':>6} {'hops':>4} {'noswap':>6}  capital / route")
        for r in grp:
            L.append(f"  {short(r['bot']):13} {f_num(r['usd_30d']):>8} {f_pct(r['share']):>5} {r['wins']:5d} {r['eoas']:4d} "
                     f"{f_num(r['gas']):>8} {f_num(r['gas_per_liq']):>8} {f_num(r['txi']):>4} {f_num(r['prio_gwei'], '{:.4f}'):>9} "
                     f"{f_pct(r['fee_rank']):>8} {f_pct(r['fee_of_profit']):>6} {f_num(r['hops'], '{:.0f}'):>4} {f_pct(r['no_swap']):>6}  "
                     f"{r['capital'] or r['flash']} · {r['dex']}")
            L.append(f"  {'':13} {r['kind']}, {f_num(r['size'])} bytes · tx types {r['types']} · gas limit x{f_num(r['gas_headroom'], '{:.1f}')}"
                     + (f" · txs/day {f_num(r.get('txs_day'), '{:,.0f}')}, reverted {f_pct(r.get('failed'))}, "
                        f"spend ${f_num(r.get('spend_day'), '{:,.0f}')}/day" if r.get("txs_day") is not None else ""))
            if tag == "M1":
                L.append(f"  {'':13} auction {f_pct(r['auction'])} · pull {f_pct(r['pull'])} · price update in its OWN tx "
                         f"{f_pct(r['own_update'])}, earlier in the block {f_pct(r['upd_in_block'])} (median txs after it "
                         f"{f_num(r['after_update'], '{:.0f}')}) · competitors/block "
                         f"{f_num(r['competitors'], '{:.0f}')} ({r['comp_reverted']} reverted) · full close {f_pct(r['full_close'])}"
                         f" · batched {f_pct(r['batched'])}")
    if any(r["sampled"] for r in bots):
        L.append("\n  gas = per tx (median of the sample) · gas/liq = when one tx liquidates several · txi = position in the block")
        L.append("  fee rank = share of the block's other txs paying a LOWER priority fee (100% = top; arbs: from eth_feeHistory\n"
                 "  percentiles 25/50/75/90/99, a lower bound) · fee/$ = (gas + L1 fee) / profit")
        L.append("  noswap = txs without a DEX swap (collateral kept / sold later) · capital = flash callbacks found in the contract code")
        L += you_lines(bots)
    else:
        L.append("  (skipped: --no-part1)")
    L.append("\nPART 2 - GAPS (where the top bots are NOT)")
    L += g1_lines(g1)
    L += g2_lines(g2)
    L += niche_lines(bots, rows_m1, rows_arb, a)
    L.append("\nlabels: open blocks = EXACT state checks (upper bound if the price bounced) · lag = ESTIMATED (last other swap,"
             " a CEX move leaves no swap) · niches = OBSERVED")
    return L


def group_by(rows, key):
    g = defaultdict(list)
    for r in rows:
        g[key(r)].append(r)
    return sorted(g.items(), key=lambda kv: kv[0])


def you_lines(bots):
    L = ["\nYOU vs THEM (what to copy / what to beat)"]
    m1 = [r for r in bots if r["strategy"] == "M1"]
    for c in sorted({r["chain"] for r in m1}):
        rs = [r for r in m1 if r["chain"] == c and r.get("gas_per_liq")]
        if not rs:
            continue
        lead = rs[0]
        gpl = med(r["gas_per_liq"] for r in rs)
        L.append(f"  M1 {c}: top bots median {f_num(gpl)} gas/liq (leader {f_num(lead['gas_per_liq'])}) vs ours "
                 f"{OUR_GAS_SINGLE[0]:,}-{OUR_GAS_SINGLE[1]:,} single -> "
                 + ("gas is NOT our gap" if gpl and gpl >= OUR_GAS_SINGLE[0] else "W4.7 gas cut + W5.1e batching needed"))
        au = med(r.get("auction") for r in rs)
        if au is not None and au > 0.5:
            L.append(f"  M1 {c}: top bots win {f_pct(au)} through OEV auctions -> copying them needs the auction, not speed")
        own = med(r.get("own_update") for r in rs)
        if own is not None and own > 0.5:
            L.append(f"  M1 {c}: {f_pct(own)} of winning txs carry the price update INSIDE the tx (SVR / Atlas or pull) -> "
                     "the update is bought, a speed bot only gets what is left")
        aft = med(r.get("after_update") for r in rs if (r.get("own_update") or 0) < 0.5)
        if aft is not None:
            L.append(f"  M1 {c}: non-auction winners land {f_num(aft, '{:.0f}')} tx(s) after the block's oracle update -> "
                     + ("same-block timing (validity tx + fee) is the game" if aft <= 2 else "not tied to the update tx: watch + fee"))
        ns = med(r.get("no_swap") for r in rs)
        if ns is not None and ns > 0.3:
            L.append(f"  M1 {c}: {f_pct(ns)} of winning txs sell NO collateral in the tx -> they hold inventory (needs capital)")
    for tag in ("M3", "M4"):
        rs = [r for r in bots if r["strategy"] == tag]
        if rs:
            L.append(f"  {tag} {rs[0]['chain']}: top bots median {f_num(med(r['gas'] for r in rs))} gas, {f_num(med(r['hops'] for r in rs), '{:.0f}')} hops, "
                     f"fee rank {f_pct(med(r['fee_rank'] for r in rs))}, fee/profit {f_pct(med(r['fee_of_profit'] for r in rs))}, "
                     f"top-3 position {f_pct(med(r['top3'] for r in rs))}")
    if any(r["strategy"] == "M4" for r in bots):
        L.append("  M4 ethereum: fee/profit is BEFORE builder payments in ETH (coinbase transfers, no traces) -> "
                 "results/01: bots pay 58-82 % to builders")
    return L


def g1_lines(g1):
    L = ["\nG1 M1 - blocks a position was ALREADY liquidatable before someone took it"]
    if not g1:
        return L + ["  (not measured)"]
    for c, rs in group_by(g1, lambda r: r["chain"]):
        known = [r for r in rs if r["open_blocks"] is not None]
        tot = sum(r["bonus_usd"] for r in known) or 1.0
        L.append(f"  [{c}] {len(rs)} sampled, {len(known)} measured · " + " · ".join(
            f"{name}: {f_pct(sum(1 for r in known if bucket(r['open_blocks'], OPEN_BUCKETS) == name) / len(known) if known else None)} "
            f"(${sum(r['bonus_usd'] for r in known if bucket(r['open_blocks'], OPEN_BUCKETS) == name):,.0f})" for _, name in OPEN_BUCKETS))
        slow = [r for r in known if r["open_blocks"] >= 3]
        if slow:
            L.append(f"    slow (>= 3 blocks): {len(slow)} liqs, ${sum(r['bonus_usd'] for r in slow):,.0f} = "
                     f"{f_pct(sum(r['bonus_usd'] for r in slow) / tot)} of measured $, taken by a top bot "
                     f"{f_pct(share(slow, lambda r: r['top_bot']))}, median open {f_num(med(r['open_s'] for r in slow))} s")
            worth = [r for r in slow if r["bonus_usd"] > 2 * (r.get("gas_usd") or 0) and r["bonus_usd"] >= 5]
            L.append(f"    slow AND worth it (bonus > 2x the winner's gas and >= $5): {len(worth)} liqs, "
                     f"${sum(r['bonus_usd'] for r in worth):,.0f}, median bonus ${f_num(med(r['bonus_usd'] for r in worth), '{:,.2f}')}"
                     " (the rest = dust nobody can take at a profit)")
            for pair, xs in sorted(group_by(worth, lambda r: (r["protocol"], r["pair"])), key=lambda kv: -sum(x["bonus_usd"] for x in kv[1]))[:6]:
                L.append(f"      {pair[0]:7} {pair[1] or '?':22} {len(xs):3d} liqs ${sum(x['bonus_usd'] for x in xs):9,.0f} "
                         f"median open {f_num(med(x['open_blocks'] for x in xs))} blocks · bots {len({x['bot'] for x in xs})}")
    L.append("  sample = biggest + random small liquidations · slow + small bots = a market the leaders do not watch")
    return L


def g2_lines(g2):
    L = ["\nG2 M3 / M4 - blocks since the last other swap on the arb's pools"]
    if not g2:
        return L + ["  (not measured)"]
    for (tag, c), rs in group_by(g2, lambda r: (r["strategy"], r["chain"])):
        known = [r for r in rs if r["lag"] is not None]
        L.append(f"  [{tag} {c}] {len(rs)} sampled, {len(known)} with a prior swap · " + " · ".join(
            f"{name}: {f_pct(sum(1 for r in known if bucket(r['lag'], LAG_BUCKETS) == name) / len(known) if known else None)}"
            for _, name in LAG_BUCKETS) + f" · no other swap in range {f_pct(1 - len(known) / len(rs) if rs else None)}")
        for who, sel in (("top bots", True), ("others", False)):
            xs = [r for r in known if r["top_bot"] == sel]
            if xs:
                L.append(f"    {who:8} median lag {f_num(med(r['lag'] for r in xs), '{:.0f}')} · backrun share "
                         f"{f_pct(share(xs, lambda r: r['lag'] == 0))} · median $ {f_num(med(r['usd'] for r in xs), '{:,.2f}')}")
        slow = [r for r in known if r["lag"] >= 3 and r["usd"] > 0]
        if slow:
            L.append(f"    slow + profitable (lag >= 3): {len(slow)} arbs, ${sum(r['usd'] for r in slow):,.0f} in the sample, "
                     f"top bots {f_pct(share(slow, lambda r: r['top_bot']))}; tokens: "
                     + ", ".join(k for k, _ in Counter(s for r in slow for s in (r["syms"] or "?").split(",")).most_common(8)))
    L.append("  lag 0 = backrun of a swap in the same block (speed / position game) · lag >= 3 = stale pool nobody watched")
    return L


def niche_lines(bots, rows_m1, rows_arb, a):
    L = ["\nNICHES - real $ where none of that chain's top bots took anything (all bots' pie, OBSERVED)"]
    top = defaultdict(set)
    for r in bots:
        top[(r["strategy"], r["chain"])].add(r["bot"])
    for c in sorted({r["chain"] for r in rows_m1}):
        rs = [r for r in rows_m1 if r["chain"] == c]
        days = max(1.0, (max(r["ts"] for r in rs) - min(r["ts"] for r in rs)) / 86400)
        ns = niches(rs, lambda r: [(r.get("protocol"), r.get("pair"))], "bot", "bonus_usd", top[("M1", c)], a.niche_min * days / 30)
        if ns:
            L.append(f"  [M1 {c}] " + " · ".join(f"{k[0]} {k[1]} ${u * 30 / days:,.0f}/30d ({n} liqs, {nb} bots)" for k, u, n, nb in ns[:6]))
    for (tag, c), rs in rows_arb.items():
        if not rs:
            continue
        days = max(1 / 24, (max(r["ts"] for r in rs) - min(r["ts"] for r in rs)) / 86400)
        key = (lambda r: [s for s in (r.get("syms") or "").split(",") if s]) if tag == "M3" else (lambda r: (r.get("venues") or "?").split("+"))
        ns = niches([r for r in rs if r["usd"] > 0], key, "bot", "usd", top[(tag, c)], a.niche_min * days / 30)
        if ns:
            L.append(f"  [{tag} {c}] " + " · ".join(f"{k} ${u * 30 / days:,.0f}/30d ({n} arbs, {nb} bots)" for k, u, n, nb in ns[:8]))
    L.append(f"  shown: groups >= ${a.niche_min:,.0f}/30d · RULE 4: >= $500/month, no extra cost -> module candidate")
    return L


def write_csv(path, rows):
    if not rows:
        return
    cols = list(dict.fromkeys(k for r in rows for k in r))
    with open(path, "w", newline="") as fh:
        w = csv.DictWriter(fh, fieldnames=cols, extrasaction="ignore")
        w.writeheader()
        w.writerows(rows)


# ================================================================ main
def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--liqs", default=sm.DEFAULT_GLOB, help="Stage 1 liqs.csv glob (M1)")
    ap.add_argument("--m1-chains", default=M1_CHAINS)
    ap.add_argument("--m3-arbs", help="M3 arbs.csv (default: newest Base l2_arb_scan output)")
    ap.add_argument("--m4-arbs", help="M4 arbs.csv (default: results/26-rate-arb/ethereum/arbs.csv)")
    ap.add_argument("--only", default="M1,M3,M4", help="strategies to run")
    ap.add_argument("--bots", type=int, default=5, help="top bots per strategy x chain")
    ap.add_argument("--per-bot", type=int, default=25, help="txs read per bot")
    ap.add_argument("--gap-big", type=int, default=40, help="G1: biggest liquidations per chain")
    ap.add_argument("--gap-small", type=int, default=60, help="G1: random smaller liquidations per chain")
    ap.add_argument("--gap-max-hours", type=float, default=24, help="G1: look back at most this long")
    ap.add_argument("--gap-arbs", type=int, default=200, help="G2: arbs per strategy")
    ap.add_argument("--lag-max", type=int, default=30, help="G2: blocks back")
    ap.add_argument("--activity-days", type=float, default=2, help="bot activity window (needs ENVIO_API_TOKEN)")
    ap.add_argument("--activity-max-min", type=float, default=10, help="time cap per chain for the activity step")
    ap.add_argument("--niche-min", type=float, default=500, help="niche groups >= this $/30d")
    ap.add_argument("--no-source", dest="check_source", action="store_false", help="skip the Sourcify check")
    ap.add_argument("--quick", action="store_true", help="small sample (smoke test)")
    ap.add_argument("--no-part1", action="store_true", help="gaps only (G1 / G2 / niches), no tx teardown or activity")
    ap.add_argument("--no-g1", action="store_true", help="skip G1 (blocks open)")
    ap.add_argument("--workers", type=int, default=6)
    ap.add_argument("--rps", type=float, default=12)
    ap.add_argument("--out-dir", default=OUT_DIR)
    a = ap.parse_args()
    if a.quick:
        a.bots, a.per_bot, a.gap_big, a.gap_small, a.gap_arbs, a.activity_days = 2, 4, 3, 3, 10, 0.05
    a.key = os.environ.get("ALCHEMY_KEY")
    token = os.environ.get("ENVIO_API_TOKEN")
    only = {s.strip().upper() for s in a.only.split(",")}
    say = lambda s: print(s, flush=True)  # noqa: E731
    if not a.key and not any(k.startswith("RPC_") for k in os.environ):
        sys.exit("need ALCHEMY_KEY (or RPC_<CHAIN> urls)")
    t0 = time.time()
    m1_chains = [c.strip() for c in a.m1_chains.split(",") if c.strip()]
    nat = native_usd(set(m1_chains) | {"base", "ethereum"})
    bots, txs, cons, g1, g2, rows_m1, rows_arb = [], [], [], [], [], [], {}
    if "M1" in only:
        rows_m1, n_files = load_m1(a.liqs, set(m1_chains))
        say(f"M1: {n_files} Stage 1 files, {len(rows_m1)} verified liquidations on {', '.join(m1_chains)}")
        if rows_m1:
            b_, t_, c_, g_ = study_m1(m1_chains, rows_m1, a, say, nat)
            bots += b_; txs += t_; cons += c_; g1 += g_  # noqa: E702
    for tag, chain, path in (("M3", "base", a.m3_arbs or newest(["results/25-strategies/l2-arb/base_*/arbs.csv",
                                                                  "results/06-l2-arbitrage/base_*/arbs.csv"])),
                             ("M4", "ethereum", a.m4_arbs or newest(["results/26-rate-arb/ethereum/arbs.csv",
                                                                     "results/26-rate-arb/arbs.csv"]))):
        if tag not in only:
            continue
        if not path:
            say(f"{tag}: no arbs.csv on disk - skipped")
            continue
        rows = load_arbs(path, chain)
        rows_arb[(tag, chain)] = rows
        say(f"{tag}: {path} -> {len(rows)} priced arbs on {chain}")
        if rows:
            b_, t_, c_, g_ = study_arb(tag, chain, rows, a, say, nat)
            bots += b_; txs += t_; cons += c_; g2 += g_  # noqa: E702
    if token and a.activity_days > 0 and not a.no_part1:
        for (tag, c), grp in group_by(bots, lambda r: (r["strategy"], r["chain"])):
            say(f"[{tag} {c}] activity: every tx to the top bots, last {a.activity_days:g} days (HyperSync)")
            ch = Chain(c, a.key, a.rps)
            act = activity(c, {r["bot"] for r in grp}, a.activity_days, token, ch, nat.get(c), say, a.activity_max_min)
            for r in grp:
                r.update(act.get(r["bot"], {}))
    elif not token:
        say("no ENVIO_API_TOKEN: bot activity (txs/day, reverted %) not measured")
    lines = report(bots, txs, cons, g1, g2, rows_m1, rows_arb, a)
    os.makedirs(a.out_dir, exist_ok=True)
    with open(os.path.join(a.out_dir, "report.txt"), "w") as fh:
        fh.write("\n".join(lines) + "\n")
    write_csv(os.path.join(a.out_dir, "bots.csv"), bots)
    write_csv(os.path.join(a.out_dir, "txs.csv"), txs)
    write_csv(os.path.join(a.out_dir, "contracts.csv"), cons)
    write_csv(os.path.join(a.out_dir, "gaps_m1.csv"), g1)
    write_csv(os.path.join(a.out_dir, "gaps_arb.csv"), g2)
    print("\n".join(lines))
    print(f"\nsaved {a.out_dir}/ report.txt bots.csv txs.csv contracts.csv gaps_m1.csv gaps_arb.csv "
          f"({(time.time() - t0) / 60:.1f} min)")


if __name__ == "__main__":
    main()
