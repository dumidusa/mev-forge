#!/usr/bin/env python3
"""
H8 flash-loan census: every tx that takes a flash loan -> who profits, how much, doing WHAT? (free data only)

A flash loan needs no capital, so every strategy funded by one is open to a $50 bot. Instead of guessing strategies,
take ALL flash-loan txs of a window and let the data show the clusters (docs/FABLE_WEEK.md H8).

  flash logs (per lender)                 receipts (batched)                    prices                clusters
  Aave V3/V2 FlashLoan ─┐
  Balancer V2 FlashLoan ─┤                per tx: C = {from, to, flash          DefiLlama at the      kind x chain:
  Morpho FlashLoan      ─┼─► tx hashes ─►  recipient}; net ERC-20 flow to C ─►  tx's HOUR (unpriced ─► txs, NET/30d,
  Uniswap V3 Flash      ─┤                + what C sent to a passive EOA        token = tx left out)  leader, median,
  Uniswap V4 / Bal V3   ─┘                (the bot's own wallet) = GROSS                              p90, flags
  (no event: take X and settle exactly X)  − gas (+ L1 fee) = NET

  kind (first match)   liquidation (a liquidation event) · own position (borrow / repay / collateral events, or a
                       position NFT moved to / from C, e.g. a Fluid vault: the user's OWN money, leverage or refinance;
                       hand check 2026-11-12: a "$51k arb" on Ethereum was a user closing a Fluid reUSD position) · LP management · vault mint / redeem ·
                       DEX arb (>= 2 pools of the 12 DEX kinds we decode) · other (<= 1 known swap: mostly arbitrage
                       through venues we do NOT decode, hand check 2026-11-12)
  unresolved           |GROSS| > 20 % of the loan (ASSUMED): not a profit. Either own funds moving, or the loan came
                       in / went back through a contract outside C (GROSS = ± the loan). No NET number, only counted.
  bot = tx.to (the contract). "users?" = one sender per tx (>= 90 %): a shared contract (bundler), not one bot.
  ✅ candidate = no capital need (liquidation, DEX arb, other) AND leader < 80 % AND NET >= $500 / 30 d
  outlier  = one tx with NET > $100k (ASSUMED threshold): its own row, CHECK BY HAND (protocol exploit = not ours)

Log source: HyperSync (topic only: every lender, forks, every V3 pool) when ENVIO_API_TOKEN is set, else public RPC
with the KNOWN lender addresses (publicnode refuses a getLogs without an address, OBSERVED 2026-11-12).
Labels: txs, gas, flows OBSERVED · USD ESTIMATED (DefiLlama, hourly) · per 30 d = the window scaled (ESTIMATED).
NOT seen (honest): flash SWAPS (V2 / V3 swap callbacks, no flash event) and Morpho liquidations paid in the callback
· native ETH flows: a bribe paid by unwrapping WETH IS a cost (the WETH burn is seen); ETH a bot already holds and sends
  to the builder is NOT (Ethereum NET = an upper bound) · profit sent out as native ETH looks like a cost (NET too low) · reverted attempts (a reverted tx has
no logs: the losers' gas is missing, NET of all bots is too high) · public RPC mode: Uniswap V3 Flash, lender forks
not in the list, V4 / Balancer V3 flashes of tokens outside the major-token list.
Sandwiches: not here by construction (a flash loan is repaid inside ONE tx; a sandwich needs two).

Run:  python3 tools/flash_census.py --chains base --days 1            (sample first: --hours 2)
Out:  results/58-flash-census/<chains>_<end date>_<N>d/ report.txt clusters.csv bots.csv txs.csv
"""
import argparse
import csv
import gzip
import json
import os
import pickle
import statistics
import sys
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
from collections import Counter, defaultdict
from concurrent.futures import ThreadPoolExecutor

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import l2_arb_scan as la  # noqa: E402  (12 DEX swap topics)
import liq_survey_multi as m  # noqa: E402  (chain ids, public RPC hosts, block_at)

