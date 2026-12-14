#!/usr/bin/env python3
"""
Idea D - Liquity v2 (BOLD) + forks: are the liquidation rewards worth a module for us?  DATA STUDY, no bot code.

Why it may fit (liquity/bold contracts/src, read 2026-11-22, EXACT):
  TroveManager.batchLiquidateTroves(uint256[]) - anyone may call; the Stability Pool (or redistribution) absorbs the
  debt, so the caller needs NO capital. Caller gets, per trove: ETH_GAS_COMPENSATION = 0.0375 WETH (GasPool) +
  min(collSPPortion / COLL_GAS_COMPENSATION_DIVISOR (200), COLL_GAS_COMPENSATION_CAP (2 coll)) of the collateral.
  A losing call reverts (NothingToLiquidate) -> costs only the gas used until the revert.
  Forks may change the constants: the study measures them per branch from the events (IMPLIED) and, where an explorer
  gives verified source (Ethereum Blockscout), greps them (SOURCE).

Per chain (one run = one chain list):
  1 Liquidation(10 x uint256) logs by topic only (any emitter = every fork) + seed registries -> TroveManagers
  2 per tx: TroveOperation(op = liquidate = 5) logs -> troves, debt, coll (EXACT); gas used x price (+ L1 fee)
  3 reward = gas-comp token (Transfer of exactly _boldGasCompensation in the tx -> token) x DefiLlama 5-min price
           + _collGasCompensation x _price (branch oracle, 18 dec USD)  ->  NET = reward - gas   (per tx)
  4 race: Chainlink feed of the branch (PriceFeed slot 2 -> ethUsdOracle) -> first AnswerUpdated after which the
          trove's ICR < MCR -> blocks / seconds until the liquidation (ESTIMATED for LST branches: rate held fixed)
  5 live: every open trove now (getLatestTroveData x lastGoodPrice) -> ICR buckets near MCR
Data (free only): Ethereum = eth.blockscout.com logs + publicnode eth_call; other chains = Envio HyperSync
(ENVIO_API_TOKEN, env only) + public RPC. Topics/selectors keccak-verified in tools/test_liquity_study.py.
Output: results/70-liquity/<chain>/ report.txt, liquidations.csv, txs.csv, monthly.csv, live.csv, forks.json
Run:  python3 tools/liquity_study.py --chains ethereum --days 7          (small sample first)
      ENVIO_API_TOKEN=... python3 tools/liquity_study.py --chains hyperevm,arbitrum,scroll --days 180   (A1 / Mac)
Read-only: eth_call / getLogs only, never sends a transaction.
"""
import argparse
import csv
import json
import os
import re
import sys
import time
from collections import Counter, defaultdict
from concurrent.futures import ThreadPoolExecutor

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import dutch_auction_study as d  # noqa: E402  (Blockscout / HyperSync / RPC / DefiLlama data layer)

# ------------------------------------------------------------------ topics + selectors (keccak-verified in the test)
T_LIQUIDATION = "0x7243af9a1cff94d3429b2ee00b78c1c10589259f20dc167cb67704f38f9e824e"  # Liquidation(uint256 x10)
T_TROVE_OP = "0x962110f281c1213763cd97a546b337b3cbfd25a31ea9723e9d8b7376ba45da1a"     # TroveOperation(u256,u8,u256,u256,u256,i256,u256,i256)
T_REDEMPTION = "0x84ec8e1674d62e3a8ff294b1a7f53527d2d10291765fadf94e0ce431b2334334"   # Redemption(uint256 x6)
T_ANSWER = "0x0559884fd3a460db3073b7fc896cc77986f16e378210ded43186175bf646fc5f"       # AnswerUpdated(int256,uint256,uint256)
T_TRANSFER = "0xddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef"     # Transfer(address,address,uint256)
OP_LIQUIDATE = 5    # ITroveEvents.Operation: openTrove, closeTrove, adjustTrove, adjustTroveInterestRate,
#                     applyPendingDebt, liquidate (=5), redeemCollateral, ...

SEL = {"coll_registry": "0x45a74626", "total_colls": "0x30504b6f", "get_tm": "0x0bc17feb", "get_token": "0xe4b50cb8",
       "trove_count": "0x4aff96e1", "trove_at": "0x1ef11b62", "latest_trove": "0xaad3f404", "last_good": "0x0490be83",
       "mcr": "0x794e5724", "bo": "0x77553ad4", "sp": "0x048c661d", "coll_token": "0x31b8c946", "eth_usd": "0x8a97f9c9",
       "aggregator": "0x245a7bfc", "phase_id": "0x58303b10", "phase_agg": "0xc1597304", "symbol": "0x95d89b41",
       "batch_liq": "0xef49a6b4", "sp_deposits": "0xf71c6940", "decimals": "0x313ce567"}

# Liquity v2 constants (liquity/bold contracts/src/Dependencies/Constants.sol, read 2026-11-22, EXACT)
BOLD_CONST = dict(ETH_GAS_COMPENSATION=0.0375e18, COLL_GAS_COMPENSATION_DIVISOR=200, COLL_GAS_COMPENSATION_CAP=2e18)

CHAINS = {
    # seeds = stablecoins whose collateralRegistryAddress() lists branches even without a liquidation in the window
    "ethereum": dict(id=1, blockscout="https://eth.blockscout.com", rpc="https://ethereum-rpc.publicnode.com",
                     block_s=12.0, llama="ethereum", wnative="0xc02aaa39b223fe8d0a0e5c4f27ead9083c756cc2",
                     seeds={"BOLD": "0x6440f144b7e50d6a8439336510312d2f54beb01d",     # Liquity v2 (on-chain OK)
                            "USDaf": "0x9cf12ccd6020b6888e4d4c4e4c7aca33c1eb91f8",    # Asymmetry (on-chain OK)
                            "ebUSD": "0x09fd37d9aa613789c517e76df1c53aece2b60df4"}),  # Ebisu (symbol OK, no getter)
    "hyperevm": dict(id=999, hs_host="hyperliquid", blockscout=None, rpc="https://rpc.hyperliquid.xyz/evm", block_s=1.0, llama="hyperliquid",
                     wnative="0x5555555555555555555555555555555555555555",
                     seeds={"feUSD": "0x02c6a2fa58cc01a18b8d9e00ea48d65e4df26c70"}),   # Felix (on-chain OK)
    "arbitrum": dict(id=42161, blockscout=None, rpc="https://arbitrum-one-rpc.publicnode.com", block_s=0.25,
                     llama="arbitrum", wnative="0x82af49447d8a07e3bd95bd0d56f35241523fbab1", seeds={}),
    "scroll": dict(id=534352, blockscout=None, rpc="https://rpc.scroll.io", block_s=3.0, llama="scroll",
                   wnative="0x5300000000000000000000000000000000000004", seeds={}),
    "base": dict(id=8453, blockscout=None, rpc="https://base-rpc.publicnode.com", block_s=2.0, llama="base",
                 wnative="0x4200000000000000000000000000000000000006", seeds={}),
    "optimism": dict(id=10, blockscout=None, rpc="https://optimism-rpc.publicnode.com", block_s=2.0, llama="optimism",
                     wnative="0x4200000000000000000000000000000000000006", seeds={}),
    "sonic": dict(id=146, blockscout=None, rpc="https://rpc.soniclabs.com", block_s=1.0, llama="sonic",
                  wnative="0x039e2fb66102314ce7b64ce5ce3e5183bc94ad38", seeds={}),
    "avalanche": dict(id=43114, blockscout=None, rpc="https://avalanche-c-chain-rpc.publicnode.com", block_s=2.0,
                      llama="avax", wnative="0xb31f66aa3c1e785363f0875a1b74e27b85fd66c7", seeds={}),
    "berachain": dict(id=80094, blockscout=None, rpc="https://rpc.berachain.com", block_s=2.0, llama="berachain",
                      wnative="0x6969696969696969696969696969696969696969", seeds={}),
}
DEFAULT_CHAINS = "ethereum,hyperevm,arbitrum,scroll,base,optimism,sonic,avalanche,berachain"
ZERO = "0x" + "0" * 40


