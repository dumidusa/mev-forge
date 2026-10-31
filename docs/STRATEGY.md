# STRATEGY — what the bot earns with, in which order (2026-10-21)

Rule (CLAUDE.md §6): est. NET capture ≥ $2k/month = module ✅ · $500–2k = cheap add-on ⚠️ · < $500 = park ❌.
Wish: 5 modules ≥ $10k/month each. **Honest today: no data shows even one at ≥ $10k NET for us.**
So the plan is: measure the 5 best candidates with ONE research sprint, then build the winners as modules.

## Candidates (ranked by chance to reach $10k+)
| # | Module | Evidence today | Must be true for $10k+ | Measured by |
|---|---|---|---|---|
| M1 | **Multi-chain liquidations** (Base + HyperEVM + Arbitrum + Avalanche + Ethereum + new chains; one module, one config per chain) | 🟡 Stage 1: Base $299k, ETH $636k, HyperEVM $49k GROSS/30d all bots; "est. you" ~$28–34k GROSS before SVR | after removing SVR / OEV auctions, public NET for us ≥ $10k | sprint 1: `svr_multi.py` + `strategy_report.py` |
| M2 | **Ethereum DEX arbitrage** (backrun via builders) | 🟡 bots pay 58–82 % to builders; ~$8–16k at 5 % capture | NET after the builder bribe ≥ $10k | existing study 01; re-check later (BigQuery) |
| M3 | **L2 arbitrage with validity txs** (Base first, R9) | 🟡 Base arb pie $123k in 1 day (all bots); spam ate profits | a lost validity attempt costs $0 → arb NET flips positive | sprint 1: `l2_arb_scan.py` (spam-free view) |
| M4 | **Rate arb**: vault ↔ DEX + stablecoin depeg (F1 + F2) | 🔴 not measured | steady gap ≥ $300/day after gas + depeg days | sprint 2 (new tool) |
| M5 | **CEX–DEX arbitrage** (R10) | 🔴 not measured; needs capital | our share with ≤ $5k inventory ≥ $10k | sprint 2 (new tool) |

Niches (add-on modules after the 5; cheap ones measured in sprint 1 from the same data):
R15 long-tail forks · R17 cross-chain borrowers · R18 bundled dust (sprint 1) ·
R12 scheduled liquidations · R13 Pendle PT · R14 redemptions · R16 Dutch auctions · F3 LLAMMA · F6 new chains early (later) ·
R19 AI rule-watcher (protects the others, Week 5+).

## Module design
```text
            ┌──────────── CORE (shared, Week 5) ─────────────────────────┐
 chain ───► │ state sync · oracle tracker · Flashblocks · executor ·     │
 adapters   │ validity sender · nonce/fees · SAFETY (caps, kill switch)  │
            └───────┬───────────┬───────────┬───────────┬────────────────┘
                    │ Strategy interface: Detect → Simulate → Build
             ┌──────┴──┐  ┌─────┴───┐  ┌────┴────┐  ┌───┴─────┐
             │ M1 liq  │  │ M2 ETH  │  │ M3 L2   │  │ M4 rate │  …
             └─────────┘  └─────────┘  └─────────┘  └─────────┘
 each module: OFF by default · own $ cap · own kill switch · own P&L · 1 week dry-run before live
              RULE 3: < $500/month for 3 months → switched off
```

## Research sprint 1 — `make research-strategies` (one command, one report)
| Step | Script | Question |
|---|---|---|
| 1 | `tools/svr_multi.py` | per chain: which share of liquidation $ is won through an OEV auction (Chainlink SVR) vs public? |
| 2 | `tools/strategy_report.py` | per chain × protocol: public GROSS, est. NET for us, bots, leader share, p10/median/p90, one-month concentration; niches R15 / R17 / R18 |
| 3 | `tools/l2_arb_scan.py` (Base, 1 day) | M3: arb gross vs the cost of the winning tx only (a validity tx pays nothing when it loses) |
Inputs: the Stage 1 `liqs.csv` files already on disk (no new 90-day download).

## Sprint 1 result (2026-10-22, results/25-strategies/README.md)
M1 multi-chain liquidations ≈ **$8–10k NET/month** (ESTIMATED): Base ~$4.8k · HyperEVM ~$2.4k · Avalanche ~$1.2k ·
Ethereum Aave < $1.1k (SVR 92 %) · Ethereum Morpho ~$0 dependable (one event, leader 83 %).
→ M1 is ~$10k, not a sure ≥ $10k, but it is the cheapest first module (80 % built, same adapters).
M3 ✅ (2026-10-22): Base L2 arb steady pie ≈ $540k/30d all bots (one-off outlier removed), est. you ≈ $39k GROSS, leader 72 %, median arb $0 → with validity txs ≈ $5–20k/month for us (ESTIMATED) = strongest strategy-#2 candidate.

