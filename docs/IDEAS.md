# IDEAS — how a new idea gets into the system (without breaking it)

```text
 1 CARD      write 5 lines below (2 min)                         anyone, any time
 2 SCORE     5 questions → score 0–10                            in chat, 5 min
 3 RESEARCH  one read-only script in tools/ → results/<NN>/      gets an R-number in ROADMAP
 4 GATE      est. NET ≥ $2k/month → build · $500–2k → cheap add-on only · < $500 → park (CLAUDE.md §6)
 5 MODULE    adapter behind an interface, OFF by default (flag)  never edits the running core
 6 DRY-RUN   1 week on the server: decides, does not send
 7 LIVE      small caps first; monthly review: < $500/month for 3 months → switch off (RULE 3)
```

**Kill early:** an idea that fails a step is moved to "Parked" with the reason (it may come back when rules change).

## Card template

```text
ID / name:
What:            one sentence
Why others miss it:
Money source:    liquidation bonus / arb gap / redemption / ...   flash loan? yes/no
Cheapest test:   which data, which script
```

## Score (2 points each, 0–10)

| Question | 0 | 1 | 2 |
|---|---|---|---|
| size: NET $/month if it works (ESTIMATED) | < $500 | $500–2k | > $2k |
| competition | crowded | some bots | few / none seen |
| reuse: same core / contract / adapters? | new stack | partly | yes |
| test cost | weeks / paid data | days | one script on data we have |
| risk (rules, capital, legality) | high | medium | low (no user harm, no sandwich / front-run) |

Score ≥ 6 → research now · 4–5 → queue · < 4 → park.

## Board

