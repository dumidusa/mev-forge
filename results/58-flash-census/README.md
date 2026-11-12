# 58 — H8: flash-loan census (who takes flash loans, for what, and who profits)

docs/FABLE_WEEK.md H8: take **every** tx that borrows a flash loan and let the data show the strategies, instead of
guessing them. A flash loan needs no capital, so anything profitable here is open to a $50 bot.
Tool: `tools/flash_census.py` (14 offline tests) · `make research-flash` (`FLASH_CHAINS=… FLASH_DAYS=…`) · per chain:
`<chain>_<date>_<window>/report.txt` (clusters + top bots + outliers; CSVs stay local).

```text
flash logs (Aave V3/V2, Balancer V2, Morpho, Uni V3 Flash;          per tx: net token flow of {sender, tx.to,
Uni V4 / Balancer V3 = take X and settle exactly X back)  ──►  flash recipient} + what they paid to their own EOA
                                                                wallet, priced hourly (DefiLlama) = GROSS − gas = NET
──► kind: liquidation · DEX arb (>= 2 decoded pools) · other (<= 1 decoded swap) · vault mint/redeem
          · own position / LP / unresolved (the user's own money: no profit number)
──► per kind x chain: txs, NET/30d ALL bots, leader share, median, p90, best-day share, flags
```

## Windows actually measured (free data only, this cloud session, 2026-11-12)

| Chain | Asked | Measured | Why not 7 days |
|---|---|---|---|
| Base | 7 d | **7 d** (2026-11-05 → 11-12, 264,857 flash txs, 2,253 unpriced left out) | — |
| Ethereum | 7 d | **22 h** (9,228 flash txs, 594 unpriced) | publicnode serves logs ~1 day back only (403 older, OBSERVED) |
| Optimism | 7 d | **3 h** (2,031 flash txs, 28 unpriced) | publicnode: only recent blocks; 403 while throttling; `eth_getTransactionReceipt` refused → read via `eth_getBlockReceipts` |
| Arbitrum | 7 d | **not measured** (403 on every getLogs, 3 tries over ~1 h) | publicnode refused `eth_getLogs` (403) for every range tried this session |
| HyperEVM | 7 d | **2 h** (69 flash txs, 11 unpriced) | rpc.hyperliquid.xyz: 1,000 blocks per call, max 20 per JSON batch, 5 s timeouts on old blocks → ~21 h for 7 days |

**The full 7 days on every chain needs HyperSync** (`ENVIO_API_TOKEN`, on the Mac):

```bash
make research-flash
```

(topic-only logs: no archive limit, also catches lender forks and Uniswap V3 flash pools; Arbitrum gets measured there.)

## Base, 7 days (NET = after gas, ALL bots, ESTIMATED; counts OBSERVED)

| Cluster | txs | bots | NET / 30 d | leader | median NET | win p90 | best day | Read |
|---|---|---|---|---|---|---|---|---|
| liquidation (flash-funded) | 526 | 67 | $189k | 55 % | $0.01 | $125 | **105 % on Nov 8** (wave night) · 1 tx = 65 % | = M1, already ours. Not a new strategy |
| DEX arb (≥ 2 decoded pools) | 78,855 | 2,182 | $88k | 44 % | $0.01 | $1.03 | **101 % on Nov 5**, negative after | ❌ crowded, one burst |
| other (≤ 1 decoded swap) | 147,033 | 346 | **$52k** | **13 %** | $0.01 | $0.13 | **22 %** (steady) | the only steady cluster |
| vault mint / redeem | 1,141 | 70 | ~$0 | 40 % | $0.00 | $0.37 | — | ❌ |
| own position / LP / unresolved | 35,049 | — | — | — | — | — | — | users' own money (leverage, refinance, LP moves) |

- "other" = **DEX arbitrage through venues the tool does not decode** (2 of 2 hand-checked: flash USDC → sell on venue
  X → buy back on venue Y → +$0.78 on $1,000; flash WETH → +0.0024 WETH on 3.87). 21k txs/day, 132k of 147k win,
  median win $0.01, gas $0.017 per tx. Spread: top 10 txs 19 %, top bot 13 %.
- Our share at 5 %: **≈ $2.6k / 30 d (ESTIMATED)**, only with a route search that covers those venues = the M3
  backrun module (R9: Base arb $309k/30 d all bots, 88 % BACKRUN-NEXT). Flash-funded arb is a subset of R9's pie, not new money.

## Ethereum, 22 hours