## Sprint 2 — BEFORE Week 5 (Dumidu 2026-10-22: clear the ideas first)
Order = highest score and cheapest test first. One study at a time, each added to `make research-strategies`.
| # | Study | Card | Test | New code |
|---|---|---|---|---|
| 1 | pull-oracle markets ($ share on Pyth / RedStone, no SVR) | I4 (9) | Stage 1 files on disk + 1 oracle read per market | small |
| 2 | more protocols + skipped chains | I2 + I5 (7) | Stage 1 with new adapters (Silo, Dolomite, Fluid T2–T4) + Linea, Sei, Mantle, … | medium |
| 3 | L2 arb with validity txs | M3 | rerun (fix done) | none |
| 4 | rate arb: vault ↔ DEX + depeg | M4 = F1 + F2 | new tool | medium |
| 5 | intent solving volume + fillers | I1 (6) | Fill events, 30 days | medium |
| 6 | CEX–DEX | M5 | new tool (CEX candles) | medium |
Closed: I3 perp liquidations ❌ (GMX v2 code: onlyLiquidationKeeper role; Gains: gated bots). Parked: I6 Solana (gate).
Done in code (2026-10-22, run pending): #1 I4 · #2 I2 + I5 (Silo v2, Dolomite, chain probe) · #3 M3 fix · #4 M4 rate arb (realized, smoke-tested on 45 real ETH txs: real arbs 0.002–0.17 % edge). · #5 I1 intents (Across: 139 real Base fills in 33 min, $27.6 gross on $69k = 0.04 %, 9 relayers, leader 71 %; UniswapX: fills ≈ −gas on-chain = CEX-hedging market makers). · #6 M5 CEX–DEX markout (Base, 5 deepest V3/Slipstream pools found on-chain; V4 not included = lower bound).
All 6 sprint-2 studies are coded; ONE run: `make research-strategies`.
Cost: ~1–2 weeks before Week 5 (ESTIMATED). Week 5 then builds the core + the best 1–2 modules.

## RULE 4 (Dumidu 2026-10-22): ≥ $500/month NET + no extra cost → becomes a module
| Candidate | Extra cost? | Fits RULE 4 if ≥ $500 |
|---|---|---|
| M1 liquidations, I2/I5 new protocols / chains | none (flash loan, adapters) | ✅ |
| M3 L2 arb (validity txs) | none (flash loan / atomic) | ✅ |
| M4 rate arb (vaults, PSMs) | none (flash loan, atomic) | ✅ |
| R15 long-tail venues | none | ✅ |
| I1 Across relaying | **capital** on every chain (inventory) | only if ≥ $2k |
| M5 CEX–DEX | **capital + CEX account** | only if ≥ $2k |
| I1 UniswapX filling | capital / CEX hedge | only if ≥ $2k |

## Candidate I7 — EVM memecoin pool arb (card in docs/IDEAS.md)
= the long-tail part of M3 (do not double count). Base data: est. you ~$4.5k/30d before cleaning lumpy tokens.
STEP 1 (research, no building): extend l2_arb_scan (--age, --v4-scan, launch + hook tags) + chain_probe Robinhood Chain.
STEP 2 (Method B, Go) after Week 5. Build only if RULE 4 passes.

## Decision after the sprint
Pick the modules with est. NET ≥ $2k; Week 5 builds the core + the best one (M1 is 80 % built).
Honest target until data says more: year 1 ≈ $30–50k/month for ALL modules together, not per module.

## Final decision (W5.0, 2026-10-28) — after sprints 1 + 2 and R21–R23
| Order | Module | Est. NET for us / month (ESTIMATED) | Why |
|---|---|---|---|
| 1 | **M1** liquidations (Base, HyperEVM, Avalanche, Ethereum) | $8–10k | 80 % built; Base winners batch (278–474k gas/liq) → batching first |
| 2 | **M3** Base arb with validity txs | $5–20k | 94 % same-block backruns = validity-tx game; spam cost removed |
| 3 | **M4** ETH rate arb | $1–5k | thin margins (leader's gas ≈ its profit) → last, maybe |
Parked (need capital / CEX): C1 hold-and-redeem gaps, I1 Across relaying, M5 CEX–DEX, M2 ETH backrun arb.
Not measured yet: I9 keeper bounties · I10 fee auctions · I11 other OEV markets · I12 hidden-door scan (docs/IDEAS.md, ideas of 2026-10-25, score 6–7, no capital) → cheap research AFTER W5.7, then RULE 4.
Dropped: SVR auction (bid ≈ 99 %), UniswapX, perps, L2 rate arb, small chains, Silo / Dolomite / Euler / Fluid.
Total ≈ $14–35k/month after tuning; $100k needs capital modules + top share on Base.
