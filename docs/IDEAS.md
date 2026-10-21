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
| R13 | PT time-decay oracles | – | 3 research | ⬜ |
| R14 | Liquity redemptions | – | 3 research | ⬜ |
| R15 | long-tail forks | – | 3 research | ⬜ |
| R16 | Dutch-auction liquidations | – | 3 research | ⬜ |
| R17 | cross-chain borrowers | – | 3 research | ⬜ |
| R18 | bundled dust | – | 3 research | ⬜ |
| R19 | AI rule-watcher | – | 3 research | ⬜ |
| F1 | vault ↔ DEX arb (wstETH, sDAI/sUSDS, ERC-4626) | 7 | 2 scored | queue after proofs |
| F2 | stablecoin depeg arb (flash-mint, PSM / redeem) | 7 | 2 scored | queue after proofs |
| F3 | crvUSD LLAMMA band arb | 6 | 2 scored | queue |
| F4 | Pendle PT/YT ↔ SY mint/redeem arb | 6 | 2 scored | queue (pairs with R13) |
| F5 | Ethereum mainnet liquidations (non-SVR markets) | 8 | 2 scored | first after proofs (Stage 1 already has Ethereum) |
| F6 | new chains early (Monad, MegaETH, new L2s) | 7 | 2 scored | queue (pairs with R11) |
| F7 | deleverage-as-a-service (user pays a fee) | 4 | 2 scored | queue: a product, needs users |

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

F7 deleverage-as-a-service                               score 1·1·1·0·1 = 4
What:            users pay a fee; our flash loan unwinds their position before they get liquidated
Why others miss: a product (UI, trust), not a bot
Money source:    user fee · flash loan yes
Cheapest test:   none with data we have: needs users → queue
Est. us:         $0–5k/month (ASSUMED)
```

## Parked

| Idea | Why | Re-check when |
|---|---|---|
| pre-liquidations | ~$0, dying (study) | Morpho changes pre-liq rules |
| backrun-only bot | ~$0 now → only as an add-on | — |
| L2 DEX arb (classic) | small pie, crowded, many bots lose after spam | R9 (validity txs) is positive |
| JIT liquidity around a user swap | front-runs the user (never front-run, CLAUDE.md §9) | never |
| flash-loan oracle manipulation / governance vote borrowing | an exploit / attack, not MEV | never |
