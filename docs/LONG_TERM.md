# Long-term plan (10+ years) - Dumidu 2026-11-09

No single MEV edge lasts: a specific edge lives months to ~2 years (more bots, rule changes: Chainlink SVR took
88 % of Base liquidation $ in 3 months, OBSERVED). The **job types** last as long as DeFi does. So the plan is a
system, not a trade.

## Job types and how long they last (judgment, ASSUMED)

| Job | Why it must exist | What erodes it | Lasts? | Needs |
|---|---|---|---|---|
| Liquidations | lending must stay solvent | OEV auctions move profit to the protocol | job yes, margin shrinks | speed now, bidding later |
| Arbitrage / backruns | prices split over pools and chains | fee wars (56 % tip Oct 26, 0.6 % Nov 7) | yes | speed + routing |
| Intents / solving / filling | order flow moves to "solvers compete" | price competition | yes, likely growing | capital (inventory) |
| CEX-DEX arb | CEX and DEX prices drift | scale, fees | yes | capital + CEX account |
| New chains early | every new chain starts with few bots | window closes in months | yes, as a repeating pattern | same core + adapter |
| OEV auction bidding | - | winners keep 7-14 % (OBSERVED) | thin | - |

## The system

1. **Portable core**: one engine, one adapter per chain / protocol (done).
2. **Edge pipeline**: always research the next edge while one pays (R8 monthly, new chains, docs/IDEAS.md).
3. **Compound**: no-capital edges now -> profit becomes capital -> unlocks the durable capital jobs
   (intents, CEX-DEX, market making) that fewer people can enter. This is the key step.
4. **Low fixed costs**: survive calm months (free tiers until profit pays).
5. **Skills**: Go, EVM, infra, data stay valuable even if MEV dries up. The DevOps career is the income floor.

## Phases (ASSUMED, rough)

| Phase | What | Goal |
|---|---|---|
| Year 0-1 | M1 liquidations + M3 arb, 2-3 chains, no capital | first profit, learn the game |
| Year 1-3 | reinvest -> intents filler / CEX-DEX with own capital; new chains early | income not tied to crashes |
| Year 3+ | multi-strategy desk, maybe a small team; or sell tools / infra / data | survive any single edge dying |

Rule that follows: a share of every month's profit goes to a **capital pot** for phase 2 (amount: decided when
there is profit; never borrowed money).
