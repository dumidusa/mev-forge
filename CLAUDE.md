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
│     cmd/liqbot               the liquidation bot (Phase 0: `liqbot doctor`, docs/PHASE0.md)
│     config/<chain>.json      addresses + where each was verified (no keys)
│     tools/*.py               Python research scanners + tests (see tools/README.md)
│     results/<NN-study>/      every study's output + README (start: results/README.md)
│     docs/                    design notes (docs/old/ = early plans)
│
├── 4. HOW TO RUN / TEST
│     go build -o bin/mevsim ./cmd/mevsim && go test ./...
│     go build -o bin/liqbot ./cmd/liqbot && ./bin/liqbot doctor
│     python3 tools/test_liq_stage1.py; test_backrun_study.py; test_arb_bribes.py; test_l2_arb_scan.py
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
│
├── 6. DECISION RULES
│     per market: est. capture ≥ $2k/mo ✅ · $500–2k ⚠️ · < $500 ❌
│     skip if leader > 80% or collateral can't be sold
│     exclude any number whose oracle price does not match DefiLlama (mock tokens)
│
├── 7. DECISIONS (2026-10-13)
│     Build the Base LIQUIDATION BOT first, in Go (we learn DeFi while building)
│     Chain #2 = HyperEVM (same protocols: Morpho + Aave forks → same adapters)
│     Rust later only for a hot path (arb route search), only if measured too slow
│     L2 DEX arb: not now (small pie, crowded). Maybe later as an add-on to the bot core
│
├── 8. NEXT STEPS (in order)
│     Week 1  bot core: follow new Base blocks, keep a list of borrower positions (Morpho + Aave)
│     Week 2  find liquidatable positions live, log only (no trading)
│     Week 3  simulate liquidation + collateral sale on a fork (dry-run)
│     Week 4  contract: flash loan → liquidate → swap → repay (Foundry, fork/testnet)
│     Week 5+ live with tiny money; compare with what rival bots took
│     measure latency from week 1: oracle update → we see it → our tx would land
│     later: Euler/Fluid adapters, other chains, why the ETH arb scanner sees 5x more than bots take
│
└── 9. RULES FOR CHANGES
      ALWAYS follow docs/ENGINEERING_GUIDELINES.md (low latency, exact math, safety), even if not asked
      ALWAYS follow docs/DEFI_CONTRACT_GUIDELINES.md for every contract / protocol integration
      Verify every topic/selector with keccak before using it
      Add an offline test for every new adapter (hand-computed numbers)
      Never commit or push without asking; never print or store keys
      Never copy the 12 GB scan db (Downloads/mev-sim 6/data/mainnet-7d.db); read it in place