# ---------------------------------------------------------------- events (every topic = keccak(signature), checked
# by tools/test_flash_census.py with its own keccak; CLAUDE.md §10)
EVENTS = {
    "0xefefaba5e921573100900a3ad9cf29f222d995fb3b6045797eaea7521bd8d6f0": ("FLASH_AAVE3", "FlashLoan(address,address,address,uint256,uint8,uint256,uint16)"),
    "0x631042c832b07452973831137f2d73e395028b44b250dedc5abb0ee766e168ac": ("FLASH_AAVE2", "FlashLoan(address,address,address,uint256,uint256,uint16)"),
    "0x0d7d75e01ab95780d3cd1c8ec0dd6c2ce19e3a20427eec8bf53283b6fb8e95f0": ("FLASH_BAL2", "FlashLoan(address,address,uint256,uint256)"),
    "0xc76f1b4fe4396ac07a9fa55a415d4ca430e72651d37d3401f3bed7cb13fc4f12": ("FLASH_MORPHO", "FlashLoan(address,address,uint256)"),
    "0xbdbdb71d7860376ba52b25a5028beea23581364a40522f6bcfb86bb1f2dca633": ("FLASH_UNI3", "Flash(address,address,uint256,uint256,uint256,uint256)"),
    "0x2b627736bca15cd5381dcf80b0bf11fd197d01a037c52b927a881a10fb73ba61": ("AAVE_SUPPLY", "Supply(address,address,address,uint256,uint16)"),
    "0xb3d084820fb1a9decffb176436bd02558d15fac9b0ddfed8c465bc7359d7dce0": ("AAVE_BORROW", "Borrow(address,address,address,uint256,uint8,uint256,uint16)"),
    "0xa534c8dbe71f871f9f3530e97a74601fea17b426cae02e1c5aee42c96c784051": ("AAVE_REPAY", "Repay(address,address,address,uint256,bool)"),
    "0x3115d1449a7b732c986cba18244e897a450f61e1bb8d589cd2e69e6c8924f9f7": ("AAVE_WITHDRAW", "Withdraw(address,address,address,uint256)"),
    "0x570954540bed6b1304a87dfe815a5eda4a648f7097a16240dcd85c9b5fd42a43": ("MORPHO_BORROW", "Borrow(bytes32,address,address,address,uint256,uint256)"),
    "0x52acb05cebbd3cd39715469f22afbf5a17496295ef3bc9bb5944056c63ccaa09": ("MORPHO_REPAY", "Repay(bytes32,address,address,uint256,uint256)"),
    "0xa3b9472a1399e17e123f3c2e6586c23e504184d504de59cdaa2b375e880c6184": ("MORPHO_SUPPLY_COLL", "SupplyCollateral(bytes32,address,address,uint256)"),
    "0xe80ebd7cc9223d7382aab2e0d1d6155c65651f83d53c8b9b06901d167e321142": ("MORPHO_WITHDRAW_COLL", "WithdrawCollateral(bytes32,address,address,address,uint256)"),
    "0xedf8870433c83823eb071d3df1caa8d008f12f6440918c20d75a3602cda30fe0": ("MORPHO_SUPPLY", "Supply(bytes32,address,address,uint256,uint256)"),
    "0xa56fc0ad5702ec05ce63666221f796fb62437c32db1aa1aa075fc6484cf58fbf": ("MORPHO_WITHDRAW", "Withdraw(bytes32,address,address,address,uint256,uint256)"),
    "0xd1cf3d156d5f8f0d50f6c122ed609cec09d35c9b9fb3fff6ea0959134dae424e": ("COMET_SUPPLY", "Supply(address,address,uint256)"),
    "0x9b1bfa7fa9ee420a16e124f794c35ac9f90472acc99140eb2f6447c714cad8eb": ("COMET_WITHDRAW", "Withdraw(address,address,uint256)"),
    "0xfa56f7b24f17183d81894d3ac2ee654e3c26388d17a28dbd9549b8114304e1f4": ("COMET_SUPPLY_COLL", "SupplyCollateral(address,address,address,uint256)"),
    "0xd6d480d5b3068db003533b170d67561494d72e3bf9fa40a266471351ebba9e16": ("COMET_WITHDRAW_COLL", "WithdrawCollateral(address,address,address,uint256)"),
    "0x13ed6866d4e1ee6da46f845c46d7e54120883d75c5ea9a2dacc1c4ca8984ab80": ("CTOKEN_BORROW", "Borrow(address,uint256,uint256,uint256)"),
    "0x1a2a22cb034d26d1854bdc6666a5b91fe25efbbb5dcad3b0355478d6f5c362a1": ("CTOKEN_REPAY", "RepayBorrow(address,address,uint256,uint256,uint256)"),
    "0xcbc04eca7e9da35cb1393a6135a199ca52e450d5e9251cbd99f7847d33a36750": ("EULER_BORROW", "Borrow(address,uint256)"),
    "0x5c16de4f8b59bd9caf0f49a545f25819a895ed223294290b408242e72a594231": ("EULER_REPAY", "Repay(address,uint256)"),
    "0xdcbc1c05240f31ff3ad067ef1ee35ce4997762752e3a095284754544f4c709d7": ("V4626_DEPOSIT", "Deposit(address,address,uint256,uint256)"),
    "0xfbde797d201c681b91056529119e0b02407c7bb96a4a2c75c01fc9667232c8db": ("V4626_WITHDRAW", "Withdraw(address,address,address,uint256,uint256)"),
    "0x7a53080ba414158be7ec69b987b5fb7d07dee101fe85488f0853ae16239d0bde": ("V3_MINT", "Mint(address,address,int24,int24,uint128,uint256,uint256)"),
    "0x0c396cd989a39f4459b5fa1aed6a9a8dcdbc45908acfd67e028cd568da98982c": ("V3_BURN", "Burn(address,int24,int24,uint128,uint256,uint256)"),
    "0x70935338e69775456a85ddef226c395fb668b63fa0115f5f20610b388e6ca9c0": ("V3_COLLECT", "Collect(address,address,int24,int24,uint128,uint128)"),
    "0x3067048beee31b25b2f1681f88dac838c8bba36af25bfb2b7cf7473a5847e35f": ("NPM_INCREASE", "IncreaseLiquidity(uint256,uint128,uint256,uint256)"),
    "0x26f6a048ee9138f2c0ce266f322cb99228e8d619ae2bff30c67f8dcf9d2377b4": ("NPM_DECREASE", "DecreaseLiquidity(uint256,uint128,uint256,uint256)"),
    "0x4c209b5fc8ad50758f13e2e1088ba56a560dff690a1c6fef26394f4c03821c4f": ("V2_MINT", "Mint(address,uint256,uint256)"),
    "0xdccd412f0b1252819cb1fd330b93224ca42612892bb3f4f789976e6d81936496": ("V2_BURN", "Burn(address,uint256,uint256,address)"),
    "0x5d624aa9c148153ab3446c1b154f660ee7701e549fe9b62dab7171b1c80e6fa2": ("AERO_BURN", "Burn(address,address,uint256,uint256)"),
    "0xf208f4912782fd25c7f114ca3723a2d5dd6f3bcc3ac8db5af63baa85f711d5ec": ("V4_MODIFY", "ModifyLiquidity(bytes32,address,int24,int24,int256,bytes32)"),
    "0xa26a52d8d53702bba7f137907b8e1f99ff87f6d450144270ca25e72481cca871": ("BAL3_ADD", "LiquidityAdded(address,address,uint8,uint256,uint256[],uint256[])"),
    "0xfbe5b0d79fb94f1e81c0a92bf86ae9d3a19e9d1bf6202c0d3e75120f65d5d8a5": ("BAL3_REMOVE", "LiquidityRemoved(address,address,uint8,uint256,uint256[],uint256[])"),
    "0xe5ce249087ce04f05a957192435400fd97868dba0e6a4b4c049abf8af80dae78": ("BAL2_POOL_BALANCE", "PoolBalanceChanged(bytes32,address,address[],int256[],uint256[])"),
    "0xe413a321e8681d831f4dbccbca790d2952b56f977908e45be37335533e005286": ("LIQ_AAVE", "LiquidationCall(address,address,address,uint256,uint256,address,bool)"),
    "0xa4946ede45d0c6f06a0f5ce92c9ad3b4751452d2fe0e25010783bcab57a67e41": ("LIQ_MORPHO", "Liquidate(bytes32,address,address,uint256,uint256,uint256,uint256,uint256)"),
    "0x298637f684da70674f26509b10f07ec2fbc77a335ab1e7d6215a4b2484d8bb52": ("LIQ_COMPV2", "LiquidateBorrow(address,address,uint256,address,uint256)"),
    "0x9850ab1af75177e4a9201c65a2cf7976d5d28e40ef63494b44366f86b2f9412e": ("LIQ_COMET_ABSORB", "AbsorbCollateral(address,address,address,uint256,uint256)"),
    "0xf891b2a411b0e66a5f0a6ff1368670fefa287a13f541eb633a386a1a9cc7046b": ("LIQ_COMET_BUY", "BuyCollateral(address,address,uint256,uint256)"),
    "0x8246cc71ab01533b5bebc672a636df812f10637ad720797319d5741d5ebb3962": ("LIQ_EULER", "Liquidate(address,address,address,uint256,uint256)"),
    "0xddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef": ("TRANSFER", "Transfer(address,address,uint256)"),
    "0x8c5be1e5ebec7d5bd14f71427d1e84f3dd0314c0f7b2291e5b200ac8c7c3b925": ("APPROVAL", "Approval(address,address,uint256)"),
    "0x1c411e9a96e071241c2f21f7726b17ae89e3cab4c78be50e062b03a9fffbbad1": ("V2_SYNC", "Sync(uint112,uint112)"),
    "0xcf2aa50876cdfbb541206f89af0ee78d44a2abf8d328e37fa4917f982149848a": ("AERO_SYNC", "Sync(uint256,uint256)"),
    "0x112c256902bf554b6ed882d2936687aaeb4225e8cd5b51303c90ca6cf43a8602": ("AERO_FEES", "Fees(address,uint256,uint256)"),
    "0xe1fffcc4923d04b559f4d29a8bfc6cda04eb5b0d3c460751c2402c5c5cc9109c": ("WETH_DEPOSIT", "Deposit(address,uint256)"),
    "0x7fcf532c15f0a6db0bd6d0e038bea71d30d808c7d98cb3bf7268a95bf5081b65": ("WETH_WITHDRAWAL", "Withdrawal(address,uint256)"),
    "0x804c9b842b2748a22bb64b345453a3de7ca54a6ca45ce00d415894979e22897a": ("AAVE_RESERVE_UPDATED", "ReserveDataUpdated(address,uint256,uint256,uint256,uint256,uint256)"),
    "0x9d9bd501d0657d7dfe415f779a620a62b78bc508ddc0891fbbd8b7ac0f8fce87": ("MORPHO_ACCRUE", "AccrueInterest(bytes32,uint256,uint256,uint256)"),
}
T = {name: topic for topic, (name, _) in EVENTS.items()}
FLASH_SRC = {T["FLASH_AAVE3"]: "aave3", T["FLASH_AAVE2"]: "aave2", T["FLASH_BAL2"]: "bal2", T["FLASH_MORPHO"]: "morpho",
             T["FLASH_UNI3"]: "uni3"}


def tag_of(name):
    """event name -> the tag that decides the kind ("" = noise: Transfer, Approval, Sync, ...)"""
    if name.startswith("LIQ_"):
        return "liq"
    if name in ("MORPHO_SUPPLY", "MORPHO_WITHDRAW") or name.startswith("V4626_"):
        return "vault"
    if name.split("_")[0] in ("AAVE", "MORPHO", "COMET", "CTOKEN", "EULER") and name not in ("AAVE_RESERVE_UPDATED", "MORPHO_ACCRUE"):
        return "position"
    if name.split("_")[0] in ("V3", "NPM", "V2", "AERO", "V4", "BAL3", "BAL2") and name not in ("V2_SYNC", "AERO_SYNC", "AERO_FEES"):
        return "lp"
    return ""


TAG = {topic: tag_of(name) for topic, (name, _) in EVENTS.items()}
KINDS = ["liquidation", "DEX arb", "other (<= 1 known swap)", "vault mint / redeem", "own position", "LP management", "unresolved"]
NO_CAPITAL = {"liquidation", "DEX arb", "other (<= 1 known swap)"}   # the tx funds itself ("other": check by hand)
OWN_FUNDS = {"own position", "LP management", "unresolved"}          # no profit number: own money moves / not resolved
UNRESOLVED_RATIO = 0.20  # ASSUMED: real arbs keep < 2 % of the loan (p90 1.5 %, Base sample); a liquidation bonus <= 15 %
OUTLIER_USD = 100_000    # ASSUMED: one tx above this = its own row, checked by hand (exploit = not ours)
CANDIDATE_USD = 500      # CLAUDE.md §6 RULE 4
ZERO, DEAD = "0x" + "0" * 40, "0x" + "0" * 36 + "dead"

