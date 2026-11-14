# 61 · W6.6 step 2: SVR leftover plans in a backtest (2026-11-12, blocks 56,493,000–56,493,300)

`liqbot backtest` with and without `-m1-svr-leftovers` (code: cmd/liqbot/svrleft.go, ROADMAP W6.6). Live W6 settings
in all runs: `config/base_modules_w6.json` (bid 40 % of NET, floor 15.5, cap 23 gwei, max size $2k, validity only),
`-gas-used 400000 -gas-base 175000`, delay 2 blocks. Full output: `report.txt`. All 3 runs = CLEAN `-offline` replays.

```text
primary round r (hidden) ──► our plan at r's answer ──► parked: slot13[80..111] == r<<80 + position word
                                                         │
auction tx writes r + liquidates the BIGGEST ones ───────┤ ours promoted right after it
another tx liquidates a leftover in the same block ──────┴─► fee per gas decides (winners p50 15 gwei, OBSERVED)
```

## Result (ESTIMATED, UPPER bound: lanes not modelled)

| run | SVR plans | races on an SVR plan | SVR wins | SVR NET | all wins | all NET |
|---|---|---|---|---|---|---|
| flag OFF (today) | 0 | 0 | 0 | $0 | 3 | $51.60 |
| flag ON, cap 10 / round (default = `-m1-wait-max`) | 63 | 42 → all `svr` (the auction tx took them) | **0** | **$0** | 3 | $51.60 |
| flag ON, cap 300 / round (`-m1-svr-max 300`, experiment) | 240 | 122 → 25 WIN bid · 89 svr · 8 outbid | 25 | $489.21 | 27 | $517.68 |
| ⤷ with our **1 lane** (W6), lane picks the top-NET plan per round | | | ~0.5 | **≈ $38** (EV over 7 rounds) | | |

OBSERVED in the range: 407 Morpho liquidations; 120 by 8 SVR auction txs; **228 leftovers** in those markets
liquidated by other txs in the same block (cbBTC 200, WETH 20, cbDOGE 8) at p50 15 gwei.

## What it means

- **The cap ranks the wrong way for leftovers.** Biggest GROSS first = exactly what the auction winner takes.
  The 10 per round all went to the auction (42 `svr`); the leftovers were the smaller positions past the cap.
- **Lanes are the real limit.** 24 of the 25 wins are ONE round (cbBTC 0xe5ec…, block 56,493,282). One lane holds
  one tx: ≈ $38 expected here (a coin flip between two tied $75.74 plans, both capped at the $2k size).
- ⚠ concentration: one round = 95 % of the cap-300 SVR NET, cbBTC/USDC = 90 % of all NET. One 60 s window.
- An SVR plan's lane priority = its NET (gap 0): with 1 lane it can push out a normal waiting plan (the 3 cbETH
  wins). Not seen here (the backtest has no lanes): check in the dry run.

## Verdict (CLAUDE.md §6)

| | est. us | rule | next |
|---|---|---|---|
| SVR leftovers as built (cap 10, GROSS first) | $0 in this window | — | keep OFF |
| with a leftover-aware ranking + 2–4 lanes | ≤ $489 per such event (UPPER), ≈ $38 with 1 lane | RULE 4 cheap add-on | step 3: dry run with `-m1-svr-max` high, measure leftovers per round; ranking idea: skip the top-N by GROSS (what the auction takes) |

## Limits

- **Restricted discovery** (HyperSync not reachable from the cloud session): positions = every (market, user) with a
  Morpho event in blocks 51,002,000–56,493,300 (publicnode logs; older = token-only), market params from
  `idToMarketParams` at 56,492,999. 45,981 borrowers loaded. Positions untouched since block 51.0M are missing.
  Sanity: the OFF run (3 wins $51.60) ≈ the full-discovery run in docs/TUNING.md (2 wins $51.40).
- "would win" = our bid > the winner's fee per gas: UPPER bound (rivals can raise; lanes, nonces not modelled).
- Fire block = the replayed SecondaryRoundIdUpdated of that round (OBSERVED); sale capped at the oracle value at r (ASSUMED: the DEX is no higher than round r by then).
- Blocks arrive in steps of 5 (1 s poll); plans need plan block + 2 < the auction block.
