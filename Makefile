.PHONY: test build bench vet liqbot doctor research research-quick proofs fork-proofs research-strategies research-retry research-triggers research-deep research-exit research-bids research-arb research-races research-news research-cex research-lanes fuzz research-ci research-bidx research-sessions research-anatomy research-doors research-newmarkets research-lending research-unmeasured research-longtail research-arbtokens research-winners research-svrpublic research-mevshare research-mslanded research-mswhy research-flash research-hyperarb research-dutch backtest
.PHONY: test build bench vet liqbot doctor research research-quick proofs fork-proofs research-strategies research-retry research-triggers research-deep research-exit research-bids research-arb research-races research-news research-cex research-lanes fuzz research-ci research-bidx research-sessions research-anatomy research-doors research-newmarkets research-lending research-unmeasured research-longtail research-arbtokens research-winners research-svrpublic research-mevshare research-flash research-dutch research-comet backtest
.PHONY: test build bench vet liqbot doctor research research-quick proofs fork-proofs research-strategies research-retry research-triggers research-deep research-exit research-bids research-arb research-races research-news research-cex research-lanes fuzz research-ci research-bidx research-sessions research-anatomy research-doors research-newmarkets research-lending research-unmeasured research-longtail research-arbtokens research-winners research-svrpublic research-mevshare research-flash research-dutch research-uniswapx backtest
.PHONY: test build bench vet liqbot doctor research research-quick proofs fork-proofs research-strategies research-retry research-triggers research-deep research-exit research-bids research-arb research-races research-news research-cex research-lanes fuzz research-ci research-bidx research-sessions research-anatomy research-doors research-newmarkets research-lending research-unmeasured research-longtail research-arbtokens research-winners research-svrpublic research-mevshare research-flash research-dutch research-liquity backtest
.PHONY: test build bench vet liqbot doctor research research-quick proofs fork-proofs research-strategies research-retry research-triggers research-deep research-exit research-bids research-arb research-races research-news research-cex research-lanes fuzz research-ci research-bidx research-sessions research-anatomy research-doors research-newmarkets research-lending research-unmeasured research-longtail research-arbtokens research-winners research-svrpublic research-mevshare research-flash research-dutch research-ethbundle backtest
.PHONY: test build bench vet liqbot doctor research research-quick proofs fork-proofs research-strategies research-retry research-triggers research-deep research-exit research-bids research-arb research-races research-news research-cex research-lanes fuzz research-ci research-bidx research-sessions research-vaults

test:
	go test ./... -count=1

vet:
	gofmt -l . && go vet ./...

build:
	go build -ldflags "-X main.version=$$(git describe --always --dirty 2>/dev/null || echo dev)" -o bin/mevsim ./cmd/mevsim

bench:
	go test ./internal/... -bench=. -run=^$$ -benchmem

liqbot:
	go build -o bin/liqbot ./cmd/liqbot

doctor: liqbot
	./bin/liqbot doctor

# research: one command, one log file (results/_runs/) to attach in chat
research:
	./tools/research_all.sh full

research-quick:
	./tools/research_all.sh quick

# the open Week 2-4 proofs (~1 h 20 m): one log in results/_runs/ to attach
proofs:
	./tools/research_all.sh proofs

# fork tests only (~5 min): W4.1 read, W3.2/W3.3 replay, W3.5 validity replay
fork-proofs:
	./tools/research_all.sh fork

# strategy sprint 1 (docs/STRATEGY.md): one log in results/_runs/ to attach
research-strategies:
	./tools/research_all.sh strategies

# R21 interest-driven liquidations + R13 hard-exit collateral + R22 bot teardown + gaps: ONE log in results/_runs/
# (uses the study files on disk; ~40-60 min; ENVIO_API_TOKEN optional = bot activity)
research-triggers:
	./tools/research_all.sh triggers

research-deep: research-triggers

# R23 exit check of the gap markets + R22 G2 arb lag again (~15 min; uses the research-triggers output)
research-exit:
	./tools/research_all.sh exit

# R6 bid study: what priority fee per gas do winners pay after Cobalt, and would our bid rule beat it? (~10-20 min)
research-bids:
	./tools/research_all.sh bids

# R9: Base DEX arb with validity txs (M3 decision): fresh 1-day Base arb scan + backrun / fee study
research-arb:
	./tools/research_all.sh arb

# O2 step 1: how many seconds Binance leads Chainlink price updates on Base (public Binance data + Alchemy)
research-cex:
	./tools/research_all.sh cex

# X4: closeness vs first-passage lane ranking on the newest detect run (offline)
research-lanes:
	./tools/research_all.sh lanes
# X7: 30-day $ with confidence intervals (day-block bootstrap, offline, Stage 1 files on disk)
research-ci:
	./tools/research_all.sh ci
# X2: win rate per bid level of the randomized bid experiment (offline)
research-bidx:
	./tools/research_all.sh bidx

# news days: liquidation $ after FOMC / CPI / jobs report (offline, Stage 1 files on disk)
research-news:
	./tools/research_all.sh news

# liquidation $ per UTC session (Asia / London / New York) + weekends (offline)
research-sessions:
	./tools/research_all.sh sessions

# M3.1d: where Base's arb money is (shape, DEX kinds, trigger) from public receipts, no keys
research-anatomy:
	./tools/research_all.sh anatomy