| Cluster | txs | bots | NET / 30 d | leader | median | Read |
|---|---|---|---|---|---|---|
| DEX arb | 4,352 | 559 | −$725k | 36 % | −$0.10 | ⚠ not measurable (below) |
| other | 2,790 | 232 | −$111k | 20 % | −$0.05 | ⚠ not measurable |
| vault mint / redeem | 475 | 75 | $340k | **98 %** (one bot) | −$0.15 | ❌ leader > 80 % (RULE §6) |
| liquidation | 22 | 8 | ~$0 | 99 % | −$0.59 | ❌ |

- **Ethereum NET is not measurable from logs:** bots move native ETH (unwrap WETH, pay Fluid / the builder in ETH,
  re-wrap the rest). A hand-checked "15 % arb" (0x18f6dc1a…) is such a move; that bot is −$6.1k over its 32 txs.
  Bribes paid from ETH the bot already holds are not seen; profit sent out as ETH looks like a cost. Needs traces.
- Vault cluster: Yield Basis / ERC-4626 mint-redeem arbs (e.g. flash WBTC → Yield Basis → +5,475 crvUSD). Real, but
  one bot takes 98 % in this window.

## Optimism (3 h) and HyperEVM (2 h): small samples

| Chain | Cluster | txs | bots | NET / 30 d (scaled from the sample) | leader | Read |
|---|---|---|---|---|---|---|
| Optimism | DEX arb | 1,805 | 14 | $284 | 53 % | ❌ ~$0: 15k flash arbs/day that earn nothing (spam-like) |
| Optimism | other | 190 | 4 | −$3 | 91 % | ❌ |
| HyperEVM | other | 30 | 3 | $2.1k | **100 %** | ❌ one bot |
| HyperEVM | DEX arb, vault | 17 | 3 | $164 | 54–100 % | ❌ |

HyperEVM has few flash-loan txs (~830/day vs Base ~38k/day, OBSERVED): its liquidation money (results/49, R15) is
not flash-funded in this sample. A 2–3 h sample can miss a crash day: treat both rows as "nothing steady", not as "$0 always".

## Measurement fixes found by hand checks (all with tests)

| Bug | Effect before the fix | Fix |
|---|---|---|
| WETH9 emits Deposit / Withdrawal, no Transfer | a bot selling its OWN ETH looked like a $9k arb | wrap = mint, unwrap = burn |
| position NFT (Fluid vault) | a user closing a Fluid reUSD position looked like a $51k arb | ERC-721 moved to / from C → own position |
| "profit" > 20 % of the loan | −$71M "1 swap" cluster (30 min sample) | → unresolved, no profit number |
| publicnode 403 while throttling, HyperEVM 5 s timeouts | chains skipped | retried with backoff |
| receipts refused (Optimism), batch limit 20 (HyperEVM) | 0 receipts read, all txs "unpriced" (no block times) | `eth_getBlockReceipts` fallback · batches split themselves |

## Not seen (honest)

Flash SWAPS (V2 / V3 callbacks, no flash event) · Morpho liquidations paid inside `liquidate`'s callback (no flash
loan: most Base M1 races) · reverted attempts (no logs: losers' gas missing → NET of all bots too high) ·
lender forks + Uni V3 Flash in public-RPC mode · sandwiches (need two txs: not in a flash-loan tx by construction).

## Verdict (CLAUDE.md §6)

| Lead | est. NET for us / 30 d | Leader | Verdict |
|---|---|---|---|
| Base undecoded-venue micro arb | ≈ $2.6k (ESTIMATED, 5 % share) | 13 % | ⚠ **measure more** inside M3: name the venues first (IDEAS H8-C1) |
| Base flash-funded liquidations | — (= M1) | 55 % | already built (M1); crash days only |
| Ethereum vault mint / redeem | ? (one bot 98 %) | 98 % | ❌ for now, re-check with traces (IDEAS H8-C3) |
| Base / Ethereum decoded DEX arb | ~$0 steady | 36–44 % | ❌ crowded (matches studies 01 + 06) |
| Optimism / HyperEVM (samples) | ~$0 | 53–100 % | ❌ nothing steady in the sample |
| Arbitrum | not measured | — | run on the Mac with HyperSync (below) |

**No new no-capital strategy above the $2k/month line was found in the flash-loan txs of Base, Ethereum, Optimism and
HyperEVM.**
The flash-funded money on Base is the two things already on the roadmap: liquidations (M1) and DEX backruns (M3).
