# tools/

Python research scripts (Python 3.8+). Run them from the repo root.
Outputs go to `results/<study>/` (each script has `--out-dir`); see `results/README.md` for what every study found.

| Script | Question it answers | Needs | Writes |
|---|---|---|---|
| `bq_export.py` | Export Ethereum logs/blocks for `mevsim ingest --bq-dir` | BigQuery | `bq/` |
| `liq_survey.py` (old) | Which Ethereum lending markets are easiest to win? | BigQuery | `liq_txs.csv`, `liq_markets.csv` |
| `liq_survey_arb.py` (old) | Same for Arbitrum, ranked by $ per competing bot | BigQuery | `arb_liq_*.csv` |
| `liq_survey_multi.py` (old) | Same across many EVM chains | `ALCHEMY_KEY` (+ `ENVIO_API_TOKEN` recommended) | `multi_liq_*.csv` |
| **`liq_stage1.py`** | **Stage 1: all lending protocols (Aave, Compound V2/V3, Morpho, Euler V2, Fluid) × 24 chains, EXACT bonus (protocol oracle @ block), months, bots, est. capture** | `ALCHEMY_KEY` (archive), `ENVIO_API_TOKEN` | `results/04-stage1-lending/<chains>/` |
| **`l2_arb_scan.py`** | **Realized DEX arbitrage on an L2 (Uni V2/V3/V4, Aerodrome, Curve, Balancer, DODO, Maverick…): who took it, cost incl. spam txs, major vs long-tail** | `ENVIO_API_TOKEN`, `ALCHEMY_KEY` | `results/06-l2-arbitrage/<chain>_<date>_<N>d/` |
| `base_morpho_check.py` | Last N days of 2 Base Morpho markets: bonus, winners, rivals, can you sell the collateral? | `ALCHEMY_KEY`, `ENVIO_API_TOKEN` | stdout |
| `backrun_study.py` | Buying the collateral liquidators dump on DEX (oracle-free dump impact) | `ENVIO_API_TOKEN` | `results/05-backrun/` |
| `arb_bribes.py` | What ETH arb bots really pay builders (BigQuery traces) | BigQuery | `results/01-eth-v2-arbitrage/` |
| `base_morpho_deep.py` | 1 year: months, waves, how winners win (speed after oracle update) | `ALCHEMY_KEY` (archive), `ENVIO_API_TOKEN` | `results/02-base-morpho-deep/` |
| **`liq_net_stage2.py`** | **Stage 2: NET profit after selling the collateral on a DEX (quoter @ block − 1), best partial size, sell-later; corrects Stage 1 with net/gross** | `ALCHEMY_KEY` (archive) + Stage 1 `liqs.csv` | `results/07-stage2-net/` |
| **`market_oracle_check.py`** | **R2: per top Morpho market on Base — PUSH (speed race), AUCTION (Chainlink SVR / bundled), PULL (Pyth/RedStone) or CUSTOM oracle; feed heartbeat + deviation step** | `ALCHEMY_KEY`, `ENVIO_API_TOKEN` | `results/08-market-checks/` |
| `svr_check.py` / `svr_bids.py` | R2b / R20: share of Base Morpho liquidation $ won via the Chainlink SVR auction; what the auction winners bid | `ALCHEMY_KEY` | `results/23-svr/`, `results/24-svr-bids/` |
| `w4_replay_cases.py` / `w3_validity_cases.py` | fork-test cases: real liquidations (W3.3) and same-block, non-SVR ones for the validity-tx replay (W3.5) | `ALCHEMY_KEY` (archive) | `contracts/test/fixtures/` |
| **`svr_multi.py`** | **Strategy sprint: how each liquidation was won per chain × protocol — OEV auction (Chainlink SVR, Atlas = RedStone Atom, API3) vs open race (push, or Pyth / RedStone pull price pushed by the winner, I4)** | `ALCHEMY_KEY` + Stage 1 `liqs.csv` | `results/25-strategies/` |
| **`rate_arb_scan.py`** | **M4: REALIZED arbitrage between exact-rate venues (sDAI, sUSDS, sfrxETH, scrvUSD, Maker LitePSM, Spark PSM3) and DEXes: profit after gas, bots, leader, best-day share** | `ENVIO_API_TOKEN`, `ALCHEMY_KEY` | `results/26-rate-arb/` |
| **`intent_scan.py`** | **I1: Across relayer fees (permissionless) + UniswapX filler P&L (realized): fills, $/30d, actors, leader, exclusive share** | `ENVIO_API_TOKEN`, `ALCHEMY_KEY` | `results/27-intents/` |
| **`cexdex_scan.py`** | **M5: CEX–DEX bots on Base by MARKOUT (each single swap valued at the Binance 1 s price): NET per bot after gas + CEX fee, bots vs others** | `ENVIO_API_TOKEN`, `ALCHEMY_KEY`, api.binance.com | `results/28-cexdex/` |
| **`vault_gap_scan.py`** | **F1 long tail: every ERC-4626 vault on Base with a DEX pool against its own asset — gap after fee + gas, blocks each gap stays open (untaken gaps too)** | free public RPC (ALCHEMY_KEY / ENVIO_API_TOKEN optional) | `results/46-vault-gaps/` |
| `chain_probe.py` | I5: can Stage 1 scan a chain? RPC answers, archive state 90 days back, HyperSync host | `ALCHEMY_KEY` | `results/25-strategies/chain_probe.txt` |
| **`strategy_report.py`** | **Strategy sprint: est. NET for us per chain × protocol (public part only), verdicts, niches R15 / R17 / R18** | Stage 1 `liqs.csv` + `svr_multi.csv` | `results/25-strategies/` |
| **`flash_census.py`** | **H8: every tx that takes a flash loan (Aave V3/V2, Balancer V2, Morpho, Uniswap V3; Uni V4 / Balancer V3 by exact take-and-settle) → net token flow of sender + tx.to + flash recipient + their EOA wallet, priced hourly (DefiLlama) − gas = NET; clusters kind × chain: txs, NET/30d, leader share, median, p10/p90, ✅ candidates** | none (public RPCs, known lender addresses) · `ENVIO_API_TOKEN` = topic-only logs (forks, V3 pools) | `results/58-flash-census/<chain>_<date>_<N>d/` |
| **`mevshare_study.py`** | **Track #3: MEV-Share hints (raw from `liqbot mevshare-listen`) → census (swaps by DEX, VISIBLE amounts, V2/V3 coverage) + on-chain sample (landed, backrun right after, builder refund to the user, searchers, payments) → searchers' $/30d and est. for us (share × keep grid)** | none (publicnode + DefiLlama; `--eth-usd` if blocked) | `results/66-mevshare/` |
| **`eth_bundle_liq.py`** | **idea E: Ethereum liquidations (Aave v3 Core/Prime/EtherFi, Spark, Morpho) → SVR auction vs PUBLIC class per liq, winners' builder payment (priority + coinbase via Blockscout), GROSS (DefiLlama), est. for us at 2/5/10 % + concentration + $100 gate** | `ENVIO_API_TOKEN` for 90 d (or `--source rpc` = last ~1 day, no key) | `results/71-eth-liq-bundle/` |
| **`svr_public.py`** | **H1b: SVR prices that turn public on Base Morpho (30 d): liquidations after another tx's SVR update in the same block and after the SVR fallback (no event); winners' priority; our share at 15.5–17 gwei** | none (publicnode logs + mainnet.base.org archive state + DefiLlama) | `results/57-svr-public/` |