# ------------------------------------------------------------------ pure decoders (tested offline)
def words(h):
    return d.words(h)


def s256(x):
    return x - (1 << 256) if x >= 1 << 255 else x


def decode_liquidation(data_hex):
    """Liquidation log data -> dict of raw ints (10 words, all uint256). None if shorter."""
    w = words(data_hex)
    if len(w) < 10:
        return None
    k = ["debt_offset", "debt_redist", "gas_comp", "coll_gas_comp", "coll_sp", "coll_redist", "coll_surplus",
         "L_coll", "L_debt", "price"]
    return dict(zip(k, w[:10]))


def decode_trove_op(topic1, data_hex):
    """TroveOperation -> (troveId, op, debt_change, coll_change) ; debt/coll changes are signed (int256)"""
    w = words(data_hex)
    if len(w) < 7:
        return None
    return dict(trove=int(topic1, 16), op=w[0], rate=w[1], debt_redist=w[2], upfront=w[3], debt_change=s256(w[4]),
                coll_redist=w[5], coll_change=s256(w[6]))


def decode_latest_trove(ret_hex):
    """getLatestTroveData -> (entireDebt, entireColl, annualInterestRate) (LatestTroveData.sol field order)"""
    w = words(ret_hex)
    if len(w) < 7:
        return None
    return dict(debt=w[0], coll=w[1], rate=w[6])


def liq_values(lq):
    """totals of one Liquidation event: debt (18 dec coin), coll (18 dec coll token), reward parts (raw)"""
    debt = lq["debt_offset"] + lq["debt_redist"]
    coll = lq["coll_gas_comp"] + lq["coll_sp"] + lq["coll_redist"] + lq["coll_surplus"]
    return dict(debt=debt, coll=coll, coll_usd=coll * lq["price"] / 1e36, debt_usd=debt / 1e18,
                coll_gas_usd=lq["coll_gas_comp"] * lq["price"] / 1e36)


def implied_coll_divisor(lq):
    """collGasComp = min(collSPPortion / DIV, CAP) and collSPPortion = collGasComp + collSP + surplus-from-offset.
    With no redistribution, collSPPortion = coll_gas + coll_sp + coll_surplus -> DIV = collSPPortion / collGasComp.
    None when redistribution happened (surplus split is ambiguous) or no coll gas comp."""
    if lq["coll_gas_comp"] == 0 or lq["debt_redist"] or lq["coll_redist"]:
        return None
    return (lq["coll_gas_comp"] + lq["coll_sp"] + lq["coll_surplus"]) / lq["coll_gas_comp"]


def threshold_price(debt, coll, mcr):
    """price (18 dec) below which ICR = coll * p / debt < MCR  ->  p* = debt * MCR / coll"""
    return debt * mcr / coll if coll else None


def crossing(updates, liq_block, p_star):
    """updates = [(block, ts, price18)] sorted. The first update of the last uninterrupted run of prices < p_star that
    ends before (or in) liq_block. Returns (block, ts) or ('above', None) if the last update before the liquidation
    is still above p_star (not driven by this feed: interest / redistribution / LST rate), or (None, None) if no data."""
    before = [u for u in updates if u[0] <= liq_block]
    if not before or p_star is None:
        return None, None
    if before[-1][2] >= p_star:
        return "above", None
    i = len(before) - 1
    while i > 0 and before[i - 1][2] < p_star:
        i -= 1
    if i == 0:
        return None, None                         # below since before the data starts: unknown start
    return before[i][0], before[i][1]


def reward_for_trove(coll, price, gas_comp_token_usd, div=200, cap=2e18, gas_comp=0.0375e18):
    """expected liquidator reward (USD) if this trove is liquidated fully via the SP (live pipeline, ESTIMATED)"""
    cg = min(coll / div, cap)
    return gas_comp / 1e18 * gas_comp_token_usd + cg * price / 1e36


def pct(xs, q):
    return d.pct(xs, q)


def share_top(counter):
    tot = sum(counter.values())
    return [(k, v, v / tot if tot else 0) for k, v in counter.most_common(5)]