# ---------------------------------------------------------------- chains
# Lender addresses for the public-RPC mode. A wrong address cannot give wrong data: only an address that EMITS the
# exact flash topic is counted (self-checking); it can only miss data. Sources: config/base.json, config/hyperevm.json
# (verified there) · Aave V3 pools: bgd-labs/aave-address-book · Morpho: morpho-org/sdks addresses.ts · Balancer
# Vault V2 0xBA12… / V3 0xbA13… (same address on every chain; V3 from memory, code exists on Base, OBSERVED) ·
# V4 PoolManager: tools/arb_anatomy.py CHAINS. tokens = majors watched for the V4 / Balancer V3 take-and-settle rule.
BAL2, BAL3 = "0xba12222222228d8ba445958a75a0704d566bf2c8", "0xba1333333333a1ba1108e8412f11850a5c319ba9"
CHAINS = {
    "base": dict(chunk=20_000, wrapped="0x4200000000000000000000000000000000000006",
                 lenders={"0xa238dd80c259a72e81d7e4664a9801593f98d1c5": "aave3", "0x8f44fd754285aa6a2b8b9b97739b79746e0475a7": "aave3 (Seamless)",
                          BAL2: "bal2", "0xbbbbbbbbbb9cc5e90e3b3af64bdaf62c37eeffcb": "morpho"},
                 vaults={"0x498581ff718922c3f8e6a244956af099b2652b2b": "v4", BAL3: "bal3"},
                 tokens=["0x4200000000000000000000000000000000000006", "0x833589fcd6edb6e08f4c7c32d4f71b54bda02913",
                         "0xcbb7c0000ab88b473b1f5afd9ef808440eed33bf", "0xfde4c96c8593536e31f229ea8f37b2ada2699bb2",
                         "0x50c5725949a6f0c72e6c4a641f24049a917db0cb", "0xc1cba3fcea344f92d9239c08c0568f6f2f0ee452",
                         "0x2ae3f1ec7f1f5012cfeab0185bfc7aa3cf0dec22", "0x60a3e35cc302bfa44cb288bc5a4f316fdb1adb42",
                         "0xd9aaec86b65d86f6a7b5b1b0c42ffa531710b6ca", "0x940181a94a35a4569e4529a3cdfb74e38fd98631"]),
    "ethereum": dict(chunk=2_000, wrapped="0xc02aaa39b223fe8d0a0e5c4f27ead9083c756cc2",
                     lenders={"0x87870bca3f3fd6335c3f4ce8392d69350b4fa4e2": "aave3", "0xc13e21b648a5ee794902342038ff3adab66be987": "aave3 (Spark)",
                              "0x7d2768de32b0b80b7a3454c06bdac94a69ddc7a9": "aave2", BAL2: "bal2",
                              "0xbbbbbbbbbb9cc5e90e3b3af64bdaf62c37eeffcb": "morpho"},
                     vaults={"0x000000000004444c5dc75cb358380d2e3de08a90": "v4", BAL3: "bal3"},
                     tokens=["0xc02aaa39b223fe8d0a0e5c4f27ead9083c756cc2", "0xa0b86991c6218b36c1d19d4a2e9eb0ce3606eb48",
                             "0xdac17f958d2ee523a2206206994597c13d831ec7", "0x6b175474e89094c44da98b954eedeac495271d0f",
                             "0x2260fac5e5542a773aa44fbcfedf7c193bc2c599", "0x7f39c581f595b53c5cb19bd0b3f8da6c935e2ca0",
                             "0xcbb7c0000ab88b473b1f5afd9ef808440eed33bf", "0x4c9edd5852cd905f086c759e8383e09bff1e68b3",
                             "0xcd5fe23c85820f7b72d0926fc9b05b43e359b7ee", "0xdc035d45d973e3ec169d2276ddab16f1e407384f"]),
    "arbitrum": dict(chunk=10_000, wrapped="0x82af49447d8a07e3bd95bd0d56f35241523fbab1",
                     lenders={"0x794a61358d6845594f94dc1db02a252b5b4814ad": "aave3", BAL2: "bal2",
                              "0x6c247b1f6182318877311737bac0844baa518f5e": "morpho"},
                     vaults={"0x360e68faccca8ca495c1b759fd9eee466db9fb32": "v4", BAL3: "bal3"},
                     tokens=["0x82af49447d8a07e3bd95bd0d56f35241523fbab1", "0xaf88d065e77c8cc2239327c5edb3a432268e5831",
                             "0xfd086bc7cd5c481dcc9c85ebe478a1c0b69fcbb9", "0x2f2a2543b76a4166549f7aab2e75bef0aefc5b0f",
                             "0x912ce59144191c1204e64559fe8253a0e49e6548", "0xda10009cbd5d07dd0cecc66161fc93d7c9000da1",
                             "0x5979d7b546e38e414f7e9822514be443a4800529", "0xff970a61a04b1ca14834a43f5de4533ebddb5cc8"]),
    "optimism": dict(chunk=10_000, wrapped="0x4200000000000000000000000000000000000006",
                     lenders={"0x794a61358d6845594f94dc1db02a252b5b4814ad": "aave3", BAL2: "bal2",
                              "0xce95afbb8ea029495c66020883f87aae8864af92": "morpho"},
                     vaults={"0x9a13f98cb987694c9f086b1f5eb990eea8264ec3": "v4", BAL3: "bal3"},
                     tokens=["0x4200000000000000000000000000000000000006", "0x0b2c639c533813f4aa9d7837caf62653d097ff85",
                             "0x94b008aa00579c1307b0ef2c499ad98a8ce58e58", "0x4200000000000000000000000000000000000042",
                             "0x1f32b1c2345538c0c6f582fcb022739c4a194ebb", "0xda10009cbd5d07dd0cecc66161fc93d7c9000da1",
                             "0x7f5c764cbc14f9669b88837ca1490cca17c31607", "0x68f180fcce6836688e9084f035309e29bf0a2095"]),
    # rpc.hyperliquid.xyz: "query exceeds max block range 1000" (OBSERVED 2026-11-12)
    "hyperevm": dict(chunk=1_000, wrapped="0x5555555555555555555555555555555555555555",
                     lenders={"0x00a89d7a5a02160f20150ebea7a2b5e4879a1a8b": "aave3 (fork, config/hyperevm.json)",
                              "0x68e37de8d93d3496ae143f2e900490f6280c57cd": "morpho"},
                     vaults={}, tokens=[]),
}
# contracts many users share: the bot / user is the flash recipient, not tx.to
SHARED_TO = {"0x5ff137d4b0fdcd49dca30c7cf57e578a026d2789": "ERC-4337 EntryPoint v0.6",
             "0x0000000071727de22e5e9d8baf0edac6f37da032": "ERC-4337 EntryPoint v0.7",
             "0xca11bde05977b3631167028862be2a173976ca11": "Multicall3"}
UA = {"Content-Type": "application/json", "User-Agent": "flash-census/1.0"}
CACHE_VERSION = 3   # bump when parse_receipt changes: old slices are parsed rows, not raw receipts
#                   (v2: WETH wrap / unwrap · v3: an ERC-721 moved to / from C = a position NFT -> own position)
LLAMA = os.environ.get("LLAMA_COINS_URL", "https://coins.llama.fi")
LLAMA_CHAIN = {"hyperevm": "hyperliquid"}   # DefiLlama's chain key when it differs from ours


def hx(v):
    return int(v, 16) if isinstance(v, str) else int(v or 0)


def addr_of(topic):
    return "0x" + topic[-40:].lower()


def pad(a):
    return "0x" + "0" * 24 + a[2:].lower()


def word(data, i):
    return int(data[2 + 64 * i: 66 + 64 * i] or "0", 16)


# ---------------------------------------------------------------- RPC (batched, bounded retries)
class RPCError(Exception):
    pass