| ID | Idea | Score | Step | Result / reason |
|---|---|---|---|---|
| R9 | L2 arb with validity txs | – | 3 research | ⬜ |
| R10 | CEX–DEX on Base | – | 3 research | ⬜ |
| R11 | crash-day study (which chains) | – | 3 research | ⬜ |
| R12 | scheduled liquidations (timelocks) | – | 3 research | ⬜ |
| R13 | PT time-decay oracles · hard-exit collateral (PT, ERC-4626) | – | 3 research | ⬜ part A of `tools/trigger_scan.py` |
| R14 | Liquity redemptions | – | 3 research | 🟡 tool ✅ 2026-11-03 (`tools/redemption_scan.py`, results/52) · run `make research-unmeasured` |
| R15 | long-tail forks | – | 3 research | ⬜ |
| R16 | Dutch-auction liquidations | – | 3 research | ⬜ |
| R17 | cross-chain borrowers | – | 3 research | ⬜ |
| R18 | bundled dust | – | 3 research | ⬜ |
| R19 | AI rule-watcher | – | 3 research | ⬜ |
| R21 | interest-driven liquidations (no oracle move → no SVR auction) | 8 | 3 research | ⬜ `make research-triggers` |
| R22 | bot teardown + gaps (how top bots win, where they are not) for M1 / M3 / M4 | – | 3 research | ⬜ `make research-triggers` (`tools/bot_teardown.py`) |
| F1 | vault ↔ DEX arb (wstETH, sDAI/sUSDS, ERC-4626) | 7 | 2 scored | Base direct ❌ 2026-12-02 (study 46: 34 pools ≈ $80 liquidity); ETH = M4 |
| F2 | stablecoin depeg arb (flash-mint, PSM / redeem) | 7 | 2 scored | queue after proofs |
| F3 | crvUSD LLAMMA band arb | 6 | 2 scored | queue |
| F4 | Pendle PT/YT ↔ SY mint/redeem arb | 6 | 2 scored | queue (pairs with R13) |
| F5 | Ethereum mainnet liquidations (non-SVR markets) | 8 | 2 scored | first after proofs (Stage 1 already has Ethereum) |
| F6 | new chains early (Monad, MegaETH, new L2s) | 7 | 2 scored | queue (pairs with R11) |
| F7 | deleverage-as-a-service (user pays a fee) | 4 | 2 scored | queue: a product, needs users |
| I1 | intent solving (UniswapX filler, CoW solver, 1inch Fusion, Across relayer) | 6 | 2 scored | sprint 2 (#5) · UniswapX ❌ (results/29: Arbitrum 130 fills/day, leader 80.8%) |
| I2 | lending protocols Stage 1 does not cover (Silo, Dolomite, Fluid T2–T4, Liquity v2 forks) | 7 | 2 scored | sprint 2 (#2) |
| I3 | perp-DEX liquidations (GMX v2, Gains, …) | 3 | ❌ closed | GMX v2 `executeLiquidation` is `onlyLiquidationKeeper` (gmx-synthetics LiquidationHandler.sol, 2026-10-22) = permissioned; Gains: NFT-holder bots (gated) |
| I4 | pull-oracle markets (Pyth / RedStone: liquidator pushes the price) | 9 | 🟡 open race, keyed data | HyperLend 92 % RedStone push, OPEN to any address; prod packages need an `x-api-key` (results/50) → ask RedStone for a free liquidator key |
| I5 | chains Stage 1 skipped (Linea, Sei, Mantle, Fraxtal, Metis, Mode) | 7 | 2 scored | sprint 2 (#2, same run as I2) |
| I7 | EVM memecoin pool arb (new-token pools drift apart; V4 hook fees misquoted) | 7 | 2 scored | research STEP 1 next (extend l2_arb_scan), Method B after Week 5 |
| I6 | Solana (Kamino, MarginFi, Drift liquidations; arb) | 4 | 2 scored | park until the gate (CLAUDE.md: modules later) |
| O1 | more in-tx collateral exits (ERC-4626, unwrap, Pendle PT redeem/swap, Midas instant redeem) | 7 | ✅ tested 2026-11-02 | ❌ Midas exit open (no greenlist, ~$15k capacity) but mBASIS liqs $45/54 d, 7 bots; PT gap = 1 event, leader 97 % (results/32-exit) |
| O2 | CEX price ranks which waiting plans get a validity lane + early re-price | 8 | 3 research | step 1 `make research-cex` (Binance lead over Chainlink, results/37) → step 2 lane replay |
| O3 | volatility regime flag (Binance CEX liquidation stream + Deribit DVOL) | 7 | 2 scored | DVOL part testable now (public history); forceOrder must be recorded forward |
| O4 | market whitelist from curated MetaMorpho vaults | – | safety | cheap add-on next to the DefiLlama check |
| O5 | per-position cooldown after a failed attempt + seize buffer | – | safety | cooldown ✅ code 2026-10-31 (ROADMAP W6.1b); seize buffer: not needed for waiting plans (price pinned by the predicate), normal plans keep minProfit + 100/75/50/25/10 % sizes |
| O6 | reorg-safe AMM state cache (amms-rs pattern) | – | engineering | M3 Rust sidecar |
| I8 | Sui (liquidations Suilend / Navi / AlphaLend, Pyth push in one PTB; arb) | 4 | 🅿️ parked | arb ≈ $0 (sui-arb-scanner, OBSERVED) · liqs ≈ $1k/month base case (ESTIMATED) · new Move stack |
| I9 | keeper bounties (public functions that pay the caller: harvest, earmarkRewards, rollover) | 7 | 2 scored | found by I12 · no capital · Base ❌ (results/48) · Ethereum + Arbitrum: `make research-unmeasured` |
| I9b | ⭐ **trigger JIT**: flash-loan JIT around a public swap we call (harvest / compound) — Dumidu: should try | 7 | 2 scored | after W6 live: stage 1 scan (extend `door_scan.py`, multi-chain, $0) during W6.4 wait · build only if ≥ $500/month, after M3 |
| I10 | protocol fee auctions (Uniswap TokenJar/Firepit, Euler FeeFlow, Sky clipper `take`) | 7 | 2 scored | found by I12 · pairs with R16 · Base ❌ (results/48) · Ethereum + Arbitrum: `make research-unmeasured` |
| I11 | other OEV markets (API3 OEV, RedStone Atom) on smaller chains | 6 | 2 scored | 🟡 tool ✅ 2026-11-03 (`tools/oev_bids.py`, results/51: bid / GROSS per chain, like R20) · run `make research-unmeasured` |
| H8-C1 | Base flash arb through DEX venues we do not decode (H8 "other" cluster) | 7 | 2 scored | measure inside M3: name the venues (results/58) |
| H8-C2 | Ethereum vault mint/redeem flash arb (Yield Basis, ERC-4626) — data for F1 | 5 | 2 scored | queue with F1; one bot 98 % in 22 h, NET needs traces |
| S1 | ⭐ **startup: verified signing machine** (reproducible OS + verified state + revm sim; v2 post-quantum) — not MEV, own company | – | 💡 idea | plan in `docs/STARTUP.md` · no code before Dec 11 checkpoint |
| I12 | **hidden-door scan**: who profits, by calling WHICH function? → unknown doors | 7 | ✅ tested 2026-11-01 | ❌ Base, 3 windows: no open door ≥ $500/month (results/48); `make research-doors` monthly |

## Cards: flash-loan ideas (2026-10-21)

Scores = size · competition · reuse · test cost · risk (2 each). All $ = ASSUMED until researched.

```text
F1 vault ↔ DEX arb                                       score 1·1·2·1·2 = 7
What:            DEX price of a vault share (wstETH, sDAI, sUSDS, sfrxETH, ERC-4626) != the vault's exact rate
Why others miss: many small vaults on many chains; big bots cover only the top pairs
Money source:    arb gap · flash loan yes: borrow → buy share cheap → redeem/convert at the exact rate → repay
Cheapest test:   swap logs + convertToAssets() at the same block → gap after fee/gas, per vault, 30 days
Est. us:         $1–6k/month (ASSUMED)

F2 stablecoin depeg arb                                  score 2·1·1·1·2 = 7
What:            a stable trades < $1 on a DEX while a PSM / redemption still pays $1
Why others miss: rare days, nobody keeps a bot ready for them
Money source:    arb gap · flash loan / flash mint yes
Cheapest test:   the 5 biggest depeg days of 12 months (USDC Mar-23, crvUSD, GHO, USDe ...): gap × depth
Est. us:         $0–10k/month, lumpy (crash-wave income)

F3 crvUSD LLAMMA band arb                                score 1·1·1·1·2 = 6
What:            LLAMMA bands soft-liquidate by trading; their price lags Curve / other pools
Why others miss: Curve-specific math, few teams outside the Curve ecosystem
Money source:    arb gap · flash loan yes
Cheapest test:   LLAMMA TokenExchange logs vs pool prices at the same block, 30 days
Est. us:         $1–5k/month (ASSUMED)

F4 Pendle PT/YT ↔ SY arb                                 score 1·1·1·1·2 = 6
What:            PT + YT price on the AMM != 1 SY (mint/redeem is exact)
Why others miss: new markets every month, each with its own expiry
Money source:    arb gap · flash loan yes: borrow → mint PT+YT → sell both → repay (or the reverse)
Cheapest test:   Pendle market swap logs + SY rate per block, 30 days (shares the R13 data)
Est. us:         $1–5k/month (ASSUMED)

F5 Ethereum mainnet liquidations (non-SVR)               score 2·0·2·2·2 = 8
What:            the same Morpho / Spark / Compound adapters on Ethereum; Aave ETH = SVR → skip it
Why others miss: they don't — crowded; edge only in the long tail (small Morpho markets, new oracles)
Money source:    liquidation bonus · flash loan yes (same Liquidator.sol)
Cheapest test:   Stage 1 + svr_check.py on Ethereum (scripts exist), then Stage 2 on the top pairs
Est. us:         $2–10k/month (ASSUMED)

F6 new chains early                                      score 1·2·2·1·1 = 7
What:            liquidations + arb in the first months of a new chain (Monad, MegaETH, new L2s)
Why others miss: big teams wait for volume; first months have few bots
Money source:    bonus + arb · flash loan yes where a flash lender exists
Cheapest test:   R11 data per new chain: pie, number of distinct winners
Est. us:         $1–8k/month for a few months (edge dies as bots arrive)

F6 note (2026-10-25): "fewer bots" alone is not an edge. On small chains ONE fast bot takes ~all (BSC 99 %,
Sui gaps < 0.25 s). The edge is being EARLY (weeks 0–8 of a new chain / market) with adapters we already have
→ W2.5 new-market watcher + R11 data decide when a window is open. EVM first; non-EVM only if the pie is big.

F7 deleverage-as-a-service                               score 1·1·1·0·1 = 4
What:            users pay a fee; our flash loan unwinds their position before they get liquidated
Why others miss: a product (UI, trust), not a bot
Money source:    user fee · flash loan yes
Cheapest test:   none with data we have: needs users → queue
Est. us:         $0–5k/month (ASSUMED)
Variants (2026-11-03): debt migration (Aave → Morpho), collateral swap, 1-click leverage — same flash-loan
                 contract, same blocker (users, trust, audit) → no new card, score stays 4
```

## Cards: unexplored areas (2026-10-22)

Scores = size · competition · reuse · test cost · risk (2 each). All $ = ASSUMED until researched.

```text
I1 intent solving                                         score 2·1·1·1·1 = 6
What:            fill users' signed orders (UniswapX, CoW, 1inch Fusion, Across) better than their limit; keep the gap
Why others miss: solver/filler onboarding, inventory, per-protocol APIs; fewer teams than plain arb
Money source:    order surplus · flash loan sometimes (fill-then-swap) · NOT front-running: the user signs for it
Cheapest test:   Fill events of the reactors / settlement contracts, 30 days: volume, # fillers, leader share
Risk:            some need whitelisting (CoW solvers bond), inventory for cross-chain (Across)

I2 lending protocols not in Stage 1                       score 1·2·2·1·2 = 7
What:            Silo v2, Dolomite, Fluid smart vaults (T2–T4), Liquity v2 forks: more liquidation pies
Why others miss: each needs its own adapter; big bots cover Aave/Morpho first
Money source:    liquidation bonus · flash loan yes (same Liquidator pattern)
Cheapest test:   add their events to tools/liq_stage1.py, 90 days on the chains where they live

I3 perp-DEX liquidations                                  score 1·1·1·1·0 = 3
What:            liquidate leveraged traders on GMX v2, Gains, …
Why others miss: protocol-specific
Money source:    liquidation fee
Cheapest test:   FIRST read the docs: GMX v2 / Gains use their own keepers (permissioned?) -> if yes, no access ❌

I4 pull-oracle markets                                    score 1·2·2·2·2 = 9
What:            markets priced by Pyth / RedStone pull oracles: the liquidator posts the price update itself, then liquidates
Why others miss: needs the off-chain price feed (Hermes API) wired into the bot
Money source:    liquidation bonus · no Chainlink SVR auction on these -> a speed race we can win
Cheapest test:   Stage 1 liqs.csv on disk + read each market's oracle once: $ share on Pyth / RedStone per chain

I5 chains Stage 1 skipped                                 score 1·1·2·1·2 = 7
What:            Linea, Sei (old RPC had no history), Mantle, Fraxtal, Metis, Mode
Why others miss: smaller chains, fewer bots
Money source:    liquidation bonus (same adapters)
Cheapest test:   tools/liq_stage1.py with an RPC that has history (Alchemy where it exists, else RPC_<CHAIN>)

I6 Solana                                                 score 2·1·0·1·1 = 5 -> park (gate)
What:            Kamino / MarginFi / Drift liquidations, Jupiter arb
Why others miss: they don't: crowded, Jito bundles
Cheapest test:   later; new stack (Rust/TS SDKs), CLAUDE.md: modules only after the core earns
```

## Card: I7 EVM memecoin pool arb (Dumidu 2026-10-22)

```text
I7 memecoin pool arb                                       score 1·1·2·1·2 = 7
What:            new memecoin -> more pools (V3, V4 hooks, Aerodrome) -> prices drift -> atomic cycle WETH -> MEME -> WETH
Launch types:    direct-to-pool (Clanker, Zora) · bonding curve -> graduation (Virtuals, IMF, Pons) · V4 hooks (Flaunch, Pons V2)
Why others miss: V4 hook / dynamic fees misquoted; new pools not indexed yet (our own scan resolved only 181 of 3,025 V4 pool ids)
Money source:    arb gap · capital: V4<->V4 inside one unlock() = 0; V4<->V3/Aero = Morpho flash loan WETH; never hold MEME
Safety:          WETH after >= WETH before + fees else revert · honeypot / sell-tax check (scan saw 7,819 fee-on-transfer leaks / day)
Data so far:     Base long-tail class (M3 scan, 1 day, OBSERVED): $115k/30d all bots, 207 bots, leader 35 %, est. you ~$4.5k,
                 median $0.00 - lumpy: fBOMB $42.8k (leader 93 %), "?" tokens ~$40k each (unreliable prices)
Overlap:         this IS the long-tail part of M3 -> never add both numbers
Chains:          Base (validity txs) · Robinhood Chain (UNVERIFIED: chain_probe first) · Ethereum (bribes ~90 %: big gaps only)
STEP 1 test:     l2_arb_scan --age --v4-scan + launch tag (factory) + hook-fee tag, per chain, 1 day (~2 h each)
STEP 2 test:     Method B in Go: replay pool states, gaps > fees, best size, taken within 1-2 blocks? (after Week 5)
Go / no-go:      RULE 4 (>= $500/month NET, no capital via flash accounting) -> module; >= $2k -> focus
```

```text
R21 interest-driven liquidations                          score 1·1·2·2·2 = 8
What:            positions that cross LLTV from debt interest alone (no price update) → liquidatable at a block
                 we can compute ahead; pre-signed validity tx waits for it
Why others miss: SVR / OEV auctions only fire on a price update → these stay a public race; most bots trigger
                 on oracle events, not on interest
Money source:    liquidation bonus · flash loan / Morpho callback (no capital)
Cheapest test:   tools/trigger_scan.py: biggest Morpho + Aave liqs per chain → oracle ratio at block−window,
                 block−1, block (archive eth_call) → INTEREST / PRICE_NOW / PRICE_RECENT / AUCTION / PULL $ share
Risk:            low (public liquidations); a user's own action (borrow / withdraw) also lands in INTEREST
```

## Cards: open-source scan (2026-10-30, docs/OSS_SCAN.md)

```text
O1 more in-tx collateral exits
What:            add exit steps the official Morpho bot uses: ERC-4626 withdraw, wrapper unwrap, Pendle PT
                 (expired: redeem 1:1 · live: Pendle router swap), Midas redeemInstant; chain them (unwrap -> swap)
Why others miss: most bots only swap on a DEX; R23 found gap markets open for DAYS with "no in-tx exit"
Money source:    liquidation bonus on hard-exit collateral                       flash loan? yes
Cheapest test:   for the R23 gap markets: does one of these exits return the loan token in-tx at those blocks?
Score:           size 1 · competition 1 (Morpho's bot has it) · reuse 1 (contract exit step) · test 2 · risk 2 = 7

O2 CEX price ranks the validity lanes
What:            Chainlink follows the CEX price; when CEX moves toward a waiting plan's trigger X, that plan gets a
                 lane first and is re-priced now (not every 150 blocks). Public trade streams, no CEX account
Why others miss: lanes are few (<= 16 bot wallets, 1 parked tx each); picking the RIGHT positions is the edge
Money source:    more in-time races won in W6 (226 PUBLIC in-time races in 8 h, OBSERVED)   flash loan? yes
Cheapest test:   replay the 2026-10-29 8 h run: Binance 1 s klines (data.binance.vision, free) vs our 193 waiting
                 positions -> would CEX ranking have parked the winners earlier / with fewer lanes?
Score:           size 1 · competition 1 · reuse 2 · test 2 · risk 2 = 8

O3 volatility regime flag
What:            CEX liquidation burst (Binance !forceOrder@arr) or DVOL jump -> "cascade starting" alert, more lanes
Why others miss: on-chain bots watch only the chain; CEX cascades start first (ASSUMED, to test)
Money source:    readiness (caps, lanes, uptime) on the few days that hold most of the $ (top 2 days = 48 %)
Cheapest test:   DVOL history (public) vs our Stage 1 days, same method as tools/news_days.py
Score:           size 1 · competition 1 · reuse 2 · test 1 (forceOrder has no history) · risk 2 = 7

## Cards: hidden doors (talk 2026-10-25)

MEV = value left on the table at a moment you can predict. Who pays, and why?
```text
A price gap between venues ........ swap arb        ✅ scanned (25+ studies)
B protocol pays a bonus ........... liquidations    ✅ scanned
G user posted an order ............ intents, limit  🟡 I1 (UniswapX ❌)
C protocol PAYS for housework ..... keeper bounty   ⬜ I9
D protocol SELLS at falling price . fee auctions    ⬜ I10 (+ R16)
E rate jumps on a known schedule .. LST reports     🟡 = F1 / F4
F someone sells priority .......... OEV markets     🟡 I11 (Chainlink SVR on Base ❌ R20)
Never: sandwich, JIT front-run, donation / first-depositor, oracle manipulation, flash governance votes
```

```text
I9 keeper bounties                                        score 1·1·2·1·2 = 7
What:            public functions that pay msg.sender a cut for doing protocol work
                 (Convex / Aura earmarkRewards, vault harvest / compound, epoch rollover, rebalance) — ASSUMED, verify each
Why others miss: many small contracts on many chains, each one small
Money source:    bounty · no capital (sometimes a flash loan for the sale)
Base ordering:   a STATE condition, not a price update → validity tx waits on the storage predicate (R5) → fee auction
Cheapest test:   I12 output: selector clusters where the caller receives a token from the protocol itself

I10 protocol fee auctions                                 score 1·1·2·1·2 = 7
What:            protocols sell collected fees at a falling price / for a fixed burn
                 (Uniswap fee switch TokenJar + Firepit: burn UNI → take the jar; Euler FeeFlow; Sky clipper take) — ASSUMED
Why others miss: one auction per protocol, per-protocol code, slow
Money source:    jar value − price paid − DEX sale − gas · flash loan yes (like a liquidation without a borrower)
Cheapest test:   per protocol: past auction txs → value taken vs paid, # winners, leader share

I11 other OEV markets                                     score 1·1·1·2·1 = 6
What:            API3 OEV / RedStone Atom: bid for the first liquidation after a price update, on smaller chains
Why others miss: new, small chains, few bidders (ASSUMED)
Money source:    liquidation bonus − bid · flash loan yes
Cheapest test:   same run as I4: oracle type per market in the Stage 1 files → $ share on API3 / RedStone OEV
Warning:         Chainlink SVR on Base = winners pay ≈ 99 % of the bonus (R20) → check bid share first

I12 hidden-door scan                                      score 1·2·2·1·2 = 7
What:            start from PROFIT, not from a strategy we already know
Steps:           1 find bot contracts (EOAs calling the same contract often, ending with + balance)
                 2 group their txs by the function selector they call on the target protocol
                 3 label known selectors (swap, liquidationCall, …) → what is LEFT = doors we never heard of
                 4 per door: $/month, # bots, leader share, median + p10/p90 → normal gate
Why:             R22 tore down KNOWN bots in KNOWN games; this is the reverse
Cheapest test:   HyperSync, 30 days, Base + Ethereum first (a few days, ESTIMATED)
Order:           after I4 (rule: finish open proofs first)
```

## Card: I9b trigger JIT (talk 2026-11-08) — ⭐ should try (Dumidu), after W6 is live

```text
I9b trigger JIT (flash-loan JIT on a swap WE trigger)     score 1·1·1·2·2 = 7
What:            ONE tx: flash borrow (Morpho, 0 fee) → mint a 1-tick range just above / below the price
                 (one-sided = one token) → call a PUBLIC function that swaps through that CL pool
                 (vault harvest / compound / rebalance, = I9 doors) → burn + collect → buy back on Pool B → repay
Why it is allowed: the swapper is a contract we call, not a user → no front-run (CLAUDE.md §9);
                 the vault gets MORE depth = better price · normal LPs at that tick lose fee share (accepted)
Money source:    fee share (≈ 90 % of the swap fee) + spread (sold at the moved price) − Pool B fee − impact − gas
                 + the I9 caller bounty when the vault pays one · capital $0 (flash loan)
Edge (ESTIMATED): 0.05 % pool ≈ 0.045 % of swap · 0.3 % pool ≈ 0.1–0.25 % · thin / no Pool B → 0 (revert)
                 example 100k USDC swap: +45 fee +45 spread −45 Pool B −9 impact ≈ +36 NET
Size (ESTIMATED): NET/month = N swaps × V size × edge × w win share → likely $50–1k, top case few $k
                 Base hint: I12 doors (results/48) found no open door ≥ $500/month → Base N is probably small
Only on CL pools: Uni v3 / v4, Aerodrome Slipstream · v2 / stable pools = no JIT
NOT this card:   classic JIT around a user swap (capital ≈ swap size, front-run → Parked: never)
                 filler JIT (UniswapX etc.): we pay the fee to ourselves → no extra income = I1 (❌ UniswapX)
Cost to test:    stage 1 scan $0 · stage 2 fork $0 · stage 3 shadow 1 week $0 · stage 4 live ≈ $5–11 (deploy + gas)
Contract notes:  pool.mint() directly (own mint callback, no NFT: 120–200k gas vs 400–500k) · callbacks check
                 msg.sender + initiator · profit swept to OWNER in the same tx · exact approvals · require(minProfit)
Cheapest test:   extend tools/door_scan.py: public call (≥ 3 callers) → Swap on a CL pool in the same tx →
                 per chain (Base, Arbitrum, Ethereum, HyperEVM): N/day, V p50/p90, fee tier, active-tick depth,
                 Pool B fee + depth, caller leader share → est. NET with the edge formula → normal gate (≥ $500)
Order:           W6 live first (M1, 2026-11-11) → stage 1 scan during the W6.4 "14 clean days" wait (research
                 only, $0, next to M3 work) → build ONLY if ≥ $500/month AND after M3 is live (one new live
                 strategy at a time, RULE 2b)
```

## Cards: H8 flash-loan census (2026-11-12, results/58-flash-census)

```text
H8-C1 Base undecoded-venue flash arb                        score 1·1·1·2·2 = 7
What:            the biggest STEADY flash-loan cluster on Base: flash USDC/WETH → sell on venue X → buy back on
                 venue Y → keep the gap. ≤ 1 swap event we decode per tx (the other legs are venues we do not know)
Data (7 d):      147,033 txs (21k/day) · 346 bots · leader 13 % · NET all bots $52k/30d · median $0.01, win p90
                 $0.13 · best day 22 %, top 10 txs 19 % (spread, not one crash) — OBSERVED counts, $ ESTIMATED
Why others miss: they don't: 346 bots. The edge would be covering venues a typical M3 route search skips
Money source:    DEX arb gap · flash loan yes (Morpho / Uni V4, 0 fee) · capital $0
Our share:       5 % ≈ $2.6k/30d (ESTIMATED) — a SUBSET of R9's $309k/30d Base arb pie, not new money
Cheapest test:   from txs.csv: group the "unknown events" (0xca5f7361/0xfcfa6125/0x41d81c23, 0x51ab1232/
                 0x1047930a/0x46a85bb0, 0x09625cab/0x858ca532) by emitter, name the venues (explorer by hand),
                 then: is each venue quotable in-process (state on chain, no RFQ / signature)? → add to M3 route search
Gate:            only inside M3 (no separate module). ≥ $500/month of M3 NET from these venues → build the adapters
```

```text
H8-C2 Ethereum vault mint/redeem flash arb (data for F1)    score 1·0·1·1·2 = 5
What:            flash WBTC / stables → mint or redeem a vault / LP token at its exact rate (Yield Basis, ERC-4626)
                 → swap back on a DEX → keep the gap (e.g. 0x22960cb0…: flash WBTC → Yield Basis → +5,475 crvUSD)
Data (22 h):     475 txs · 75 bots · "NET" $340k/30d but ONE bot 98 % (0xd1c6aca7…) and the top tx $7.4k →
                 leader > 80 % = no extra work (CLAUDE.md §6). Ethereum NET from logs is NOT reliable (native ETH
                 bribes / payouts are invisible)
Why it may still matter: F1 (vault ↔ DEX arb) scored 7 without data; this is the first data: real, concentrated
Cheapest test:   7 days with HyperSync (Mac: make research-flash FLASH_CHAINS=ethereum) + builder payment per tx
                 (trace or coinbase balance diff) → leader share over a week, NET after the bribe
Gate:            leader < 80 % over 7 days AND NET after bribe ≥ $2k/month (needs builder access = new infra) → else park
```

## Card: I8 Sui (talk 2026-10-25)

```text
I8 Sui                                                    score 0·1·0·1·2 = 4 -> park
What:            Sui HFT / flash-loan strategies (PTB = atomic; flash loans from DeepBook / Navi / Scallop / Cetus)
Measured:        github.com/dumidusa/sui-arb-scanner v0.3, 14 days mainnet (OBSERVED):
                 DEX<->DEX arb all bots ≈ $0/day · 90 % of gaps closed in the same checkpoint (< 0.25 s)
                 · Sui DEX lags Binance only ~0.3 s → arb / CEX-DEX / backrun / launch arb ❌
                 (scanner only labels swap arbs: liquidity / liquidations / oracles were NOT measured)
Not measured:    liquidations (Suilend, Navi, Scallop, AlphaLend, Bucket) + Pyth push inside the liquidator's PTB
Estimate:        NET = borrowed $ × $20–40k bonus per $1B borrowed (Stage 1 ruler: Arbitrum, HyperEVM, Avalanche)
                 × our share 5–20 % × 80 % kept after sale − infra ~$0.3k
                 bear ≈ $0 · base ≈ $1k · bull ≈ $5k per month (ESTIMATED; borrowed $0.3–0.8B = ASSUMED, not checked;
                 Scallop TVL ≈ $10M OBSERVED on DefiLlama 2026-10-20)
Why parked:      base case < $2k and needs a new non-EVM stack (Move + Sui SDK), 0 reuse of our Go adapters
Cheapest test:   DefiLlama "Borrowed" for Sui lending (2 min) → then 30 d of liquidation events (bots, leader share)
```

## Parked

Re-check this table **every month together with R8**: for each row, did its "re-check when" happen? If yes, move it back to RESEARCH.

| Idea | Why | Re-check when |
|---|---|---|
| pre-liquidations | ~$0, dying (study) | Morpho changes pre-liq rules |
| backrun-only bot | ~$0 now → only as an add-on | — |
| L2 DEX arb (classic) | small pie, crowded, many bots lose after spam | R9 (validity txs) is positive |
| JIT liquidity around a user swap | front-runs the user (never front-run, CLAUDE.md §9); needs capital ≈ swap size (flash loan can't span 3 txs) | never (the flash-loan version we trigger ourselves = I9b) |
| flash-loan oracle manipulation / governance vote borrowing | an exploit / attack, not MEV | never |
| I8 Sui arb / CEX-DEX / backrun (2026-10-25) | ≈ $0/day, gaps close < 0.25 s (sui-arb-scanner, OBSERVED) | a big new Sui DEX or launchpad appears, or a scanner re-run shows arb > $100/day |
| I8 Sui liquidations (2026-10-25) | ≈ $1k/month base case (ESTIMATED), new Move stack | Sui lending borrowed > $1.5B (DefiLlama), or a crash month shows Sui liqs > $50k all bots |
| I6 Solana (2026-10-22) | crowded (Jito bundles), new stack | the gate: core earns a few $k/month for 2–3 months |