# ------------------------------------------------------------------ chain access
class LChain(d.Chain):
    """dutch_auction_study.Chain + topic-only logs, receipts with gas, HyperSync tx fields we need"""

    def __init__(self, name, rps, say):
        d.CHAIN_CFG[name] = CHAINS[name]
        super().__init__(name, rps, say)
        self.txs = {}                           # hash -> dict(frm, to, gas_used, gas_price, l1_fee, input)
        self.discover_budget = 900.0            # s; Blockscout v1 topic-only scans time out / 429 (OBSERVED 2026-11-23)

    def rpc(self, method, params):
        out = d.http_json(self.cfg["rpc"], {"jsonrpc": "2.0", "id": 1, "method": method, "params": params},
                          lim=self.lim_rpc)
        return out.get("result")

    def block_at_ts(self, ts, hi, hi_ts):
        """binary search the first block with timestamp >= ts (RPC, ~25 calls)"""
        lo = max(1, hi - int((hi_ts - ts) / self.cfg["block_s"] * 3))
        while True:
            b = self.rpc("eth_getBlockByNumber", [hex(lo), False])
            if b is None or int(b["timestamp"], 16) <= ts or lo == 1:
                break
            lo = max(1, lo - (hi - lo))
        while hi - lo > 1:
            mid = (lo + hi) // 2
            b = self.rpc("eth_getBlockByNumber", [hex(mid), False])
            if b and int(b["timestamp"], 16) < ts:
                lo = mid
            else:
                hi = mid
        return hi

    # --- topic-only logs (discovery of every fork)
    def topic_logs(self, topic0, start, end):
        key = f"{self.name}_any_{topic0[:10]}_{start // 1000}_{end // 1000}.json"
        path = os.path.join(self.cache_dir, key) if self.cache_dir else None
        if path and os.path.exists(path):
            with open(path) as f:
                got = json.load(f)
            for h, t in got.get("txs", {}).items():
                self.txs.setdefault(h, t)
            return got["logs"]
        if self.use_hs:
            logs = self.hs(None, [topic0], start, end)
        else:
            logs, stack, n, t0 = [], [(start, end)], 0, time.time()
            while stack:
                if time.time() - t0 > self.discover_budget:
                    self.say(f"  topic-only discovery over its {self.discover_budget:.0f} s budget -> seed registries only")
                    return []
                a, b = stack.pop()
                url = (f"{self.cfg['blockscout']}/api?module=logs&action=getLogs&fromBlock={a}&toBlock={b}"
                       f"&topic0={topic0}")
                try:
                    res = d.http_json(url, lim=self.lim_bs, timeout=60, retries=2).get("result") or []
                except Exception as e:
                    if b - a > 20_000:          # a topic-only scan over a big range times out: halve it (bounded)
                        mid = (a + b) // 2
                        stack += [(mid + 1, b), (a, mid)]
                        self.say(f"    topic {topic0[:10]} {a}..{b}: {str(e)[:40]} -> split")
                        continue
                    self.say(f"  topic-only discovery failed ({str(e)[:60]}) -> seed registries only")
                    return []
                if not isinstance(res, list):
                    raise RuntimeError(f"blockscout: {str(res)[:200]}")
                n += 1
                if len(res) >= 1000 and b > a:
                    mid = (a + b) // 2
                    stack += [(mid + 1, b), (a, mid)]
                    continue
                for x in res:
                    t = x["topics"] + [None] * (4 - len(x["topics"]))
                    logs.append(dict(address=x["address"].lower(), topic0=t[0], topic1=t[1], topic2=t[2],
                                     topic3=t[3], data=x["data"], block=int(x["blockNumber"], 16),
                                     ts=int(x["timeStamp"], 16), tx=x["transactionHash"].lower(),
                                     log_index=int(x["logIndex"] or "0x0", 16)))
            logs.sort(key=lambda r: (r["block"], r["log_index"]))
        if path:
            with open(path, "w") as f:
                json.dump(dict(logs=logs, txs={lg["tx"]: self.txs[lg["tx"]] for lg in logs if lg["tx"] in self.txs}), f)
        return logs

    def hs(self, addresses, topics, start, end):
        """HyperSync logs (+ their txs with gas fields into self.txs). addresses None = any emitter."""
        url = os.environ.get(f"HYPERSYNC_URL_{self.name.upper()}") or \
            f"https://{self.cfg.get('hs_host', self.cfg['id'])}.hypersync.xyz/query"
        hdr = dict(d.UA, Authorization=f"Bearer {self.token}")
        sel = {"topics": [topics]}
        if addresses:
            sel["address"] = addresses
        fields = {"log": ["block_number", "transaction_hash", "log_index", "address", "topic0", "topic1", "topic2",
                          "topic3", "data"], "block": ["number", "timestamp"],
                  "transaction": ["hash", "from", "to", "input", "gas_used", "effective_gas_price", "l1_fee"]}
        out, frm, last = [], start, time.time()
        while frm <= end:
            q = {"from_block": frm, "to_block": end + 1, "logs": [sel], "field_selection": fields}
            try:
                dd = d.http_json(url, q, headers=hdr, timeout=120)
            except RuntimeError as e:          # a chain without the l1_fee column: retry once without it
                if "l1_fee" not in fields["transaction"] or "HTTP 4" not in str(e):
                    raise
                self.say(f"    hypersync: {str(e)[:80]} -> retry without l1_fee")
                fields["transaction"].remove("l1_fee")
                continue
            for part in dd.get("data", []):
                for b in part.get("blocks") or []:
                    v = b["timestamp"]
                    self.ts_cache[int(b["number"])] = int(v, 16) if isinstance(v, str) else int(v)
                for t in part.get("transactions") or []:
                    self.txs[t["hash"].lower()] = dict(frm=(t.get("from") or "").lower(), to=(t.get("to") or "").lower(),
                                                       input=(t.get("input") or "")[:10], gas_used=hexint(t.get("gas_used")),
                                                       gas_price=hexint(t.get("effective_gas_price")),
                                                       l1_fee=hexint(t.get("l1_fee")))
                for lg in part.get("logs") or []:
                    out.append(dict(address=lg["address"].lower(), topic0=lg.get("topic0"), topic1=lg.get("topic1"),
                                    topic2=lg.get("topic2"), topic3=lg.get("topic3"), data=lg.get("data") or "0x",
                                    block=int(lg["block_number"]), ts=None, tx=lg["transaction_hash"].lower(),
                                    log_index=int(lg["log_index"])))
            nxt = dd.get("next_block")
            if time.time() - last > 15:
                last = time.time()
                self.say(f"    hypersync {topics[0][:10]} at block {nxt} / {end}")
            if not nxt or nxt <= frm:
                break
            frm = nxt
        for lg in out:
            lg["ts"] = self.ts_cache.get(lg["block"], 0)
        return sorted(out, key=lambda r: (r["block"], r["log_index"]))

    def logs(self, address, topic0, start, end):
        """Blockscout: v2 address logs (v1 getLogs is 429 for shared cloud IPs, OBSERVED 2026-11-22), topic filter
        here; HyperSync: the parent's cached path"""
        if self.cfg["blockscout"] and not self.use_hs:
            return [lg for lg in self.addr_logs(address, start, end) if lg["topic0"] == topic0]
        return super().logs(address, topic0, start, end)

    def fill_tx_hash(self, lg):
        """Blockscout v2 address logs often carry transaction_hash "" (OBSERVED 2026-11-23, 12,512 of 14,985 on the
        BOLD WETH TM): one v1 getLogs for that single block + address, matched by log index"""
        if lg["tx"]:
            return lg["tx"]
        url = (f"{self.cfg['blockscout']}/api?module=logs&action=getLogs&fromBlock={lg['block']}&toBlock={lg['block']}"
               f"&address={lg['address']}&topic0={lg['topic0']}")
        try:
            res = d.http_json(url, lim=self.lim_bs, timeout=60, retries=5).get("result") or []
        except Exception as e:
            self.say(f"    tx hash of block {lg['block']} log {lg['log_index']}: {str(e)[:60]}")
            return ""
        for x in res if isinstance(res, list) else []:
            if int(x.get("logIndex") or "0x0", 16) == lg["log_index"]:
                lg["tx"] = x["transactionHash"].lower()
                lg["ts"] = lg["ts"] or int(x["timeStamp"], 16)
        return lg["tx"]

    def addr_logs(self, address, start, end):
        """every log of one address in [start, end] via Blockscout v2 (newest first, 50 per page), cached on disk"""
        address = address.lower()
        if not hasattr(self, "_al"):
            self._al = {}
        if address in self._al:
            return self._al[address]
        key = f"{self.name}_v2_{address}_{start // 1000}_{end // 1000}.json"
        path = os.path.join(self.cache_dir, key) if self.cache_dir else None
        if path and os.path.exists(path):
            with open(path) as f:
                self._al[address] = json.load(f)
            return self._al[address]
        url, params, out, pages, last = f"{self.cfg['blockscout']}/api/v2/addresses/{address}/logs", "", [], 0, time.time()
        while True:
            x = d.http_json(url + params, lim=self.lim_bs, timeout=60)
            items = x.get("items") or []
            for it in items:
                b = int(it["block_number"])
                if start <= b <= end:
                    tp = [(t or "").lower() or None for t in (it.get("topics") or [])] + [None] * 4
                    out.append(dict(address=address, topic0=tp[0], topic1=tp[1], topic2=tp[2], topic3=tp[3],
                                    data=it.get("data") or "0x", block=b, ts=iso_ts(it.get("block_timestamp")),
                                    tx=(it.get("transaction_hash") or "").lower(), log_index=int(it.get("index") or 0)))
            pages += 1
            if time.time() - last > 15:
                last = time.time()
                self.say(f"    v2 logs {address[:10]}..: page {pages}, at block {items[-1]['block_number'] if items else '-'}"
                         f" (stop at {start})")
            nxt = x.get("next_page_params")
            if not nxt or not items or int(items[-1]["block_number"]) < start:
                break
            params = "?" + "&".join(f"{k}={v}" for k, v in nxt.items())
        out.sort(key=lambda r: (r["block"], r["log_index"]))
        if path:
            with open(path, "w") as f:
                json.dump(out, f)
        self._al[address] = out
        return out

    def _logs_hs(self, addresses, topics, start, end):     # parent's logs() -> our HyperSync client (host slug)
        return self.hs(addresses, topics, start, end)

    def tx_full(self, h):
        """tx gas + all its logs. Blockscout v2 (2 calls, cached on disk); HyperSync: filled by bulk queries"""
        path = os.path.join(self.cache_dir, f"tx_{h}.json") if self.cache_dir else None
        if path and os.path.exists(path):
            with open(path) as f:
                return json.load(f)
        if self.use_hs or not self.cfg["blockscout"]:
            return None
        bs = self.cfg["blockscout"]
        t = d.http_json(f"{bs}/api/v2/transactions/{h}", lim=self.lim_bs)
        items, params = [], ""
        for _ in range(20):                    # paginated, 50 per page
            lg = d.http_json(f"{bs}/api/v2/transactions/{h}/logs{params}", lim=self.lim_bs)
            items += lg.get("items") or []
            nxt = lg.get("next_page_params")
            if not nxt:
                break
            params = "?" + "&".join(f"{k}={v}" for k, v in nxt.items())
        logs = []
        for x in items:
            tp = [(tt or None) for tt in (x.get("topics") or [])] + [None] * 4
            logs.append(dict(address=((x.get("address") or {}).get("hash") or "").lower(), topic0=tp[0],
                             topic1=tp[1], topic2=tp[2], topic3=tp[3], data=x.get("data") or "0x",
                             log_index=int(x.get("index") or 0)))
        info = dict(frm=((t.get("from") or {}).get("hash") or "").lower(),
                    to=(((t.get("to") or {}) or {}).get("hash") or "").lower(),
                    input=(t.get("raw_input") or "")[:10], gas_used=int(t.get("gas_used") or 0),
                    gas_price=int(t.get("gas_price") or 0), l1_fee=int(t.get("l1_fee") or 0) if t.get("l1_fee") else 0,
                    status=t.get("status"), ts=iso_ts(t.get("timestamp")), logs=logs)
        if path:
            with open(path, "w") as f:
                json.dump(info, f)
        return info

    def source_constants(self, addr):
        """verified source (Blockscout v2 only) -> the 3 reward constants as written, or {} if not available"""
        if not self.cfg["blockscout"] or self.use_hs:
            return {}
        try:
            sc = d.http_json(f"{self.cfg['blockscout']}/api/v2/smart-contracts/{addr}", lim=self.lim_bs)
        except Exception:
            return {}
        src = (sc.get("source_code") or "") + "".join(x.get("source_code") or "" for x in sc.get("additional_sources") or [])
        out = {}
        for k in ("ETH_GAS_COMPENSATION", "COLL_GAS_COMPENSATION_DIVISOR", "COLL_GAS_COMPENSATION_CAP", "MIN_DEBT"):
            m = re.search(rf"constant\s+{k}\s*=\s*([^;]+);", src)
            if m:
                out[k] = m.group(1).strip()
        out["verified_name"] = sc.get("name")
        return out