class Rpc:
    """JSON-RPC over HTTP with a shared rate limit and JSON batches. Errors never carry the URL (it may hold a key)."""

    def __init__(self, url, rps=8.0, max_batch=200):
        self.url, self.gap, self.lock, self.last, self.calls = url, 1.0 / rps, threading.Lock(), 0.0, 0
        self.max_batch = max_batch   # shrinks itself: HyperEVM answers "batch too large ... max limit of 20" (OBSERVED)

    def _post(self, payload, timeout):
        with self.lock:
            wait = self.last + self.gap - time.time()
            if wait > 0:
                time.sleep(wait)
            self.last = time.time()
            self.calls += 1
        req = urllib.request.Request(self.url, data=json.dumps(payload).encode(), headers=UA)
        with urllib.request.urlopen(req, timeout=timeout) as r:
            return json.load(r)

    def call(self, method, params, retries=5, timeout=90):
        last = None
        for attempt in range(retries):
            try:
                out = self._post({"jsonrpc": "2.0", "id": 1, "method": method, "params": params}, timeout)
            except urllib.error.HTTPError as e:
                last = f"HTTP {e.code}"
                if e.code in (400, 413):               # a refusal (range / size): the caller shrinks the ask
                    raise RPCError(f"{method}: {last}")
                # 403: publicnode answers it for archive refusals AND while it throttles (OBSERVED 2026-11-12: the same
                # Optimism range passed, then failed minutes later) -> wait and retry; still 403 = a refusal
                time.sleep(min(3 * 2 ** attempt, 30))
                continue
            except Exception as e:                     # network hiccup; never str(e): urllib errors can quote the URL
                last = type(e).__name__
                time.sleep(min(2 ** attempt, 20))
                continue
            if isinstance(out, dict) and "error" in out:
                msg = str(out["error"].get("message") if isinstance(out["error"], dict) else out["error"])[:200]
                # throttling, or a node that timed out on a busy range (HyperEVM: "execution aborted (timeout = 5s)",
                # OBSERVED 2026-11-12): wait and retry; still failing -> get_logs halves the range
                if any(k in msg.lower() for k in ("rate", "429", "capacity", "too many", "timeout", "execution aborted")):
                    last = msg
                    time.sleep(min(2 ** attempt, 20))
                    continue
                raise RPCError(f"{method}: {msg}")
            return out["result"]
        raise RPCError(f"{method}: no answer after {retries} tries ({last})")   # get_logs halves the range on this

    def batch(self, method, params_list, retries=5, timeout=120):
        """results in the order of params_list; a missing / failed item is None (the caller decides)"""
        if len(params_list) > self.max_batch:
            out, step = [], self.max_batch            # fixed step: max_batch may shrink inside the loop
            for i in range(0, len(params_list), step):
                out += self.batch(method, params_list[i:i + step], retries, timeout)
            return out
        want = {i: p for i, p in enumerate(params_list)}
        got = {}
        for attempt in range(retries):
            if not want:
                break
            try:
                out = self._post([{"jsonrpc": "2.0", "id": i, "method": method, "params": p} for i, p in want.items()], timeout)
            except Exception:
                time.sleep(min(2 ** attempt, 20))
                continue
            if not isinstance(out, list):              # the whole batch was refused
                if "too large" in str(out).lower() and len(want) > 1:     # a node batch limit: split and go on
                    self.max_batch = max(1, len(want) // 2)
                    rest = sorted(want)
                    for i, r in zip(rest, self.batch(method, [want[i] for i in rest], retries, timeout)):
                        if r is not None:
                            got[i] = r
                    want = {}
                    break
                time.sleep(min(2 ** attempt, 20))      # rate limit: wait, try again
                continue
            for x in out:
                if isinstance(x, dict) and x.get("result") is not None and x.get("id") in want:
                    got[x["id"]] = x["result"]
                    del want[x["id"]]
            if want:
                time.sleep(min(2 ** attempt, 10))
        return [got.get(i) for i in range(len(params_list))]

    def batch_all(self, method, params_list, size):
        out = []
        for i in range(0, len(params_list), size):
            out += self.batch(method, params_list[i:i + size])
        return out


def get_logs(rpc, start, end, flt, chunk, say, what):
    """eth_getLogs over [start, end] in chunks; a refused chunk is halved (bounded: down to 16 blocks)"""
    logs, a, t0, last = [], start, time.time(), time.time()
    while a <= end:
        z = min(end, a + chunk - 1)
        try:
            logs += rpc.call("eth_getLogs", [dict(flt, fromBlock=hex(a), toBlock=hex(z))])
        except RPCError as e:
            if chunk <= 16:
                raise RPCError(f"{what}: blocks {a}..{z} refused even at 16 blocks ({e})")
            chunk //= 2
            continue
        a = z + 1
        if time.time() - last > 15:
            last = time.time()
            say(f"    {what}: {100 * (a - start) / max(end - start + 1, 1):5.1f} %  {len(logs):,} logs  {time.time() - t0:.0f} s")
    return logs


def hypersync_logs(chain, token, start, end, selections, say):
    """logs matching any of `selections` ([{"topics": [[t0...], [t1...], ...]}]) from Envio HyperSync (topic only: no
    address list needed). Same request shape as liq_survey_multi.get_logs_hypersync (used since Stage 1)."""
    host = m.HYPERSYNC_SLUG.get(chain, m.CHAIN_ID[chain])
    url = os.environ.get(f"HYPERSYNC_URL_{chain.upper()}") or f"https://{host}.hypersync.xyz/query"
    fields = ["block_number", "transaction_hash", "log_index", "address", "topic0", "topic1", "topic2", "topic3", "data"]
    logs, frm, last = [], start, time.time()
    while frm <= end:
        q = {"from_block": frm, "to_block": end + 1, "logs": selections, "field_selection": {"log": fields}}
        req = urllib.request.Request(url, data=json.dumps(q).encode(), headers={**UA, "Authorization": f"Bearer {token}"})
        res = None
        for attempt in range(6):
            try:
                with urllib.request.urlopen(req, timeout=120) as r:
                    res = json.load(r)
                break
            except urllib.error.HTTPError as e:
                if e.code in (401, 403):
                    raise RPCError(f"HyperSync auth failed ({e.code}): check ENVIO_API_TOKEN")
                time.sleep(2 ** attempt)
            except Exception:
                time.sleep(2 ** attempt)
        if res is None:
            raise RPCError("HyperSync: no answer after 6 tries")
        data = res.get("data") or []
        for bt in (data if isinstance(data, list) else [data]):
            for lg in bt.get("logs") or []:
                bn = lg["block_number"]
                logs.append({"blockNumber": bn if isinstance(bn, str) else hex(bn), "transactionHash": lg["transaction_hash"],
                             "address": lg["address"], "data": lg.get("data") or "0x",
                             "topics": [t for t in (lg.get(f"topic{i}") for i in range(4)) if t]})
        nxt = res.get("next_block")
        if nxt is None or nxt <= frm:
            break
        frm = nxt
        if time.time() - last > 15:
            last = time.time()
            say(f"    hypersync {100 * (frm - start) / max(end - start, 1):5.1f} %  {len(logs):,} logs")
    return logs


# ---------------------------------------------------------------- flash logs -> loans per tx
def decode_flash(lg, lenders):
    """one flash log -> dict(src, lender, token, amount, who) or None. who = the addresses the loan went to (the
    bot's contract): they join the caller set C."""
    t = [x.lower() for x in lg.get("topics") or []]
    if not t or t[0] not in FLASH_SRC:
        return None
    src, a, d = FLASH_SRC[t[0]], (lg.get("address") or "").lower(), lg.get("data") or "0x"
    if src == "aave3" and len(t) == 4:      # target idx, asset idx, referral idx | initiator, amount, mode, premium
        token, amount, who = addr_of(t[2]), word(d, 1), {addr_of(t[1]), "0x" + d[26:66].lower()}
    elif src == "aave2" and len(t) == 4:    # target idx, initiator idx, asset idx | amount, premium, referral
        token, amount, who = addr_of(t[3]), word(d, 0), {addr_of(t[1]), addr_of(t[2])}
    elif src == "bal2" and len(t) == 3:     # recipient idx, token idx | amount, fee
        token, amount, who = addr_of(t[2]), word(d, 0), {addr_of(t[1])}
    elif src == "morpho" and len(t) == 3:   # caller idx, token idx | assets
        token, amount, who = addr_of(t[2]), word(d, 0), {addr_of(t[1])}
    elif src == "uni3" and len(t) == 3:     # sender idx, recipient idx | amount0, amount1, paid0, paid1 (token: from the receipt)
        token, amount, who = None, max(word(d, 0), word(d, 1)), {addr_of(t[1]), addr_of(t[2])}
    else:
        return None
    name = lenders.get(a)
    if name is None:                         # HyperSync mode: the same event from a lender we do not know by name
        name = src + " (fork?)"
    return dict(src=name, lender=a, token=token, amount=amount, who=who)


def vault_flashes(out_logs, in_logs, vaults):
    """Uniswap V4 / Balancer V3 have NO flash event (unlock -> take -> settle). Rule: in one tx the vault sends token
    X out and gets EXACTLY the same amount of X back = a zero-fee flash loan. Unequal amounts = a swap route, not a
    loan (probe 2026-11-12, Base: 85 exact of 204 take-and-settle txs). -> {tx: [loan]}"""
    o, i, who, blk = defaultdict(int), defaultdict(int), defaultdict(set), {}
    for lg in out_logs:      # Transfer(vault -> X)
        t = lg["topics"]
        if len(t) == 3 and addr_of(t[1]) in vaults:
            k = (lg["transactionHash"].lower(), addr_of(t[1]), lg["address"].lower())
            o[k] += hx(lg["data"]) if lg["data"] != "0x" else 0
            who[k].add(addr_of(t[2]))
            blk[k[0]] = hx(lg["blockNumber"])
    for lg in in_logs:       # Transfer(X -> vault)
        t = lg["topics"]
        if len(t) == 3 and addr_of(t[2]) in vaults:
            i[(lg["transactionHash"].lower(), addr_of(t[2]), lg["address"].lower())] += hx(lg["data"]) if lg["data"] != "0x" else 0
    loans = defaultdict(list)
    for k, amount in o.items():
        if amount > 0 and i.get(k) == amount:
            loans[k[0]].append(dict(src=vaults[k[1]], lender=k[1], token=k[2], amount=amount, who=who[k]))
    return loans, blk


# ---------------------------------------------------------------- one receipt -> one compact row
def parse_receipt(rc, loans, infra, wrapped=None):
    """infra = lender + vault addresses (never part of the caller set). wrapped = the chain's WETH9-style token: its
    Deposit / Withdrawal (no Transfer log!) count as a mint to / burn from that address. Without this a bot that wraps
    ETH and pays WETH out looked like a loss, and an unwrap (WETH -> ETH, e.g. to pay the builder) was invisible."""
    frm, to = (rc.get("from") or "").lower(), (rc.get("to") or "").lower()
    C = {a for a in [frm, to] + [w for l in loans for w in l["who"]] if a and a not in infra and a != ZERO}
    net, cand = defaultdict(int), defaultdict(lambda: defaultdict(int))
    emitters, senders, tags, unknown, pools = set(), set(), Counter(), Counter(), set()
    swaps = 0
    for lg in rc.get("logs") or []:
        t = [x.lower() for x in lg.get("topics") or []]
        if not t:
            continue
        a, t0 = (lg.get("address") or "").lower(), t[0]
        emitters.add(a)
        wrap = a == wrapped and len(t) == 2 and t0 in (T["WETH_DEPOSIT"], T["WETH_WITHDRAWAL"])
        if t0 == T["TRANSFER"] or wrap:
            if not wrap and len(t) == 4:          # ERC-721 = a position NFT (Fluid vault, LP, ...) of C: own funds
                if addr_of(t[1]) in C or addr_of(t[2]) in C:
                    tags["position"] += 1
                continue
            if len(t) != (2 if wrap else 3):
                continue
            if wrap:   # Deposit(dst, wad) = mint to dst · Withdrawal(src, wad) = burn from src
                f, r = (ZERO, addr_of(t[1])) if t0 == T["WETH_DEPOSIT"] else (addr_of(t[1]), ZERO)
            else:
                f, r = addr_of(t[1]), addr_of(t[2])
            v = hx(lg["data"]) if (lg.get("data") or "0x") != "0x" else 0
            senders.add(f)
            if f in C and r not in C:
                net[a] -= v
                if r not in (ZERO, DEAD) and r not in infra:
                    cand[r][a] += v
            elif r in C and f not in C:
                net[a] += v
            continue
        if t0 in la.SWAPS:
            swaps += 1
            pools.add((a, t[1]) if la.SWAPS[t0] in ("v4", "bal2", "bal3") and len(t) > 1 else a)   # one vault, many pools
            continue
        if t0 in TAG:
            if TAG[t0]:
                tags[TAG[t0]] += 1
        else:
            unknown[t0] += 1
    # the bot's own wallet: an address that only RECEIVES from C and did nothing else in the tx (no log, no token out).
    # Whether it is an EOA (and not e.g. an aToken taking a repayment) is checked later with eth_getCode.
    cand = {r: dict(v) for r, v in cand.items() if r not in emitters and r not in senders}
    for l in loans:          # Uniswap V3 Flash does not name the token: the pool's Transfer of that amount does
        if l["token"] is None:
            for lg in rc.get("logs") or []:
                t = lg.get("topics") or []
                if len(t) == 3 and t[0].lower() == T["TRANSFER"] and addr_of(t[1]) == l["lender"] and hx(lg["data"]) == l["amount"]:
                    l["token"] = (lg.get("address") or "").lower()
                    break
    return dict(tx=(rc.get("transactionHash") or "").lower(), block=hx(rc.get("blockNumber")), frm=frm, to=to,
                gas=hx(rc.get("gasUsed")), price=hx(rc.get("effectiveGasPrice")), l1=hx(rc.get("l1Fee")),
                net={k: v for k, v in net.items() if v}, cand=cand, tags=dict(tags), swaps=swaps, pools=len(pools),
                unknown=unknown.most_common(4), nlogs=len(rc.get("logs") or []),
                who=sorted({w for l in loans for w in l["who"] if w not in infra and w != ZERO}),
                loans=[(l["src"], l["lender"], l["token"], l["amount"]) for l in loans])


def classify(tags, swaps, pools):
    if tags.get("liq"):
        return "liquidation"
    if tags.get("position"):
        return "own position"
    if tags.get("lp"):
        return "LP management"
    if tags.get("vault"):
        return "vault mint / redeem"
    if pools >= 2:
        return "DEX arb"
    return "other (<= 1 known swap)"


def resolve_kind(kind, gross, loan):
    """a 'profit' above 20 % of the loan is not a profit (see the header): own funds, or a flow we could not follow"""
    if kind not in ("liquidation", "own position", "LP management") and loan > 0 and abs(gross) > UNRESOLVED_RATIO * loan:
        return "unresolved"
    return kind


# ---------------------------------------------------------------- prices (DefiLlama, hourly)
def _llama(url):
    for attempt in range(4):
        try:
            with urllib.request.urlopen(urllib.request.Request(url, headers=UA), timeout=40) as r:
                return json.load(r).get("coins", {})
        except Exception:
            time.sleep(2 * (attempt + 1))
    return {}


def llama_prices(chain, need, say, cache=None):
    """need = {token: set(hour timestamps)} -> {(token, hour): USD per RAW unit}. A token DefiLlama does not know
    NOW (no decimals) or has no price within 2 h of that hour is simply missing (= unpriced: the tx is left out)."""
    out = {}
    if cache and os.path.exists(cache):
        with open(cache) as f:
            out = {(k.split("@")[0], int(k.split("@")[1])): v for k, v in json.load(f).items()}
    need = {t: {h for h in hs if (t, h) not in out} for t, hs in need.items()}
    need = {t: hs for t, hs in need.items() if hs}
    if not need:
        return out
    ch = LLAMA_CHAIN.get(chain, chain)
    toks, dec = sorted(need), {}
    for i in range(0, len(toks), 80):                       # decimals: the "current" endpoint has them
        for k, v in _llama(f"{LLAMA}/prices/current/{','.join(f'{ch}:{t}' for t in toks[i:i + 80])}").items():
            if v.get("decimals") is not None:
                dec[k.split(":", 1)[1].lower()] = int(v["decimals"])
    say(f"    prices: {len(dec):,} of {len(toks):,} tokens known to DefiLlama")
    batch, size, calls = {}, 0, 0

    def flush():
        nonlocal batch, size, calls
        if not batch:
            return
        q = urllib.parse.quote(json.dumps(batch, separators=(",", ":")))
        for k, v in _llama(f"{LLAMA}/batchHistorical?coins={q}&searchWidth=2h").items():
            t = k.split(":", 1)[1].lower()
            got = [(int(p["timestamp"]), float(p["price"])) for p in v.get("prices") or [] if p.get("price") is not None]
            for h in batch[k]:
                near = min(got, key=lambda p: abs(p[0] - h), default=None)
                if near and abs(near[0] - h) <= 2 * 3600 + 60:
                    out[(t, h)] = near[1] / 10 ** dec[t]
        batch, size, calls = {}, 0, calls + 1

    for t in toks:
        if t not in dec:
            continue
        hs = sorted(need[t])
        for i in range(0, len(hs), 120):
            part = hs[i:i + 120]
            if size + 60 + 11 * len(part) > 5000:           # keep the URL short
                flush()
            batch.setdefault(f"{ch}:{t}", []).extend(part)
            size += 60 + 11 * len(part)
    flush()
    say(f"    prices: {len(out):,} (token, hour) prices in {calls} calls")
    if cache:
        os.makedirs(os.path.dirname(cache), exist_ok=True)
        with open(cache + ".tmp", "w") as f:
            json.dump({f"{t}@{h}": v for (t, h), v in out.items()}, f)
        os.replace(cache + ".tmp", cache)
    return out


def value(row, hour, px, wrapped, eoa):
    """-> dict(gross, sink, gas, net, loan, unpriced). gross = flow to C + what C sent to its passive EOA wallet(s)
    (sink, part of gross). Any moved token without a price -> unpriced (the tx is left out, CLAUDE.md §6)."""
    flows = defaultdict(int, row["net"])
    sink = defaultdict(int)
    for r, toks in row["cand"].items():
        if eoa.get(r):
            for t, v in toks.items():
                flows[t] += v
                sink[t] += v
    gross = sink_usd = 0.0
    for t, v in flows.items():
        p = px.get((t, hour))
        if p is None:
            if v:
                return dict(unpriced=True)
            continue
        gross += v * p
        sink_usd += sink.get(t, 0) * p
    native = px.get((wrapped, hour))
    if native is None:
        return dict(unpriced=True)
    gas = (row["gas"] * row["price"] + row["l1"]) * native
    loan = sum(a * px.get((t, hour), 0.0) for _, _, t, a in row["loans"] if t)
    return dict(unpriced=False, gross=gross, sink=sink_usd, gas=gas, net=gross - gas, loan=loan)


# ---------------------------------------------------------------- statistics
def pct(xs, q):
    """q-th percentile, nearest rank (xs not empty)"""
    s = sorted(xs)
    return s[min(len(s) - 1, max(0, int(round(q * (len(s) - 1)))))]


def cluster_stats(rows, days):
    """rows of ONE (chain, kind): dicts with bot, frm, net, gross, gas, loan -> one table row"""
    n = len(rows)
    nets = [r["net"] for r in rows]
    by_bot = defaultdict(float)
    for r in rows:
        by_bot[r["bot"]] += r["net"]
    pos = sum(v for v in by_bot.values() if v > 0)
    leader, lead_net = max(by_bot.items(), key=lambda kv: kv[1])
    senders = len({r["frm"] for r in rows})
    total = sum(nets)
    by_day = defaultdict(float)
    for r in rows:
        by_day[int(r.get("hour", 0)) // 86400] += r["net"]
    return dict(txs=n, bots=len(by_bot), senders=senders, gross30=sum(r["gross"] for r in rows) * 30 / days,
                gas30=sum(r["gas"] for r in rows) * 30 / days, net30=total * 30 / days,
                leader=leader, leader_share=(lead_net / pos if pos > 0 and lead_net > 0 else None),
                median=statistics.median(nets), p10=pct(nets, 0.10), p90=pct(nets, 0.90),
                top_tx_share=(max(nets) / total if total > 0 else None),
                best_day_share=(max(by_day.values()) / total if total > 0 and days >= 2 else None), loan30=sum(r["loan"] for r in rows) * 30 / days,
                sink_share=(sum(r["sink"] for r in rows) / sum(r["gross"] for r in rows) if sum(r["gross"] for r in rows) > 0 else 0.0),
                users=(n >= 10 and senders / n >= 0.9))


def flag(kind, st):
    if kind == "outlier":
        return "⚠ CHECK BY HAND (exploit = not ours)"
    if kind == "unresolved":
        return "not a profit (own funds / flow not followed)"
    if kind in OWN_FUNDS:
        return "own funds (no profit number)"
    if kind == "vault mint / redeem":
        return "check: own funds or arb?"
    if st["net30"] < CANDIDATE_USD:
        return "❌ < $500 / 30 d"
    if st["users"]:
        return "users? (shared contract)"
    if st["leader_share"] is not None and st["leader_share"] >= 0.80:
        return f"❌ leader {100 * st['leader_share']:.0f} %"
    warn = (" ⚠ top tx > 50 %" if (st["top_tx_share"] or 0) > 0.5 else "") + \
           (" ⚠ one day > 50 %" if (st.get("best_day_share") or 0) > 0.5 else "")
    return "✅ candidate" + warn


def usd(v):
    if v is None:
        return "—"
    a = abs(v)
    s = f"{a / 1e6:.2f}M" if a >= 1e6 else f"{a / 1e3:.1f}k" if a >= 1e4 else f"{a:,.0f}" if a >= 100 else f"{a:.2f}"
    return ("-$" if v < 0 else "$") + s


def short(a):
    return a[:8] + "…" + a[-4:] if a and len(a) == 42 else (a or "?")


# ---------------------------------------------------------------- one chain
def collect_slice(rpc, chain, cfg, start, end, a, token, say):
    """flash txs of [start, end] -> (rows, source log counts, flash txs found). Cached on disk per slice: a long run
    that stops is resumed from the finished slices."""
    cache = os.path.join(a.cache_dir, f"v{CACHE_VERSION}_{chain}_{start}_{end}{'_s%d' % a.max_txs if a.max_txs else ''}.pkl.gz")
    if os.path.exists(cache):
        with gzip.open(cache, "rb") as f:
            rows, src_logs, found = pickle.load(f)
        say(f"  slice {start:,}..{end:,}: cache ({len(rows):,} txs)")
        return rows, src_logs, found
    infra = set(cfg["lenders"]) | set(cfg["vaults"])
    loans, blk = defaultdict(list), {}
    vt = [pad(v) for v in cfg["vaults"]]
    if token:
        flash = hypersync_logs(chain, token, start, end, [{"topics": [list(FLASH_SRC)]}], say)
        vout = hypersync_logs(chain, token, start, end, [{"topics": [[T["TRANSFER"]], vt]}], say) if vt else []
        vin = hypersync_logs(chain, token, start, end, [{"topics": [[T["TRANSFER"]], [], vt]}], say) if vt else []
    else:
        flash = get_logs(rpc, start, end, {"address": sorted(cfg["lenders"]), "topics": [sorted(FLASH_SRC)]}, cfg["chunk"], say, "flash logs")
        vout = vin = []
        if vt and cfg["tokens"]:
            vout = get_logs(rpc, start, end, {"address": cfg["tokens"], "topics": [T["TRANSFER"], vt]}, cfg["chunk"], say, "vault out")
            vin = get_logs(rpc, start, end, {"address": cfg["tokens"], "topics": [T["TRANSFER"], None, vt]}, cfg["chunk"], say, "vault in")
    for lg in flash:
        l = decode_flash(lg, cfg["lenders"])
        if l:
            loans[lg["transactionHash"].lower()].append(l)
            blk[lg["transactionHash"].lower()] = hx(lg["blockNumber"])
    vl, vb = vault_flashes(vout, vin, cfg["vaults"])
    for tx, ls in vl.items():
        loans[tx] += ls
        blk.setdefault(tx, vb[tx])
    src_logs = dict(flash=len(flash), vault_out=len(vout), vault_in=len(vin))
    txs = sorted(loans, key=lambda h: (blk[h], h))
    found = len(txs)
    if a.max_txs and found > a.max_txs:
        step = found / a.max_txs
        txs = [txs[int(i * step)] for i in range(a.max_txs)]      # evenly spread over the slice
    say(f"  slice {start:,}..{end:,}: {found:,} flash txs · reading {len(txs):,} receipts")
    rows, t0, done, last = [], time.time(), 0, time.time()
    parts = [txs[i:i + a.batch] for i in range(0, len(txs), a.batch)]

    def fetch(part):
        return part, rpc.batch("eth_getTransactionReceipt", [[h] for h in part])

    missing = []
    with ThreadPoolExecutor(max_workers=a.workers) as ex:
        for part, rcs in ex.map(fetch, parts):
            for h, rc in zip(part, rcs):
                if rc is None:
                    missing.append(h)
                elif hx(rc.get("status")) == 1:
                    rows.append(parse_receipt(rc, loans[h], infra, cfg["wrapped"]))
            done += len(part)
            if time.time() - last > 15:
                last = time.time()
                say(f"    receipts {done:,}/{len(txs):,}  {time.time() - t0:.0f} s")
    if missing:   # Optimism publicnode refused eth_getTransactionReceipt (403) but answered eth_getBlockReceipts (OBSERVED)
        say(f"    {len(missing):,} receipts did not arrive: trying eth_getBlockReceipts for their blocks")
        for rc in receipts_by_block(rpc, missing, blk, a.batch):
            h = (rc.get("transactionHash") or "").lower()
            if hx(rc.get("status")) == 1:
                rows.append(parse_receipt(rc, loans[h], infra, cfg["wrapped"]))
    if len(rows) < 0.98 * len(txs):
        say(f"  ⚠ only {len(rows):,} of {len(txs):,} receipts arrived (no answer for the rest): totals are a lower bound")
    os.makedirs(a.cache_dir, exist_ok=True)
    with gzip.open(cache + ".tmp", "wb") as f:
        pickle.dump((rows, src_logs, found), f)
    os.replace(cache + ".tmp", cache)
    return rows, src_logs, found


def receipts_by_block(rpc, hashes, blk, size):
    """receipts of `hashes` via eth_getBlockReceipts (one call per block holds every tx of it); missing ones are skipped"""
    want = {h.lower() for h in hashes}
    blocks = sorted({blk[h] for h in want})
    out = []
    for i in range(0, len(blocks), size):
        for rcs in rpc.batch("eth_getBlockReceipts", [[hex(b)] for b in blocks[i:i + size]]):
            out += [rc for rc in rcs or [] if (rc.get("transactionHash") or "").lower() in want]
    return out


def scan_chain(chain, a, say):
    cfg = CHAINS[chain]
    url = os.environ.get(f"FLASH_RPC_{chain.upper()}") or m.PUBLIC_RPC[chain]
    rpc = Rpc(url, a.rps)
    head = hx(rpc.call("eth_blockNumber", []))
    end = a.end_block or head - 20
    end_ts = hx(rpc.call("eth_getBlockByNumber", [hex(end), False])["timestamp"])
    span_s = int(a.hours * 3600) if a.hours else a.days * 86400
    start = m.block_at(rpc, end_ts - span_s, 1, end)
    token = os.environ.get("ENVIO_API_TOKEN") if a.logs in ("auto", "hypersync") else None
    if a.logs == "hypersync" and not token:
        raise RPCError("--logs hypersync needs ENVIO_API_TOKEN")
    mode = "hypersync (topic only: all lenders, forks, V3 pools)" if token else "public RPC (known lender addresses)"
    say(f"{chain}: blocks {start:,}..{end:,} ({end - start + 1:,} blocks, {span_s / 3600:.1f} h to "
        f"{time.strftime('%Y-%m-%d %H:%M', time.gmtime(end_ts))} UTC) · logs: {mode}")
    infra = set(cfg["lenders"]) | set(cfg["vaults"])
    n_slices = max(1, round(span_s / 86400))
    edges = [start + (end - start + 1) * i // n_slices for i in range(n_slices)] + [end + 1]
    rows, src_logs, found = [], Counter(), 0
    for s, e in zip(edges, edges[1:]):
        r, sl, fnd = collect_slice(rpc, chain, cfg, s, e - 1, a, token, say)
        rows += r
        src_logs.update(sl)
        found += fnd
    # sampled (--max-txs): the window counts as a shorter one, so every "/30 d" number scales up by found / read
    days = span_s / 86400 * (len(rows) / found if found and a.max_txs else 1.0)
    # block -> time: a header every ~30 min, linear in between (prices are hourly)
    marks = sorted(set(list(range(start, end, max(1, (end - start) // max(48, span_s // 1800)))) + [end]))
    hdrs = rpc.batch_all("eth_getBlockByNumber", [[hex(b), False] for b in marks], a.batch)
    anchors = [(b, hx(h["timestamp"])) for b, h in zip(marks, hdrs) if h]
    # passive receivers: an EOA (the bot's wallet) or a contract (e.g. an aToken taking a repayment: not a wallet)?
    cands = sorted({r for row in rows for r in row["cand"]})
    codes = rpc.batch_all("eth_getCode", [[c, "latest"] for c in cands], a.batch)
    eoa = {c: (code is not None and (code in ("0x", "") or code.lower().startswith("0xef0100"))) for c, code in zip(cands, codes)}
    hour = {r["tx"]: block_time(anchors, r["block"]) // 3600 * 3600 for r in rows}
    need = defaultdict(set)
    for r in rows:
        h = hour[r["tx"]]
        need[cfg["wrapped"]].add(h)
        for t in list(r["net"]) + [t for c, v in r["cand"].items() if eoa.get(c) for t in v] + [l[2] for l in r["loans"] if l[2]]:
            need[t].add(h)
    px = llama_prices(chain, need, say, os.path.join(a.cache_dir, f"{chain}_{start}_{end}_prices.json"))
    out, unpriced = [], 0
    for r in rows:
        v = value(r, hour[r["tx"]], px, cfg["wrapped"], eoa)
        if v["unpriced"]:
            unpriced += 1
            continue
        bot = r["to"]
        if bot in SHARED_TO or bot in infra or not bot:      # a shared entry point: the flash recipient is the actor
            bot = next(iter(r["who"]), r["frm"])
        kind = resolve_kind(classify(r["tags"], r["swaps"], r["pools"]), v["gross"], v["loan"])
        out.append(dict(r, **v, chain=chain, kind=kind, bot=bot, hour=hour[r["tx"]],
                        src="+".join(sorted({l[0] for l in r["loans"]}))))
    say(f"  {len(out):,} txs priced · {unpriced:,} left out (a moved token has no DefiLlama price) · {rpc.calls:,} RPC calls")
    return out, dict(chain=chain, start=start, end=end, end_ts=end_ts, days=days, span_days=span_s / 86400, found=found,
                     flash_txs=len(rows), unpriced=unpriced, mode=mode, src_logs=dict(src_logs))


def block_time(anchors, b):
    """linear time of block b between the two nearest header anchors [(block, ts)] (sorted)"""
    if not anchors:
        return 0
    lo = anchors[0]
    for hi in anchors[1:]:
        if b <= hi[0]:
            if hi[0] == lo[0]:
                return hi[1]
            return int(lo[1] + (hi[1] - lo[1]) * (b - lo[0]) / (hi[0] - lo[0]))
        lo = hi
    return anchors[-1][1]


# ---------------------------------------------------------------- report
def build_tables(rows, metas):
    days = {mt["chain"]: mt["days"] for mt in metas}
    groups = defaultdict(list)
    for r in rows:
        k = "outlier" if (r["kind"] not in OWN_FUNDS and r["net"] > OUTLIER_USD) else r["kind"]
        groups[(r["chain"], k)].append(r)
    clusters = []
    for (chain, kind), rs in groups.items():
        st = cluster_stats(rs, days[chain])
        clusters.append(dict(chain=chain, kind=kind, flag=flag(kind, st), src=Counter(r["src"] for r in rs).most_common(1)[0][0], **st))
    order = {k: i for i, k in enumerate(KINDS + ["outlier"])}
    clusters.sort(key=lambda c: (c["chain"], order.get(c["kind"], 99)))
    bots = defaultdict(list)
    for r in rows:
        if r["kind"] in NO_CAPITAL or r["kind"] == "vault mint / redeem":
            bots[(r["chain"], r["bot"])].append(r)
    bot_rows = []
    for (chain, bot), rs in bots.items():
        nets = [r["net"] for r in rs]
        best = max(rs, key=lambda r: r["net"])
        unk = Counter()
        for r in rs:
            for t, c in r["unknown"]:
                unk[t] += c
        bot_rows.append(dict(chain=chain, bot=bot, txs=len(rs), senders=len({r["frm"] for r in rs}),
                             net30=sum(nets) * 30 / days[chain], median=statistics.median(nets), p90=pct(nets, 0.9),
                             kinds=", ".join(f"{k} {c}" for k, c in Counter(r["kind"] for r in rs).most_common(3)),
                             src=Counter(r["src"] for r in rs).most_common(1)[0][0], sample=best["tx"],
                             unknown=" ".join(t[:10] for t, _ in unk.most_common(3))))
    bot_rows.sort(key=lambda b: -b["net30"])
    return clusters, bot_rows


def write_report(out_dir, rows, metas, clusters, bot_rows, say):
    os.makedirs(out_dir, exist_ok=True)
    L = ["H8 flash-loan census (tools/flash_census.py)", ""]
    for mt in metas:
        L.append(f"{mt['chain']:9s} blocks {mt['start']:,}..{mt['end']:,} · {mt['span_days']:.2f} d to "
                 f"{time.strftime('%Y-%m-%d %H:%M', time.gmtime(mt['end_ts']))} UTC · {mt['found']:,} flash txs, {mt['flash_txs']:,} read · "
                 f"{mt['unpriced']:,} left out (unpriced token) · logs: {mt['mode']}")
    L += ["", "Labels: txs / gas / flows OBSERVED · USD ESTIMATED (DefiLlama hourly) · per 30 d = window scaled (ESTIMATED)",
          "NET = GROSS (net token flow to sender + tx.to + flash recipient + their passive EOA wallet) − gas − L1 fee, ALL bots.",
          "Not in NET: builder bribes in native ETH (Ethereum), reverted attempts, flash swaps. bot = tx.to.", "",
          "CLUSTERS (kind x chain)",
          f"{'chain':9s} {'kind':20s} {'txs':>7s} {'bots':>5s} {'NET/30d':>9s} {'leader':>7s} {'median':>8s} {'p90':>8s} "
          f"{'p10':>8s} {'best day':>8s} {'lender':12s} flag"]
    for c in clusters:
        own = c["kind"] in OWN_FUNDS
        lead = "—" if own or c["leader_share"] is None else "%.0f %%" % (100 * c["leader_share"])
        L.append(f"{c['chain']:9s} {c['kind']:20s} {c['txs']:7,d} {c['bots']:5,d} {'—' if own else usd(c['net30']):>9s} "
                 f"{lead:>7s} "
                 f"{'—' if own else usd(c['median']):>8s} {'—' if own else usd(c['p90']):>8s} {'—' if own else usd(c['p10']):>8s} "
                 f"{'—' if own or c['best_day_share'] is None else '%.0f %%' % (100 * c['best_day_share']):>8s} {c['src'][:12]:12s} {c['flag']}")
    L += ["", "TOP BOTS (no-capital kinds + vault, by NET / 30 d). unknown = the events we have no name for (hand check)",
          f"{'chain':9s} {'bot (tx.to)':14s} {'txs':>6s} {'EOAs':>5s} {'NET/30d':>9s} {'median':>8s} {'p90':>8s} {'lender':10s} kinds · sample tx · unknown events"]
    for b in bot_rows[:40]:
        L.append(f"{b['chain']:9s} {short(b['bot']):14s} {b['txs']:6,d} {b['senders']:5,d} {usd(b['net30']):>9s} {usd(b['median']):>8s} "
                 f"{usd(b['p90']):>8s} {b['src'][:10]:10s} {b['kinds']} · {b['sample']} · {b['unknown']}")
    outl = sorted((r for r in rows if r["kind"] not in OWN_FUNDS and r["net"] > OUTLIER_USD), key=lambda r: -r["net"])
    L += ["", f"OUTLIERS: one tx with NET > ${OUTLIER_USD:,} (ASSUMED threshold). Check each by hand: a protocol exploit is NOT ours."]
    L += [f"{r['chain']:9s} {r['tx']}  NET {usd(r['net'])}  {r['kind']}  bot {short(r['bot'])}  lender {r['src']}" for r in outl[:25]] or ["(none)"]
    with open(os.path.join(out_dir, "report.txt"), "w") as f:
        f.write("\n".join(L) + "\n")
    with open(os.path.join(out_dir, "clusters.csv"), "w", newline="") as f:
        w = csv.writer(f)
        cols = ["chain", "kind", "txs", "bots", "senders", "gross30", "gas30", "net30", "leader", "leader_share", "median",
                "p10", "p90", "top_tx_share", "best_day_share", "loan30", "sink_share", "src", "flag"]
        w.writerow(cols)
        w.writerows([[c[k] for k in cols] for c in clusters])
    with open(os.path.join(out_dir, "bots.csv"), "w", newline="") as f:
        w = csv.writer(f)
        cols = ["chain", "bot", "txs", "senders", "net30", "median", "p90", "kinds", "src", "sample", "unknown"]
        w.writerow(cols)
        w.writerows([[b[k] for k in cols] for b in bot_rows])
    with open(os.path.join(out_dir, "txs.csv"), "w", newline="") as f:
        w = csv.writer(f)
        w.writerow(["chain", "tx", "block", "hour", "kind", "bot", "from", "to", "src", "gross_usd", "sink_usd", "gas_usd", "net_usd",
                    "loan_usd", "swaps", "pools", "logs", "unknown"])
        for r in rows:
            w.writerow([r["chain"], r["tx"], r["block"], r["hour"], r["kind"], r["bot"], r["frm"], r["to"], r["src"],
                        f"{r['gross']:.4f}", f"{r['sink']:.4f}", f"{r['gas']:.4f}", f"{r['net']:.4f}", f"{r['loan']:.2f}",
                        r["swaps"], r["pools"], r["nlogs"], " ".join(t[:10] for t, _ in r["unknown"])])
    for line in L:
        say(line)


def main():
    p = argparse.ArgumentParser(description="H8 flash-loan census (free data)")
    p.add_argument("--chains", default="base")
    p.add_argument("--days", type=int, default=1)
    p.add_argument("--hours", type=float, default=0, help="a short sample instead of --days (e.g. 2)")
    p.add_argument("--end-block", type=int, default=0, help="one chain only: the window ends here (default: head - 20)")
    p.add_argument("--logs", choices=["auto", "hypersync", "rpc"], default="auto")
    p.add_argument("--max-txs", type=int, default=0, help="read at most N receipts per day slice (evenly spread; /30 d numbers scale up)")
    p.add_argument("--rps", type=float, default=8.0)
    p.add_argument("--workers", type=int, default=4)
    p.add_argument("--batch", type=int, default=50, help="receipts per JSON-RPC batch")
    p.add_argument("--out-dir", default="results/58-flash-census")
    p.add_argument("--cache-dir", default="")
    a = p.parse_args()
    a.cache_dir = a.cache_dir or os.path.join(a.out_dir, "_cache")
    chains = [c.strip() for c in a.chains.split(",") if c.strip()]
    bad = [c for c in chains if c not in CHAINS]
    if bad:
        sys.exit(f"unknown chain(s) {bad}; known: {', '.join(CHAINS)}")
    if a.end_block and len(chains) != 1:
        sys.exit("--end-block needs exactly one chain")
    log = []

    def say(s):
        print(s, flush=True)
        log.append(s)

    rows, metas, failed = [], [], []
    for c in chains:
        try:
            r, mt = scan_chain(c, a, say)
        except Exception as e:            # one dead chain must not lose the others (CLAUDE.md: bounded, reported)
            failed.append(c)
            say(f"{c}: FAILED ({type(e).__name__}: {str(e)[:160]}) — skipped")
            continue
        rows += r
        metas.append(mt)
    if not metas:
        sys.exit("no chain could be scanned")
    span = f"{a.hours:g}h" if a.hours else f"{a.days}d"
    out_dir = os.path.join(a.out_dir, f"{'-'.join(mt['chain'] for mt in metas)}_{time.strftime('%Y-%m-%d', time.gmtime(max(mt['end_ts'] for mt in metas)))}_{span}")
    clusters, bot_rows = build_tables(rows, metas)
    write_report(out_dir, rows, metas, clusters, bot_rows, say)
    say(f"\nwrote {out_dir}/ report.txt clusters.csv bots.csv txs.csv" + (f" · FAILED chains: {', '.join(failed)}" if failed else ""))
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
