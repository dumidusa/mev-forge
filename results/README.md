# Results — start here

> **Read with the [research catalog](../docs/research/README.md).** This table was written while the project ran
> and is kept as recorded. Several estimates below were later overturned (SVR oracle auctions, see
> [corrections C1–C6](../docs/research/README.md#5-corrections)); the live bot's realized result was **−$29.67**
> (61 txs, 0 wins). Dollar figures here are estimates or other participants' observed value, never this
> project's revenue.

Goal (as set at the start): **$100k / month** from EVM MEV. Every study below answers one question.
Numbers are per 30 days unless written otherwise.

| # | Study | Question | Result | Verdict |
|---|---|---|---|---|
| 01 | [ETH V2 arbitrage](01-eth-v2-arbitrage/) | Flash-loan arb on Uniswap V2 / Sushi (Ethereum, 7 days) | Headline $476k/day was with **0%** to builders. Real bots pay 58–82% on normal arbs. Realistic for you: **~$8–16k at 5%** | ⚠️ second strategy, hard |
| 02 | [Base Morpho deep](02-base-morpho-deep/) | 1 year of Morpho liquidations on Base (cbXRP + WETH) | ~$167k/month pie (all bots), comes in crash waves, winners react in 0–2 s | ✅ main target |
| 03 | [Pre-liquidations](03-preliquidations/) | Morpho pre-liquidations on Base | $712k lifetime, but **~$0 in the last 4 months** (dying) | ❌ add-on only |
| 04 | [Stage 1 lending](04-stage1-lending/) | 6 lending protocols × 24 chains, exact bonus | Realistic for you **~$28–34k**: **Base ~$17.5k**, HyperEVM ~$3k; Euler/Fluid and most new chains ~$0 | ✅ main strategy |
| 05 | [Backrun](05-backrun/) | Buy the collateral liquidators dump on DEX | $239k/year, but $200k came from 2 crash months; **~$0 now** | ❌ not a strategy |
| 06 | [L2 arbitrage](06-l2-arbitrage/) | Realized DEX arbitrage on Base, Arbitrum, Optimism (1 day each) | Pie (all bots) Base $123k · OP $26k · ARB $19k. Median arb **$0.00**, many bots lose money after spam. Realistic for you **~$3–8k** | ❌ not now |
| 07 | [Stage 2 net](07-stage2-net/) | Net profit after selling the collateral on a DEX (Base, top 5 Morpho pairs) | **82% of gross kept** (cbXRP 86%, WETH 97%, SOL 88%; cbLTC 32%, cbDOGE 49%). Base NET est. you **≈ $17k** | ✅ plan holds, now NET |
| 10 | [Detect live](10-detect-live/) | W2: does our bot see each real liquidation first? | ⏳ waiting for the first live run | — |
| 11 | [Same-block race](11-same-block/) | R5: most big liqs are won in the price update's own block — how, and how do we compete? | Base **validity txs** (live 2026-09-30) = wait inside the sequencer, land right after the update; it becomes a priority-fee auction. Tools built, data runs pending | 🟡 design ✅, measure next |
| 08 | [Market checks](08-market-checks/) | R2: is each top market a speed race, an auction (SVR) or a pull oracle? | **All 7 Chainlink markets = PUSH** (0 SVR updates, 0% same-tx liqs); JitoSOL custom oracle | ✅ speed race, plan holds |
| 12 | [Arb x validity](12-arb-validity/) | R9: would a validity-tx bot win Base DEX backruns now that a loss costs $0? (decides M3) | ⏳ run `make research-arb` | — |
| 35 | [Bid study](35-bids/) | R6: priority fee per gas of winners after Cobalt vs our bid rule (W5.2 numbers) | ⏳ run `make research-bids` | — |
| 36 | [News days](36-news-days/) | liquidation $ in the hours after FOMC / CPI / jobs report vs other hours (offline) | ✅ 2026-10-30 | no proof: lift ≤ 1, p > 0.3; top 2 days (48 % of $) not news days |
| 46 | [Vault gaps (F1 long tail)](46-vault-gaps/) | do small ERC-4626 vaults on Base trade on a DEX away from their exact rate (flash loan, free RPC)? | 41 vaults, 34 vault↔asset pools, **all together ≈ $80 liquidity**, 0 trades in 3 days (OBSERVED) | ❌ direct F1 on Base = $0; multi-hop / V4 / Balancer V3 not covered |
| 45 | [Sessions](45-sessions/) | which UTC hours carry the liquidation $ (Asia / London / New York, weekend)? | NY hours = most $ on a normal day (median 18 %), **Base NY = 57 %**; weekends quiet (lift 0.35); one 04:00 UTC crash = 31 % → crashes come any hour | ✅ uptime 24/7, deploys on weekend mornings (SL) |
| 46 | [M3 backrun dry run](46-m3-backrun/) | after each Base swap, how big is the best two-pool arb and who takes it? (exact replay, tx by tx) | Sat, exact replay (92,336/92,336 states): 2-pool gaps incl. long tail (232 pools) ≈ **$66/day GROSS all bots**, 85 % taken by the next tx | 🟡 tool ✅; 2-pool M3 ≈ $0 → find where R9's $ is (M3.1d) |
| 47 | [Arb anatomy](47-arb-anatomy/) | M3.1d: where is Base's arb $ — shape, DEX, trigger, pairs, uncontested (public receipts, R9's rule) | 4 × 30 min: calm Mon **≈ $10.7k/day GROSS** all bots, crash $7–15k, Sat $1.2k; tip 28–53 %; m3-detect's shape 1–5 %; no repeat uncontested pair; LST 0.1–1.5 % | 🟡 R9 holds; M3.2 needs V4 + PCS + V2 forks + triangles |
| 48 | [Profit doors](48-doors/) | I12: which contracts pay their caller (keeper bounties, fee auctions, unknown doors)? public receipts | 3 windows + on-chain check of every repeat: 0xf101 = sponsored B3 reward claims (EIP-7702 wallets), 0x05d2 = a user's service fee, 0x0f34 = Arcadia compounding (permissioned) | ❌ no open door ≥ $500/month; re-check monthly |
| 49 | [New markets](49-new-markets/) | idea A: do NEW Morpho markets on Base get liquidated early, with fewer bots? | 54 days: new markets = **0.9 %** of GROSS ($17.7k, 94 % one cbZEC market, mostly SVR); first-day liqs total $35 | ❌ no extra work; W2.5 watcher stays as is |
| 50 | [Pull oracles](50-pull-oracles/) | I4: where do liquidators push the price themselves, and can we join? | only HyperEVM: **HyperLend 92 %** = RedStone push in the winner's tx; push OPEN to any address (replay ✅); prod data needs a RedStone **API key** (403 without) | 🟡 ask RedStone for a free key → then dry run |
| 51 | [OEV bids](51-oev-bids/) | I11: API3 OEV / Atlas (RedStone Atom) / SVR on every chain: what do winners bid vs the GROSS bonus? | tool ✅ 2026-11-03, run pending | ⏳ `make research-unmeasured` |
| 70 | [Liquity v2 liquidations](70-liquity/) | idea D: no-capital Liquity v2 / fork liquidation rewards (gas comp + 0.5 % coll): count, NET, race, live pipeline | ETH 180 d: **16 liqs, NET $376/30d all bots**, median $100/liq, 11 rivals, p50 1 block after the oracle; 64 % one day; est. you 10–20 % = **$38–75** | ❌ ETH (add-on later) · ⏳ HyperEVM/ARB/Scroll on A1 |
| 52 | [Redemptions](52-redemptions/) | R14: Liquity v2 redemption arb (Felix, BOLD, forks): volume, fee, redeemers, atomic share, NET | tool ✅ 2026-11-03, run pending | ⏳ `make research-unmeasured` |
| 37 | [CEX lead](37-cex-lead/) | O2 step 1: seconds Binance leads Chainlink price updates on Base | ⏳ run `make research-cex` | — |
| 34 | [Validity e2e](34-validity-e2e/) | W5.1b(c): do validity txs park, promote and expire on the real Base Sepolia sequencer? | ⏳ run `liqbot validity-e2e` (docs/VALIDITY_E2E.md) | — |
| 33 | [Server latency](33-latency/) | W5.6: which server region is closest to the Base RPC + sequencer? | ⏳ run `liqbot latency --label <region>` on 2–3 servers (docs/DEPLOY.md) | — |
| 32 | [Exit check](32-exit/) | R23 + O1: can the gap markets' collateral be sold / redeemed inside the tx (no capital)? | gaps (PT-reUSD, AVLT, sNUSD…) = no in-tx exit (cooldowns, no route); O1 2026-11-02: Midas redeemInstant open on Base but mBASIS liqs $45/54 d, 7 bots; PT gap 1 event, leader 97 % | ❌ capital strategy C1 (parked) |
| 31 | [Bot teardown + gaps](31-teardown/) | R22: how do the top M1 / M3 / M4 bots win, and where are they absent? | Base = SVR auction winners (batch 69–88 %, 278–474k gas/liq); HyperEVM + ETH gaps = hard-exit collateral (AVLT, sNUSD, PT-reUSD) open > 1 day | 🟡 exit check next (R23) |
| 69 | [UniswapX filling](69-uniswapx/) | idea B: can a no-inventory callback filler earn ≥ $500/mo? (ETH 90 d ✅; L2s on the A1 pending) | ETH: 92 % of V2 fills inside the RFQ window; open-phase callback pie ≈ **$34k/30 d** steady (all fillers, REALIZED, p50 $0.08–0.85/fill) + one $305k crash-night fill; 5 % ≈ $1.7k/mo UPPER bound | ⚠ add-on band, L2s + API lead time decide |
| 29 | [UniswapX fills](29-uniswapx/) | I1: room for a new UniswapX filler? (Arbitrum, 1 day) | **130 fills/day**, one filler **80.8%**, 5 others share the rest. Realistic for you **< $500 NET** | ❌ not a strategy |
| 00 | [Early surveys](00-early-surveys/) | First rough liquidation surveys (assumed 5% bonus) | Replaced by 04 | 📦 reference |

## Where we are

```text
TARGET   $100k / month  ████████████████████████████████████████
NOW      ~$39–57k (est.) ██████████████████                         ≈ 1/2

  Liquidations, all chains        ~$28–34k   (Base ~$17k NET after selling collateral ✅ study 07, HyperEVM ~$3k gross)
  ETH V2 arbitrage at 5%          ~$8–16k
  L2 DEX arbitrage (3 chains)     ~$3–8k
  Pre-liq, backrun                ~$0 (add-ons inside the liquidation bot)
```

All of this is **ESTIMATED** ("what a good new bot could take"). Only a real bot gives the true number.
Base is now NET (study 07: 82% of gross survives the collateral sale); other lines are still GROSS.
⚠️ Concentration: cbXRP ≈ 2/3 of Base net, Base ≈ half of the liquidation total → HyperEVM right after Week 6.

## Decision (2026-10-13)
Build the **Base liquidation bot first, in Go**, and learn DeFi while building it. Chain #2: **HyperEVM**.
L2 DEX arbitrage is not worth a bot of its own now.

## Next
Full plan with checkboxes: **[`docs/ROADMAP.md`](../docs/ROADMAP.md)**.
Now: **Week 2 code is built** (`liqbot detect`, W2.1–W2.7) → live runs: W1.4 1-hour positions, W2.1 30-min oracles, then `liqbot detect` for hours (results in [10-detect-live](10-detect-live/)). Research in one command: `make research`.

## How to read numbers
| Label | Means |
|---|---|
| OBSERVED | read from the chain |
| EXACT | computed with the protocol's own price at that block |
| ESTIMATED | depends on a model or today's prices |
| ASSUMED | a setting we chose (e.g. "you win 10%") |

New runs write here automatically (each script has `--out-dir`). Big CSVs are git-ignored; READMEs and reports are kept.
| 55 | [Backtest harness](55-backtest/) | B1: replay past blocks (wave night) through the real detector + M1 + Runner: would we have won, at what NET? | tool ✅ 2026-11-10 (smoke: 701 wave-night blocks, offline replay 3 s, repeatable); match with the live DECIDE lines not run yet | 🟡 run `make backtest` on the server + `-compare` |
| 56 | [H1 unexplained](56-h1-unexplained/) | why were 667 wave-night liquidations UNEXPLAINED and 977 without a plan? (every one checked on-chain) | 77 % of GROSS = SVR auction; ≈ $110k = SVR prices that turn public (delayed fallback, same-block leftovers) which we only poll; 1 bug fixed (> 32 hits per market per scan lost their plan) | ✅ measured over 30 days → study 57 |
| 57 | [H1b SVR prices that turn public](57-svr-public/) | 30 days of Base Morpho: liquidations after an SVR update by another tx in the same block (a) and after the SVR fallback (b): size, winners, their priority, our share at 15.5–17 gwei | (a) 1,709 liqs $192k GROSS · (b) 311 liqs $92k GROSS, all bots; the $ is bid at 97 / 1,303 gwei (weighted p50); at 15.5–17 gwei we out-bid 13–21 % of the $ → est. you ≈ $1.4k/30d each (ESTIMATED), 59–98 % from one day · fallback = 30 s after the primary update (10 s before Nov 4), not 1.2 s | 🟡 (a) small add-on after W6 is stable · ❌ (b) |
| 58 | [H8 flash-loan census](58-flash-census/) | Every tx that takes a flash loan (Aave, Balancer, Morpho, Uni V3/V4): who profits, doing what? Base 7 d · ETH 22 h · OP 3 h · HyperEVM 2 h (free RPCs) | Base 264,857 flash txs: liquidations $189k/30d all bots (105 % one crash day, = M1) · decoded DEX arb $88k (101 % one day) · **undecoded-venue arb $52k steady, 346 bots, leader 13 %, median $0.01** → ~$2.6k for us inside M3 (ESTIMATED). ETH: NET not measurable from logs (native ETH bribes); vault arb one bot 98 %. OP / HyperEVM ~$0. Arbitrum not measured (403) | ❌ no new strategy · H8-C1 → M3 |
| 67 | [Dutch auctions](67-dutch-auctions/) | Track #1: Sky/Maker Clipper, Ajna, Euler v2 on Ethereum (365 d, free Blockscout): auctions, size, decay point, winners, flash-style | Maker take **$6.8k/30d GROSS all bots** (94 takes, 16 winners, leader 21 %, taken 9–17 min in at 0.4 % discount, 80 % flash-style) → est. you $0.3–1.4k · Ajna $11k but 95 % one take (leader 95 %) · bark reward $1.5k · Euler $748 (results/04). Base not measured | ⚠️ no adapter now; Maker watcher only inside the ETH bot (track #3) |
| 75 | [MEV-Share dry run](75-mevshare-dry/) | Track #3 step 1: per MEV-Share V2/V3 swap hint, the best 2-pool backrun on cloned pools (GROSS, NET), then landed? backrun? by whom? | tool ✅ 2026-11-23 · 15 min live: 328 hints evaluated, **0 gaps ≥ $0.50**, replay 7,481/7,481 exact, selftest prediction = real ($0.0126) | 🟡 A1 4.7 h: WOULD SEND 40, NET sum $51.64, prediction p50 1.00 · step 2 contract + step 3 sender built 2026-11-24 (docs/MEVSHARE_LIVE.md) |
| 76 | [M1 miss audit](76-m1-miss-audit/) | Why 0 wins in 5 live days: which misses are bugs, which are out of scope? | 3 lane bugs + stuck never cleared + doomed simulations (fixed, tested). Nov 21 crash: **95 % SVR markets**, in-scope cbETH $5.5k GROSS but 99 % won at 515–2,157 gwei (cap 23) | ⚠️ coverage fixed; money needs a bid / gas answer |
| 72 | [Idea F HyperEVM DEX arb](72-hyperevm-arb/) | Is DEX arbitrage on HyperEVM (1 s blocks, $0.003 gas) worth a module for a $50, flash-only bot? 19 venues verified on-chain | 1 day: 3,463 arbs, 22 bots, NET **$28/day all bots** ($843/30d), median arb $0.0003, leader 28 %; Morpho flash free; est. you 10 % ≈ $84/month (ESTIMATED) · 7 d pending | ❌ below first-dollar line (1 d) |
| 73 | [Idea F step 1: HyperEVM arb dry run](73-hyperevm-arb-dry/) | `liqbot hyper-arb`: follows HyperEVM, exact two-pool gaps on 138 verified pools, logs "would send", sends nothing | smoke runs exact (0 DRIFT after the latest-only-node fix: rpc.hyperliquid.xyz ignores eth_call's block number) · HyperSwap V2 30 bps EXACT 19/19 · no gap ≥ $0.01 NET in 27 min | 🟡 1-day run on the server next |
| 68 | [Compound v3 absorb + buyCollateral](68-comet/) | idea A: is Comet's discounted collateral sale a module for us? ETH 365 d (Blockscout) + Base/ARB/OP state now | ETH: 871 buys, GROSS $232k/30 d, builder bribes 54 % of GROSS → NET all buyers $86.6k/30 d mean but **median month $1.7k** (4 of 13 months = 99 %); 149/150 flash-style (no capital); 66 buyers, leader 21 % → est. you 5 % = $4.3k mean / **$83 median month** (ESTIMATED). 2 rsETH buys at a ~$0 oracle ($40.7M raw) excluded. L2s: all open, $0 for sale now | 🟡 crash-only on ETH · L2 history → A1 run |
| 71 | [ETH bundle liquidations](71-eth-liq-bundle/) | idea E: can M1 liquidate on Ethereum (Aave v3, Spark, Morpho) with Flashbots-style bundles (lost bundle = $0)? SVR share, winners' builder payment, est. for us | tool ✅ 2026-11-23, 1-day smoke: 7 liqs, $5 GROSS, est. 5 % → $4/30 d (calm day, says little); SVR bundle seen paying 32.76 ETH to the builder | ⏳ 90-day run: `make research-ethbundle` (HyperSync) |
