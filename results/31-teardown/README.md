# 31 — Bot teardown + gaps (R22)

**WHAT:** for the 3 chosen strategies (M1 liquidations, M3 Base arb, M4 ETH rate arb):
how do the top bots win (part 1), and where are they NOT playing (part 2)?

```text
study files on disk (Stage 1 liqs.csv · M3 arbs.csv · M4 arbs.csv)
   │
   ├─► PART 1  top 5 bots per strategy x chain, 25 winning txs each (RPC)
   │      contract: EOA / proxy / size / flash callbacks it can receive
   │      tx: gas (per liq), block position, priority fee + rank in the block, route, flash source
   │      M1: auction share (SVR / Atlas / pull), txs after the oracle update, competitors that reverted,
   │          full close or partial
   │      activity (ENVIO_API_TOKEN): txs/day, reverted %, spend/day (10 min cap per chain)
   │
   ├─► PART 2  G1 M1: blocks a position was already liquidatable before it was taken (exact eth_call
   │              state checks: Aave healthFactor, Morpho borrowed vs collateral x price x lltv)
   │           G2 M3/M4: blocks since the last other swap on the arb's pools (0 = backrun)
   │           niches: markets / tokens / venues with real $ where none of the top bots play
   │
   └─► YOU vs THEM: our gas (fork 575–709k single liq) vs theirs, auction vs speed, same-block timing
```

**HOW:** `make research-triggers` (runs R21 `trigger_scan.py` first, then `tools/bot_teardown.py`).
Smoke test (2026-10-24, public Base + Ethereum RPC, small sample): all parts ran, 0 errors.
First real signal from the smoke test (OBSERVED, 13 txs): the top Base Morpho/Aave liquidators carry the
Chainlink SVR update (`SecondaryRoundIdUpdated`) **inside their own tx** = auction winners, not speed bots.

**OUTPUT:** `report.txt` · `bots.csv` · `txs.csv` · `contracts.csv` · `gaps_m1.csv` · `gaps_arb.csv`

**RESULT (2026-10-25 run + G2 re-run 2026-10-26, OBSERVED):**

| Strategy | How the top bots win | Gap? |
|---|---|---|
| M1 Base | 4 of 5 top bots = **SVR auction winners** (update inside their own tx), batch 69–88 %, **278–474k gas/liq** (ours 575–709k single → W4.7 + W5.1e batching). The one public winner (`0x8cc0…`, $22.7k/30d) uses 36 EOAs and only 0.0018 gwei priority fee | none (91 % taken in the same block) |
| M1 Avalanche | 1 tx after the price update (backrun), 1.1–2.3M gas (we are cheaper), 5–8 rivals per block, many revert | none (slow ones = dust) |
| M1 Ethereum | leader 48 %: top of block (bundle), holds the collateral | slow + worth it $58k = hard-exit collateral (sNUSD, PT-reUSD) |
| M1 HyperEVM | leader 34 %: 1.5 KB contract, 47 EOAs, **holds the collateral** (no swap) | 67 % open > 50 blocks; AVLT/USD₮0 $62.6k open > 1 day (3 bots) → exit check R23 |
| M3 Base | **94 % are backruns in the same block** (top bots 100 %) → validity tx right after the trigger swap = the game; one bot sends 53k txs/day | none (stale pools ≈ $0) |
| M4 Ethereum | leader 29 % at the top of the block, gas ≈ its profit; only 39 % backruns, **43 of 174 sampled arbs open ≥ 3 blocks ($47.9k in the sample)** → less of a speed race | yes: slow rate gaps (LitePSM, sUSDS, scrvUSD, sfrxETH); builder payments still unknown |