def iso_ts(v):
    if not v:
        return 0
    import calendar
    return calendar.timegm(time.strptime(v[:19], "%Y-%m-%dT%H:%M:%S"))


def hexint(v):
    if v is None:
        return 0
    return int(v, 16) if isinstance(v, str) else int(v)


# ------------------------------------------------------------------ discovery
def addr_word(r):
    return "0x" + r[-40:] if r and len(r) >= 42 and int(r, 16) else None


def discover(ch, liq_logs, say):
    """TroveManagers: emitters of Liquidation + branches of the seed registries. -> {tm: meta}"""
    tms = {}
    for name, tok in ch.cfg["seeds"].items():
        sym = sym_of(ch, tok)
        cr = addr_word(ch.call(tok, SEL["coll_registry"]))
        if not cr:
            say(f"  seed {name} {tok}: symbol {sym!r}, no collateralRegistryAddress() -> only topic discovery")
            continue
        n = ch.call_uint(cr, SEL["total_colls"]) or 0
        for i in range(n):
            a = format(i, "064x")
            tm = addr_word(ch.call(cr, SEL["get_tm"] + a))
            coll = addr_word(ch.call(cr, SEL["get_token"] + a))
            if tm:
                tms[tm] = dict(fork=sym or name, registry=cr, coll_token=coll, branch=i)
        say(f"  seed {name}: {sym} registry {cr} -> {n} branches")
    for lg in liq_logs:
        tms.setdefault(lg["address"], dict(fork="?", registry=None, coll_token=None, branch=None))
    for tm, m in tms.items():
        sp = addr_word(ch.call(tm, SEL["sp"]))
        m["sp"] = sp
        if sp and not m["coll_token"]:
            m["coll_token"] = addr_word(ch.call(sp, SEL["coll_token"]))
        if m["fork"] == "?" and sp:
            bold = addr_word(ch.call(sp, "0x630afce5"))      # boldToken()
            m["fork"] = sym_of(ch, bold) or "?"
        m["coll_sym"] = sym_of(ch, m["coll_token"]) if m["coll_token"] else "?"
        bo = addr_word(ch.call(tm, SEL["bo"]))
        m["borrower_ops"] = bo
        m["mcr"] = ch.call_uint(bo, SEL["mcr"]) if bo else None
        pf = None
        try:
            pf = addr_word(ch.rpc("eth_getStorageAt", [tm, "0x2", "latest"]))   # LiquityBase slot 2 = priceFeed
        except Exception:
            pf = None
        m["price_feed"] = pf if pf and ch.call_uint(pf, SEL["last_good"]) else None
        m["last_good_price"] = ch.call_uint(m["price_feed"], SEL["last_good"]) if m["price_feed"] else None
        r = ch.call(m["price_feed"], SEL["eth_usd"]) if m["price_feed"] else None
        m["cl_proxy"] = addr_word(r[:66]) if r and len(r) >= 194 else None
        m["cl_decimals"] = int(r[130:194], 16) if m["cl_proxy"] else None
        m["source"] = ch.source_constants(tm)
    return tms


