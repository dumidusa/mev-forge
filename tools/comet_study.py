#!/usr/bin/env python3
"""
Idea A (2026-11-22) - Compound v3 (Comet) absorb + buyCollateral: DATA STUDY, no bot code.

Question: is a Comet module worth building for us (~$50 capital, flash loans only, free infra, a lost try ~$0)?
Rule (CLAUDE.md §6): build only if est. NET for us >= $500/month.

How Comet liquidates (EXACT, contracts/CometWithExtendedAssetList.sol):
  absorb(absorber, accounts[])  anyone; the PROTOCOL takes the bad account's collateral + debt. The absorber gets
                                NO tokens, only liquidatorPoints (numAbsorbs, numAbsorbed, approxSpend) = governance points.
  buyCollateral(asset, minAmount, baseAmount, recipient)
                                anyone pays base token, gets collateral at quoteCollateral() = oracle price x
                                (1 - storeFrontPriceFactor x (1 - liquidationFactor)). Reverts NotForSale while
                                getReserves() >= targetReserves(). collateralAmount in the event = quoteCollateral(EXACT).
Events: AbsorbCollateral(absorber, borrower, asset, collateralAbsorbed, usdValue 1e8) · AbsorbDebt(absorber, borrower,
        basePaidOut, usdValue) · BuyCollateral(buyer, asset, baseAmount, collateralAmount). keccak in the test.

Markets: github.com/compound-finance/comet deployments/<chain>/<market>/roots.json "comet" (read 2026-11-22),
verified on-chain at run time (baseToken(), numAssets(), getAssetInfo(i)); a market that fails is flagged UNVERIFIED.

Data (free only): Ethereum logs via eth.blockscout.com (no key); other chains via Envio HyperSync (ENVIO_API_TOKEN, env
only). State at "latest" via public RPCs (override: COMET_RPC_<CHAIN>=url, never printed). Prices: DefiLlama 5-min
buckets (buys) · protocol usdValue (absorbs). Per buy: GROSS = collateral x market - base paid (DefiLlama, ESTIMATED);
NET = GROSS - tx gas (OBSERVED for looked-up txs) - DEX exit (--exit-bps, ASSUMED).

Output (--out-dir, default results/68-comet/<chain>/): report.txt, markets.csv (state now), absorbs.csv, buys.csv,
monthly.csv, summary.json · `--merge` writes results/68-comet/report_all.txt from every chain's summary.json.
Run:  python3 tools/comet_study.py --chains ethereum --days 7          (sample, here)
      ENVIO_API_TOKEN=... python3 tools/comet_study.py --chains base,arbitrum,optimism,polygon,scroll,mantle,linea,unichain,ronin --days 365
      python3 tools/comet_study.py --merge
"""
import argparse
import csv
import json
import os
import statistics
import sys
import time
from collections import Counter, defaultdict

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import dutch_auction_study as das  # noqa: E402  (data layer: Chain, http_json, Limiter, helpers)

words, addr_of, pct, month, fmt, http_json, Limiter = (das.words, das.addr_of, das.pct, das.month, das.fmt,
                                                        das.http_json, das.Limiter)

# ------------------------------------------------------------------ topics + selectors (keccak-verified in the test)
T_ABSORB_COLL = "0x9850ab1af75177e4a9201c65a2cf7976d5d28e40ef63494b44366f86b2f9412e"  # AbsorbCollateral(address,address,address,uint256,uint256)
T_ABSORB_DEBT = "0x1547a878dc89ad3c367b6338b4be6a65a5dd74fb77ae044da1e8747ef1f4f62f"  # AbsorbDebt(address,address,uint256,uint256)
T_BUY = "0xf891b2a411b0e66a5f0a6ff1368670fefa287a13f541eb633a386a1a9cc7046b"          # BuyCollateral(address,address,uint256,uint256)
TOPICS = [T_ABSORB_COLL, T_ABSORB_DEBT, T_BUY]

SEL = {"base_token": "0xc55dae63", "num_assets": "0xa46fe83b", "asset_info": "0xc8c7fe6b", "reserves": "0x0902f1ac",
       "target": "0x32176c49", "coll_reserves": "0x9ff567f8", "quote": "0x7ac88ed1", "store_front": "0x1f5954bd",
       "base_feed": "0xe7dad6bd", "get_price": "0x41976e09", "buy_paused": "0xd8e5f611",
       "points": "0xc5fa15cf", "decimals": "0x313ce567", "symbol": "0x95d89b41",
       "buy_collateral": "0xe4e6e779", "absorb": "0xc3cecfd2"}

FACTOR = 10 ** 18
PRICE_SCALE = 10 ** 8
T_TRANSFER = "0xddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef"  # Transfer(address,address,uint256)
WETH_ETH = "0xc02aaa39b223fe8d0a0e5c4f27ead9083c756cc2"                         # WETH9 on Ethereum (builder bribes in WETH)

# roots.json "comet" per market (compound-finance/comet main, read 2026-11-22). Lower-cased.
MARKETS = {
    "ethereum": {"usdc": "0xc3d688b66703497daa19211eedff47f25384cdc3", "usds": "0x5d409e56d886231adaf00c8775665ad0f9897b56",
                 "usdt": "0x3afdc9bca9213a35503b077a6072f3d0d5ab0840", "wbtc": "0xe85dc543813b8c2cfeaac371517b925a166a9293",
                 "weth": "0xa17581a9e3356d9a858b789d68b4d866e593ae94", "wsteth": "0x3d0bb1ccab520a66e607822fc55bc921738fafe3"},
    "base": {"aero": "0x784efeb622244d2348d4f2522f8860b96fbece89", "usdbc": "0x9c4ec768c28520b50860ea7a15bd7213a9ff58bf",
             "usdc": "0xb125e6687d4313864e53df431d5425969c15eb2f", "usds": "0x2c776041ccfe903071af44aa147368a9c8eea518",
             "weth": "0x46e6b214b524310239732d51387075e0e70970bf"},
    "arbitrum": {"usdc.e": "0xa5edbdd9646f8dff606d7448e414884c7d905dca", "usdc": "0x9c4ec768c28520b50860ea7a15bd7213a9ff58bf",
                 "usdt": "0xd98be00b5d27fc98112bde293e487f8d4ca57d07", "weth": "0x6f7d514bbd4aff3bcd1140b7344b32f063dee486"},
    "optimism": {"usdc": "0x2e44e174f7d53f0212823acc11c01a11d58c5bcb", "usdt": "0x995e394b8b2437ac8ce61ee0bc610d617962b214",
                 "weth": "0xe36a30d249f7761327fd973001a32010b521b6fd"},
    "polygon": {"usdc": "0xf25212e676d1f7f89cd72ffee66158f541246445", "usdt": "0xaeb318360f27748acb200ce616e389a6c9409a07"},
    "scroll": {"usdc": "0xb2f97c1bd3bf02f5e74d13f02e3e26f93d77ce44"},
    "mantle": {"usde": "0x606174f62cd968d8e684c645080fa694c1d7786e"},
    "linea": {"usdc": "0x8d38a3d6b3c3b7d96d6536da7eef94a9d7dbc991", "weth": "0x60f2058379716a64a7a5d29219397e79bc552194"},
    "unichain": {"usdc": "0x2c7118c4c88b9841fcf839074c26ae8f035f2921", "weth": "0x6c987dde50db1dcdd32cd4175778c2a291978e2a"},
    "ronin": {"weth": "0x4006ed4097ee51c09a04c3b0951d28ccf19e6dfe", "wron": "0xc0afdbd1ceb621ef576ba969ce9d4cef78dbc0c0"},
}
# block_s = only the first guess of the start-block search (the search itself reads real timestamps)
CHAINS = {
    "ethereum": dict(id=1, rpc="https://ethereum-rpc.publicnode.com", blockscout="https://eth.blockscout.com", block_s=12.0,
                     llama="ethereum", native="ethereum"),
    "base": dict(id=8453, rpc="https://base-rpc.publicnode.com", blockscout=None, block_s=0.2, llama="base", native="ethereum"),
    "arbitrum": dict(id=42161, rpc="https://arbitrum-one-rpc.publicnode.com", blockscout=None, block_s=0.25,
                     llama="arbitrum", native="ethereum"),
    "optimism": dict(id=10, rpc="https://optimism-rpc.publicnode.com", blockscout=None, block_s=2.0, llama="optimism",
                     native="ethereum"),
    "polygon": dict(id=137, rpc="https://polygon-bor-rpc.publicnode.com", blockscout=None, block_s=2.0, llama="polygon",
                    native="polygon-ecosystem-token"),
    "scroll": dict(id=534352, rpc="https://scroll-rpc.publicnode.com", blockscout=None, block_s=1.0, llama="scroll",
                   native="ethereum"),
    "mantle": dict(id=5000, rpc="https://mantle-rpc.publicnode.com", blockscout=None, block_s=2.0, llama="mantle",
                   native="mantle"),
    "linea": dict(id=59144, rpc="https://linea-rpc.publicnode.com", blockscout=None, block_s=2.0, llama="linea",
                  native="ethereum"),
    "unichain": dict(id=130, rpc="https://unichain-rpc.publicnode.com", blockscout=None, block_s=1.0, llama="unichain",
                     native="ethereum"),
    "ronin": dict(id=2020, rpc="https://api.roninchain.com/rpc", blockscout=None, block_s=3.0, llama="ronin",
                  native="ronin"),
}


