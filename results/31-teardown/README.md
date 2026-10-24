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

**RESULT:** ⏳ waiting for the run.
