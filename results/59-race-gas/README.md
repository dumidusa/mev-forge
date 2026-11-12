# 59 · our real gas in a live cbETH race (2026-11-12, block 56,493,241)

One cbETH/USDC Chainlink update (tx #5) made ~50 Morpho positions liquidatable; every winner was promoted right
after it, ordered by priority fee (W6 live, we won none: 17 gwei cap, flat 750k gas assumption).

Fork replay (contracts/test/ValidityReplay.t.sol, state before the update, update applied, our Liquidator, best of
3 routes; cases.json here; OBSERVED):

| position (repaid) | GROSS | our profit after the sale | our gas | winner gas | winner bid |
|---|---|---|---|---|---|
| $41,986 | $3,112 | $2,013 | 1,009,500 | 392,417 | 900 gwei |
| $13,713 | $1,016 | $852 | 942,182 | 304,013 | 612 gwei |
| $3,123 | $231 | $222 | 351,929 | 297,301 | 176 gwei |
| $622 | $46 | $45 | 319,815 | 450,592 | 17.06 gwei |

Findings:
- our gas grows with the SALE size (~320–350k small/mid, ~1M for the biggest swaps): the flat 750k (R-GAS) is
  wrong both ways → per-plan gas is the lever
- at real gas, $600–3k races are profitable to win at the winners' bids (e.g. $622: 17.1 gwei → +$33 NET;
  ~$1k repaid at ~60 gwei → ~+$29, ESTIMATED); the lane limit (balance ≥ gas limit × max fee) allows ~60 gwei
  at a 480k limit with 0.0356 ETH
- the 2 giant races need ~1.4 ETH in the lane and pay ~$0 at the winning bid → not ours

Next (ROADMAP W6.7): per-plan gas from the sale size · bid = share of NET capped by what the lane affords ·
gas limit = plan gas × 1.5 → backtest on this block → dry run → live.

## W6.7 step 2 calibration (2026-11-12): the quoter's swap gas estimate at the race block's parent state

dexquote now decodes QuoterV2 / Slipstream `gasEstimate` (head word 3). Best route per sale, OBSERVED:

| sale | route | quoter swap gas | our real total (fork above) | total − quoter |
|---|---|---|---|---|
| $667 | univ3 cbETH -100-> WETH -500-> USDC | 146,413 | 319,815 | 173,402 |
| $3,346 | univ3 cbETH -100-> WETH -500-> USDC | 232,545 | 351,929 | 119,384 |
| $14,564 | slip cbETH -1-> WETH -100-> USDC | 1,201,749 | 942,182 | (quoter over-estimates) |
| $43,999 | slip cbETH -1-> WETH -100-> USDC | 1,329,017 | 1,009,500 | (quoter over-estimates) |

`-gas-base 175000`: plan gas = 175k + quoter swap gas ≥ our real gas in all 4 cases (321k / 408k / 1.38M / 1.50M
vs 320k / 352k / 942k / 1.01M): never under-priced; within 0–16 % on the sizes we bid on (≤ $2k cap). Gas limit =
plan gas × 1.5. Aerodrome V2 / local quotes (no estimate) keep the flat -gas-used.