# ------------------------------------------------------------------ pure helpers (tested offline)
def to_int256(v):
    return v - (1 << 256) if v >= 1 << 255 else v


def decode_absorb_coll(lg):
    w = words(lg["data"])                 # collateralAbsorbed, usdValue (1e8, comet's price unit)
    return dict(absorber=addr_of(lg["topic1"]), borrower=addr_of(lg["topic2"]), asset=addr_of(lg["topic3"]),
                amount_raw=w[0], value_raw=w[1])


def decode_absorb_debt(lg):
    w = words(lg["data"])                 # basePaidOut, usdValue
    return dict(absorber=addr_of(lg["topic1"]), borrower=addr_of(lg["topic2"]), base_raw=w[0], value_raw=w[1])


def decode_buy(lg):
    w = words(lg["data"])                 # baseAmount, collateralAmount
    return dict(buyer=addr_of(lg["topic1"]), asset=addr_of(lg["topic2"]), base_raw=w[0], coll_raw=w[1])


def decode_asset_info(hexdata):
    """getAssetInfo(uint8) -> AssetInfo (8 static words)"""
    w = words(hexdata)
    if len(w) < 8:
        return None
    return dict(offset=w[0], asset=addr_of(w[1]), feed=addr_of(w[2]), scale=w[3], borrow_cf=w[4], liq_cf=w[5],
                liq_factor=w[6], supply_cap=w[7])


def store_discount(store_front, liq_factor):
    """quoteCollateral discount = storeFrontPriceFactor x (1 - liquidationFactor), 1e18 scale (EXACT, mulFactor)"""
    return store_front * (FACTOR - liq_factor) // FACTOR


def quote_collateral(asset_price, base_price, base_amount, asset_scale, base_scale, store_front, liq_factor):
    """Python copy of Comet.quoteCollateral (integer math, same order of operations)"""
    disc = store_discount(store_front, liq_factor)
    discounted = asset_price * (FACTOR - disc) // FACTOR
    return base_price * base_amount * asset_scale // discounted // base_scale


def buy_economics(base_amt, coll_amt, p_base, p_coll):
    """units already scaled. GROSS = collateral at market - base paid (USD), discount vs market"""
    if p_base is None or p_coll is None:
        return None, None, None, None
    base_usd, coll_usd = base_amt * p_base, coll_amt * p_coll
    gross = coll_usd - base_usd
    return base_usd, coll_usd, gross, (1 - base_usd / coll_usd) if coll_usd else None


MAX_DISC = 0.15        # biggest protocol discount seen now on any market (EXACT, section 1)
ORACLE_MARGIN = 0.10   # discount vs DefiLlama this far above the protocol's own -> oracle != market (ASSUMED)


def oracle_mismatch(disc_mkt, disc_now, margin=ORACLE_MARGIN, cap=MAX_DISC):
    """True when the buyer's discount vs DefiLlama is far outside what quoteCollateral can give:
    above the asset's protocol discount (or the cap if the asset is gone) + margin, or a premium below -margin.
    -> the protocol oracle did not match the market (broken feed / mock price): CLAUDE.md says exclude it."""
    if disc_mkt is None:
        return False
    return disc_mkt > (disc_now if disc_now is not None else cap) + margin or disc_mkt < -margin


def verdict_text(mean_us, median_us, rule=500):
    """RULE: build only if est. NET for us >= $500/month. Mean AND the median month must pass:
    a mean carried by crash months alone is not a monthly income."""
    if mean_us >= rule and median_us >= rule:
        return f"✅ >= ${rule}/month (mean ${mean_us:,.0f} · median month ${median_us:,.0f})"
    if mean_us >= rule:
        return (f"🟡 crash-only: mean ${mean_us:,.0f} passes, a normal (median) month ${median_us:,.0f} does not "
                f"-> only as a cheap add-on, never a focus")
    return f"❌ < ${rule}/month (mean ${mean_us:,.0f} · median month ${median_us:,.0f})"


def link_absorbs_buys(absorbs, buys):
    """per (comet, asset): each buy -> the last absorb at or before it (same tx = 0 delay); each absorb -> first buy after.
    rows need comet, asset, block, ts, tx, log_index. Mutates: buy['since_absorb_blocks'/'_s'], buy['same_tx_absorb'],
    absorb['to_buy_blocks'/'_s'], absorb['same_tx_buy']."""
    ab = defaultdict(list)
    for a in absorbs:
        ab[(a["comet"], a["asset"])].append(a)
    by = defaultdict(list)
    for b in buys:
        by[(b["comet"], b["asset"])].append(b)
    for key in set(ab) | set(by):
        A = sorted(ab.get(key, []), key=lambda r: (r["block"], r["log_index"]))
        B = sorted(by.get(key, []), key=lambda r: (r["block"], r["log_index"]))
        atx = {a["tx"] for a in A}
        btx = {b["tx"] for b in B}
        i = -1
        for b in B:
            while i + 1 < len(A) and (A[i + 1]["block"], A[i + 1]["log_index"]) <= (b["block"], b["log_index"]):
                i += 1
            if i >= 0:
                b["since_absorb_blocks"] = b["block"] - A[i]["block"]
                b["since_absorb_s"] = b["ts"] - A[i]["ts"]
            else:
                b["since_absorb_blocks"] = b["since_absorb_s"] = None
            b["same_tx_absorb"] = b["tx"] in atx
        j = 0
        for a in A:
            while j < len(B) and (B[j]["block"], B[j]["log_index"]) < (a["block"], a["log_index"]):
                j += 1
            if j < len(B):
                a["to_buy_blocks"] = B[j]["block"] - a["block"]
                a["to_buy_s"] = B[j]["ts"] - a["ts"]
            else:
                a["to_buy_blocks"] = a["to_buy_s"] = None
            a["same_tx_buy"] = a["tx"] in btx


def share_table(values_by_key):
    """{key: $} -> (leader, leader share, n)"""
    tot = sum(v for v in values_by_key.values() if v > 0)
    if not tot:
        return None, None, len(values_by_key)
    k, v = max(values_by_key.items(), key=lambda kv: kv[1])
    return k, v / tot, len(values_by_key)


def concentration(rows, key, money):
    """largest group's share of the positive $ (one market / one day > 50 % = flag)"""
    g = defaultdict(float)
    for r in rows:
        g[key(r)] += max(r.get(money) or 0, 0)
    tot = sum(g.values())
    if not tot:
        return None, None
    k, v = max(g.items(), key=lambda kv: kv[1])
    return k, v / tot


def decode_string(hexdata):
    if not hexdata or hexdata == "0x":
        return None
    raw = bytes.fromhex(hexdata[2:])
    try:
        if len(raw) >= 96 and int.from_bytes(raw[:32], "big") == 32:
            n = int.from_bytes(raw[32:64], "big")
            return raw[64:64 + n].decode(errors="replace")
        return raw[:32].rstrip(b"\0").decode(errors="replace")     # bytes32 symbols (MKR-style)
    except Exception:
        return None