def sym_of(ch, tok):
    if not tok:
        return None
    r = ch.call(tok, SEL["symbol"])
    if not r or len(r) < 130:
        return None
    try:
        b = bytes.fromhex(r[2:])
        n = int.from_bytes(b[32:64], "big")
        return b[64:64 + n].decode(errors="replace")
    except Exception:
        return None


def chainlink_updates(ch, proxy, decimals, start, end, say):
    """[(block, ts, price18)] from the current + previous phase aggregators of a Chainlink proxy"""
    pid = ch.call_uint(proxy, SEL["phase_id"])
    aggs = []
    if pid:
        for p in (pid, pid - 1):
            if p > 0:
                a = addr_word(ch.call(proxy, SEL["phase_agg"] + format(p, "064x")))
                if a:
                    aggs.append(a)
    else:
        a = addr_word(ch.call(proxy, SEL["aggregator"]))
        aggs = [a] if a else []
    ups = []
    for a in aggs:
        try:
            for lg in ch.logs(a, T_ANSWER, start, end):
                ts = lg["ts"] or (words(lg["data"]) or [0])[0]       # AnswerUpdated data = updatedAt
                ups.append((lg["block"], ts, s256(int(lg["topic1"], 16)) * 10 ** (18 - decimals)))
        except Exception as e:
            say(f"    chainlink {a}: {str(e)[:80]}")
    return sorted(set(ups))