```bash
python3 -m venv .venv && . .venv/bin/activate
pip install -r tools/requirements.txt        # only for the BigQuery scripts
export ALCHEMY_KEY=...  ENVIO_API_TOKEN=...
python3 tools/base_morpho_deep.py --start 2025-10-01 --no-attempts   # fast run
python3 tools/liq_survey_multi.py --chains base,arbitrum --days 30
python3 tools/liq_stage1.py --chains base --days 90          # Stage 1 screen
python3 tools/test_liq_stage1.py                              # offline tests
python3 tools/l2_arb_scan.py --chains base --days 1       # L2 arbitrage (1 day sample)
python3 tools/test_l2_arb_scan.py                         # offline tests
python3 tools/liq_stage1.py --chains hyperevm,monad --days 90   # newer chains
python3 tools/liq_net_stage2.py --check                   # Stage 2: do all DEX quoters answer?
python3 tools/liq_net_stage2.py --pairs cbXRP/USDC --max-liqs 100   # quick look
python3 tools/test_liq_net_stage2.py                      # offline tests
python3 tools/market_oracle_check.py                      # R2: oracle type per market (~5 min)
python3 tools/test_market_oracle_check.py                 # offline tests
```

Labels in every report: **OBSERVED** (on-chain), **EXACT** (oracle price at that block),
**ESTIMATED** (current prices, proxies), **ASSUMED** (e.g. `--bonus-pct`).

Known limits:
- `liq_survey*`: bonus is `--bonus-pct` × repaid (ASSUMED). Morpho's real bonus is
  `min(1.15, 1/(0.3·LLTV+0.7)) − 1`, e.g. 4.4% at LLTV 86%, 12.7% at 62.5%.
- Compound III: one `AbsorbCollateral` event per collateral asset, so one absorb can count as several
  liquidations, and its `usdValue` is the collateral value (absorb itself pays no bonus).
- Pre-liquidations are scanned in Go: `mevsim preliq --chain base` (see `docs/PRELIQ_SCANNER.md`).

Old surveys (`liq_survey*.py`) still write to the current folder; their results are in `results/00-early-surveys/`.