def month_days(start_ts, end_ts):
    """{YYYY-MM: days of the window inside that month} (partial first / last month)"""
    out, t = defaultdict(float), int(start_ts)
    while t < end_ts:
        nxt = min(end_ts, (t // 86400 + 1) * 86400)
        out[month(t)] += (nxt - t) / 86400
        t = nxt
    return dict(out)


def per30_by_month(rows, money, start_ts, end_ts, min_days=7):
    """{month: $ per 30 d} using only the days the window covers; months with < min_days covered are dropped"""
    md = month_days(start_ts, end_ts)
    tot = defaultdict(float)
    for r in rows:
        tot[month(r["ts"])] += max(r.get(money) or 0, 0)
    return {m: tot.get(m, 0.0) * 30 / d for m, d in md.items() if d >= min_days}


def find_block(ts_of, target_ts, lo, hi):
    """smallest block in [lo, hi] with timestamp >= target_ts (ts_of(block) -> ts), binary search"""
    while lo < hi:
        mid = (lo + hi) // 2
        if ts_of(mid) < target_ts:
            lo = mid + 1
        else:
            hi = mid
    return lo


# ------------------------------------------------------------------ chain access (reuses das.Chain)
class CometChain(das.Chain):
    def __init__(self, name, rps, say):          # noqa: super() would look up das.CHAIN_CFG
        self.name, self.cfg, self.say = name, dict(CHAINS[name]), say
        env_rpc = os.environ.get(f"COMET_RPC_{name.upper()}")
        if env_rpc:
            self.cfg["rpc"] = env_rpc
        self.lim_bs, self.lim_rpc, self.lim_llama = Limiter(rps), Limiter(max(rps, 4)), Limiter(3)
        self.token = os.environ.get("ENVIO_API_TOKEN")
        self.use_hs = bool(self.token) and (self.cfg["blockscout"] is None or os.environ.get("COMET_HYPERSYNC") == "1")
        self.ts_cache, self.tx_cache, self.failed, self.cache_dir = {}, {}, [], None
        self.rpc_ok = None

    def safe_call(self, to, data):
        try:
            return self.call(to, data)
        except Exception as e:
            self.failed.append((to, data[:10], str(e)[:80]))
            return None

    def u(self, to, data):
        r = self.safe_call(to, data)
        return int(r, 16) if r and r != "0x" else None

    # --- block timestamps: RPC header, else HyperSync (Base publicnode refuses old blocks: "Archive requests ...")
    def block_ts(self, n):
        if n in self.ts_cache:
            return self.ts_cache[n]
        ts = None
        try:
            out = http_json(self.cfg["rpc"], {"jsonrpc": "2.0", "id": 1, "method": "eth_getBlockByNumber",
                                              "params": [hex(n), False]}, lim=self.lim_rpc, retries=3)
            if out.get("result"):
                ts = int(out["result"]["timestamp"], 16)
        except Exception:
            ts = None
        if ts is None and self.token:
            q = {"from_block": n, "to_block": n + 1, "include_all_blocks": True,
                 "field_selection": {"block": ["number", "timestamp"]}}
            d = http_json(f"https://{self.cfg['id']}.hypersync.xyz/query", q,
                          headers=dict(das.UA, Authorization=f"Bearer {self.token}"), timeout=60)
            for part in d.get("data", []):
                for b in part.get("blocks") or []:
                    ts = hexint(b["timestamp"])
        if ts is None:
            raise RuntimeError(f"{self.name}: no timestamp for block {n} (RPC refused + no HyperSync)")
        self.ts_cache[n] = ts
        return ts

    def head_hs(self):
        d = http_json(f"https://{self.cfg['id']}.hypersync.xyz/height", headers=dict(das.UA, Authorization=f"Bearer {self.token}"))
        return int(d["height"])

    def start_block(self, head, head_ts, days):
        target = head_ts - int(days * 86400)
        guess = max(head - int(days * 86400 / self.cfg["block_s"] * 1.3), 1)
        lo = guess
        while lo > 1 and self.block_ts(lo) > target:          # guess too late -> step back
            lo = max(1, head - 2 * (head - lo))
        return find_block(self.block_ts, target, lo, head)

    # --- logs of every comet x 3 topics
    def comet_logs(self, comets, start, end):
        if not self.use_hs:
            got = self.logs_many(comets, TOPICS, start, end)
            return [lg for a in got for lg in got[a]]
        key = os.path.join(self.cache_dir, f"hs_{self.name}_{start}_{end}.json")
        if os.path.exists(key):
            with open(key) as f:
                d = json.load(f)
            self.tx_cache.update(d["tx"])
            return d["logs"]
        logs = self._hs(comets, TOPICS, start, end)
        with open(key, "w") as f:
            json.dump(dict(logs=logs, tx=self.tx_cache), f)
        return logs

    def _hs(self, addresses, topics, start, end):
        url = f"https://{self.cfg['id']}.hypersync.xyz/query"
        hdr = dict(das.UA, Authorization=f"Bearer {self.token}")
        fields = {"log": ["block_number", "transaction_hash", "log_index", "address", "topic0", "topic1", "topic2",
                          "topic3", "data"], "block": ["number", "timestamp"],
                  "transaction": ["hash", "from", "to", "input", "gas_used", "effective_gas_price",
                                  "max_priority_fee_per_gas"]}
        out, frm, last = [], start, time.time()
        while frm <= end:
            q = {"from_block": frm, "to_block": end + 1, "logs": [{"address": addresses, "topics": [topics]}],
                 "field_selection": fields}
            d = http_json(url, q, headers=hdr, timeout=120)
            for part in d.get("data", []):
                for b in part.get("blocks") or []:
                    self.ts_cache[int(b["number"])] = hexint(b["timestamp"])
                for t in part.get("transactions") or []:
                    self.tx_cache[t["hash"].lower()] = dict(
                        frm=(t.get("from") or "").lower(), to=(t.get("to") or "").lower(), input=(t.get("input") or "")[:10],
                        gas_used=hexint(t.get("gas_used")), gas_price=hexint(t.get("effective_gas_price")),
                        prio=hexint(t.get("max_priority_fee_per_gas")))
                for lg in part.get("logs") or []:
                    out.append(dict(address=lg["address"].lower(), topic0=lg.get("topic0"), topic1=lg.get("topic1"),
                                    topic2=lg.get("topic2"), topic3=lg.get("topic3"), data=lg.get("data") or "0x",
                                    block=int(lg["block_number"]), ts=None, tx=lg["transaction_hash"].lower(),
                                    log_index=int(lg["log_index"])))
            nxt = d.get("next_block")
            if time.time() - last > 15:
                last = time.time()
                self.say(f"    hypersync at block {nxt:,} of {end:,} · {len(out)} logs")
            if not nxt or nxt <= frm:
                break
            frm = nxt
        for lg in out:
            lg["ts"] = self.ts_cache.get(lg["block"], 0)
        return out

    def hs_block_topics(self, block, tops):
        """HyperSync: {tx: Counter(topic0)} of swap / flash topics in one block (tx-level detail, no Blockscout)"""
        q = {"from_block": block, "to_block": block + 1, "logs": [{"topics": [sorted(tops)]}],
             "field_selection": {"log": ["transaction_hash", "topic0"]}}
        d = http_json(f"https://{self.cfg['id']}.hypersync.xyz/query", q,
                      headers=dict(das.UA, Authorization=f"Bearer {self.token}"), timeout=60)
        res = defaultdict(Counter)
        for part in d.get("data", []):
            for lg in part.get("logs") or []:
                res[lg["transaction_hash"].lower()][(lg.get("topic0") or "").lower()] += 1
        return res

    def miner(self, block):
        if not hasattr(self, "_miner"):
            self._miner = {}
        if block not in self._miner:
            d = http_json(f"{self.cfg['blockscout']}/api/v2/blocks/{block}", lim=self.lim_bs)
            self._miner[block] = ((d.get("miner") or {}).get("hash") or "").lower()
        return self._miner[block]

    def bribe_blockscout(self, h, block, max_pages=30):
        """native ETH (internal calls + top-level value) and WETH Transfer logs paid to the block's fee recipient
        (= builder payment, Ethereum). Pages of 50 internal calls, capped -> lower bound if capped."""
        coinbase = self.miner(block)
        eth, pages, params, capped = 0, 0, "", False
        while True:
            d = http_json(f"{self.cfg['blockscout']}/api/v2/transactions/{h}/internal-transactions{params}", lim=self.lim_bs)
            for x in d.get("items") or []:
                if ((x.get("to") or {}).get("hash") or "").lower() == coinbase:
                    eth += int(x.get("value") or 0)
            nxt = d.get("next_page_params")
            pages += 1
            if not nxt:
                break
            if pages >= max_pages:
                capped = True
                break
            params = "?" + "&".join(f"{k}={str(v).lower() if isinstance(v, bool) else v}" for k, v in nxt.items())
        lg = http_json(f"{self.cfg['blockscout']}/api/v2/transactions/{h}/logs", lim=self.lim_bs)
        weth = 0
        for x in lg.get("items") or []:
            t = x.get("topics") or []
            if len(t) >= 3 and (t[0] or "").lower() == T_TRANSFER and \
                    ((x.get("address") or {}).get("hash") or "").lower() == WETH_ETH and addr_of(t[2]) == coinbase:
                weth += int(x.get("data") or "0x0", 16)
        return dict(coinbase=coinbase, bribe_wei=eth + weth, bribe_capped=capped)

    def tx_detail(self, h, block):
        if not self.use_hs:
            info = self.tx_info(h)                 # Blockscout v2: from, to, input, gas, swaps, flash
            if "bribe_wei" not in info and self.name == "ethereum":
                try:
                    info.update(self.bribe_blockscout(h, block))
                except Exception as e:
                    info["bribe_err"] = str(e)[:80]
            return info
        info = dict(self.tx_cache.get(h, {}))
        if "swaps" not in info:
            try:
                swaps, flash = das.swap_topics(), das.flash_topics()
                cnt = self.hs_block_topics(block, swaps | flash).get(h, Counter())
                info["swaps"] = sum(v for t, v in cnt.items() if t in swaps)
                info["flash"] = sum(v for t, v in cnt.items() if t in flash)
            except Exception as e:
                info.update(swaps=None, flash=None, err=str(e)[:80])
            self.tx_cache[h] = info
        return info


def hexint(v):
    if v is None:
        return None
    if isinstance(v, int):
        return v
    return int(v, 16) if str(v).startswith("0x") else int(v)


# ------------------------------------------------------------------ prices (DefiLlama, cached on disk)
class Prices:
    def __init__(self, ch, path):
        self.ch, self.path, self.c = ch, path, {}
        if path and os.path.exists(path):
            with open(path) as f:
                self.c = {tuple(k.split("|", 1)): (tuple(v) if v else None) for k, v in json.load(f).items()}
                self.c = {(int(k[0]), k[1]): v for k, v in self.c.items()}

    def save(self):
        if self.path:
            with open(self.path, "w") as f:
                json.dump({f"{b}|{t}": v for (b, t), v in self.c.items()}, f)

    def at(self, prefix, tokens, ts, bucket=300):
        b = int(ts) // bucket
        need = sorted({t for t in tokens if (b, t) not in self.c})
        for i in range(0, len(need), 60):
            keys = ",".join(f"{prefix}:{t}" for t in need[i:i + 60])
            try:
                d = http_json(f"{das.LLAMA}/prices/historical/{b * bucket + bucket // 2}/{keys}?searchWidth=1h",
                              lim=self.ch.lim_llama, retries=4)
            except Exception:
                d = {}
            got = {k.split(":", 1)[1].lower(): v for k, v in (d.get("coins") or {}).items()}
            for t in need[i:i + 60]:
                v = got.get(t)
                self.c[(b, t)] = (float(v["price"]), int(v.get("decimals") or 18), v.get("symbol") or "?") \
                    if v and v.get("price") is not None else None
        return {t: self.c.get((b, t)) for t in tokens}

    def now(self, prefix, tokens):
        out = {}
        for i in range(0, len(tokens), 60):
            keys = ",".join(f"{prefix}:{t}" for t in tokens[i:i + 60])
            try:
                d = http_json(f"{das.LLAMA}/prices/current/{keys}", lim=self.ch.lim_llama, retries=4)
            except Exception:
                d = {}
            for k, v in (d.get("coins") or {}).items():
                out[k.split(":", 1)[1].lower()] = (float(v["price"]), int(v.get("decimals") or 18), v.get("symbol") or "?")
        return out


# ------------------------------------------------------------------ markets now (verify + state)
def market_state(ch, name, comet, px_now_fn):
    m = dict(market=name, comet=comet, verified=False)
    base = ch.safe_call(comet, SEL["base_token"])
    n = ch.u(comet, SEL["num_assets"])
    if not base or len(base) < 66 or n is None:
        m["note"] = "UNVERIFIED: baseToken()/numAssets() did not answer (RPC unreachable?)"
        return m
    m.update(verified=True, base=addr_of(base[:66]), num_assets=n)
    m["base_dec"] = ch.u(m["base"], SEL["decimals"])
    m["base_sym"] = decode_string(ch.safe_call(m["base"], SEL["symbol"])) or m["base"][:8]
    m["store_front"] = ch.u(comet, SEL["store_front"])
    m["reserves"] = to_int256(ch.u(comet, SEL["reserves"]) or 0)
    m["target"] = ch.u(comet, SEL["target"])
    paused = ch.u(comet, SEL["buy_paused"])
    m["buy_paused"] = bool(paused) if paused is not None else None
    feed = ch.safe_call(comet, SEL["base_feed"])
    m["base_feed"] = addr_of(feed[:66]) if feed and len(feed) >= 66 else None
    m["base_feed_px"] = ch.u(comet, SEL["get_price"] + m["base_feed"][2:].rjust(64, "0")) if m["base_feed"] else None
    m["assets"] = {}
    for i in range(n):
        ai = decode_asset_info(ch.safe_call(comet, SEL["asset_info"] + format(i, "064x")) or "0x")
        if not ai:
            continue
        ai["dec"] = len(str(ai["scale"])) - 1
        ai["sym"] = decode_string(ch.safe_call(ai["asset"], SEL["symbol"])) or ai["asset"][:8]
        ai["for_sale_raw"] = ch.u(comet, SEL["coll_reserves"] + ai["asset"][2:].rjust(64, "0")) or 0
        ai["disc"] = store_discount(m["store_front"] or 0, ai["liq_factor"]) / FACTOR if m["store_front"] is not None else None
        m["assets"][ai["asset"]] = ai
    m["open"] = (m["reserves"] < (m["target"] or 0)) and not m.get("buy_paused")
    pn = px_now_fn([m["base"]] + list(m["assets"]))
    pb = pn.get(m["base"])
    m["base_px_now"] = pb[0] if pb else None
    # comet's price unit -> USD (USD markets: 1.0; WETH/wstETH/WBTC markets price in their own unit) - ESTIMATED from now
    if pb and m["base_feed_px"]:
        m["unit_usd"] = pb[0] / (m["base_feed_px"] / PRICE_SCALE)
    sale = 0.0
    for a, ai in m["assets"].items():
        p = pn.get(a)
        ai["for_sale_usd"] = ai["for_sale_raw"] / 10 ** ai["dec"] * p[0] if p else None
        sale += ai["for_sale_usd"] or 0
    m["for_sale_usd"] = sale
    if m["base_dec"] is not None and pb:
        m["reserves_usd"] = m["reserves"] / 10 ** m["base_dec"] * pb[0]
        m["target_usd"] = (m["target"] or 0) / 10 ** m["base_dec"] * pb[0]
    return m


# ------------------------------------------------------------------ one chain
def run_chain(name, a, say):
    ch = CometChain(name, a.rps, say)
    ch.cache_dir = os.path.join(a.out_dir, "_cache")
    os.makedirs(ch.cache_dir, exist_ok=True)
    out = os.path.join(a.out_dir, name)
    os.makedirs(out, exist_ok=True)
    if a.state_only:
        return state_only(name, a, ch, out, say)
    if not ch.cfg["blockscout"] and not ch.token:
        say(f"\n{name}: SKIPPED - logs need HyperSync here (set ENVIO_API_TOKEN). Blockscout works for Ethereum only.")
        return None
    px = Prices(ch, os.path.join(ch.cache_dir, f"prices_{name}.json"))
    markets = MARKETS[name]
    if a.markets:
        markets = {k: v for k, v in markets.items() if k in a.markets.split(",")}

    # head: RPC, else HyperSync height
    if a.head:
        head = a.head
        head_ts = ch.block_ts(head)
    else:
        try:
            head, head_ts = ch.head()
        except Exception:
            head = ch.head_hs() - 1
            head_ts = ch.block_ts(head)
    start = ch.start_block(head, head_ts, a.days)
    say(f"\n{name}: blocks {start:,}-{head:,} ({a.days} d, start found by timestamp) · logs via "
        f"{'HyperSync' if ch.use_hs else 'Blockscout'} · {len(markets)} markets")

    # 1. markets now
    say("  markets: verify baseToken / numAssets, read reserves, targets, collateral for sale ...")
    states = {}
    for mk, comet in markets.items():
        states[comet] = market_state(ch, mk, comet, lambda toks: px.now(ch.cfg["llama"], toks))
        s = states[comet]
        say(f"    {mk:<7} {comet} " + (f"base {s['base_sym']} · {s['num_assets']} assets · open {s['open']}"
                                         if s["verified"] else s["note"]))

    # 2. logs
    say("  logs: AbsorbCollateral / AbsorbDebt / BuyCollateral ...")
    logs = ch.comet_logs(list(markets.values()), start, head)
    mname = {v: k for k, v in markets.items()}
    absorbs, debts, buys = [], [], []
    for lg in logs:
        c = lg["address"].lower()
        t0 = (lg["topic0"] or "").lower()
        base = dict(comet=c, market=mname.get(c, c[:8]), block=lg["block"], ts=lg["ts"], tx=lg["tx"], log_index=lg["log_index"])
        if t0 == T_ABSORB_COLL:
            absorbs.append({**base, **decode_absorb_coll(lg)})
        elif t0 == T_ABSORB_DEBT:
            debts.append({**base, **decode_absorb_debt(lg)})
        elif t0 == T_BUY:
            buys.append({**base, **decode_buy(lg)})
    say(f"  logs: {len(absorbs)} AbsorbCollateral · {len(debts)} AbsorbDebt · {len(buys)} BuyCollateral")
    link_absorbs_buys(absorbs, buys)

    # 3. absorbed $ = protocol usdValue (1e8) x unit -> USD (EXACT protocol oracle; unit ESTIMATED from now)
    for r in absorbs + debts:
        s = states.get(r["comet"], {})
        unit = s.get("unit_usd")
        r["value_usd"] = r["value_raw"] / PRICE_SCALE * unit if unit else None
        ai = s.get("assets", {}).get(r.get("asset"))
        r["sym"] = ai["sym"] if ai else (r.get("asset") or "")[:8]
        if ai and "amount_raw" in r:
            r["amount"] = r["amount_raw"] / 10 ** ai["dec"]

    # 4. buys: DefiLlama 5-min prices of base + collateral -> GROSS, discount
    say(f"  prices: DefiLlama 5-min buckets for {len(buys)} buys ...")
    t_last = time.time()
    for i, b in enumerate(buys):
        s = states.get(b["comet"], {})
        ai = s.get("assets", {}).get(b["asset"])
        toks = [x for x in (s.get("base"), b["asset"]) if x]
        p = px.at(ch.cfg["llama"], toks, b["ts"])
        pb, pc = p.get(s.get("base")), p.get(b["asset"])
        bdec = s.get("base_dec") if s.get("base_dec") is not None else (pb[1] if pb else None)
        cdec = ai["dec"] if ai else (pc[1] if pc else None)
        b["sym"] = ai["sym"] if ai else (pc[2] if pc else b["asset"][:8])
        b["base_sym"] = s.get("base_sym") or (pb[2] if pb else "?")
        b["base_amt"] = b["base_raw"] / 10 ** bdec if bdec is not None else None
        b["coll_amt"] = b["coll_raw"] / 10 ** cdec if cdec is not None else None
        b["base_usd"], b["lot_usd"], b["gross"], b["disc_mkt"] = buy_economics(
            b["base_amt"] or 0, b["coll_amt"] or 0, pb[0] if pb else None, pc[0] if pc else None) \
            if b["base_amt"] is not None and b["coll_amt"] is not None else (None, None, None, None)
        b["disc_now"] = ai["disc"] if ai else None
        if oracle_mismatch(b["disc_mkt"], b["disc_now"]):
            # keep the raw numbers in the CSV, drop the row from every $ sum (CLAUDE.md: oracle != DefiLlama -> exclude)
            b["flag"], b["gross_raw"], b["lot_raw"] = "oracle_mismatch", b["gross"], b["lot_usd"]
            b["gross"] = b["lot_usd"] = None
        if time.time() - t_last > 15:
            t_last = time.time()
            say(f"    prices {i + 1}/{len(buys)}")
            px.save()
    px.save()

    # 5. tx details of the biggest buys: who, contract, swaps / flash loans in the same tx, gas
    big = sorted(buys, key=lambda r: -(r.get("lot_usd") or 0))[:a.max_tx]
    say(f"  tx details for the {len(big)} biggest buys ...")
    txc = os.path.join(ch.cache_dir, f"tx_{name}.json")
    if os.path.exists(txc) and not ch.use_hs:
        with open(txc) as f:
            ch.tx_cache.update(json.load(f))
    native, tx_lot = {}, defaultdict(float)
    for b in buys:
        tx_lot[b["tx"]] += b.get("lot_usd") or 0
    for i, b in enumerate(big):
        info = ch.tx_detail(b["tx"], b["block"])
        b.update(winner=info.get("frm", ""), contract=info.get("to", ""), sel=(info.get("input") or "")[:10],
                 swaps=info.get("swaps"), flash=info.get("flash"), gas_used=info.get("gas_used"),
                 prio_gwei=(info.get("prio") or 0) / 1e9 if info.get("prio") is not None else None)
        gp = info.get("gas_price")
        day = b["ts"] // 86400
        if day not in native:
            native[day] = (px.at("coingecko", [ch.cfg["native"]], b["ts"], bucket=86400).get(ch.cfg["native"]) or (None,))[0]
        # one tx can hold several buys (and the absorb): split gas + bribe by lot size (ESTIMATED split, EXACT total)
        w = (b.get("lot_usd") or 0) / (tx_lot.get(b["tx"]) or 1) if tx_lot.get(b["tx"]) else 1.0
        if b.get("gas_used") and gp and native[day]:
            b["gas_usd"] = b["gas_used"] * gp / 1e18 * native[day] * w
        if info.get("bribe_wei") is not None and native[day]:
            b["bribe_usd"] = info["bribe_wei"] / 1e18 * native[day] * w
            b["bribe_capped"] = info.get("bribe_capped")
        if (i + 1) % 50 == 0:
            say(f"    tx details {i + 1}/{len(big)}")
            if not ch.use_hs:
                with open(txc, "w") as f:
                    json.dump(ch.tx_cache, f)
    if not ch.use_hs:
        with open(txc, "w") as f:
            json.dump(ch.tx_cache, f)
    px.save()
    # bribe for buys NOT looked up = their GROSS x the $-weighted bribe share of the looked-up ones (ESTIMATED)
    seen = [b for b in buys if b.get("bribe_usd") is not None and (b.get("gross") or 0) > 0]
    bshare = (sum(b["bribe_usd"] for b in seen) / sum(b["gross"] for b in seen)) if seen else None
    if bshare is not None:
        for b in buys:
            if b.get("bribe_usd") is None and b.get("gross") is not None:
                b["bribe_usd"], b["bribe_src"] = max(b["gross"], 0) * bshare, "share"
            elif b.get("bribe_usd") is not None and not b.get("bribe_src"):
                b["bribe_src"] = "tx"
    gas_seen = [b["gas_usd"] for b in buys if b.get("gas_usd") is not None]
    gas_med = statistics.median(gas_seen) if gas_seen else 0.0
    for b in buys:
        if b.get("gross") is None:
            b["net"] = None
            continue
        g = b.get("gas_usd")
        b["gas_src"] = "tx" if g is not None else ("median" if gas_seen else "none")
        b["exit_usd"] = (b["lot_usd"] or 0) * a.exit_bps / 1e4
        br = b.get("bribe_usd")
        b["net"] = b["gross"] - (g if g is not None else gas_med) - b["exit_usd"] - (br if br is not None else 0)

    # 6. report
    L, summ = report(name, a, ch, states, absorbs, debts, buys, start, head, head_ts)
    write_csv(os.path.join(out, "absorbs.csv"), absorbs,
              ["ts", "block", "tx", "market", "comet", "sym", "asset", "amount", "value_usd", "absorber", "borrower",
               "to_buy_blocks", "to_buy_s", "same_tx_buy"])
    write_csv(os.path.join(out, "buys.csv"), buys,
              ["ts", "block", "tx", "market", "comet", "sym", "asset", "base_sym", "base_amt", "coll_amt", "base_usd",
               "lot_usd", "gross", "disc_mkt", "disc_now", "flag", "gross_raw", "lot_raw", "gas_usd", "gas_src", "bribe_usd", "bribe_src", "bribe_capped", "exit_usd", "net", "buyer", "winner",
               "contract", "sel", "swaps", "flash", "prio_gwei", "since_absorb_blocks", "since_absorb_s", "same_tx_absorb"])
    mrows = []
    for s in states.values():
        for ai in (s.get("assets") or {}).values():
            mrows.append(dict(market=s["market"], comet=s["comet"], verified=s["verified"], base=s.get("base_sym"),
                              open=s.get("open"), reserves_usd=s.get("reserves_usd"), target_usd=s.get("target_usd"),
                              asset=ai["sym"], asset_addr=ai["asset"], liq_factor=ai["liq_factor"] / FACTOR,
                              store_front=(s.get("store_front") or 0) / FACTOR, disc=ai["disc"],
                              for_sale_usd=ai.get("for_sale_usd")))
        if not s.get("assets"):
            mrows.append(dict(market=s["market"], comet=s["comet"], verified=s["verified"]))
    write_csv(os.path.join(out, "markets.csv"), mrows,
              ["market", "comet", "verified", "base", "open", "reserves_usd", "target_usd", "asset", "asset_addr",
               "liq_factor", "store_front", "disc", "for_sale_usd"])
    by = defaultdict(lambda: [0, 0.0, 0, 0.0, 0.0, 0.0])
    for r in absorbs:
        x = by[(r["market"], month(r["ts"]))]
        x[0] += 1
        x[1] += r.get("value_usd") or 0
    for r in buys:
        x = by[(r["market"], month(r["ts"]))]
        x[2] += 1
        x[3] += r.get("lot_usd") or 0
        x[4] += max(r.get("gross") or 0, 0)
        x[5] += max(r.get("net") or 0, 0)
    with open(os.path.join(out, "monthly.csv"), "w", newline="") as f:
        w = csv.writer(f)
        w.writerow(["chain", "market", "month", "absorbs", "absorbed_usd", "buys", "lot_usd", "gross_usd", "net_pos_usd"])
        for (mk, mth), v in sorted(by.items()):
            w.writerow([name, mk, mth] + [round(x, 2) if isinstance(x, float) else x for x in v])
    with open(os.path.join(out, "report.txt"), "w") as f:
        f.write("\n".join(L) + "\n")
    with open(os.path.join(out, "summary.json"), "w") as f:
        json.dump(summ, f, indent=1, default=str)
    say("\n".join(L))
    return summ


def state_only(name, a, ch, out, say):
    """--state-only: verify every market + reserves vs target + collateral for sale NOW (no logs, no HyperSync)"""
    px = Prices(ch, None)
    markets = MARKETS[name]
    L = [f"COMET markets NOW · {name} · {time.strftime('%Y-%m-%d %H:%M', time.gmtime())} UTC · eth_call at latest (EXACT)",
         f"  {'market':<7} {'comet':<43} {'base':<7} {'n':>3} {'reserves $':>13} {'target $':>13} {'open':<5} {'for sale $':>11}"
         "  discount min-max"]
    rows = []
    for mk, comet in markets.items():
        s = market_state(ch, mk, comet, lambda toks: px.now(ch.cfg["llama"], toks))
        if not s["verified"]:
            L.append(f"  {mk:<7} {comet:<43} {s['note']}")
            rows.append(dict(market=mk, comet=comet, verified=False))
            continue
        ds = [ai["disc"] for ai in s["assets"].values() if ai.get("disc") is not None]
        L.append(f"  {mk:<7} {comet:<43} {s['base_sym'][:7]:<7} {s['num_assets']:>3} {fmt(s.get('reserves_usd')):>13} "
                 f"{fmt(s.get('target_usd')):>13} {str(s['open']):<5} {fmt(s.get('for_sale_usd')):>11}  "
                 + (f"{100 * min(ds):.2f}-{100 * max(ds):.2f} %" if ds else "-"))
        for ai in s["assets"].values():
            rows.append(dict(market=mk, comet=comet, verified=True, base=s["base_sym"], open=s["open"],
                             reserves_usd=s.get("reserves_usd"), target_usd=s.get("target_usd"), asset=ai["sym"],
                             asset_addr=ai["asset"], liq_factor=ai["liq_factor"] / FACTOR,
                             store_front=(s.get("store_front") or 0) / FACTOR, disc=ai["disc"],
                             for_sale_usd=ai.get("for_sale_usd")))
    write_csv(os.path.join(out, "markets_now.csv"), rows,
              ["market", "comet", "verified", "base", "open", "reserves_usd", "target_usd", "asset", "asset_addr",
               "liq_factor", "store_front", "disc", "for_sale_usd"])
    with open(os.path.join(out, "markets_now.txt"), "w") as f:
        f.write("\n".join(L) + "\n")
    say("\n".join(L))
    return None


def write_csv(path, rows, cols):
    with open(path, "w", newline="") as f:
        w = csv.DictWriter(f, fieldnames=cols, extrasaction="ignore")
        w.writeheader()
        for r in rows:
            w.writerow({c: (round(v, 6) if isinstance(v, float) else v) for c, v in r.items() if c in cols})


def t_fmt(s):
    if s is None:
        return "-"
    if s < 120:
        return f"{s:.0f} s"
    if s < 7200:
        return f"{s / 60:.0f} min"
    if s < 172800:
        return f"{s / 3600:.1f} h"
    return f"{s / 86400:.1f} d"


def report(name, a, ch, states, absorbs, debts, buys, start, head, head_ts):
    scale = 30.0 / a.days
    L = [f"COMPOUND v3 (COMET) absorb + buyCollateral · {name} · last {a.days} d (blocks {start:,}-{head:,}) · "
         f"{time.strftime('%Y-%m-%d', time.gmtime(head_ts))} · OBSERVED unless marked"]
    # --- markets now
    L.append("\n== 1. markets NOW (eth_call at latest, EXACT) · open = getReserves() < targetReserves() and buy not paused ==")
    L.append(f"  {'market':<7} {'base':<7} {'ok':<3} {'assets':>6} {'reserves $':>13} {'target $':>13} {'open':<5} "
             f"{'for sale $':>11}  discount (sf x (1-LF)) min-max")
    for s in states.values():
        if not s["verified"]:
            L.append(f"  {s['market']:<7} {'?':<7} {'NO':<3}  {s.get('note')}")
            continue
        ds = [ai["disc"] for ai in s["assets"].values() if ai.get("disc") is not None]
        L.append(f"  {s['market']:<7} {s['base_sym'][:7]:<7} {'yes':<3} {s['num_assets']:>6} {fmt(s.get('reserves_usd')):>13} "
                 f"{fmt(s.get('target_usd')):>13} {str(s['open']):<5} {fmt(s.get('for_sale_usd')):>11}  "
                 + (f"{100 * min(ds):.2f}-{100 * max(ds):.2f} %" if ds else "-"))
    tot_sale = sum(s.get("for_sale_usd") or 0 for s in states.values())
    open_sale = sum(s.get("for_sale_usd") or 0 for s in states.values() if s.get("open"))
    L.append(f"  collateral sitting in reserves now: ${tot_sale:,.0f} · in OPEN markets (buyable now): ${open_sale:,.0f}")

    # --- absorbs
    L.append("\n== 2. absorbs (AbsorbCollateral; $ = protocol usdValue x unit, ESTIMATED unit for non-USD markets) ==")
    av = [r["value_usd"] for r in absorbs if r.get("value_usd") is not None]
    accts = {(r["comet"], r["borrower"], r["tx"]) for r in absorbs}
    L.append(f"  {len(absorbs):,} collateral rows · {len(accts):,} account absorbs · {len(debts):,} AbsorbDebt · "
             f"absorbed ${sum(av):,.0f} (≈ ${sum(av) * scale:,.0f}/30 d) · per row p50 ${fmt(pct(av, .5))} p90 "
             f"${fmt(pct(av, .9))} max ${fmt(max(av) if av else None)}")
    who = Counter()
    for r in absorbs:
        who[r["absorber"]] += r.get("value_usd") or 0
    lead, ls, n = share_table(who)
    if lead:
        L.append(f"  absorbers (absorber arg, $-weighted): {n} distinct · leader {lead} {100 * ls:.0f} % · top 3 "
                 f"{100 * sum(v for _, v in who.most_common(3)) / sum(who.values()):.0f} %")
        pts = ch.safe_call(next(iter(states)), SEL["points"] + lead[2:].rjust(64, "0")) if states else None
        if pts and len(pts) >= 2 + 64 * 3:
            w = words(pts)
            L.append(f"  leader's liquidatorPoints now (first market): numAbsorbs {w[0]} · numAbsorbed {w[1]} · approxSpend "
                     f"{w[2] / 1e18:.4f} native · = governance POINTS only")
    L.append("  absorb() pays the absorber NOTHING (EXACT, source: only liquidatorPoints++; no transfer) -> money is only in"
             " buyCollateral")
    same = sum(1 for r in absorbs if r.get("same_tx_buy"))
    L.append(f"  absorb rows whose tx ALSO buys that collateral: {same}/{len(absorbs)} "
             f"({100 * same / len(absorbs):.0f} %)" if absorbs else "  no absorbs")
    tb = [r["to_buy_s"] for r in absorbs if r.get("to_buy_s") is not None]
    never = [r for r in absorbs if r.get("to_buy_s") is None]
    if absorbs:
        never_usd = sum(r.get("value_usd") or 0 for r in never)
        L.append(f"  absorb -> FIRST buy of that asset: p10 {t_fmt(pct(tb, .1))} p50 {t_fmt(pct(tb, .5))} p90 "
                 f"{t_fmt(pct(tb, .9))} · blocks p50 {fmt(pct([r['to_buy_blocks'] for r in absorbs if r.get('to_buy_blocks') is not None], .5))}"
                 f" · never bought in the window: {len(never)} rows ${never_usd:,.0f}")
    # --- buys
    L.append("\n== 3. buys (BuyCollateral; GROSS = collateral x DefiLlama 5-min - base paid, ESTIMATED) ==")
    g = [r["gross"] for r in buys if r.get("gross") is not None]
    lot = [r["lot_usd"] for r in buys if r.get("lot_usd") is not None]
    net = [r["net"] for r in buys if r.get("net") is not None]
    gpos, npos = sum(x for x in g if x > 0), sum(x for x in net if x > 0)
    L.append(f"  {len(buys):,} buys ({len(buys) * scale:.1f}/30 d) · lot ${sum(lot):,.0f} (≈ ${sum(lot) * scale:,.0f}/30 d) · "
             f"per buy p50 ${fmt(pct(lot, .5))} p90 ${fmt(pct(lot, .9))} max ${fmt(max(lot) if lot else None)} · "
             f"priced {len(g)}/{len(buys)}")
    if g:
        L.append(f"  GROSS all buyers: +sum ${gpos:,.0f} (≈ ${gpos * scale:,.0f}/30 d) · per buy p10 ${fmt(pct(g, .1), 2)} "
                 f"p50 ${fmt(pct(g, .5), 2)} p90 ${fmt(pct(g, .9), 2)}")
    bad = [r for r in buys if r.get("flag") == "oracle_mismatch"]
    if bad:
        L.append(f"  EXCLUDED {len(bad)} buys: oracle price != DefiLlama (discount > protocol + {ORACLE_MARGIN:.0%}) · "
                 f"raw GROSS ${sum(r['gross_raw'] or 0 for r in bad):,.0f} · "
                 + ", ".join(sorted({f"{r['market']}/{r['sym']} {time.strftime('%Y-%m-%d', time.gmtime(r['ts']))} "
                                     f"disc {r['disc_mkt']:.0%}" for r in bad})))
        L.append(f"  NET (- gas OBSERVED/median, - builder bribe OBSERVED (ETH), - DEX exit {a.exit_bps} bps ASSUMED): +sum ${npos:,.0f} "
                 f"(≈ ${npos * scale:,.0f}/30 d) · per buy p10 ${fmt(pct(net, .1), 2)} p50 ${fmt(pct(net, .5), 2)} "
                 f"p90 ${fmt(pct(net, .9), 2)} · negative {sum(1 for x in net if x < 0)}")
    d = [r["disc_mkt"] for r in buys if r.get("disc_mkt") is not None]
    dn = [r["disc_now"] for r in buys if r.get("disc_now") is not None]
    if d:
        L.append(f"  discount vs market at the buy: p10 {100 * pct(d, .1):.2f} % p50 {100 * pct(d, .5):.2f} % p90 "
                 f"{100 * pct(d, .9):.2f} % · protocol discount today p50 {100 * pct(dn, .5):.2f} %" if dn else "")
    sa = [r["since_absorb_s"] for r in buys if r.get("since_absorb_s") is not None]
    if sa:
        st = sum(1 for r in buys if r.get("same_tx_absorb"))
        L.append(f"  time since the last absorb of that asset: p10 {t_fmt(pct(sa, .1))} p50 {t_fmt(pct(sa, .5))} p90 "
                 f"{t_fmt(pct(sa, .9))} · same tx as an absorb: {st}/{len(buys)} · no absorb before it in the window: "
                 f"{sum(1 for r in buys if r.get('since_absorb_s') is None)}")
    who = Counter()
    for r in buys:
        if r.get("winner"):
            who[r["winner"]] += max(r.get("gross") or 0, 0)
    lead_b, lsb, nb = share_table(who)
    if lead_b:
        L.append(f"  buyers (tx.from, GROSS-weighted, {sum(1 for r in buys if r.get('winner'))} looked-up): {nb} distinct · "
                 f"leader {lead_b} {100 * lsb:.0f} % · top 3 {100 * sum(v for _, v in who.most_common(3)) / sum(who.values()):.0f} %")
        conts = Counter(r.get("contract") for r in buys if r.get("winner"))
        L.append("  called contract (tx.to) top 3: " + " · ".join(f"{(c or '?')[:12]}… {k}" for c, k in conts.most_common(3)))
    sw = [r for r in buys if r.get("swaps") is not None]
    if sw:
        atom = [r for r in sw if (r["swaps"] or 0) > 0 or (r["flash"] or 0) > 0]
        fl = sum(1 for r in sw if (r["flash"] or 0) > 0)
        gall = sum(max(r.get("gross") or 0, 0) for r in sw)
        gat = sum(max(r.get("gross") or 0, 0) for r in atom)
        L.append(f"  flash-style (DEX swap or flash loan in the SAME tx = no capital): {len(atom)}/{len(sw)} buys "
                 + (f"({100 * gat / gall:.0f} % of their GROSS)" if gall else "") + f" · with a flash loan {fl}")
    gs = [r["gas_usd"] for r in buys if r.get("gas_usd") is not None]
    if gs:
        pr = [r["prio_gwei"] for r in buys if r.get("prio_gwei") is not None]
        L.append(f"  gas per buy tx (OBSERVED, L2 = without L1 data fee): p50 ${pct(gs, .5):.2f} p90 ${pct(gs, .9):.2f}"
                 + (f" · priority p50 {pct(pr, .5):.3f} gwei p90 {pct(pr, .9):.3f}" if pr else ""))
    brs = [r for r in buys if r.get("bribe_src") == "tx"]
    if brs:
        bsum = sum(r["bribe_usd"] for r in brs)
        gsum = sum(max(r.get("gross") or 0, 0) for r in brs)
        shares = [r["bribe_usd"] / r["gross"] for r in brs if (r.get("gross") or 0) > 0]
        L.append(f"  builder bribes (ETH + WETH to the block's fee recipient, OBSERVED on {len(brs)} buys): ${bsum:,.0f} = "
                 f"{100 * bsum / gsum:.0f} % of their GROSS · per buy share p50 {100 * (pct(shares, .5) or 0):.0f} % p90 "
                 f"{100 * (pct(shares, .9) or 0):.0f} % · capped look-ups {sum(1 for r in brs if r.get('bribe_capped'))}"
                 if gsum else f"  builder bribes ${bsum:,.0f} on {len(brs)} buys")
        est = [r for r in buys if r.get("bribe_src") == "share"]
        if est:
            L.append(f"  the other {len(est)} buys: bribe = GROSS x {100 * bsum / gsum:.0f} % (ESTIMATED, same share)" if gsum else "")
    # --- per market x month
    L.append("\n== 4. per market x month: absorbs · absorbed $ · buys · GROSS $ · NET $ (bought = window open) ==")
    mm = defaultdict(lambda: [0, 0.0, 0, 0.0, 0.0])
    for r in absorbs:
        x = mm[(r["market"], month(r["ts"]))]
        x[0] += 1
        x[1] += r.get("value_usd") or 0
    for r in buys:
        x = mm[(r["market"], month(r["ts"]))]
        x[2] += 1
        x[3] += max(r.get("gross") or 0, 0)
        x[4] += max(r.get("net") or 0, 0)
    for mk in sorted({k[0] for k in mm}):
        rows = [(mth, v) for (m2, mth), v in sorted(mm.items()) if m2 == mk]
        L.append(f"  {mk}: " + " · ".join(f"{mth} {v[0]}/${v[1]:,.0f}/{v[2]}/${v[3]:,.0f}/${v[4]:,.0f}" for mth, v in rows))
        dark = [mth for mth, v in rows if v[0] and not v[2]]
        if dark:
            L.append(f"    absorbs but NO buy (likely closed: reserves >= target, or nobody bid): {', '.join(dark)}")
    # --- est for us
    L.append("\n== 5. est. NET for us (ESTIMATED; CLAUDE.md §6: >= $2k focus · $500-2k cheap add-on · < $500 no work) ==")
    net30 = npos * scale
    km, sm = concentration(buys, lambda r: r["market"], "net")
    kd, sd = concentration(buys, lambda r: time.strftime("%Y-%m-%d", time.gmtime(r["ts"])), "net")
    kmo, smo = concentration(buys, lambda r: month(r["ts"]), "net")
    start_ts = ch.block_ts(start)
    mon = per30_by_month(buys, "net", start_ts, head_ts)       # months with no buy count as $0 (closed or quiet)
    mvals = sorted(mon.values())
    L.append(f"  NET all buyers ≈ ${net30:,.0f}/30 d (window mean) · per month (per 30 d, months >= 7 d covered, $0 "
             f"months included) median ${fmt(pct(mvals, .5))} p10 ${fmt(pct(mvals, .1))} p90 ${fmt(pct(mvals, .9))} "
             f"({len(mvals)} months)")
    if mon:
        L.append("  per month NET/30 d: " + " · ".join(f"{m} ${v:,.0f}" for m, v in sorted(mon.items())))
    for sh in (0.05, 0.10, 0.20):
        L.append(f"  us at {int(sh * 100):>2} % share ≈ ${sh * net30:,.0f}/month (mean) · ${sh * (pct(mvals, .5) or 0):,.0f} "
                 f"(median month)")
    for lbl, k, s in (("one market", km, sm), ("one day", kd, sd), ("one month", kmo, smo)):
        if s is not None:
            L.append(f"  concentration {lbl}: {k} = {100 * s:.0f} % of NET" + ("  ⚠ > 50 %" if s > 0.5 else ""))
    L.append(f"  verdict ({name} alone, 5 % share = a new bot): {verdict_text(.05 * net30, .05 * (pct(mvals, .5) or 0))}")
    L.append("  lost try: ETH = private bundle (no fee if not included) · L2 = public mempool/sequencer: a reverted buy "
             "pays gas (cents)")
    if ch.failed:
        L.append(f"\n⚠ {len(ch.failed)} calls FAILED (numbers are a LOWER bound): "
                 + "; ".join(f"{x[0][:10]}… {x[2][:50]}" for x in ch.failed[:5]))
    summ = dict(chain=name, days=a.days, start=start, head=head, markets=len(states),
                verified=sum(1 for s in states.values() if s["verified"]),
                open_now=[s["market"] for s in states.values() if s.get("open")],
                for_sale_now_usd=tot_sale, for_sale_open_usd=open_sale,
                absorbs=len(absorbs), absorbed_usd30=sum(av) * scale, buys=len(buys), gross30=gpos * scale,
                net30=net30, net_month_median=pct(mvals, .5), buyer_leader=lead_b, buyer_leader_share=lsb,
                top_market=km, top_market_share=sm, top_day=kd, top_day_share=sd,
                flash_style=(sum(1 for r in sw if (r["swaps"] or 0) > 0 or (r["flash"] or 0) > 0), len(sw)) if sw else None,
                disc_p50=pct(d, .5) if d else None, failed_calls=len(ch.failed))
    return L, summ


def merge(out_dir):
    rows = []
    for c in CHAINS:
        p = os.path.join(out_dir, c, "summary.json")
        if os.path.exists(p):
            with open(p) as f:
                rows.append(json.load(f))
    L = ["COMET all chains (from <chain>/summary.json) · $ per 30 d · ESTIMATED unless marked",
         f"  {'chain':<9} {'days':>4} {'mk':>3} {'abs/30d $':>11} {'buys':>6} {'GROSS':>9} {'NET':>9} {'5 %':>7} "
         f"{'10 %':>7} {'20 %':>7} {'lead':>5} {'for sale now (open)':>22}"]
    tot = 0.0
    for r in sorted(rows, key=lambda r: -(r.get("net30") or 0)):
        n30 = r.get("net30") or 0
        tot += n30
        L.append(f"  {r['chain']:<9} {r['days']:>4.0f} {r['markets']:>3} {fmt(r.get('absorbed_usd30')):>11} {r['buys']:>6} "
                 f"{fmt(r.get('gross30')):>9} {fmt(n30):>9} {fmt(.05 * n30):>7} {fmt(.1 * n30):>7} {fmt(.2 * n30):>7} "
                 f"{fmt(100 * (r.get('buyer_leader_share') or 0)):>4}% "
                 f"{fmt(r.get('for_sale_now_usd')):>10} ({fmt(r.get('for_sale_open_usd'))})")
    L.append(f"  TOTAL NET all buyers ≈ ${tot:,.0f}/30 d · us 5 % ${.05 * tot:,.0f} · 10 % ${.1 * tot:,.0f} · "
             f"20 % ${.2 * tot:,.0f}")
    med = sum(r.get("net_month_median") or 0 for r in rows)   # sum of per-chain median months (rough, ESTIMATED)
    L.append(f"  median months summed ≈ ${med:,.0f}/30 d all buyers · us 5 % ${.05 * med:,.0f}")
    L.append("  rule (5 % share, mean AND median month >= $500): " + verdict_text(.05 * tot, .05 * med))
    with open(os.path.join(out_dir, "report_all.txt"), "w") as f:
        f.write("\n".join(L) + "\n")
    print("\n".join(L))


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--chains", default="ethereum")
    ap.add_argument("--markets", default="", help="comma list (e.g. usdc,weth); empty = all of the chain")
    ap.add_argument("--days", type=float, default=365)
    ap.add_argument("--rps", type=float, default=1.0, help="Blockscout /api bans after bursts of ~4/s (OBSERVED)")
    ap.add_argument("--max-tx", type=int, default=400, help="tx look-ups (winner, swaps, gas) per chain, biggest buys first")
    ap.add_argument("--exit-bps", type=float, default=30, help="DEX exit cost of the bought collateral (ASSUMED 0.30 %%)")
    ap.add_argument("--out-dir", default="results/68-comet")
    ap.add_argument("--head", type=int, default=0, help="pin the end block (re-use cached logs of an earlier run)")
    ap.add_argument("--state-only", action="store_true", help="verify markets + reserves/target/for sale NOW, no logs")
    ap.add_argument("--merge", action="store_true", help="only merge <chain>/summary.json into report_all.txt")
    a = ap.parse_args()
    if a.merge:
        return merge(a.out_dir)
    for c in a.chains.split(","):
        if c.strip() not in CHAINS:
            sys.exit(f"unknown chain {c}: {list(CHAINS)}")
    t0 = time.time()
    for c in a.chains.split(","):
        try:
            run_chain(c.strip(), a, lambda s: print(s, flush=True))
        except Exception as e:             # one chain must not kill a 10-chain run
            print(f"\n{c}: FAILED {str(e)[:200]}", flush=True)
    if not a.state_only:
        merge(a.out_dir)
    print(f"\ndone in {(time.time() - t0) / 60:.1f} min")


if __name__ == "__main__":
    main()
