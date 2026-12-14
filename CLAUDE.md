CLAUDE.md
│
├── 1. GOAL
│     $100k/month total from EVM MEV (liquidations + arb + add-ons)
│     Research first, no live trading yet. Side project next to a DevOps career
│
├── 2. HOW TO WORK WITH ME
│     Short answers, simple English, tables/diagrams over long text
│     Hands-on: write → run → show result
│     Label every number: OBSERVED / EXACT / ESTIMATED / ASSUMED
│
├── 3. PROJECT MAP
│     cmd/mevsim + internal/   Go: arb simulator, preliq scanner, HyperSync client
│     cmd/liqbot               the liquidation bot (doctor · positions · oracles · detect = Week 2, log only)
│                              m3-detect = M3 backrun dry run (separate process, internal/modules/backrun)
│                              mevshare-dry (-live) = track #3 Ethereum MEV-Share bot; own /dash on :9118 (docs/MEVSHARE_DASH.md)
│                              mevshare-dry = ETH track #3 MEV-Share backrun (results/75; -selftest = no stream; -live on = sends
│                              bundles, docs/MEVSHARE_LIVE.md, tools/mevshare.sh) · contract contracts/src/EthBackrun.sol
│     config/<chain>.json      addresses + where each was verified (no keys)
│     tools/*.py               Python research scanners + tests (see tools/README.md)
│     results/<NN-study>/      every study's output + README (start: results/README.md)
│     docs/SYSTEM.md           how the bot works (architecture) · docs/QA_W5.md what is tested, gaps, ASSUMED numbers
│     docs/TUNING.md           W6: what to read each day, one knob a day (safe ranges), tuning log
│     docs/ROADMAP.md          THE PLAN: phases, weeks, research steps, checkboxes (shortcuts: section 8)
│     docs/PLAN_NOV_DEC.md     ⭐ CURRENT PLAN to Dec 31 (2026-11-18): Dec 11 checkpoint, M3 pivot, free speed ideas, money ladder
│     docs/LONG_TERM.md        10+ year plan: job types that last, portable core, edge pipeline, profit → capital pot
│     docs/OSS_SCAN.md         ideas from open-source bots (read only, nothing copied) → cards O1–O6 in docs/IDEAS.md
│     docs/                    design notes (docs/old/ = early plans)
│
├── 4. HOW TO RUN / TEST
│     go build -o bin/mevsim ./cmd/mevsim && go test ./...
│     go build -o bin/liqbot ./cmd/liqbot && ./bin/liqbot doctor
│     contracts: cd contracts && forge test (Mac) · tools/forge_cloud.sh (cloud session: solcjs shim, same 0.8.28)
│     server: docs/DEPLOY.md (docker compose up -d; liqbot latency --label <region>)
│     backtest (B1): make backtest → then make backtest ARGS=-offline (results/55-backtest: replay past blocks, never sends)
│     python3 tools/test_liq_stage1.py; test_backrun_study.py; test_arb_bribes.py; test_l2_arb_scan.py
│        test_liq_net_stage2.py; test_market_oracle_check.py; test_bid_study.py; test_arb_validity_study.py; test_race_svr_split.py; test_news_days.py; test_cex_lead.py; test_lane_eval.py; test_bid_ev.py; test_bootstrap_ci.py; test_bid_experiment.py; test_session_study.py; test_arb_anatomy.py; test_door_scan.py; test_new_market_study.py; test_redstone_check.py; test_redemption_scan.py; test_oev_bids.py; test_rpc_url.py; test_arb_token_check.py; test_race_winners.py; test_svr_public.py; test_flash_census.py; test_svr_slot_check.py; test_mevshare_study.py; test_mevshare_landed.py; test_mevshare_why.py
│     make research / research-quick / research-bids (R6) / research-arb (R9) / research-races / research-news / research-cex (O2) / research-lanes (X4) / research-ci (X7) / research-bidx (X2) / research-sessions / research-anatomy (M3.1d) / research-doors (I12) / research-newmarkets (idea A) / research-lending (idea C) / research-unmeasured (M4 I1 M5 R14 I11 I9/I10) / research-arbtokens / research-winners / research-svrpublic (H1b) / research-flash (H8) / research-mevshare (track #3) / research-mslanded (landed-only NET) / research-mswhy (live: why not sent) / fuzz (X13)   research steps in one go → ONE log in results/_runs/ to attach
│        test_liq_net_stage2.py; test_market_oracle_check.py; test_bid_study.py; test_arb_validity_study.py; test_race_svr_split.py; test_news_days.py; test_cex_lead.py; test_lane_eval.py; test_bid_ev.py; test_bootstrap_ci.py; test_bid_experiment.py; test_session_study.py; test_arb_anatomy.py; test_door_scan.py; test_new_market_study.py; test_redstone_check.py; test_redemption_scan.py; test_oev_bids.py; test_rpc_url.py; test_arb_token_check.py; test_race_winners.py; test_svr_public.py; test_flash_census.py; test_svr_slot_check.py; test_mevshare_study.py; test_uniswapx_study.py
│     make research / research-quick / research-bids (R6) / research-arb (R9) / research-races / research-news / research-cex (O2) / research-lanes (X4) / research-ci (X7) / research-bidx (X2) / research-sessions / research-anatomy (M3.1d) / research-doors (I12) / research-newmarkets (idea A) / research-lending (idea C) / research-unmeasured (M4 I1 M5 R14 I11 I9/I10) / research-arbtokens / research-winners / research-svrpublic (H1b) / research-flash (H8) / research-mevshare (track #3) / research-uniswapx (idea B) / fuzz (X13)   research steps in one go → ONE log in results/_runs/ to attach
│        test_liq_net_stage2.py; test_market_oracle_check.py; test_bid_study.py; test_arb_validity_study.py; test_race_svr_split.py; test_news_days.py; test_cex_lead.py; test_lane_eval.py; test_bid_ev.py; test_bootstrap_ci.py; test_bid_experiment.py; test_session_study.py; test_arb_anatomy.py; test_door_scan.py; test_new_market_study.py; test_redstone_check.py; test_redemption_scan.py; test_oev_bids.py; test_rpc_url.py; test_arb_token_check.py; test_race_winners.py; test_svr_public.py; test_flash_census.py; test_svr_slot_check.py; test_mevshare_study.py; test_liquity_study.py
│     make research / research-quick / research-bids (R6) / research-arb (R9) / research-races / research-news / research-cex (O2) / research-lanes (X4) / research-ci (X7) / research-bidx (X2) / research-sessions / research-anatomy (M3.1d) / research-doors (I12) / research-newmarkets (idea A) / research-lending (idea C) / research-unmeasured (M4 I1 M5 R14 I11 I9/I10) / research-arbtokens / research-winners / research-svrpublic (H1b) / research-flash (H8) / research-mevshare (track #3) / research-liquity (idea D) / fuzz (X13)   research steps in one go → ONE log in results/_runs/ to attach
│        test_liq_net_stage2.py; test_market_oracle_check.py; test_bid_study.py; test_arb_validity_study.py; test_race_svr_split.py; test_news_days.py; test_cex_lead.py; test_lane_eval.py; test_bid_ev.py; test_bootstrap_ci.py; test_bid_experiment.py; test_session_study.py; test_arb_anatomy.py; test_door_scan.py; test_new_market_study.py; test_redstone_check.py; test_redemption_scan.py; test_oev_bids.py; test_rpc_url.py; test_arb_token_check.py; test_race_winners.py; test_svr_public.py; test_flash_census.py; test_svr_slot_check.py; test_mevshare_study.py; test_eth_bundle_liq.py
│     make research / research-quick / research-bids (R6) / research-arb (R9) / research-races / research-news / research-cex (O2) / research-lanes (X4) / research-ci (X7) / research-bidx (X2) / research-sessions / research-anatomy (M3.1d) / research-doors (I12) / research-newmarkets (idea A) / research-lending (idea C) / research-unmeasured (M4 I1 M5 R14 I11 I9/I10) / research-arbtokens / research-winners / research-svrpublic (H1b) / research-flash (H8) / research-mevshare (track #3) / research-ethbundle (idea E) / fuzz (X13)   research steps in one go → ONE log in results/_runs/ to attach
│        test_liq_net_stage2.py; test_market_oracle_check.py; test_bid_study.py; test_arb_validity_study.py; test_race_svr_split.py; test_news_days.py; test_cex_lead.py; test_lane_eval.py; test_bid_ev.py; test_bootstrap_ci.py; test_bid_experiment.py; test_session_study.py; test_vault_gap_scan.py
│     make research / research-quick / research-bids (R6) / research-arb (R9) / research-races / research-news / research-cex (O2) / research-lanes (X4) / research-ci (X7) / research-bidx (X2) / research-sessions / research-vaults (F1) / fuzz (X13)   research steps in one go → ONE log in results/_runs/ to attach
│        (Dumidu does not want to run scripts one by one: add every new research script to tools/research_all.sh)
│     keys: ALCHEMY_KEY, ENVIO_API_TOKEN (from env, never write into files)
│     every script writes to results/<study>/ (flag --out-dir)
│
├── 5. RESULTS SO FAR  (details: results/README.md)
│     Liquidations, 24 chains: realistic for us ~$28–34k (Base ~$17.5k, HyperEVM ~$3k, Monad ~$0.3k)
│     Euler + Fluid ~$0 · Unichain/Plasma/Berachain/Katana/Ink/Celo/World Chain ~$0
│     ETH V2 arb: real bots pay 58–82% to builders; ~$8–16k/month at 5% capture
│     Pre-liq ~$0 (dying) · Backrun ~$0 now → only add-ons inside the liquidation bot
│     L2 DEX arb (1 day each): pie Base $123k · Optimism $26k · Arbitrum $19k (all bots)
│        our share ~$3–8k total; median arb $0.00; many bots lose money after spam → ❌ later
│     Total measured ≈ $39–57k/month (ESTIMATED) ≈ about half of the target
│     Stage 2 (R1 ✅, results/07-stage2-net): 82% of gross survives selling the collateral (top 5 Base pairs)
│        cbXRP 86% · WETH 97% · SOL 88% · cbLTC 32% · cbDOGE 49% (thin DEX: per-liq check, no extra work)
│        → Base ≈ $17k/month NET (no bid cost yet)
│        other lines above are still GROSS
│     ⚠️ concentration: cbXRP ≈ 2/3 of Base net, Base ≈ half of all liquidations → single-chain risk
│     R2 ✅ (results/08): all top Morpho markets on Base = Chainlink PUSH, no SVR auction → speed race holds
│        oracle steps: alts ~0.5%, ETH/cbETH ~0.15% (W6.2 triggers) · JitoSOL = custom oracle (check by hand)
│     ⚠️ R2 CORRECTED 2026-10-21: big cbXRP winners' txs START with SecondaryRoundIdUpdated (Chainlink SVR
│        DualAggregator, XRP/USD 0xfa9e…): the OEV-auction winner writes the price inside its own liquidation tx.
│        R2 only looked at AnswerUpdated → missed it. Likely all "slot 17" feeds (ETH XRP SOL BTC DOGE LTC ADA HYPE ZEC)
│        → those markets' price-driven liqs = AUCTION, not speed/validity tx. R2b (tools/svr_check.py) measures the $ share
│     R2b ✅ (results/23-svr, 300 biggest, OBSERVED): SVR share of GROSS $ Aug 1.7% → Sep 69% → OCT 88%
│        WETH/USDC 99.6% · cbXRP 65% (rising) → Base ≈ $17k NET is TOO HIGH; speed/validity bots get the PUBLIC rest
│        all Base markets (Stage 1, VERIFIED prices only): non-SVR left ≈ cbETH/USDC $7.9k/30d NET all bots,
│        98% one month (Oct 8 crash) → Base liquidations alone ≈ small for us. MAMO/AERO/mETH = unverified prices
│        → strategy shifts to a portfolio: R20 SVR auction · R11 other chains · R9/R10 arbitrage · R12–R14 niches
│     R20 ✅ (results/24): SVR auction on Base = Atlas, permissionless, BUT winning bid ≈ 99% of GROSS bonus (median,
│        59 auctions, OBSERVED); winners keep ~7% before DEX + gas → ❌ not worth building
│     RULE (Dumidu 2026-10-21): finish open PROOFS first, one at a time; no new building / parallel work until then
│     SPRINT 1 ✅ (results/25, 2026-10-22): M1 multi-chain liquidations ≈ $8–10k NET/month for us (ESTIMATED)
│        Base ~4.8k (SVR 74%) · HyperEVM ~2.4k · Avalanche ~1.2k · ETH Aave <1.1k (SVR 92%, bundle style)
│        ETH Morpho ~0 dependable (one event, leader 83%) · bribes = lower bound (no traces on Alchemy free)
│     R21–R23 ✅ (results/30–32, 2026-10-26): Base liqs = SVR auction (76 %), winners batch (278–474k gas/liq)
│        HyperEVM 53 % + ETH 5 % interest-driven; real gaps = hard-exit collateral (PT-reUSD, AVLT, sNUSD) open
│        for days → NO in-tx exit (redeem cooldown / no route) → capital strategy C1, parked
│        M3 Base = 94 % same-block backruns (validity tx game) · M4 ETH: 25 % of arbs stay open ≥ 3 blocks
│     R6 ✅ (results/35-bids, 2026-10-29, 400 biggest, OBSERVED): after Cobalt SVR = 87 % of GROSS; PUBLIC 93 liqs $52.9k/~29 d
│        winners' prio p50 0.24 gwei (was 5.25) · tip share of GROSS p50 0.29 % p90 4.9 % → our 10 % rule over-pays
│        all PUBLIC wins land 1+ blocks after the update (none same-block) → < 2 s block-level detection competes
│        top bot 53 % (12 wallets) · sweep → W5.2 ✅ bid = 3 % of NET, floor 0.02, cap 6 gwei: out-bids 84 % (UPPER bound)
│     W6.1 shadow ✅ (results/10-detect-live, 8 h crash wave 2026-10-29): 231 in-time races, 226 PUBLIC (only 5 SVR) → real races
│        NET/row median $149 p90 $603, top 10 = 13 %; capped $100/row ≈ $16k in 8 h before win share (ESTIMATED)
│        177 PUBLIC wins SAME block as the update → rivals park validity txs too → fee per gas decides (corrects R6)
│     R9 ✅ (results/12-arb-validity, 2026-10-31): Base arbs 98 % = backruns of ONE swap (validity shape fits)
│        calm day NET all bots $258k/30d (crash day $1.08M) · winners pay 56 % of profit as tip (fee war)
│        new validity bot at 5 % share, paying winners' tip: calm $4.9k · crash $37.8k /30d (ESTIMATED) → M3 = #2
│     R9 re-run 2026-11-08 (1 day to Nov 7, PUBLIC=1): NET all bots $10.3k/day ($309k/30d) · BACKRUN-NEXT 88 %
│        winners' tip only 0.6 % of profit (was 56 %) → 5 % share ≈ $13k/30d (ESTIMATED) BUT ⚠️ 3 unknown long-tail
│        tokens on Uni V4 ≈ 2/3 of the $ → CHECKED (results/53, research-arbtokens): REAL, one token FAMILY
│        (GULD GROW GIVE CDXR ≈ $0.02, $0.5–3.8M liquidity, ~$4M vol/day each); 75 % of arb $ touches it → ⚠️
│        concentration (reward-program tokens can vanish) → re-check on a 2nd day before building M3 for it
│     R15 ✅ (results/18, 2026-11-08, 27k verified liqs, 18 chains): real long tail is SMALL. Best: HyperLend (HyperEVM,
│        Aave fork = OURS) ~$0.8k/30d est. you · Benqi Avalanche ~$0.9k (NEW compv2 adapter) · rest < $500 → no extra work;
│        HyperLend rides along with chain #2. (Morpho Blue was mis-listed as long tail: name fixed)
│     R12 ✅ (results/15, 2026-11-08, 14 chains, 96 d): 25 threshold cuts, ALL direct (risk steward / multisig),
│        0 via timelock → never known ahead; liqs after cuts ≈ $150 GROSS in 96 d → ❌ topic closed
│     Idea A HyperEVM ✅ (results/49, 60 d via HyperSync): 11 new Morpho markets, 1 with liqs, $20 GROSS → ❌
│        side note: OLD HyperEVM markets $239k GROSS / 60 d, 0 % SVR (100 % PUBLIC), top bot 69 %, p50 $0.15 →
│        heavy tail + R15 says $37k/30d: check concentration before using this number (chain #2 planning)
│     UNMEASURED run 2026-11-08 (PUBLIC=1, Mac): I1 intents ❌ Across Arbitrum relayers $37k/30d ALL, leader 63 %, median
│        fill $0.00, needs inventory CAPITAL · R14 redemptions ❌ Arbitrum $3.5k/30d REDEEMED (fees $144, 5 redeemers),
│        HyperEVM 0 logs (Felix topic? check), ETH failed (bug), Base archive 403 → re-run later · I11 ❌ Base SVR 78
│        auctions: bid p50 86 % of GROSS → keep 14 % before DEX + gas (R20 said 7 %), no other OEV kind found ·
│        doors (1 h ETH, 18 min ARB): mostly own-fund moves; 2 ⭐ to check by hand (ETH 0x52aa8994…, ARB 0x00fc00ed…)
│        · M4 + M5: HyperSync free too slow / too big (M4 ~11 h per chain) → parked
│     WAVE NIGHT 2026-11-09 ✅ (Oracle dry run + results/54 race_winners, 600 of 1,501 Morpho races, OBSERVED): 37 winners,
│        top 0x583dcf… 48 % at a FLAT 15.00 gwei with 8 EOAs (lanes) and BATCHES of ~27 liqs/tx (107k gas/liq);
│        #2 0x0268… 13 % at 3.7–60 gwei, batch ~40 · gas/liq p50 165k p90 497k (batching) · our 15.5 gwei floor beats
│        the winner's priority in 92 % · our in-time races NET p50 $49 · LESSON: winners batch → their tip per liq
│        ≈ $4 vs ours single ≈ $22 at 600k ASSUMED gas → X6 -m1-wait-batch matters before small races pay
│        ⚠️ CORRECTED 2026-11-19: 0x583dcf… = ATLAS (FastLane), the Chainlink SVR AUCTION contract, not a bot: its txs
│        write the price themselves (SecondaryRoundIdUpdated first, OBSERVED tx 0xdce50c…) → those 48 % were auction
│        wins, NOT fee races → "our 15.5 gwei beats the winner in 92 %" overstated our winnable share
│        → fix: -m1-auction-weight (lane priority × the market's public-race share, data/auction_markets_base.json)
│     H1b ✅ (results/57-svr-public, 2026-11-11, 30 d, 7,527 Base Morpho liqs $2.57M GROSS, public RPCs, OBSERVED):
│        AUCTION 83 % · (a) SVR update by another tx, same block: 1,709 liqs $192k · (b) SVR fallback (no event): 311 liqs
│        $92k · fallback = primary update + cutoffTime (10 s → 30 s on 2026-11-04), NOT 1.2 s (H1 corrected) → everybody
│        knows it ahead → fee auction: $-weighted winner priority 97 gwei (a) / 1,303 gwei (b); at 15.5–17 gwei we out-bid
│        81–88 % by count but 13–21 % of the $ → est. you ≈ $1.4k/30d each (ESTIMATED), ⚠️ 59 % / 98 % from ONE day
│        → (a) small add-on after W6 is stable (+1 predicate: aggregator slot 13 latestSecondaryRoundId) · (b) ❌ not now
│     W6.6 step 2 ✅ code (results/61, 2026-11-12, backtest 301 blocks, UPPER bound): -m1-svr-leftovers OFF by default;
│        cap 10/round = 0 SVR wins (the auction tx takes the biggest) · no cap 25 wins $489, 24 in ONE round · 1 lane ≈ $38
│        → ranking for leftovers + lanes decide; 228 leftovers OBSERVED at p50 15 gwei (we bid 23)
│     W6.6 step 3 ✅ (results/62, 2026-11-13, backtest -lanes 1): skip-top-30 kills the auction losses (5 → 0) BUT with
│        1 lane even the baseline wins 0 (was 3): a $115 plan hogs the lane and loses its fee race · ON + wait-batch
│        1 win $75.74 · batch useless under the $2k size cap → next: lane priority = NET × P(win at our bid)
│     W6.6 step 4 ✅ (results/63, 2026-11-13): -m1-winp P(win) by GROSS bucket, wave-night trained (out of sample):
│        P @23 gwei 0.94 ($0–5) · 0.82–0.85 ($5–100) · 0.39 ($100–500) · 0.60 ($500+) · test window unchanged (1 lane 0 wins,
│        ON+wb 1 win $75.74; 2 lanes ON 1 win). 3 lanes don't save the baseline: 3 $115 plans wait 230 blocks then lose
│        → next: time-to-fire in the lane priority
│     Lane models (results/64, 2026-11-13, 2 windows × 1–2 lanes): no config wins on BOTH → keep the baseline (NET × closeness);
│        wave night baseline 2 / $72 (1 lane) · 4 / $107 (2 lanes); first-passage = baseline in short replays (no volatility yet)
│     H8 flash census ✅ (results/58, 2026-11-12, free RPCs: Base 7 d · ETH 22 h · OP 3 h · HyperEVM 2 h; Arbitrum 403):
│        no new no-capital strategy ≥ $2k. Base flash money = M1 liquidations (crash day) + DEX arb; steady part = arb via
│        venues we do not decode ($52k/30d all bots, leader 13 %, median $0.01) → ~$2.6k for us INSIDE M3 (H8-C1) ·
│        ETH NET not measurable from logs (native-ETH bribes) · full 7 d all chains: make research-flash on the Mac (HyperSync)
│     Keeper bounties ❌ (2026-11-19, Base Beefy, 307 strategies, OBSERVED): callReward() overstates ~4,000× (whole harvest);
│        harvest(addr) from anyone works but the caller gets ~0.000004–0.000011 WETH (≈ $0.01–0.02) for ~3.6–3.8M gas
│        (≈ 0.0000185 ETH at 0.005 gwei base) → gas > reward → why harvests sit 13.5 h (p50) unclaimed → topic closed
│     Idea A Comet ✅ ETH (results/68, 2026-11-23, 365 d, Blockscout): absorb pays only points; money = buyCollateral (75 % same tx)
│        871 buys GROSS $232k/30d · bribes 54 % of GROSS · NET all buyers $86.6k/30d mean, MEDIAN month $1.7k (4 of 13 months = 99 %)
│        flash-style 149/150 (no capital) · 66 buyers, leader 21 % · est. you 5 % $4.3k mean / $83 median → 🟡 crash-only
│        2 rsETH buys at a ~$0 oracle ($40.7M raw) EXCLUDED · L2s (Base/ARB/OP) open, $0 for sale now → history = A1 HyperSync run
│     News days ✅ (results/36, 99 d, 19.5k liqs): FOMC/CPI/NFP windows lift ≤ 1, p > 0.3 → no proof; top 2 days
│        (Aug 25, Oct 8 = 48 % of GROSS) were NOT release days → crashes unscheduled; uptime > calendar
│        per-day median test: all 1.96x p 0.17 · Base 0.18x p 0.93 → no news-day effect, topic closed
│     Track #3 MEV-Share ✅ dry (results/75, 24 h, A1 2026-11-26): WOULD SEND 238 NET $300/day (upper) · user tx LANDED
│        $51/day (lower bound: 73 % of rechecked "not landed" had landed) → est. you $460/month at 30 % win (ASSUMED),
│        break-even 6.5 % · ⚠️ WETH/USDT 64 %, half the landed rows unverified tokens (verified only ≈ $325 at 30 %)
│        → GO capped live (docs/MEVSHARE_LIVE.md); contract + sender built, not deployed
│     Idea D Liquity v2 ✅ ETH (results/70, 180 d, OBSERVED): 16 liqs (all BOLD, USDaf 0), reward EXACT 0.0375 WETH + coll/200
│        NET all bots $376/30d, median $100/liq, gas $1.34; 11 rivals, p50 1 block after the oracle; 64 % one day (Jun 5)
│        est. you 10–20 % = $38–75 → ❌ below $100 first-dollar bar · HyperEVM (Felix) / Arbitrum / Scroll ⏳ A1 run
│     R5 🟡 (docs/BASE_ORDERING.md): big liqs mostly won IN the price update's block (61% cbXRP, 90% WETH)
│        → Base validity txs (Cobalt, 2026-09-30): signed liq waits in the sequencer on a Chainlink storage
│          predicate, promoted right after the update; no gas if it loses → becomes a per-gas fee auction
│
├── 6. DECISION RULES
│     PRIORITY (where to spend EXTRA work, not what the bot may take — see RULE 1):
│        est. NET capture ≥ $2k/mo = focus ✅ · $500–2k = cheap add-on only ⚠️ · < $500 = no extra work ❌
│        no extra work if leader > 80% or collateral can't be sold at all
│     exclude any number whose oracle price does not match DefiLlama (mock tokens)
│     RULE 1  every liquidation is checked alone: net > minProfit → do it (best size), else skip that one
│             every market on an adapter we already have is included (cbLTC, cbDOGE too)
│             a market that keeps < 50% of gross after the sale gets NO extra work (no special code/infra)
│     RULE 2  don't depend on one source (once live):
│             2a  no single chain > 80% of NET income → add the next chain (HyperEVM, Arbitrum, Avalanche)
│                 (60% is impossible with liquidations alone: Base ≈ 77% even with all 4 chains)
│             2b  when the Base bot is stable → add a 2nd STRATEGY (Ethereum arbitrage first),
│                 so a quiet market for liquidations does not mean $0 everywhere
│     RULE 3  a chain / market with net < $500/month for 3 months in a row → move the effort elsewhere
│     RULE 4 (Dumidu 2026-10-22) est. NET ≥ $500/month AND no extra cost → add it as a module:
│             no capital (flash loan or none) · no paid infra / data · no CEX account · fits the plug-in core
│             (Detect → Simulate → Build), OFF by default, own cap + kill switch, 1 week dry-run first
│             needs capital / CEX / paid infra → only if ≥ $2k/month (normal FOCUS rule)
│
├── 7. DECISIONS (2026-10-13)
│     Build the Base LIQUIDATION BOT first, in Go (we learn DeFi while building)
│     Chain #2 = HyperEVM (same protocols: Morpho + Aave forks → same adapters)
│     Rust: allowed wherever it is the better tool (Dumidu 2026-10-28, was "only if measured too slow")
│        planned: Rust sidecar for M3/M4 = revm local EVM sim + route search (unix socket to the Go bot)
│        Go stays for the core, M1, sender, safety (M1 check 4–5 ms of a 401 ms block, OBSERVED: RPC-bound)
│     L2 DEX arb: not now (small pie, crowded). Maybe later as an add-on to the bot core
│     2026-10-20: ⚡ validity-tx FAST PATH first (ROADMAP top): W2 proof → W3 fork → W4 Morpho contract (gas!)
│        → W5.1b validity sender → W6. Aave extras later. New research: R9 arb with validity txs, R10 CEX–DEX
│        Honest target: year 1 ≈ $30–50k/month; $100k needs top-3 share on Base + R9/R10 positive
│     2026-10-31 BUDGET: upfront money max ~$50 (Dumidu: "most probably $50"), server = GitHub Student Pack credit, keys/RPC free tiers
│        → W6 starts validity-only, 1 lane, $40 gas/day, $10 loss/day (Dumidu 2026-11-09, was $5: one win at the 15.5 gwei
│          floor ≈ $10 tip, paid only on wins; wave night winners bid 15 gwei); scale ONLY from profit (ROADMAP W6.5)
        2026-11-09 dry run: 1,851 plans refused "worst case" (600k gas × 15.5 gwei ≈ $22 > $10 cap) → keep the $10 cap,
          price a lost race at revert_gas 200k (LostRace fork test, OBSERVED 187k on 2 Oct cases, one market, Panic 0x11 = Morpho underflow: rival took it; +7 % margin)
        money goals: protect the $50 first (stop at −$25 total) · ≥ $250 NET before Dec 1 or pause
│        never plan work that needs capital, paid data or paid infra until profit pays for it
│     2026-11-09 (Dumidu): W6 starts 2026-11-13 (was Dec 12): goal ≥ $500 before Dec 2 to pay for RPC / server.
│        dry run on Oracle until the morning of Nov 13, then W6 day 1 (docs/W6_DAY1.md) with the free-RPC flags
│        ⚠️ dRPC free drops to ~2.5M req/month on Dec 1 · Oracle trial credit ends ~Dec 6–7 (E5 is paid)
│
├── 8. ROADMAP + SHORTCUTS   (full plan with checkboxes: docs/ROADMAP.md)
│     Phase 0 ✅ doctor · Week 1 🟡 positions · Week 2 detect live · Week 3 fork dry-run · Week 4 contract
│     Week 5 executor + safety · Week 6+ live tiny money · HyperEVM (chain #2, right after Week 6)
│     · Scale · Modules (NFT, Solana) after the gate
│     Research R1–R10 run next to the weeks (R1 ✅ R2 ✅ R5 🟡; R6 urgent; R8 monthly; R9 R10 new)
│
│     When Dumidu types a SHORTCUT, do this:
│       "week N" / "phase N" / an ID like "W2.3" or "R2"
│                 → read docs/ROADMAP.md, find that step, check what already exists in the repo,
│                   then start the FIRST unchecked item: small step → he runs it → read output together
│       "next"    → the first unchecked item in the current week (or the research step it depends on)
│       "status"  → short table: done / in progress / next 3, from ROADMAP.md + git log
│       "done"    → tick the finished item in ROADMAP.md (ask before commit/push), say what is next
│       "explain X" → simple diagram + example for X, at the level the code needs right now
│       "review"  → check the last change against the guidelines checklist and LESSONS below
│       "idea X"  → write the card + score in docs/IDEAS.md (no code), say the next step
│     Each answer ends with ONE line: "Next: <ID> <what>"
│
├── 9. LESSONS (2026-10-19) — apply even if not asked
│   RESEARCH
│     Every $ number says GROSS or NET. Net = bonus − collateral sale (DEX @ block) − gas − bid
│     "est. you" = target AFTER tuning; month 1–2 expect $0 or negative
│     Ask "how much would MY bot win?" → P(win) vs bid, latency, failed attempts (not only "what existed")
│     Report median + p10/p90, not only averages (heavy tails, crash waves)
│     Flag concentration: one market or one month > 50% of a number → say so
│     Before building for a protocol/market CHECK: OEV auction? (Chainlink SVR on Aave Base since 2026-03 →
│        bidding game, not speed) · oracle push or pull? · collateral exit: DEX depth or hold/off-DEX?
│     Chain ordering changes (Base Flashblocks, Arbitrum Timeboost): re-verify from official docs, never assume
│     Base = 200 ms blocks (5/s, OBSERVED 2026-11-07, 17,880 blocks in 3,576 s): per-block RPC = 10 calls/s → too much for
│        free RPCs → detect follows by RANGE (one eth_getLogs for many blocks, -range-blocks); budgets/day are 10× the 2 s era
│     FREE-RPC SETUP THAT WORKS (Oracle, 2026-11-08, ~1 h, OBSERVED: caught up in 4 min, 46 range errors, 3 NO_BLOCK,
│        8 poll misses): dRPC free = main + catch-up · Chainstack free = RANGE_RPC_URL for recent ranges only (keeps
│        ~128 blocks = 25 s; ≤ 1,000 addresses) · flags -rps 3 -poll 2s -range-whole -range-blocks 20 · the head poll
│        + range call have their own fail-fast clients (one shared 429 pause froze the loop for up to 30 s)
│   ALGORITHMS (edge = doing less work, not a faster language)
│     Event-driven + dependency index · positions sorted by liquidation price (range lookup, no full scan)
│     Oracle anticipation (near Chainlink threshold → pre-built, pre-signed tx) · size to DEX depth (concave)
│     Two-stage check: float pre-filter → exact uint256 on survivors · Rust where it is the better tool (revm sim, M3 route search)
│   STRATEGY
│     Money levers in order: size to depth · oracle anticipation · collateral exit · new-market watcher ·
│        more chains with the same adapters
│     Prefer niches big teams ignore ($2–5k/month markets) over head-on races with top bots
│     Never sandwich or front-run users. Liquidations, backruns, arbitrage only
│   RISK (single chain / protocol / market)
│     Rules can change any time: OEV auction on Morpho oracles, Base ordering, curator LLTV / market changes,
│        calm markets, more bots. We cannot remove this risk, only survive it:
│        portable core (adapters) · 2–3 chains early · 2nd strategy (ETH arb) · rule-change alerts (W2.7)
│        · R8 monthly · low fixed costs
│   ARCHITECTURE
│     Core engine chain-agnostic; each chain = a Go interface adapter (EVM now, Solana later)
│     Modules only after the gate (core earns a few $k/month for 2–3 months): NFT (EVM) → Solana memecoin
│   ALPHA
│     Weekly governance check (Aave, Morpho, Base, Chainlink); monthly re-run Stage 1 + 2. Edges die → keep a next one
│   HONESTY
│     Weak plan or number → say it directly with data, no hype. Correct earlier answers when new data shows they were wrong
│   BEFORE HANDING DUMIDU A RUN (2026-10-21: many wasted runs)
│     1 compile + ALL tests, check the exit code (never push code that does not build)
│     2 list how the thing differs per chain / venue (e.g. SVR: inside the tx on Base, separate bundle tx on ETH)
│     3 review against real RPC behaviour: errors, 429/403, huge responses, slow forks → bounded retries
│     4 long runs: progress output + a small sample first; reuse forks / data on disk
│     5 live smoke test here first when the cloud network allows it (public RPCs, no keys)
│
└── 10. RULES FOR CHANGES
      ALWAYS follow docs/ENGINEERING_GUIDELINES.md (low latency, exact math, safety), even if not asked
      ALWAYS follow docs/DEFI_CONTRACT_GUIDELINES.md for every contract / protocol integration
      Verify every topic/selector with keccak before using it
      Add an offline test for every new adapter (hand-computed numbers)
      Never commit or push without asking; never print or store keys; never ask Dumidu to paste keys (env only)
      Never copy the 12 GB scan db (Downloads/mev-sim 6/data/mainnet-7d.db); read it in place