# ------------------------------------------------------------------ the study of one chain
def study(chain, a, say):
    out_dir = os.path.join(a.out_dir, chain)
    os.makedirs(out_dir, exist_ok=True)
    ch = LChain(chain, a.rps, say)
    ch.discover_budget = a.discover_budget
    ch.cache_dir = os.path.join(a.cache_dir, chain)
    os.makedirs(ch.cache_dir, exist_ok=True)
    head, head_ts = ch.head()
    if a.end_block:                             # pin the window (re-use cached logs of an earlier run)
        head = a.end_block
        head_ts = int(ch.rpc("eth_getBlockByNumber", [hex(head), False])["timestamp"], 16)
    start = ch.block_at_ts(head_ts - a.days * 86400, head, head_ts)
    say(f"[{chain}] blocks {start}..{head} ({a.days} d), logs via {'HyperSync' if ch.use_hs else 'Blockscout'}")

    liq_logs = ch.topic_logs(T_LIQUIDATION, start, head)
    say(f"  {len(liq_logs)} Liquidation logs (topic only) from {len(set(l['address'] for l in liq_logs))} emitters")
    red_logs = []
    if a.redemptions:
        red_logs = ch.topic_logs(T_REDEMPTION, start, head)
        say(f"  {len(red_logs)} Redemption logs from {len(set(l['address'] for l in red_logs))} emitters")
    tms = discover(ch, liq_logs, say)
    for tm, m in tms.items():
        say(f"  TM {tm} {m['fork']}/{m['coll_sym']} MCR {fmt_pct(m['mcr'])} feed {m['cl_proxy'] or '-'}"
            f" src {m['source'] or '-'}")

    if not ch.use_hs:                           # Blockscout: each TM's own logs (v2) -> its Liquidation logs
        seen = {(lg["tx"], lg["log_index"]) for lg in liq_logs}
        for tm in tms:
            for lg in ch.logs(tm, T_LIQUIDATION, start, head):
                if (lg["tx"], lg["log_index"]) not in seen:
                    liq_logs.append(lg)
        liq_logs.sort(key=lambda r: (r["block"], r["log_index"]))
        miss = [lg for lg in liq_logs if not lg["tx"]]
        for lg in miss:
            ch.fill_tx_hash(lg)
        liq_logs = [lg for lg in liq_logs if lg["tx"]]
        say(f"  {len(liq_logs)} Liquidation logs after per-TM v2 logs ({len(miss)} tx hashes filled via v1,"
            f" {sum(1 for lg in miss if not lg['tx'])} still missing -> dropped)")

    # trove-level rows: HyperSync = one TroveOperation query for all TMs; Blockscout = per liquidation tx
    liq_txs = sorted({lg["tx"] for lg in liq_logs if lg["address"] in tms})
    txlogs = defaultdict(list)
    if ch.use_hs:                               # gas-comp token stays ASSUMED = wrapped native (no tx logs here)
        want = set(liq_txs)
        for lg in ch.hs(sorted(tms), [T_TROVE_OP], start, head):
            if lg["tx"] in want:
                txlogs[lg["tx"]].append(lg)
    else:
        last = time.time()
        for i, h in enumerate(liq_txs):
            info = ch.tx_full(h)
            if info:
                ch.txs[h] = {k: v for k, v in info.items() if k != "logs"}
                txlogs[h] = info["logs"]
        for lg in liq_logs:
            if not lg["ts"]:
                lg["ts"] = ch.txs.get(lg["tx"], {}).get("ts") or 0
            if time.time() - last > 15:
                last = time.time()
                say(f"    tx details {i + 1}/{len(liq_txs)}")

    # prices (DefiLlama 5-min): gas-comp token (= wrapped native, checked by the Transfer amount), native for gas
    pcache = {}
    rows, txrows = [], []
    for lg in liq_logs:
        if lg["address"] not in tms:
            continue
        m = tms[lg["address"]]
        lq = decode_liquidation(lg["data"])
        if not lq:
            continue
        v = liq_values(lq)
        t = ch.txs.get(lg["tx"], {})
        logs = txlogs.get(lg["tx"], [])
        ops = [decode_trove_op(x["topic1"], x["data"]) for x in logs
               if (x.get("topic0") or "").lower() == T_TROVE_OP and (x.get("address") or lg["address"]) == lg["address"]
               and x.get("topic1")]
        ops = [o for o in ops if o and o["op"] == OP_LIQUIDATE]
        gas_tok = None
        for x in logs:                         # Transfer(GasPool -> liquidator, exactly the gas comp) -> token
            if (x.get("topic0") or "").lower() == T_TRANSFER and lq["gas_comp"] and words(x["data"])[:1] == [lq["gas_comp"]]:
                gas_tok = x["address"].lower()
        tok_px = d.llama_at(ch.cfg["llama"], [ch.cfg["wnative"], m["coll_token"] or ch.cfg["wnative"]], lg["ts"], pcache)
        nat = tok_px.get(ch.cfg["wnative"])
        nat_usd = nat[0] if nat else None
        coll_llama = tok_px.get(m["coll_token"]) if m["coll_token"] else None
        gas_comp_usd = lq["gas_comp"] / 1e18 * nat_usd if nat_usd is not None else None
        reward = v["coll_gas_usd"] + (gas_comp_usd or 0)
        gas_wei = (t.get("gas_used") or 0) * (t.get("gas_price") or 0) + (t.get("l1_fee") or 0)
        gas_usd = gas_wei / 1e18 * nat_usd if nat_usd is not None and t.get("gas_used") else None
        n_tr = len(ops) or (round(lq["gas_comp"] / BOLD_CONST["ETH_GAS_COMPENSATION"]) if lq["gas_comp"] else 0)
        txrow = dict(chain=chain, fork=m["fork"], branch=m["coll_sym"], tm=lg["address"], tx=lg["tx"], block=lg["block"],
                     ts=lg["ts"], day=time.strftime("%Y-%m-%d", time.gmtime(lg["ts"])), month=d.month(lg["ts"]),
                     liquidator=t.get("frm", ""), contract=t.get("to", ""), selector=t.get("input", ""),
                     troves=n_tr, debt_usd=v["debt_usd"], coll_usd=v["coll_usd"],
                     redistributed=bool(lq["debt_redist"]), gas_comp_raw=lq["gas_comp"],
                     gas_comp_per_trove=(lq["gas_comp"] / n_tr / 1e18) if n_tr else None,
                     gas_comp_token=gas_tok or "", coll_gas_comp=lq["coll_gas_comp"] / 1e18,
                     implied_div=implied_coll_divisor(lq), price=lq["price"] / 1e18,
                     llama_ratio=(lq["price"] / 1e18 / coll_llama[0]) if coll_llama and coll_llama[0] else None,
                     native_usd=nat_usd, reward_usd=reward, gas_usd=gas_usd,
                     net_usd=(reward - gas_usd) if gas_usd is not None else None,
                     gas_used=t.get("gas_used"), gas_gwei=(t.get("gas_price") or 0) / 1e9,
                     swaps=sum(1 for x in logs if (x.get("topic0") or "").lower() in d.swap_topics()))
        txrows.append(txrow)
        m["last_liq_price"] = lq["price"]
        for o in ops:
            rows.append(dict(txrow, trove=hex(o["trove"]), t_debt=-o["debt_change"] / 1e18, t_coll=-o["coll_change"] / 1e18,
                             t_coll_usd=-o["coll_change"] * lq["price"] / 1e36))

    # race: blocks / seconds from the oracle crossing to the liquidation (Chainlink feeds only)
    feeds = {}
    for tm, m in tms.items():
        if m["cl_proxy"] and any(r["tm"] == tm for r in rows):
            if m["cl_proxy"] not in feeds:
                pad = int(86400 / ch.cfg["block_s"])
                feeds[m["cl_proxy"]] = chainlink_updates(ch, m["cl_proxy"], m["cl_decimals"] or 8,
                                                         max(0, start - pad), head, say)
                say(f"  chainlink {m['cl_proxy']}: {len(feeds[m['cl_proxy']])} updates")
    for r in rows:
        m = tms[r["tm"]]
        ups = feeds.get(m["cl_proxy"]) if m["cl_proxy"] else None
        r["blocks_after"] = r["secs_after"] = None
        r["trigger"] = "n/a"
        if not ups or not m["mcr"] or not r["t_coll"]:
            continue
        at = [u for u in ups if u[0] <= r["block"]]
        if not at:
            continue
        ratio = r["price"] * 1e18 / at[-1][2]          # branch price / feed price (LST rate, ~1 for WETH)
        p_star = threshold_price(r["t_debt"] * 1e18, r["t_coll"] * 1e18, m["mcr"]) / ratio
        cb, cts = crossing(ups, r["block"], p_star)
        if cb == "above":
            r["trigger"] = "not-price"
        elif cb is None:
            r["trigger"] = "unknown-start"
        else:
            r["trigger"] = "price"
            r["blocks_after"], r["secs_after"] = r["block"] - cb, r["ts"] - cts

    live = live_pipeline(ch, tms, a, say) if a.live else []
    write_csv(os.path.join(out_dir, "liquidations.csv"), rows)
    write_csv(os.path.join(out_dir, "txs.csv"), txrows)
    write_csv(os.path.join(out_dir, "live.csv"), live)
    monthly = monthly_rows(txrows, rows)
    write_csv(os.path.join(out_dir, "monthly.csv"), monthly)
    with open(os.path.join(out_dir, "forks.json"), "w") as f:
        json.dump(dict(chain=chain, blocks=[start, head], days=a.days, tms=tms,
                       redemption_emitters=Counter(l["address"] for l in red_logs),
                       failed=ch.failed), f, indent=1, default=str)
    rep = report(chain, a, tms, txrows, rows, live, monthly, red_logs)
    with open(os.path.join(out_dir, "report.txt"), "w") as f:
        f.write(rep)
    print(rep)