# I12: profit doors = contracts that pay their caller (public receipts, no keys)
research-doors:
	./tools/research_all.sh doors

# idea A (W2.5 proof): new Morpho markets on Base vs old ones (public getLogs, no keys)
research-newmarkets:
	./tools/research_all.sh newmarkets

# idea C: Stage 1 for lending protocols / chains not covered yet (Liquity v2 forks, Silo v2, Dolomite, new chains)
research-lending:
	./tools/research_all.sh lending

# every scored idea nobody measured yet (M4, I1, M5, R14, I11, I9/I10 on Ethereum + Arbitrum), one log
research-unmeasured:
	./tools/research_all.sh unmeasured
# F1 long tail: vault <-> DEX gaps on Base (VAULT_DAYS=30; free public RPC OK)
research-vaults:
	./tools/research_all.sh vaults

# W6.1: which in-time races of the newest detect run were PUBLIC (winnable) vs SVR (never ours)
research-races:
	./tools/research_all.sh races

# rerun only the parts that failed on 2026-10-22: M4 + I1 on Ethereum, M5 CEX-DEX (one log in results/_runs/)
research-retry:
	./tools/research_all.sh retry

# X13: every Go fuzz target for FUZZTIME (default 30s) each; seeds also run in plain `go test`
FUZZTIME ?= 30s
fuzz:
	go test -run '^$$' -fuzz FuzzSharesMath   -fuzztime $(FUZZTIME) ./internal/protocols/morpho
	go test -run '^$$' -fuzz FuzzHealthAndLiq -fuzztime $(FUZZTIME) ./internal/protocols/morpho
	go test -run '^$$' -fuzz FuzzTriggerEdge  -fuzztime $(FUZZTIME) ./internal/validity
	go test -run '^$$' -fuzz FuzzTip          -fuzztime $(FUZZTIME) ./internal/bid
	go test -run '^$$' -fuzz FuzzRead         -fuzztime $(FUZZTIME) ./internal/pnl

research-longtail:
	./tools/research_all.sh longtail

# are the long-tail profit tokens of study 06 / R9 real? (DefiLlama vs GeckoTerminal + liquidity; no keys)
research-arbtokens:
	./tools/research_all.sh arbtokens

# H1b: SVR prices that turn public (same-block leftovers + fallback) over 30 days, no keys; SVRPUB_DAYS=1 = small sample
research-svrpublic:
	./tools/research_all.sh svrpublic

# track #3: MEV-Share hints on disk -> census + on-chain sample + est. for us (no keys); MS_SAMPLE=50 = quick sample
research-mevshare:
	./tools/research_all.sh mevshare

# track #3: dry-run would-sends whose user tx LANDED (results/75 CSV + raw hints) -> landed-only NET, recheck by amount
research-mslanded:
	./tools/research_all.sh mslanded

# track #3 live: top would-sends with sanity flags + why each landed would-send was not sent (CSV only, no RPC)
research-mswhy:
	./tools/research_all.sh mswhy

# H8 flash-loan census: every flash-loan tx -> clusters, NET /30 d, leader share (no keys). FLASH_DAYS=1 FLASH_CHAINS=base = sample
research-flash:
	./tools/research_all.sh flash

# idea F HyperEVM DEX arbitrage, read-only, no keys. HYPERARB_DAYS=1 = ~15 min sample
research-hyperarb:
	./tools/research_all.sh hyperarb

# track #1 Dutch-auction liquidations (Sky/Maker Clipper, Ajna, Euler v2), 365 d. Base needs ENVIO_API_TOKEN
research-dutch:
	./tools/research_all.sh dutch

# idea A Compound v3 (Comet) absorb + buyCollateral, 365 d. Chains other than Ethereum need ENVIO_API_TOKEN
research-comet:
	./tools/research_all.sh comet
# idea B UniswapX filling, 90 d (UNIX_CHAINS=..., UNIX_DAYS=3 sample, UNIX_PROBE=30 order API). L2s need ENVIO_API_TOKEN
research-uniswapx:
	./tools/research_all.sh uniswapx
# idea D: Liquity v2 (BOLD) + forks liquidation rewards, 180 d. Non-Ethereum chains need ENVIO_API_TOKEN
research-liquity:
	./tools/research_all.sh liquity
# idea E: Ethereum liquidations by Flashbots-style bundle, 90 d (ENVIO_API_TOKEN); ETHB_DAYS=7 = sample first
research-ethbundle:
	./tools/research_all.sh ethbundle

# who won the newest dry run's races (priority, gas per liquidation, batching); PUBLIC=1 recommended
research-winners:
	./tools/research_all.sh winners

# B1 backtest harness: replay past blocks through the REAL detector + M1 + Runner (never sends), results/55-backtest.
# Default = the wave night core (2026-11-09: 1,377 of its 1,501 Morpho liquidations, OBSERVED) + 500 warm-up blocks.
# First run needs an archive RPC and records a tape; then: make backtest ARGS=-offline (seconds, repeatable)
BT_FROM ?= 54921500
BT_TO ?= 54924000
BT_MODULES ?= config/base_modules_w6.json
backtest:
	go build -o bin/liqbot ./cmd/liqbot
	./bin/liqbot backtest -from $(BT_FROM) -to $(BT_TO) -modules-config $(BT_MODULES) $(ARGS)