def live_pipeline(ch, tms, a, say):
    """every open trove now: ICR at lastGoodPrice; reward if liquidated (Liquity constants, ASSUMED for forks)"""
    out = []
    nat = d.llama_at(ch.cfg["llama"], [ch.cfg["wnative"]], time.time() - 600, {}).get(ch.cfg["wnative"])
    for tm, m in tms.items():
        n = ch.call_uint(tm, SEL["trove_count"]) or 0
        price, m["live_price_src"] = m["last_good_price"], "lastGoodPrice"
        if not price and m["coll_token"]:       # no readable PriceFeed (HyperEVM: no eth_getStorageAt, OBSERVED)
            px = d.llama_at(ch.cfg["llama"], [m["coll_token"]], time.time() - 600, {}).get(m["coll_token"])
            price, m["live_price_src"] = (int(px[0] * 1e18), "DefiLlama") if px else (None, None)
        if not price and m.get("last_liq_price"):
            price, m["live_price_src"] = m["last_liq_price"], "last Liquidation event (stale)"
        if not price or not m["mcr"]:
            say(f"  live {tm}: no price / MCR -> skipped")
            continue
        ids = []

        def tid(i):
            return ch.call_uint(tm, SEL["trove_at"] + format(i, "064x"))

        def tdata(t):
            return t, decode_latest_trove(ch.call(tm, SEL["latest_trove"] + format(t, "064x")) or "0x")

        with ThreadPoolExecutor(4) as ex:
            ids = [x for x in ex.map(tid, range(min(n, a.max_troves))) if x is not None]
            data = list(ex.map(tdata, ids))
        for t, x in data:
            if not x or not x["debt"]:
                continue
            icr = x["coll"] * price / x["debt"] / 1e18
            out.append(dict(fork=m["fork"], branch=m["coll_sym"], tm=tm, price_src=m["live_price_src"], trove=hex(t),
                            debt_usd=x["debt"] / 1e18,
                            coll=x["coll"] / 1e18, coll_usd=x["coll"] * price / 1e36, icr=icr, mcr=m["mcr"] / 1e18,
                            icr_over_mcr=icr / (m["mcr"] / 1e18), price=price / 1e18, rate=x["rate"] / 1e18,
                            drop_to_liq=1 - (m["mcr"] / 1e18) / icr if icr else None,
                            reward_usd=reward_for_trove(x["coll"], price, nat[0] if nat else 0)))
        say(f"  live {m['fork']}/{m['coll_sym']}: {len(data)} troves read (of {n})")
    return out


def monthly_rows(txrows, rows):
    g = defaultdict(lambda: dict(txs=0, troves=0, debt_usd=0.0, coll_usd=0.0, reward_usd=0.0, gas_usd=0.0, net_usd=0.0))
    for t in txrows:
        k = (t["fork"], t["branch"], t["month"])
        x = g[k]
        x["txs"] += 1
        x["troves"] += t["troves"]
        for f in ("debt_usd", "coll_usd", "reward_usd"):
            x[f] += t[f] or 0
        x["gas_usd"] += t["gas_usd"] or 0
        x["net_usd"] += t["net_usd"] or 0
    return [dict(fork=k[0], branch=k[1], month=k[2], **v) for k, v in sorted(g.items())]


def write_csv(path, rows):
    keys = []
    for r in rows:
        for k in r:
            if k not in keys:
                keys.append(k)
    with open(path, "w", newline="") as f:
        w = csv.DictWriter(f, fieldnames=keys or ["empty"])
        w.writeheader()
        for r in rows:
            w.writerow(r)


def fmt_pct(x):
    return "-" if not x else f"{x / 1e16:.0f}%"


def f0(x, dgt=0):
    return d.fmt(x, dgt)


def report(chain, a, tms, txrows, rows, live, monthly, red_logs):
    L = [f"Liquity v2 + forks - liquidation rewards - {chain} - last {a.days} d "
         f"(run {time.strftime('%Y-%m-%d %H:%M', time.gmtime())} UTC)",
         "Labels: counts/$ from events = OBSERVED; reward formula = EXACT (source); gas = OBSERVED; "
         "est. for us = ESTIMATED", ""]
    L.append("BRANCHES (TroveManagers found: seeds + Liquidation emitters)")
    L.append(f"  {'fork':8} {'branch':9} {'TM':42} {'MCR':>5} {'feed':>8}  source constants")
    for tm, m in tms.items():
        L.append(f"  {m['fork'][:8]:8} {str(m['coll_sym'])[:9]:9} {tm} {fmt_pct(m['mcr']):>5} "
                 f"{'CL' if m['cl_proxy'] else '-':>8}  {m['source'] or '-'}")
    L.append("")
    if not txrows:
        L.append("NO liquidations in the window.")
    days_f = a.days / 30.0
    by_fork = defaultdict(list)
    for t in txrows:
        by_fork[t["fork"]].append(t)
    for fork, ts in sorted(by_fork.items(), key=lambda kv: -sum(t["reward_usd"] for t in kv[1])):
        tr = [r for r in rows if r["fork"] == fork]
        rew = sum(t["reward_usd"] for t in ts)
        net = [t["net_usd"] for t in ts if t["net_usd"] is not None]
        L.append(f"== {fork}: {len(ts)} liquidation txs, {sum(t['troves'] for t in ts)} troves, "
                 f"debt ${f0(sum(t['debt_usd'] for t in ts))}, coll ${f0(sum(t['coll_usd'] for t in ts))} (OBSERVED)")
        L.append(f"   reward to liquidators ${f0(rew)} GROSS, gas ${f0(sum(t['gas_usd'] or 0 for t in ts))}, "
                 f"NET ${f0(sum(net))} -> ${f0(sum(net) / days_f)}/30d all liquidators")
        L.append(f"   NET per tx: p10 ${f0(pct(net, .1), 2)}  median ${f0(pct(net, .5), 2)}  p90 ${f0(pct(net, .9), 2)}"
                 f"   reward per tx median ${f0(pct([t['reward_usd'] for t in ts], .5), 2)}"
                 f"   gas per tx median ${f0(pct([t['gas_usd'] for t in ts], .5), 2)}")
        gpt = sorted({round(t["gas_comp_per_trove"], 6) for t in ts if t["gas_comp_per_trove"]})
        divs = [t["implied_div"] for t in ts if t["implied_div"]]
        toks = Counter(t["gas_comp_token"] for t in ts if t["gas_comp_token"])
        L.append(f"   IMPLIED constants: gas comp per trove {gpt[:4]} (token {toks.most_common(1)[0][0] if toks else '?'}),"
                 f" coll divisor median {f0(pct(divs, .5), 1)} (bold: 0.0375 WETH, 200, cap 2)")
        lr = [t["llama_ratio"] for t in ts if t["llama_ratio"]]
        L.append(f"   oracle vs DefiLlama: median {f0(pct(lr, .5), 3)} (p10 {f0(pct(lr, .1), 3)}, p90 {f0(pct(lr, .9), 3)});"
                 f" {sum(1 for x in lr if abs(x - 1) > .05)} txs off > 5 % -> check by hand")
        for b in sorted({t["branch"] for t in ts}):
            bt = [t for t in ts if t["branch"] == b]
            bn = [t["net_usd"] for t in bt if t["net_usd"] is not None]
            L.append(f"   - {b:9} txs {len(bt):4} troves {sum(t['troves'] for t in bt):4} debt ${f0(sum(t['debt_usd'] for t in bt)):>12}"
                     f" reward ${f0(sum(t['reward_usd'] for t in bt)):>9} NET ${f0(sum(bn)):>9} redistributed txs "
                     f"{sum(1 for t in bt if t['redistributed'])}")
        # who
        who = Counter()
        who_rew = Counter()
        for t in ts:
            who[t["liquidator"]] += 1
            who_rew[t["liquidator"]] += t["reward_usd"]
        con = Counter(t["contract"] for t in ts)
        L.append(f"   WHO: {len(who)} liquidator EOAs, {len(con)} target contracts")
        for k, v, s in share_top(who_rew):
            L.append(f"     {k}  {s:5.0%} of reward  ({who[k]} txs)")
        L.append("   top contracts: " + ", ".join(f"{k[:12]}.. {s:.0%}" for k, v, s in share_top(con)))
        # batching
        nb = [t["troves"] for t in ts]
        multi = sum(n for n in nb if n > 1)
        L.append(f"   BATCH: troves/tx p50 {pct(nb, .5)} p90 {pct(nb, .9)} max {max(nb) if nb else 0};"
                 f" {multi / max(1, sum(nb)):.0%} of troves in multi-trove txs;"
                 f" atomic DEX swap in tx: {sum(1 for t in ts if t['swaps'])}/{len(ts)}")
        for k, _, _ in share_top(who_rew)[:3]:
            kn = [t["troves"] for t in ts if t["liquidator"] == k]
            L.append(f"     {k[:12]}..  avg troves/tx {sum(kn) / len(kn):.1f}")
        # race
        pr = [r for r in tr if r["trigger"] == "price"]
        trig = Counter(r["trigger"] for r in tr)
        ba = [r["blocks_after"] for r in pr]
        sa = [r["secs_after"] for r in pr]
        L.append(f"   RACE: trigger {dict(trig)}; price-driven troves: blocks after crossing p10 {pct(ba, .1)} "
                 f"p50 {pct(ba, .5)} p90 {pct(ba, .9)} (secs p50 {pct(sa, .5)}); same block {sum(1 for x in ba if x == 0)},"
                 f" <= 1 block {sum(1 for x in ba if x <= 1)}, <= 5 blocks {sum(1 for x in ba if x <= 5)} of {len(ba)}")
        # concentration
        day = Counter()
        for t in ts:
            day[t["day"]] += t["reward_usd"]
        trove_rew = Counter()
        for r in tr:
            trove_rew[(r["tm"], r["trove"])] += r["reward_usd"] / max(1, r["troves"])
        if rew:
            dk, dv = day.most_common(1)[0]
            tk, tv = trove_rew.most_common(1)[0] if trove_rew else (("", ""), 0)
            flag = " <- FLAG > 50 %" if dv / rew > .5 or tv / rew > .5 else ""
            L.append(f"   CONCENTRATION: top day {dk} {dv / rew:.0%} of reward; top trove {tv / rew:.0%}{flag}")
        mon = sum(net) / days_f if net else 0
        L.append(f"   est. for us (ESTIMATED, NET/30d at our share, gas like the winners'): 10 % ${f0(mon * .1)} "
                 f"· 20 % ${f0(mon * .2)} · 50 % ${f0(mon * .5)}")
        L.append("")
    L.append("MONTHLY (fork x branch x month): txs troves debt$ reward$ gas$ NET$")
    for mrow in monthly:
        L.append(f"  {mrow['fork'][:8]:8} {mrow['branch'][:9]:9} {mrow['month']} {mrow['txs']:4} {mrow['troves']:4} "
                 f"{f0(mrow['debt_usd']):>12} {f0(mrow['reward_usd']):>9} {f0(mrow['gas_usd']):>8} {f0(mrow['net_usd']):>9}")
    L.append("")
    if live:
        L.append("LIVE NOW (open troves at lastGoodPrice; reward = Liquity constants, ASSUMED for forks)")
        g = defaultdict(list)
        for x in live:
            g[(x["fork"], x["branch"])].append(x)
        L.append(f"  {'fork':8} {'branch':9} {'troves':>6} {'debt$':>12}  ICR/MCR<1.00  <1.05 (n, debt$, reward$)"
                 f"   <1.10   <1.25")
        for (fk, br), xs in sorted(g.items()):
            cells = []
            for lim in (1.0, 1.05, 1.10, 1.25):
                sel = [x for x in xs if x["icr_over_mcr"] < lim]
                cells.append(f"{len(sel)} ${f0(sum(x['debt_usd'] for x in sel))} r${f0(sum(x['reward_usd'] for x in sel))}")
            L.append(f"  {fk[:8]:8} {br[:9]:9} {len(xs):6} {f0(sum(x['debt_usd'] for x in xs)):>12}  " + " | ".join(cells))
        L.append("")
    if red_logs:
        L.append(f"REDEMPTION logs (topic {T_REDEMPTION[:10]}): {len(red_logs)} from "
                 f"{dict(Counter(l['address'] for l in red_logs).most_common(8))}")
    return "\n".join(L) + "\n"


def main():
    p = argparse.ArgumentParser(description=__doc__.split("\n")[1])
    p.add_argument("--chains", default="ethereum")
    p.add_argument("--days", type=float, default=7)
    p.add_argument("--rps", type=float, default=3)
    p.add_argument("--out-dir", default="results/70-liquity")
    p.add_argument("--cache-dir", default=os.path.expanduser("~/.cache/mev-forge/liquity"))
    p.add_argument("--max-troves", type=int, default=3000)
    p.add_argument("--no-live", dest="live", action="store_false")
    p.add_argument("--end-block", type=int, default=0, help="last block (default: head); pins the cache window")
    p.add_argument("--discover-budget", type=float, default=900, help="s for Blockscout topic-only fork discovery")
    p.add_argument("--redemptions", action="store_true", help="also count Redemption logs by emitter (R14 re-check)")
    a = p.parse_args()

    def say(msg):
        print(msg, file=sys.stderr, flush=True)

    rc = 0
    for c in [x.strip() for x in a.chains.split(",") if x.strip()]:
        if c not in CHAINS:
            say(f"unknown chain {c}")
            rc = 2
            continue
        if CHAINS[c]["blockscout"] is None and not os.environ.get("ENVIO_API_TOKEN"):
            say(f"[{c}] needs ENVIO_API_TOKEN (HyperSync) -> skipped")
            rc = rc or 1
            continue
        try:
            study(c, a, say)
        except Exception as e:                  # one chain must not kill the others
            say(f"[{c}] FAILED: {str(e)[:300]}")
            rc = 1
    return rc


if __name__ == "__main__":
    sys.exit(main())
