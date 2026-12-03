package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"math/big"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/pprof"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/dumidu/mev-sim/internal/aavesync"
	"github.com/dumidu/mev-sim/internal/bid"
	"github.com/dumidu/mev-sim/internal/cexfeed"
	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/chainconf"
	"github.com/dumidu/mev-sim/internal/clmm"
	"github.com/dumidu/mev-sim/internal/dexquote"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/hypersync"
	"github.com/dumidu/mev-sim/internal/liq"
	"github.com/dumidu/mev-sim/internal/liqtx"
	"github.com/dumidu/mev-sim/internal/modules/liquidation"
	"github.com/dumidu/mev-sim/internal/monitor"
	"github.com/dumidu/mev-sim/internal/morphosync"
	"github.com/dumidu/mev-sim/internal/multicall"
	"github.com/dumidu/mev-sim/internal/oracle"
	"github.com/dumidu/mev-sim/internal/oraclesync"
	"github.com/dumidu/mev-sim/internal/pricecheck"
	"github.com/dumidu/mev-sim/internal/protocols/aave"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/dumidu/mev-sim/internal/strategy"
	"github.com/dumidu/mev-sim/internal/validity"
	"github.com/holiman/uint256"
)

// detect (Week 2) finds liquidatable positions live and logs them. It
// NEVER sends a transaction.
//
//	setup     positions (Morpho + Aave) + oracle prices, exact at one block T;
//	          borrow rates (IRM borrowRateView), Aave eMode categories, token names
//	per block ONE eth_getLogs -> positions, prices (+1 multicall), then:
//	  W2.2/4  Morpho: per market, binary search in the sorted index (float),
//	          exact uint256 health + max liquidation on the survivors
//	  W2.3    NEW / GONE lines with GROSS bonus; NET from DEX quotes (worker)
//	          Aave: float HF pre-filter -> getUserAccountData (exact) on survivors
//	  W2.5    CreateMarket -> alert + start tracking its oracle
//	  W2.6    every real Liquidate / LiquidationCall -> SEEN / SAME-BLOCK / MISSED / UNEXPLAINED
//	  W2.7    rule changes: Aave price source / risk config / eMode, Morpho
//	          new LLTV / IRM, Chainlink aggregator change, oracle starts reverting
//	exit      summary + verdict (stdout and results/10-detect-live/)
func cmdDetect(args []string) int {
	fs := flag.NewFlagSet("detect", flag.ExitOnError)
	path := fs.String("config", "config/base.json", "chain config")
	dur := fs.Duration("duration", 30*time.Minute, "how long to follow live (0 = until Ctrl-C)")
	driftEvery := fs.Duration("drift", time.Minute, "how often a background self-check runs; in turn: oracle prices == price(), positions, IRM rates + Aave math (each every 3 ticks)")
	useAave := fs.Bool("aave", true, "also detect Aave V3 liquidations")
	netMin := fs.Float64("net-min-usd", 1, "quote the collateral sale (NET) for Morpho hits with GROSS >= this (USD; unknown USD is always quoted)")
	// 2026-11-10: OUR contract, single liquidation, cold, 32 fork replays (ValidityReplay): p10 655k p50 734k p90 794k
	// max 872k (OBSERVED). Was 600k ASSUMED -> our gas cost, tip and loss gates were ~20 % too low
	aucWeight := fs.Bool("m1-auction-weight", true, "2026-11-19: lane priority x the market's PUBLIC race share (races won by the Chainlink SVR auction via Atlas count against it); no data = weight 1")
	wsFirst := fs.Bool("ws-first", true, "2026-11-16: with <CHAIN>_WS_URL set, heads come by websocket (paced to one per -poll) and the HTTP head poll only runs while the websocket is quiet (saves ~43K eth_getBlockByNumber calls/day on Base)")
	poolOverflow := fs.Bool("rpc-pool-overflow", true, "<CHAIN>_RPC_POOL as overflow only: the main RPC takes every call it can, the pool what it refuses (false = round-robin over all)")
	gasBase := fs.Uint64("gas-base", 0, "W6.7: our gas WITHOUT the swap (Morpho + oracle + transfers + checks); on = each plan priced at gas-base + the quoter's swap gas estimate, limit x1.5 (0 = off: flat -gas-used)")
	gasUsed := fs.Uint64("gas-used", 750_000, "gas of OUR liquidate + swap (750k = fork-replay p50 734k OBSERVED, rounded up)")
	txBytes := fs.Uint64("tx-bytes", 600, "ASSUMED signed tx size, for the L1 data fee")
	keep := fs.Uint64("match-blocks", 300, "blocks a closed flag is kept to match a later Liquidate event (W2.6)")
	outDir := fs.String("out-dir", "results/10-detect-live", "CSV + report folder")
	batch := fs.Int("batch", 300, "view calls per multicall")
	cachePath := fs.String("cache", "", "Morpho discovery cache (default data/morpho_<chain>_discovery.json)")
	aaveCache := fs.String("aave-cache", "", "Aave discovery cache (default data/aave_<chain>_discovery.json)")
	posCache := fs.Bool("pos-cache", true, "restart from the position snapshots saved in data/ (re-read only accounts with a log since, proven by debt / share sums + a sample; any doubt = the full snapshot). false = always the full snapshot")
	posSample := fs.Int("pos-cache-sample", 200, "pos-cache: accounts NOT re-read that are compared with the chain at each start (per protocol; a difference = the full snapshot)")
	quiet := fs.Bool("quiet", false, "do not print PRICE lines (feed updates)")
	coldEvery := fs.Int("cold-every", 150, "re-read oracles of markets with no position near liquidation every N blocks only (C4; 1 = every block). 150 = 30 s on Base (200 ms blocks; was 15 = 30 s at 2 s blocks)")
	minGross := fs.Float64("min-gross-usd", 1, "NEW hits below this GROSS bonus (USD) are dust: counted, not shown, no NET (ASSUMED)")
	llamaEvery := fs.Duration("llama-refresh", 30*time.Minute, "how often to re-check oracle prices against DefiLlama")
	cpuProf := fs.String("cpuprofile", "", "write a CPU profile here (go tool pprof bin/liqbot <file>)")
	flashblocks := fs.Bool("flashblocks", true, "W5.1c: follow pending price updates in Flashblocks (pendingLogs) and flag positions EARLY, before the block is sealed")
	modules := fs.String("modules", "", "strategy modules to run in DRY-RUN (decide + build, never send): m1 (W5.0c)")
	m1MinNet := fs.Float64("m1-min-net-usd", 1, "M1: skip plans below this NET (USD)")
	m1MaxSize := fs.Float64("m1-max-size-usd", 50_000, "M1: max repaid debt per liquidation (USD)")
	m1MaxGasDay := fs.Float64("m1-max-gas-day-usd", 20, "M1: gas budget per UTC day (USD)")
	m1MaxLossDay := fs.Float64("m1-max-loss-day-usd", 50, "M1: kill switch above this loss per UTC day (USD)")
	m1MaxReverts := fs.Int("m1-max-reverts", 3, "M1: kill switch after more reverts in a row than this")
	m1Slip := fs.Uint64("m1-slip-bps", 50, "M1: minProfit = expected profit - this share of the sale (ASSUMED)")
	m1PerLiq := fs.Uint64("m1-gas-per-extra-liq", 150_000, "M1 batch: gas for each extra borrower in one tx (ASSUMED; winners ~235k/liq at 11, results/31)")
	m1Wait := fs.Bool("m1-wait", true, "M1: also plan WAITING (validity) liquidations for positions near liquidation on Chainlink event feeds (W5.1b)")
	cexMode := fs.String("cex", "", "O2: 'binance' = stream public Binance prices and rank waiting plans by the EFFECTIVE gap (on-chain gap + Binance move since the feed's last answer); '' = off")
	specDex := fs.Bool("spec-dex", false, "X9: with -local-dex + Flashblocks: stream the pending Swap/Mint/Burn logs of the book's pools and quote sales at the PENDING block (the tx lands after those swaps); the sealed state when none")
	localDex := fs.Bool("local-dex", false, "X5: price DEX sales from a local Uniswap V3 / Slipstream pool book kept exact from the block's logs (wei-exact vs QuoterV2, results/43-local-dex); the quoter contracts only answer what the book cannot")
	waitBatch := fs.Bool("m1-wait-batch", false, "X6: waiting positions of one market on the same feed round share ONE parked tx (minProfit = the first borrower alone)")
	laneModel := fs.String("m1-lane-model", "closeness", "X4: rank waiting plans for the lanes by 'closeness' (NET x closeness, ASSUMED weights) or 'first-passage' (NET x P(reach the trigger in 20 s) from the feed's volatility)")
	// 2026-11-09: 150 was ~5 min at 2 s blocks but only 30 s at Base's 200 ms blocks: the wave night re-planned the
	// same 338 positions 117,869 times, filling the per-poll cap while 1,333 of 1,501 races had no plan (OBSERVED)
	m1WaitEvery := fs.Uint64("m1-wait-every", 1500, "M1 waiting plans: re-price an unchanged plan after this many blocks (a new oracle round re-prices at once; 1500 = 5 min of 200 ms Base blocks)")
	m1WaitMax := fs.Int("m1-wait-max", 10, "M1 waiting plans handed per scan (a scan = one head poll in range following; each plan costs a few RPC calls)")
	m1Near := fs.Float64("m1-wait-near", 0.02, "M1 waiting plans: positions within this share of liquidation (ASSUMED 2 %)")
	m1Now := fs.Bool("m1-now-validity", false, "2026-11-24 (OFF by default, results/76 §4): liquidatable-NOW hits of SVR-priced markets (auction leftovers) go out as validity txs guarded only by the position word: a lost race is never included ($0, proven on Base Sepolia by validity-race). Live needs -validity-live + -now-lane-keys")
	m1NowAll := fs.Bool("m1-now-all", false, "2026-12-03 (OFF by default; needs -m1-now-validity): EVERY liquidatable-NOW hit becomes a now validity tx, not only SVR-priced ones. A1 Dec 3 (OBSERVED): 2,014 of 5,280 races 'dropped' (normal hits refused by validity-only), ~26 % won at 0.02-6 gwei, below our bid")
	nowLaneKeys := fs.String("now-lane-keys", "", "with -m1-now-validity: comma-separated key files = the \"now\" plans' OWN lanes (each allowed by the contract: setBot; never the bot or a waiting lane)")
	m1SVR := fs.Bool("m1-svr-leftovers", false, "W6.6 (OFF by default, dry-run first): also park SVR leftover txs on slot13[80..111] == a new primary round of a PROVEN SVR aggregator (results/57 part a)")
	winPaths := fs.String("m1-winp", "", "W6.6 step 4: comma list of detect_*_races.csv (with gross_usd) and/or svr_public groups.csv: lane priority x P(win at our tip) from the OBSERVED winners' fees; off = \"\" (old ranking)")
	svrSkip := fs.Int("m1-svr-skip-top", svrAuctionTakes, "W6.6: per market and round, skip this many biggest-GROSS positions (the auction tx takes them; results/61: <= 30, OBSERVED)")
	svrMax := fs.Int("m1-svr-max", 0, "W6.6: SVR leftover plans per primary round, biggest GROSS first (0 = -m1-wait-max)")
	svrProvenPath := fs.String("svr-proven", "", "W6.6 allowlist of SVR aggregators with a proven slot (default config/<chain>_svr_slot_proven.json)")
	metricsAddr := fs.String("metrics-addr", "127.0.0.1:9108", "W5.5 Prometheus /metrics address (\"\" = off)")
	missMin := fs.Float64("alert-missed-min-usd", 500, "MISSED alerts only for liquidations with at least this repaid (USD); smaller ones could not pay our gas + tip (0 = all)")
	hookEnv := fs.String("alert-webhook-env", "ALERT_WEBHOOK", "W5.5 env variable with a Discord / Slack webhook URL for alerts (unset = terminal only)")
	rangeWhole := fs.Bool("range-whole", false, "range following asks for every log of the range (no address list), filtered locally: for providers with an address cap (Chainstack free: 1,000; use with -range-blocks 20)")
	pollEvery := fs.Duration("poll", time.Second, "how often to ask for the newest block (range following fetches everything since the last poll in one call; 2s = half the calls, up to 2 s later)")
	rangeBlocks := fs.Int("range-blocks", 100, "follow with ONE ranged eth_getLogs (our addresses) per head poll, up to N blocks per call (Base = 5 blocks/s; dRPC free: 100 OK, 1,000 = HTTP 400, OBSERVED); 0 = old path: one header + one eth_getLogs per block")
	logsByAddr := fs.Bool("logs-by-address", false, "send our ~1,100 watched addresses with each block's eth_getLogs (old behaviour); default = the whole block's logs, filtered locally (dRPC free timed out on the filtered call, 2026-11-07)")
	rpcRPS := fs.Float64("rps", 0, "max requests per second of EACH RPC client (bulk + hot); 0 = no limit. On a free plan set it below the plan's cap (mainnet.base.org: 25/s for both together -> -rps 10)")
	hedgeMs := fs.Int("hedge-ms", 0, "X8: a read with no answer from the main RPC after this many ms is also sent to RPC2, the first answer wins (needs -rpc2-env; 0 = off; try 300)")
	rpc2Env := fs.String("rpc2-env", "RPC2_URL", "W5.5 env variable with a 2nd RPC URL (throttled / failed calls move there at once; unset = one RPC)")
	botAddr := fs.String("bot-address", "", "W5.5 bot wallet to watch for LOW_GAS (0x..; empty = not watched)")
	minGas := fs.Float64("min-gas-eth", 0.005, "W5.5 LOW_GAS alert below this balance (ETH, ASSUMED)")
	liveFlag := fs.Bool("live", false, "W6: SEND real transactions (needs -confirm-live <chain>, a live modules file, a deployed Liquidator, a funded bot key); default = dry-run")
	confirmLive := fs.String("confirm-live", "", "W6: type the chain name (e.g. base) to confirm -live")
	botKey := fs.String("bot-key", "", "W6: bot key file (keystore JSON or 0600 raw hex), OUTSIDE the repo")
	botPwEnv := fs.String("bot-key-pw-env", "BOT_KEY_PW", "W6: env variable with the bot keystore password")
	laneKeys := fs.String("lane-keys", "", "W6: comma-separated extra bot key files = validity lanes (each allowed by the contract: setBot)")
	validityLive := fs.Bool("validity-live", false, "W6: also SEND waiting (validity) plans (only after the W5.1b(c) end-to-end test passed)")
	seqURL := fs.String("sequencer", "https://mainnet-sequencer.base.org", "W6: Base sequencer (normal txs are also sent here; validity txs only here)")
	modulesCfg := fs.String("modules-config", "", "W5.3 module limits file (default config/<chain>_modules.json; explicitly set -m1-* flags override it)")
	fs.Parse(args)
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })

	cfg, err := chainconf.Load(*path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	// chain #2 (HyperEVM): what this chain does not have is switched off, never faked
	if *useAave && !cfg.HasAave() {
		fmt.Printf("chain     %s: no Aave V3 addresses in the config -> Morpho only\n", cfg.Chain)
		*useAave = false
	}
	if !cfg.Validity() {
		if *validityLive {
			fmt.Fprintf(os.Stderr, "error: %s has no validity txs (features.validity false): drop -validity-live\n", cfg.Chain)
			return 2
		}
		if *m1Wait {
			fmt.Printf("chain     %s: no validity txs -> no waiting plans (normal txs only)\n", cfg.Chain)
		}
		*m1Wait, *m1SVR = false, false
	}
	if !cfg.Flashblocks() && *flashblocks {
		fmt.Printf("chain     %s: no Flashblocks -> block-level detection only\n", cfg.Chain)
		*flashblocks = false
	}
	for _, n := range cfg.Notes {
		fmt.Printf("chain     ⚠ %s\n", n)
	}
	if *cpuProf != "" { // C5: profile, don't guess
		f, err := os.Create(*cpuProf)
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			return 1
		}
		pprof.StartCPUProfile(f)
		defer func() { pprof.StopCPUProfile(); f.Close() }()
	}
	if *cachePath == "" {
		*cachePath = filepath.Join("data", "morpho_"+cfg.Chain+"_discovery.json")
	}
	if *aaveCache == "" {
		*aaveCache = filepath.Join("data", "aave_"+cfg.Chain+"_discovery.json")
	}
	need := []string{"multicall3", "morpho_blue"}
	if *useAave {
		need = append(need, "aave_v3_pool", "aave_v3_pool_addresses_provider", "aave_v3_oracle")
	}
	for _, c := range need {
		if _, ok := cfg.Contracts[c]; !ok {
			fmt.Fprintf(os.Stderr, "error: config has no contracts.%s\n", c)
			return 1
		}
	}
	httpURL, err := cfg.RPCURL()
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	token := os.Getenv(cfg.HyperSync.TokenEnv)
	if token == "" {
		fmt.Fprintf(os.Stderr, "error: env %s is not set\n", cfg.HyperSync.TokenEnv)
		return 1
	}
	wsURL, _ := cfg.WSURL()
	rpc2, hookURL := os.Getenv(*rpc2Env), os.Getenv(*hookEnv)
	redact := func(x string) string {
		x = cfg.Redact(x)
		for _, v := range []string{rpc2, hookURL} {
			if len(v) >= 8 {
				x = strings.ReplaceAll(x, v, "***")
			}
		}
		return x
	}
	logf := func(format string, a ...any) { fmt.Fprintln(os.Stderr, redact(fmt.Sprintf(format, a...))) }
	fail := func(what string, err error) int { logf("error: %s: %v", what, err); return 1 }

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM) // SIGTERM = docker stop: still write the report
	defer stop()
	rpc := eth.NewClient(httpURL) // bulk: discovery, snapshot, drift, NET quotes, W2.6 checks
	rpc.MaxRetries = 3
	hot := eth.NewClient(httpURL) // per block: headers, logs, polls, Aave exact check
	hot.MaxRetries, hot.MaxThrottleRetries = 3, 20
	hot.BaseThrottleWait, hot.MaxThrottleWait = 100*time.Millisecond, time.Second
	// 2026-11-13: <CHAIN>_RPC_POOL = more providers (comma-separated, from the env, never printed) that SHARE the load
	// round-robin with the main URL; -rps stays "per provider", so each client gets -rps x (1 + pool size)
	var pool []string
	for _, u := range strings.Split(os.Getenv(strings.ToUpper(cfg.Chain)+"_RPC_POOL"), ",") {
		if u = strings.TrimSpace(u); u != "" && u != httpURL {
			pool = append(pool, u)
		}
	}
	rpc.Pool, hot.Pool = pool, pool
	rpc.PoolOverflow, hot.PoolOverflow = *poolOverflow, *poolOverflow
	if *rpcRPS > 0 { // a free plan's per-second cap: stay under it instead of storming into 429s (2026-11-07)
		per := *rpcRPS * float64(1+len(pool))
		rpc.SetRPS(per)
		hot.SetRPS(per)
		fmt.Printf("rps       each RPC client limited to %.0f requests/s (bulk + hot = %.0f/s; %d provider(s), %.0f/s each; pool %s)\n",
			per, 2*per, 1+len(pool), *rpcRPS, map[bool]string{true: "= overflow (main first)", false: "= round-robin"}[*poolOverflow])
	}
	if rpc2 != "" { // W5.5: never printed (it may hold a key); only its host
		rpc.Fallback, hot.Fallback = []string{rpc2}, []string{rpc2}
		if *hedgeMs > 0 {
			hot.HedgeAfter = time.Duration(*hedgeMs) * time.Millisecond // the hot path only: bulk reads can wait
			fmt.Printf("hedge     X8: hot reads also go to RPC2 after %d ms without an answer\n", *hedgeMs)
		}
		host := rpc2
		if i := strings.Index(host, "://"); i >= 0 {
			host = host[i+3:]
		}
		if i := strings.IndexAny(host, "/?"); i >= 0 {
			host = host[:i]
		}
		fmt.Printf("rpc2      2nd RPC on (%s): throttled / failed calls move there at once (W5.5)\n", host)
	}
	// every endpoint must serve THIS chain: a wrong URL (e.g. a Base RPC2 in HyperEVM's env) would feed the bot
	// another chain's state and every check would look fine (2026-11-02 W5.7 setup trap)
	ids := map[string]string{"rpc (" + cfg.Provider() + ")": httpURL, "rpc2": rpc2, "RANGE_RPC_URL": os.Getenv("RANGE_RPC_URL")}
	for i, u := range pool { // every pool member too: a wrong chain there would poison a share of all reads
		ids[fmt.Sprintf("pool #%d", i+1)] = u
	}
	cwarn, cerr := checkChainIDs(ctx, cfg.ChainID, ids)
	for _, x := range cwarn {
		logf("warning: %s", x)
	}
	if cerr != nil {
		return fail("chain id", cerr)
	}
	fmt.Printf("rpc       %s · chain id %d checked\n", cfg.Provider(), cfg.ChainID)
	mo := newMon(hookURL, func(s string) { fmt.Println(redact(s)) })
	mo.missMinUSD = *missMin
	mo.rpcStats("bulk", rpc)
	mo.rpcStats("hot", hot)
	morphoAddr, mc := cfg.Addr("morpho_blue"), cfg.Addr("multicall3")
	poolAddr, aaveOracle := "", ""
	if *useAave {
		poolAddr, aaveOracle = cfg.Addr("aave_v3_pool"), strings.ToLower(cfg.Addr("aave_v3_oracle"))
	}

	// ---- 1. discover + snapshot positions at T (same as `positions`)
	hs := hypersync.New(cfg.HyperSync.URL, token)
	var snap chain.Header
	var disc *morphosync.Discovery
	var pairs []morpho.PosKey
	var aaveUsers []aave.Addr
	// pos-cache: positions saved by the last run + only what changed since (poscache.go); the full snapshot
	// when there is no file or it cannot be proven
	mPosPath := filepath.Join("data", "morpho_"+cfg.Chain+"_positions.json")
	aPosPath := filepath.Join("data", "aave_"+cfg.Chain+"_positions.json")
	var cachedAt uint64 // the newest block a position cache is at (0 = none): the snapshot block must not be before it
	if *posCache {
		cachedAt = posCacheBlock(mPosPath)
		if *useAave {
			cachedAt = max(cachedAt, posCacheBlock(aPosPath))
		}
	}
	heights := func(c context.Context) (uint64, uint64, error) {
		// 2026-11-18 HyperEVM public RPC: "latest" answered -32603 "invalid block height" once (a load-balanced
		// node a moment behind) and the start failed (eth.IsNodeLag skips messages with "invalid", so no class
		// check here: reading the head is safe to repeat). Retry a few times before giving up.
		var head chain.Header
		var err error
		for try := 0; try < 6; try++ {
			if head, err = chain.HeaderBy(c, rpc, "eth_getBlockByNumber", "latest"); err == nil { // a read: safe to repeat on any error
				break
			}
			logf("rpc head: %v (node glitch, retry %d/5 in 3 s)", err, try+1)
			select {
			case <-c.Done():
				return 0, 0, c.Err()
			case <-time.After(3 * time.Second):
			}
		}
		if err != nil {
			return 0, 0, fmt.Errorf("rpc head: %w", err)
		}
		hsH, _, err := hsHeight(c, cfg.HyperSync.URL, token)
		if err != nil {
			return 0, 0, fmt.Errorf("hypersync height: %w", err)
		}
		return head.Number, hsH, nil
	}
	for pass := 1; ; pass++ {
		snapN, err := snapBlock(ctx, heights, cachedAt, time.Minute, 2*time.Second, logf)
		if err != nil {
			return fail("snapshot block", err)
		}
		if snap, err = chain.HeaderBy(ctx, rpc, "eth_getBlockByNumber", eth.Qty(snapN)); err != nil {
			return fail("snapshot header", err)
		}
		t0 := time.Now()
		if disc, pairs, err = discover(ctx, cfg.ChainID, rpc, hs, morphoAddr, *cachePath, snapN, logf); err != nil {
			return fail("discover morpho", err)
		}
		if *useAave {
			if aaveUsers, err = discoverAave(ctx, cfg.ChainID, rpc, hs, poolAddr, *aaveCache, snapN, logf); err != nil {
				return fail("discover aave", err)
			}
		}
		if time.Since(t0) < time.Minute || pass == 3 {
			break
		}
	}
	fmt.Printf("snapshot  block %d (%s)\n", snap.Number, snap.Hash[:10])

	logs := &blockLogs{hot: hot, logf: logf, WholeBlock: !*logsByAddr}
	msy := &morphosync.Syncer{S: morpho.NewState(), RPC: rpc, Morpho: morphoAddr, Multicall: mc, Batch: *batch, Parallel: 4,
		Logs: func(c context.Context, hash string) ([]eth.Log, error) { return logs.of(c, hash, morphoAddr) }}
	logs.addrs = append(logs.addrs, func() []string { return []string{morphoAddr} })
	posSrc := posCacheSource(rpc, hs, func() uint64 { return hs.ScannedTo }, posCacheChunk, logf)
	t0 := time.Now()
	if *posCache {
		ri, err := msy.Restore(ctx, mPosPath, morphosync.ResumeOpts{ChainID: cfg.ChainID, CreateLogs: disc.CreateLogs,
			Pairs: pairs, At: snap, Src: posSrc, Sample: *posSample}, nil)
		if err != nil {
			return fail("snapshot morpho", err)
		}
		fmt.Println(redact("pos-cache morpho: " + morphoRestoreText(ri, len(pairs), mPosPath)))
	} else if err := msy.Snapshot(ctx, disc.CreateLogs, pairs, snap.Hash, nil); err != nil {
		return fail("snapshot morpho", err)
	}
	mb, mc0 := countPositions(msy.S)
	fmt.Printf("morpho    %d markets, %d borrowers, %d collateral-only  [%s, EXACT at block %d]\n",
		len(msy.S.Markets), mb, mc0, time.Since(t0).Round(time.Second), snap.Number)
	var as *aavesync.Syncer
	if *useAave {
		as = &aavesync.Syncer{S: aave.NewState(), RPC: rpc, Hot: hot, Pool: poolAddr,
			Provider: cfg.Addr("aave_v3_pool_addresses_provider"), Multicall: mc, Batch: *batch, Parallel: 4, Logf: logf}
		as.Logs = func(c context.Context, hash string) ([]eth.Log, error) { return logs.of(c, hash, as.Addresses()...) }
		logs.addrs = append(logs.addrs, as.Addresses, func() []string { return []string{aaveOracle} })
		t0 := time.Now()
		var sums []aavesync.SumMismatch
		if *posCache {
			var ri aavesync.RestoreInfo
			ri, sums, err = as.Restore(ctx, aPosPath, aavesync.ResumeOpts{ChainID: cfg.ChainID, Candidates: aaveUsers,
				At: snap, Src: posSrc, Sample: *posSample}, nil)
			if err == nil {
				fmt.Println(redact("pos-cache aave: " + aaveRestoreText(ri, sums, len(aaveUsers), aPosPath)))
			}
		} else {
			sums, err = as.Snapshot(ctx, aaveUsers, snap.Hash, nil)
		}
		if err != nil {
			return fail("snapshot aave", err)
		}
		b, c := countAave(as.S)
		fmt.Printf("aave      %d reserves, %d borrowers, %d collateral-only  [%s, EXACT at block %d]\n",
			len(as.S.Reserves), b, c, time.Since(t0).Round(time.Second), snap.Number)
		if len(sums) > 0 {
			printSums("snapshot", snap.Number, len(as.S.Reserves), sums)
		}
	}

	// ---- 2. oracle prices at T
	var refs []oraclesync.MarketRef
	for id, m := range msy.S.Markets {
		if !m.TotalBorrowAssets.IsZero() {
			refs = append(refs, oraclesync.MarketRef{ID: id, Oracle: oracle.Addr(m.Params.Oracle)})
		}
	}
	osy := &oraclesync.Syncer{S: oracle.NewState(), RPC: rpc, Hot: hot, Multicall: mc, Batch: 200, Parallel: 4, Logf: logf}
	if *useAave {
		for _, id := range as.S.IDs() {
			osy.AaveAssets = append(osy.AaveAssets, oracle.Addr(as.S.ReserveByID(id).Asset))
		}
		osy.AaveOracle = aaveOracle
	}
	t0 = time.Now()
	rep, err := osy.Load(ctx, refs, snap.Hash)
	if err != nil {
		return fail("load oracles", err)
	}
	fmt.Printf("oracles   %d oracles for %d markets with debt: %d formula (%d event feeds), %d polled, %d revert  [%s, EXACT at block %d]\n",
		rep.Oracles, len(refs), rep.ChainlinkV2, rep.EventFeeds, rep.Polled, rep.Reverting, time.Since(t0).Round(time.Second), snap.Number)
	svrPath := filepath.Join("data", "svr_feeds_"+cfg.Chain+".json")
	svrFeeds, err := loadSVRFeeds(filepath.Join("config", cfg.Chain+"_svr_feeds.json"), svrPath)
	if err != nil {
		return fail("SVR feed list", err)
	}
	nSVR := 0
	for _, a := range svrFeeds { // known SVR feeds: polled from the first block (no stale price until one is seen)
		nSVR += osy.PollFeedsOf(a)
	}
	fmt.Printf("svr feeds %d known Chainlink SVR aggregators -> %d of our feeds polled from the start (%s + %s)\n",
		len(svrFeeds), nSVR, filepath.Join("config", cfg.Chain+"_svr_feeds.json"), svrPath)
	logs.addrs = append(logs.addrs, osy.S.Aggregators)
	// AUDIT 2026-11-24: the SVR aggregators left the list above (polled), so the classifier never saw their
	// SecondaryRoundIdUpdated and every auction liquidation looked UNEXPLAINED. Their logs ride on the same call
	// (-range-whole: filtered here, 0 extra RPC; else 12 more addresses in one filter)
	svrAddrs := make([]string, len(svrFeeds))
	for i, a := range svrFeeds {
		svrAddrs[i] = a.String()
	}
	logs.addrs = append(logs.addrs, func() []string { return svrAddrs })
	var svrLeft *svrLeftState
	if *m1SVR && *m1Wait {
		if *svrProvenPath == "" {
			*svrProvenPath = filepath.Join("config", cfg.Chain+"_svr_slot_proven.json")
		}
		allow, src, err := loadSVRProven(*svrProvenPath)
		if err != nil {
			return fail("-m1-svr-leftovers allowlist", err)
		}
		if *svrMax <= 0 {
			*svrMax = *m1WaitMax
		}
		svrLeft = newSVRLeftState(allow, *svrMax)
		svrLeft.skipTop = max(*svrSkip, 0)
		logs.addrs = append(logs.addrs, svrLeft.addrs) // their primary rounds + secondary writes
		fmt.Printf("svr left  W6.6 ON: %d proven SVR aggregators (%s, %s)\n", len(allow), *svrProvenPath, src)
	}
	osy.Logs = func(c context.Context, hash string) ([]eth.Log, error) {
		aggs := osy.S.Aggregators()
		if len(aggs) == 0 {
			return nil, nil
		}
		return logs.of(c, hash, aggs...)
	}

	// ---- 3. borrow rates, eModes, token names
	seeded, rateFail, views := seedRates(ctx, osy.Read, msy.S, snap.Hash)
	fmt.Printf("rates     %d markets: borrow rate from IRM borrowRateView (EXACT at block %d), %d without (interest = 0 until their next AccrueInterest)\n",
		seeded, snap.Number, rateFail)
	rates := &liq.Rates{At: readRateAtTarget(ctx, osy.Read, msy.S, snap.Hash)}
	var proof map[morpho.Addr]liq.IRMProof
	rates.Exact, proof = liq.ProveIRM(msy.S, rates.At, views, snap.Timestamp)
	fmt.Printf("irm       %s\n", irmLine(rates.Exact, proof, len(views)))
	logs.addrs = append(logs.addrs, func() []string { return irmAddrs(rates.Exact) })
	emodes := map[uint8]liq.EMode{}
	if *useAave {
		emodes = readEModes(ctx, osy.Read, poolAddr, as.S, snap.Hash)
		fmt.Printf("emode     %d eMode categories used by borrowers, %d read (v3.2+ getters)\n", countEModes(as.S), len(emodes))
	}
	meta := map[oracle.Addr]tokenMeta{}
	var toks []oracle.Addr
	for _, r := range refs {
		m := msy.S.Markets[r.ID]
		toks = append(toks, oracle.Addr(m.Params.CollateralToken), oracle.Addr(m.Params.LoanToken))
	}
	if *useAave {
		toks = append(toks, osy.AaveAssets...)
	}
	if err := readMeta(ctx, osy.Read, toks, snap.Hash, meta); err != nil {
		return fail("token metadata", err)
	}

	llama := map[oracle.Addr]pricecheck.Price{}
	llc := pricecheck.New(cfg.Chain)
	llamaTokens := append(append([]oracle.Addr{}, toks...), oracle.Addr(mustAddr(cfg.Addr("weth"))))
	fetchLlama := func(c context.Context) (map[oracle.Addr]pricecheck.Price, error) {
		ts := make([]pricecheck.Addr, len(llamaTokens))
		for i, t := range llamaTokens {
			ts[i] = pricecheck.Addr(t)
		}
		c, cancel := context.WithTimeout(c, 30*time.Second)
		defer cancel()
		ps, err := llc.Current(c, ts)
		out := map[oracle.Addr]pricecheck.Price{}
		for a, p := range ps {
			out[oracle.Addr(a)] = p
		}
		return out, err
	}
	if llama, err = fetchLlama(ctx); err != nil {
		logf("      DefiLlama prices: %v (markets stay UNVERIFIED until the next refresh)", err)
	}

	idx := liq.NewIndex()
	idx.Rebuild(msy.S)
	fmt.Printf("index     %d borrowers sorted by borrowShares/collateral in %d markets (W2.2)\n", idx.Len(), len(msy.S.Markets))

	// ---- 4. output + NET worker
	stamp := time.Now().UTC().Format("20060102-1504")
	out, err := newAsyncOut(*outDir, stamp, map[string][]string{
		"hits":         {"proto", "event", "block", "ts", "seen_ms", "key", "pair", "hf", "debt", "seize", "repay", "gross_loan_units", "gross_usd"},
		"net":          {"key", "block", "pair", "best_bps", "seized", "repaid", "out", "net_usd_best", "net_usd_full", "route"},
		"liquidations": {"proto", "block", "tx", "key", "pair", "class", "lead_blocks", "lead_ms", "repaid", "seized", "caller"},
		"alerts":       {"kind", "block", "what"},
		"decisions":    {"module", "block", "key", "action", "net_cents", "size_cents", "gas_cents", "ms"},
		"races":        {"block", "tx", "key", "class", "race", "our_first_block", "waiting", "our_last_action", "our_net_cents", "our_tip_wei", "gross_usd"},
		"winners":      {"tx", "block", "gas_used", "liqs", "gas_per_liq", "prio_wei"},
		"waits":        {"block", "key", "gap", "sigma", "cex_move", "eff_gap"},
	})
	if err != nil {
		return fail("output", err)
	}
	mo.print = func(x string) { out.Printf("%s\n", redact(x)) } // alerts go to the run's log too
	// dashboard (2026-11-13): /dash, /events, /state on the metrics server; read-only, fed by the printed lines
	auc := newAuctionStats(filepath.Join("data", "auction_markets_"+cfg.Chain+".json")) // survives a restart
	var mwFn func(morpho.ID) (float64, bool)
	dsh := &dash{hub: newHub(2000), mon: mo, rpc: rpc, usdc: cfg.Contracts["usdc"].Address, started: time.Now(), ledger: pnlPath(cfg.Chain),
		clients: []namedClient{{"main", rpc}, {"hot", hot}}}
	out.Tap = func(s string) {
		for _, l := range strings.Split(strings.TrimRight(s, "\n"), "\n") {
			if l != "" {
				dsh.hub.push(l)
				dsh.count(l)
			}
		}
	}
	mo.routes = dsh.handlers
	// the worker gets its own context: it is stopped (and waited for) before
	// the output closes, so a quote in flight never writes to a closed output
	wctx, stopWorker := context.WithCancel(ctx)
	defer stopWorker()
	pools := &dexquote.PoolRouter{RPC: rpc, Multicall: mc} // pools via each quoter's factory(), cached for the run
	var book *clmm.Book
	var bq *dexquote.BookQuoter
	var local dexquote.LocalQuoter // stays a nil interface when off
	if *localDex {
		book = &clmm.Book{RPC: rpc, Multicall: mc, Span: 3, Async: func(f func()) { go f() }} // reloads never block the loop
		book.Logs = func(c context.Context, hash string, addrs []string) ([]eth.Log, error) {
			return logs.of(c, hash, addrs...)
		}
		logs.addrs = append(logs.addrs, book.Pools) // the pools ride on the one getLogs per block: 0 extra calls
		book.Start(snap)
		bq = &dexquote.BookQuoter{Book: book, Pools: pools, AllowNewer: true}
		local = bq
		fmt.Println("local dex X5: ON · V3 / Slipstream sale quotes from the pool book (loaded on first use), quoter contracts as fallback")
	}
	var nw *netWorker
	if v, err := dexquote.BaseVenues(cfg.Addr); err == nil && cfg.Addr("weth") != "" && cfg.Addr("usdc") != "" {
		weth, _ := dexquote.ParseAddr(cfg.Addr("weth"))
		usdc, _ := dexquote.ParseAddr(cfg.Addr("usdc"))
		nw = &netWorker{q: &dexquote.Quoter{RPC: rpc, Multicall: mc, Venues: v, Mids: []dexquote.Addr{weth, usdc}, Chunk: 40, Keep: 3, Local: local},
			rpc: rpc, mc: mc, gasOracle: cfg.Addr("op_gas_price_oracle"), gasUsed: *gasUsed, txBytes: *txBytes, out: out,
			ch: make(chan netJob, 64), stopped: make(chan struct{})}
		go nw.run(wctx)
		fmt.Printf("net       DEX quotes on %d venues (R1 set), sizes 100/75/50/25/10%%, gas = %d gas (ASSUMED) x base fee + L1 fee for %d bytes\n",
			len(v), *gasUsed, *txBytes)
	} else {
		fmt.Printf("net       OFF: config has no DEX quoter addresses (%v)\n", err)
	}

	var mod *modRunner
	var dailyWallets []wallet
	var m1Client *eth.Client // M1's own client (nil = no module): counted in the RPC usage report
	var livePx *livePrices   // live only: prices for the receipt watcher
	if *liveFlag && !strings.Contains(*modules, "m1") {
		return fail("live", errors.New("-live needs -modules m1"))
	}
	if strings.Contains(*modules, "m1") {
		if *modulesCfg == "" {
			*modulesCfg = filepath.Join("config", cfg.Chain+"_modules.json")
		}
		mc1, src, err := m1Config(*modulesCfg, set, strategy.ModuleConfig{Enabled: true, MinNetUSD: *m1MinNet, MaxSizeUSD: *m1MaxSize,
			MaxGasDayUSD: *m1MaxGasDay, MaxLossDayUSD: *m1MaxLossDay, MaxReverts: *m1MaxReverts, SlipBps: *m1Slip, GasPerExtraLiq: *m1PerLiq}, *liveFlag)
		if err != nil {
			return fail("module limits", err)
		}
		v, err := dexquote.BaseVenues(cfg.Addr)
		if err != nil || cfg.Addr("weth") == "" || cfg.Addr("usdc") == "" {
			return fail("-modules m1 needs the DEX quoter addresses in the config", err)
		}
		weth, _ := dexquote.ParseAddr(cfg.Addr("weth"))
		usdc, _ := dexquote.ParseAddr(cfg.Addr("usdc"))
		// M1 prices plans against a deadline: its own client = the bulk client's -rps budget (shared limiter, not one
		// call more) but its own throttle pause and short waits like `hot`. E5 2026-11-10: a 429 on any bulk call
		// (drift check, NET quote, receipt) paused the shared client 1-30 s and 345 quotes hit their deadline.
		m1rpc := rpc.Sibling()
		m1rpc.MaxRetries, m1rpc.MaxThrottleRetries = 2, 20
		m1rpc.BaseThrottleWait, m1rpc.MaxThrottleWait = 100*time.Millisecond, time.Second
		// census 2026-11-14 (1,462 quote timeouts): the shared -rps queue was first come first served, so M1 waited
		// behind every queued drift-check / NET-quote call. Urgent = the next free slot (same budget)
		m1rpc.Urgent = true
		mo.rpcStats("m1", m1rpc)
		m1Client = m1rpc
		g := m1Gas{rpc: m1rpc, mc: mc, gasOracle: cfg.Addr("op_gas_price_oracle"), gasUsed: *gasUsed, txBytes: *txBytes,
			perLiq: mc1.GasPerExtraLiq, perLiqTx: 96, l1: &l1FeeCache{}}
		// NO g.observed here (AUDIT R-GAS 2026-11-10): the winners' per-liquidation gas (wave night p50 165k, they
		// batch ~27 per tx) is THEIR cost, not ours. Pricing our plans with it made the tip ~4x cheaper than what our
		// tx really pays (tip/gas x OUR gasUsed): a "win" could lose money, and the tx-gas / loss gates saw ~$5
		// instead of ~$25. The NET worker's shadow report may still use it; M1 prices OUR gas
		var liquidator morpho.Addr
		if a := cfg.Addr("liquidator"); a != "" {
			liquidator = mustAddr(a)
		}
		normalBid := bid.Rule{ShareBps: mc1.BidShareBps, FloorWei: uint64(math.Round(mc1.BidFloorGwei * 1e9)), CapWei: uint64(math.Round(mc1.BidCapGwei * 1e9))}
		waitBid := bid.Rule{}
		if mc1.BidWaitingShareBps > 0 { // same floor / cap, its own share
			waitBid = normalBid
			waitBid.ShareBps = mc1.BidWaitingShareBps
		}
		var loanOK func(context.Context, morpho.Addr) (bool, error)
		if liquidator != (morpho.Addr{}) { // AUDIT A1-1: only loan tokens the OWNER approved for Morpho
			lg := &loanGate{rpc: m1rpc, liquidator: liquidator, morpho: mustAddr(morphoAddr)} // M1's client: a 3 s read must not sit behind bulk work
			loanOK = func(c context.Context, loan morpho.Addr) (bool, error) { return lg.Check(c, loan) }
			// 2026-11-14: read USDC + WETH once at start (an ok answer is kept for the run), so a later RPC hiccup
			// can never make those markets look "not approved" in the middle of a race
			var warm []string
			for _, name := range []string{"usdc", "weth"} {
				a := cfg.Addr(name)
				if a == "" {
					continue
				}
				ok, err := false, error(nil)
				for try := 0; try < 4 && !ok; try++ {
					if try > 0 {
						time.Sleep(2 * time.Second)
					}
					ok, err = lg.Check(ctx, mustAddr(a))
				}
				warm = append(warm, fmt.Sprintf("%s %s", strings.ToUpper(name), map[bool]string{true: "approved", false: fmt.Sprintf("NOT approved / unreadable (%v)", err)}[ok]))
			}
			fmt.Printf("loan gate %s (Morpho may pull them from the Liquidator)\n", strings.Join(warm, " · "))
		}
		if *m1Now {
			mode := "DRY-RUN (decisions only)"
			switch {
			case *liveFlag && *validityLive && *nowLaneKeys != "":
				mode = "LIVE on its own lanes (-now-lane-keys)"
			case *liveFlag:
				mode = "NOT SENT (live bot without -now-lane-keys: each plan is built, priced and logged, then refused by the router = the RULE 4 dry run)"
			}
			fmt.Printf("now       -m1-now-validity ON, %s: SVR-priced NOW hits -> one validity tx per borrower, guarded by the position word, bound 2 s, deadline 20 s, normal bid (results/76 §4; proven on Base Sepolia only)\n", mode)
		}
		winP, winNote, err := winPFrom(*winPaths)
		if err != nil {
			return fail("-m1-winp", err)
		}
		fmt.Println("winp      " + winNote)
		if *aucWeight {
			mwFn = auc.weight
		}
		m1 := liquidation.New(liquidation.Config{MarketWeight: mwFn, Liquidator: liquidator, MinGrossUSD: *minGross, GasFirst: *gasUsed, GasBase: *gasBase, SlipBps: mc1.SlipBps, WinP: winP, LoanOK: loanOK,
			GasPerExtra: mc1.GasPerExtraLiq, Bid: normalBid, BidWaiting: waitBid, BidLevels: mc1.BidWaitingLevelsBps, LaneModel: *laneModel,
			WaitBatch: *waitBatch, MaxSizeCents: mc1.Limits().MaxSizeCents, // X10b: size to the cap instead of being refused above it
			NowValidity: *m1Now, Morpho: strings.ToLower(morphoAddr)},
			nil, m1Quoter{q: &dexquote.Quoter{RPC: m1rpc, Multicall: mc, Venues: v, Mids: []dexquote.Addr{weth, usdc}, Chunk: 40, Keep: 3, Local: local}},
			g, pools) // W5.1d: pools via each quoter's factory()
		var snd strategy.Sender
		if *liveFlag {
			lp, err := setupLive(ctx, liveSetup{cfg: cfg, mc1: mc1, confirm: *confirmLive, botKey: *botKey, pwEnv: *botPwEnv, laneKeys: *laneKeys,
				validityLive: *validityLive, nowLive: *m1Now && *validityLive && *nowLaneKeys != "", nowLaneKeys: *nowLaneKeys, seqURL: *seqURL, rpc2: rpc2, hot: hot, rpc: rpc, urgent: m1rpc, minGasETH: *minGas, logf: logf,
				laneGas: m1.LaneGasLimit(), gasFirst: m1.LaneGasLimit() * 2 / 3, gasPerExtra: mc1.GasPerExtraLiq, tipCapWei: max(normalBid.CapWei, waitBid.CapWei),
				print: func(s string) { out.Printf("%s\n", s) }}, wctx)
			if err != nil {
				return fail("live", err)
			}
			snd, livePx = lp.router, lp.prices
			dailyWallets = lp.wallets
			dsh.live, dsh.wallets, dsh.lanes, dsh.laneCount = true, lp.wallets, lp.waiting, lp.laneCount
			if lp.vs != nil {
				dsh.queued = lp.vs.Queued
			}
			if lp.vs != nil && lp.watchAddr != "" {
				dsh.laneNeed = lp.watchETH
			}
			*botAddr, *minGas = lp.watchAddr, lp.watchETH // LOW_GAS watches the wallet that pays (A4-4: lane 1 when validity is live)
		}
		r := strategy.NewRunner(snd, nil, func(m, msg string) { mo.n.Alert(m, msg) })
		r.PlanTimeout = 20 * time.Second // each plan its own 20 s (was: one 20 s for a whole event of up to -m1-wait-max plans)
		if err := r.Add(m1, mc1.Limits()); err != nil {
			return fail("modules", err)
		}
		m1.SetCooling(func(g string) bool { _, c := r.Cooling(liquidation.Name, g); return c }) // O5, before the first event
		if s, ok := snd.(startOnFirstUse); ok {
			s.start(r.Record, r.MayResend) // live: receipts -> Runner.Record (kill switch + day limits on REAL results)
		}
		r.StatePath = filepath.Join("data", "modules_state_"+cfg.Chain+".json") // a kill survives a restart (W5.3)
		if err := r.LoadState(r.StatePath); err != nil {
			return fail("module state", err)
		}
		if st := r.Stats()[liquidation.Name]; st.Killed {
			fmt.Printf("modules   ⚠ M1 is KILLED since an earlier run (%s): it stays off until reset\n", st.KillReason)
		}
		dsh.stats = func() strategy.Stats { return r.Stats()[liquidation.Name] }
		dsh.limits = moneyView{LossDay: mc1.MaxLossDayUSD, GasDay: mc1.MaxGasDayUSD, StopAt: -25, CapGwei: mc1.BidCapGwei, Floor: mc1.BidFloorGwei, MinNet: mc1.MinNetUSD}
		mod = &modRunner{r: r, ch: make(chan strategy.Event, 64), out: out, stopped: make(chan struct{}), actions: map[string]int{}, mon: mo, live: *liveFlag,
			eventTimeout: time.Minute, staleAfter: time.Minute} // ASSUMED 60 s: 3 full plan deadlines per event; older events are handed again, not priced
		go mod.run(wctx)
		if *liveFlag { // daily Discord report (read-only)
			go mo.daily(ctx, rpc, dailyWallets, cfg.Contracts["usdc"].Address, func() strategy.Stats { return r.Stats()[liquidation.Name] })
		}
		waitShare := normalBid.ShareBps
		if waitBid.ShareBps > 0 {
			waitShare = waitBid.ShareBps
		}
		if *laneModel != "closeness" && *laneModel != "first-passage" {
			return fail("-m1-lane-model", fmt.Errorf("%q: use closeness or first-passage", *laneModel))
		}
		if len(mc1.BidWaitingLevelsBps) > 1 {
			fmt.Printf("modules   X2 bid experiment ON: waiting plans bid %v bps of NET, level = FNV-1a(borrower) mod %d (keep this list fixed while it runs)\n",
				mc1.BidWaitingLevelsBps, len(mc1.BidWaitingLevelsBps))
		}
		fmt.Println(m1ModulesLine(*liveFlag, mc1, normalBid.ShareBps, waitShare, src))
	}

	d := &detector{auction: auc, book: book, bq: bq, livePx: livePx, mon: mo, cfg: cfg, rpc: rpc, hot: hot, mc: mc, ms: msy, as: as, osy: osy, idx: idx, meta: meta, emodes: emodes, mod: mod,
		pool: poolAddr, aaveOracle: aaveOracle, morphoAddr: strings.ToLower(morphoAddr), out: out, logs: logs, nw: nw, netMin: *netMin,
		svrFeeds: svrFeeds, svrPath: svrPath, nowValidity: *m1Now, nowAll: *m1NowAll,
		mTr: liq.NewTracker[morpho.PosKey, liq.MorphoHit](*keep), aTr: liq.NewTracker[aave.Addr, aaveHit](*keep),
		quiet: *quiet, classes: map[string]int{}, aaveCls: make(chan aaveClass, 64),
		llama: llama, llamaCh: make(chan map[oracle.Addr]pricecheck.Price, 1), stuck: map[morpho.PosKey]bool{},
		aStuck: map[aave.Addr]bool{}, minGross: *minGross,
		kindCh: make(chan [2]string, 256), kindSeen: map[string]bool{}, kinds: map[string]int{}, svrAlerted: map[string]bool{},
		gasCh: make(chan winnerInfo, 64), rateCh: make(chan rateRefresh, 1), aaveProofCh: make(chan aaveProof, 1), rates: rates}
	osy.HotOracle, osy.ColdEvery = d.isHot, *coldEvery
	dsh.sym = d.dashSym
	d.dsh = dsh
	for _, a := range svrFeeds { // already known: no new RULE alert for them
		d.svrAlerted[strings.ToLower(a.String())] = true
	}
	if as != nil {
		v, why := aaveSelfTest(ctx, d, snap.Hash, snap.Timestamp, 300)
		d.aaveMath = v
		fmt.Printf("aave math %s -> stage 2 = %s\n", why, map[bool]string{true: "LOCAL exact (no RPC)", false: "getUserAccountData eth_call"}[v != liq.AaveNone])
	}
	nOK, nBad, reasons := 0, 0, map[string]int{}
	for _, r := range refs {
		if v := d.verdict(r.ID, msy.S.Markets[r.ID]); v.OK {
			nOK++
		} else {
			nBad++
			why := v.Reason
			if i := strings.Index(why, " ("); i > 0 && strings.Contains(why, "off") {
				why = "oracle price far from DefiLlama"
			}
			reasons[why]++
		}
	}
	fmt.Printf("prices    %d tokens on DefiLlama · markets with debt: %d verified (oracle within 25%%), %d UNVERIFIED %v (hits there are not shown, no NET)\n",
		len(llama), nOK, nBad, reasons)
	go func() { // B1: refresh the DefiLlama check in the background
		t := time.NewTicker(*llamaEvery)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if ps, err := fetchLlama(ctx); err == nil && len(ps) > 0 {
					select {
					case d.llamaCh <- ps:
					default:
					}
				}
			}
		}
	}()

	// ---- 5. follow live
	if *dur > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *dur)
		defer cancel()
	}
	d.ctx = ctx
	const keepBlocks = 4096
	tracker := chain.NewTracker(keepBlocks, func(c context.Context, hash string) (chain.Header, error) {
		c, cancel := context.WithTimeout(c, 3*time.Second)
		defer cancel()
		return chain.HeaderBy(c, hot, "eth_getBlockByHash", hash)
	})
	tracker.FetchByNumber = func(c context.Context, n uint64) (chain.Header, error) { // a gap (slow start-up): by number, 4 at a time
		c, cancel := context.WithTimeout(c, 5*time.Second)
		defer cancel()
		return chain.HeaderBy(c, hot, "eth_getBlockByNumber", eth.Qty(n))
	}
	var rst rangeStats
	rangeOn := *rangeBlocks > 0
	rangeReorgs := 0
	// 2026-11-08 Oracle: 157 "context deadline exceeded" in ~40 min live on the shared hot client (its 8/s queue
	// + 429 pauses are shared with price polls and Aave checks). The range call gets its OWN client: own queue,
	// a 429 or a slow node fails at once (no pause, no RPC2: mainnet.base.org refuses getLogs, OBSERVED
	// "request limit reached"), and rangeFollow retries once right away (dRPC: likely another node).
	rangeURL := hot.URL
	if u := os.Getenv("RANGE_RPC_URL"); u != "" { // 2026-11-08: a 2nd free key only for range following (never printed)
		rangeURL = u
	}
	rangeC := eth.NewClient(rangeURL)
	rangeC.MaxRetries, rangeC.MaxThrottleRetries = 0, 0
	rangeC.SetRPS(4)
	byClient := func(cl *eth.Client) getLogsRange {
		return func(c context.Context, from, to uint64, addrs []string) ([]eth.Log, error) {
			return cl.GetLogs(c, eth.LogFilter{FromBlock: from, ToBlock: to, Addresses: addrs})
		}
	}
	var rangeHead atomic.Uint64 // newest polled head, for splitGetter
	getRange := byClient(rangeC)
	if rangeURL != hot.URL || *rangeWhole {
		// 2026-11-08: Chainstack free serves only the last ~128 blocks (~25 s of Base) and refused every catch-up
		// range as "Archive ... not available on your current plan" (1,154 times in 1 h, OBSERVED). Recent ranges
		// -> RANGE_RPC_URL; older ones (catch-up, after a stall) or an archive refusal -> dRPC with our addresses.
		rangeD := eth.NewClient(hot.URL)
		rangeD.MaxRetries, rangeD.MaxThrottleRetries = 0, 0
		rangeD.SetRPS(4)
		getRange = splitGetter(byClient(rangeC), byClient(rangeD), *rangeWhole, rangeHead.Load, 100, &rst)
	}
	if rangeOn {
		fmt.Printf("range     ON: the blocks between two head polls come from ONE eth_getLogs with our addresses (<= %d blocks per call) + %d beacon addresses, no header per block · provider %s%s\n",
			*rangeBlocks, len(rangeBeacons[cfg.ChainID]), hostOf(rangeURL), map[bool]string{true: " (RANGE_RPC_URL: its own key)", false: " (same key as the rest)"}[rangeURL != hot.URL]+map[bool]string{true: " · whole blocks, filtered locally", false: ""}[*rangeWhole])
	}
	tracker.Add(ctx, snap)
	headCh := make(chan chain.Header, 256)
	var wsSeen atomic.Int64
	wsOut, wsQuiet := headCh, max(3*time.Second, 2**pollEvery)
	if wsURL != "" && *wsFirst {
		wsRaw := make(chan chain.Header, 256)
		wsOut = wsRaw
		go chain.Pace(ctx, wsRaw, headCh, *pollEvery, &wsSeen)
		fmt.Printf("ws first  heads pushed by %s, paced to one per %s; the HTTP head poll only runs while it is quiet > %s\n", hostOf(wsURL), *pollEvery, wsQuiet)
	}
	ws := &chain.WSHeads{URL: wsURL, Out: wsOut, Stale: 30 * time.Second, Logf: logf}
	go ws.Run(ctx)
	// 2026-11-08: the head poll had the BULK client (DEX quotes, drift checks, W2.6): one 429 there pauses that
	// client for up to 30 s, every 2 s head poll then times out -> no new head -> NO_BLOCK. Own client now: own
	// queue, a 429 fails at once (no pause), the next poll comes 1-2 s later anyway.
	pollC := eth.NewClient(httpURL)
	pollC.MaxRetries, pollC.MaxThrottleRetries = 0, 0
	pollC.SetRPS(2)
	// 2026-11-08 Oracle: 1,568 head polls refused by dRPC free (429) in ~1 h -> 21 NO_BLOCK pauses. A refused poll
	// now moves at once to RPC2 (mainnet.base.org), then RANGE_RPC_URL: only the refused ones, so ~no extra calls.
	for _, u := range []string{rpc2, rangeURL} {
		if u != "" && u != httpURL {
			pollC.Fallback = append(pollC.Fallback, u)
		}
	}
	go chain.PollUnless(ctx, pollC, *pollEvery, headCh, logf, func() bool { return wsURL != "" && *wsFirst && !chain.Quiet(&wsSeen, wsQuiet) })
	var fbCh chan chain.PendingLog // nil = off: that select case never fires
	var specCh chan chain.PendingLog
	if *specDex && book != nil && *flashblocks && wsURL != "" {
		specCh = make(chan chain.PendingLog, 4096)
		spl := &chain.WSPendingLogs{URL: wsURL, Topics: [][]string{{clmm.TopicSwap, clmm.TopicMint, clmm.TopicBurn}},
			Addresses: book.Pools, Out: specCh, Stale: 5 * time.Minute, Logf: logf}
		go spl.Run(ctx)
		d.spec = map[string]bool{}
		fmt.Println("spec dex  X9: pending Swap/Mint/Burn of the book's pools -> sales quoted at the pending block")
	}
	if *flashblocks && wsURL != "" {
		d.fb = newEarly(wsURL, logf)
		fbCh = d.fb.ch
		go d.fb.pl.Run(ctx)
		fmt.Println("flashblks pendingLogs (AnswerUpdated) on: price updates are previewed ~200 ms before the block is sealed (W5.1c)")
	}
	if mod != nil && *m1Wait {
		d.svr = svrLeft
		if svrLeft != nil {
			fmt.Println("svr left  leftover plans park on slot13[80..111] == the primary round + the position word (same bid rule, caps, lane clamp)")
		}
		d.wait = newWaitState(*m1Near, *m1WaitMax, *m1WaitEvery) // per scan (ASSUMED: each plan costs ~3 RPC calls)
		mod.retry = d.wait.retry                                 // a plan lost to an RPC failure is handed again after a short pause
		aggs := eventAggs(osy.Markets)
		go d.wait.findSlots(ctx, rpc, aggs)
		fmt.Printf("waiting   M1 plans for positions within %.1f%% of liquidation on %d Chainlink event feeds (SVR feeds excluded); slots proven in the background (W5.1b)\n",
			100**m1Near, len(aggs))
		switch *cexMode {
		case "":
		case "binance":
			syms := cexSymbols(osy.S)
			d.cex = &cexfeed.Feed{Symbols: syms, Logf: logf}
			go d.cex.Run(ctx)
			fmt.Printf("cex       O2 ON: %d Binance symbols (public bookTicker); waiting plans ranked by the effective gap\n", len(syms))
		default:
			return fail("-cex", fmt.Errorf("%q: use binance or leave empty", *cexMode))
		}
	}

	mo.serve(ctx, *metricsAddr, logf)
	if *botAddr != "" {
		go mo.watchBalance(ctx, rpc, strings.ToLower(*botAddr), logf)
	}
	minG := 0.0
	if *botAddr != "" {
		minG = *minGas
	}
	wd := &monitor.Watchdog{N: mo.n, Rules: mo.rules(hot, mod, minG)}
	firing := mo.reg.Gauge("liqbot_alerts_firing", "watchdog rules firing now")
	wd.Firing = &firing
	go wd.Run(ctx, 15*time.Second)
	if *metricsAddr != "" {
		fmt.Printf("monitor   /metrics on http://%s/metrics · watchdog NO_BLOCK RPC_ERRORS M1_KILLED%s · webhook %v (W5.5)\n",
			*metricsAddr, map[bool]string{true: " LOW_GAS", false: ""}[minG > 0], hookURL != "")
	}

	var st detStages
	var caughtUp bool
	var caughtUpAt time.Time
	var catchUp, slow int
	followStart := time.Now()
	usageBase := methodsNow(rpc, hot) // per-method calls before following (discovery, snapshot) stay out of the per-day pace
	type driftOut struct {
		block uint64
		n     int
		res   oraclesync.DriftResult
		err   error
	}
	driftCh := make(chan driftOut, 1)
	type posDrift struct {
		block      uint64
		mN, aN     int
		mBad       []morphosync.Mismatch
		mErr, aErr error
		aRes       aavesync.DriftResult
		ranA       bool
	}
	posDriftCh := make(chan posDrift, 1)
	posDriftBusy := false
	var pDriftM, pDriftMBad, pDriftA, pDriftABad, rateRefreshes int
	var pending []chain.Header // accepted by the tracker, logs not fetched yet (network outage)
	netStalls := 0
	driftBusy := false
	driftTurn := 0 // which self-check runs at the next drift tick
	var dOracles, dBad int
	driftT := time.NewTicker(*driftEvery)
	statusT := time.NewTicker(time.Minute)
	defer driftT.Stop()
	defer statusT.Stop()
	mo.following(time.Now()) // arms NO_BLOCK for a first block that never comes
	fmt.Printf("following live for %s (Ctrl-C to stop) · NEW = became liquidatable · GONE = not any more · LIQ = a real liquidation\n\n", *dur)
	// the header our state is AT: drift checks compare our state with the chain at THIS block, never the newest head
	// (HyperEVM 2026-11-02: 1 s blocks, applying 0.4-1.9 s -> tracker.Tip() was 1-2 blocks ahead -> false drifts:
	// IRM "69 of 113 differ" + demoted, 36 position and 31 oracle mismatches)
	var lastApplied chain.Header
loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case p := <-specCh:
			if caughtUp {
				d.onPoolPending(p, tracker.Tip())
			}
		case p := <-fbCh:
			if caughtUp { // before we follow the head live, the state is behind: a preview would be wrong
				d.onPending(p, tracker.Tip())
			}
		case h0 := <-headCh:
			// take every head already waiting: when we are behind, the blocks
			// in between are applied together (logs in parallel, oracle poll
			// only at the newest one) instead of one full round each
			heads := []chain.Header{h0}
			for more := true; more; {
				select {
				case h2 := <-headCh:
					heads = append(heads, h2)
				default:
					more = false
				}
			}
			applied := pending // blocks the tracker accepted but whose logs we could not fetch yet
			pending = nil
			h := h0
			tApply := time.Now()
			if rangeOn {
				hN := heads[len(heads)-1] // range following: only the newest head matters
				for _, x := range heads {
					if x.Number > hN.Number {
						hN = x
					}
				}
				tR := time.Now()
				rangeHead.Store(hN.Number)
				hs, err := d.logs.rangeFollow(ctx, tracker.Tip(), hN, *rangeBlocks, rangeBeacons[cfg.ChainID], getRange, &rst)
				if err == nil && len(hs) > 0 {
					var ch chain.Change
					if ch, err = tracker.Extend(hs); err == nil {
						applied = append(applied, ch.Applied...)
						h = hN
						rangeReorgs = 0
					}
				}
				if !caughtUp && time.Since(tR) > 2*time.Second {
					logf("catch-up  head %d: %d blocks from %d ranged calls in %s (err %v)", hN.Number, len(hs), rst.Calls, time.Since(tR).Round(time.Millisecond), err)
				}
				if err != nil {
					if ctx.Err() != nil {
						break loop
					}
					if errors.Is(err, errRangeReorg) {
						if rangeReorgs++; rangeReorgs >= 5 {
							return fail("range following", fmt.Errorf("%w, 5 polls in a row: restart to resync", err))
						}
					}
					if rst.NoTimestamp {
						return fail("range following", fmt.Errorf("%w: run with -range-blocks 0", err))
					}
					logf("range: %v (retry at the next poll)", err)
				}
				heads = nil
			}
			for _, hh := range heads {
				tAdd := time.Now()
				ch, err := tracker.Add(ctx, hh)
				if !caughtUp && time.Since(tAdd) > 2*time.Second { // 2026-11-07: catch-up was silent for 15 min
					logf("catch-up  head %d: %d blocks linked in %s (err %v)", hh.Number, len(ch.Applied), time.Since(tAdd).Round(time.Millisecond), err)
				}
				if err != nil {
					if ctx.Err() != nil {
						break loop
					}
					if errors.Is(err, chain.ErrTooDeep) {
						return fail("tracker", fmt.Errorf("%w: restart", err))
					}
					logf("tracker: %v", err)
					continue
				}
				if len(ch.Reverted) > 0 {
					if _, err := d.applyBlocks(ctx, applied, caughtUp); err != nil { // state must be at the fork's old tip first
						if ctx.Err() != nil {
							break loop
						}
						return fail("apply before a reorg (restart to resync)", err)
					}
					applied = nil
					msy.Revert(ch.Reverted)
					if as != nil {
						as.Revert(ch.Reverted)
					}
					osy.Revert(ch.Reverted)
					if book != nil {
						book.Revert(ch.Reverted)
					}
					idx.Rebuild(msy.S)
					out.Printf("REORG  undo %d blocks (positions, prices, index rebuilt)\n", len(ch.Reverted))
				}
				if len(ch.Applied) > 0 {
					applied = append(applied, ch.Applied...)
					h = hh
				}
			}
			if len(applied) == 0 {
				continue
			}
			if !caughtUp && len(applied) > 2 {
				logf("catch-up  applying %d blocks %d..%d …", len(applied), applied[0].Number, applied[len(applied)-1].Number)
			}
			if n, err := d.applyBlocks(ctx, applied, caughtUp); err != nil {
				if ctx.Err() != nil {
					break loop
				}
				// network down / RPC timeout while fetching logs: nothing of that block was applied, so keep
				// it (and the ones after it) and try again with the next head - a timeout must never stop
				// the bot (ENGINEERING_GUIDELINES §6). Too far behind -> stop: state must be rebuilt.
				if !errors.Is(err, errNoLogs) || len(applied)-n > maxPending {
					return fail("apply", err)
				}
				pending = applied[n:]
				netStalls++
				if netStalls == 1 || netStalls%30 == 0 {
					out.Printf("NETWORK block %d: logs not reachable (%v); %d blocks waiting, retry on the next head (stall #%d)\n",
						pending[0].Number, err, len(pending), netStalls)
				}
				continue
			}
			for _, b := range applied { // dashboard block stream: data we already have, no RPC
				dsh.hub.pushBlock(b.Number, b.Timestamp, b.BaseFee)
			}
			tip := applied[len(applied)-1]
			lastApplied = tip
			if !caughtUp && len(applied) > 2 {
				logf("catch-up  applied %d blocks in %s", len(applied), time.Since(tApply).Round(time.Millisecond))
			}
			tScan := time.Now()
			s := d.scan(ctx, tip, h.SeenAt, caughtUp)
			mo.applied(tip.Number, float64(s.decided.Sub(h.SeenAt).Microseconds())/1000)
			if !caughtUp {
				catchUp += len(applied)
				caughtUp = len(applied) <= 2
				if rangeOn { // 5 blocks per poll is normal here: caught up = within ~2 s of the head
					caughtUp = h.Number-tip.Number <= 10 && len(applied) <= 25
				}
				if caughtUp {
					caughtUpAt = time.Now()
					d.firstLive = tip.Number
					out.Printf("caught up %d blocks behind the head in %s; latency and W2.6 counted from block %d\n",
						catchUp, time.Since(followStart).Round(time.Second), tip.Number)
				}
				continue
			}
			if h.SeenAt.After(caughtUpAt) {
				s.seen, s.applyStart, s.scanStart = h.SeenAt, tApply, tScan
				st.add(s)
				if total := s.decided.Sub(s.seen); total > time.Second {
					slow++
					out.Printf("SLOW   block %d: seen -> decided %s (%d blocks applied; apply %s, morpho %s, aave %s)\n", tip.Number, ms(total), len(applied),
						ms(s.scanStart.Sub(s.applyStart)), ms(s.morphoDone.Sub(s.scanStart)), ms(s.decided.Sub(s.morphoDone)))
				}
			}
			if tipN := tracker.Tip().Number; tipN > keepBlocks {
				msy.S.Forget(tipN - keepBlocks)
				if as != nil {
					as.S.Forget(tipN - keepBlocks)
				}
				osy.S.Forget(tipN - keepBlocks)
			}
		case c := <-d.aaveCls:
			d.recordAaveClass(c)
		case p := <-d.aaveProofCh:
			d.aaveProofN += p.n
			d.aaveProofBad += p.bad
			if p.bad > 0 && d.aaveMath != liq.AaveNone {
				d.alert("DRIFT", p.block, fmt.Sprintf("local Aave HF (%s) differs from getUserAccountData for %d of %d users (%s): back to eth_call", d.aaveMath, p.bad, p.n, p.firstBad))
				d.aaveMath = liq.AaveNone
			}
		case g := <-d.gasCh:
			d.recordGas(g.perLiq)
			d.recordWinner(g)
		case rs := <-d.rateCh:
			for id, r := range rs.rates {
				if m := msy.S.Markets[id]; m != nil {
					m.PrevBorrowRate = r
				}
			}
			d.applyIRMProof(rs)
			rateRefreshes++
		case r := <-posDriftCh:
			posDriftBusy = false
			if r.mErr == nil {
				pDriftM += r.mN
				pDriftMBad += len(r.mBad)
				for i, m := range r.mBad {
					if i < 3 {
						out.Printf("DRIFT  morpho position at block %d: %s ours %s, chain %s\n", r.block, m.What, m.Ours, m.Want)
					}
				}
			}
			if r.aErr == nil && r.ranA {
				pDriftA += r.aN
				pDriftABad += len(r.aRes.Bad)
				for i, m := range r.aRes.Bad {
					if i < 3 {
						out.Printf("DRIFT  aave account at block %d: %s ours %s, chain %s\n", r.block, m.What, m.Ours, m.Want)
					}
				}
			}
		case k := <-d.kindCh:
			d.recordKind(k, tracker.Tip().Number)
		case ps := <-d.llamaCh:
			d.llama, d.verdicts = ps, nil // verdicts are recomputed on demand
		case <-driftT.C:
			// one self-check per tick, in turn (detect 2026-10-21: all of them at once = ~2,500 calls in one
			// burst every minute -> the hot path's poll and logs timed out right after each burst)
			turn := driftTurn % 3
			driftTurn++
			if turn == 1 && caughtUp && !posDriftBusy { // B7: positions drift-checked here too (same jobs as `positions`)
				posDriftBusy = true
				tip := lastApplied
				mJob := msy.PrepareDrift(driftSample(msy, 200), tip.Hash)
				var aJob *aavesync.DriftJob
				if as != nil {
					aJob = as.PrepareDrift(aaveSample(as, 100), tip.Hash)
				}
				go func() {
					c, cancel := context.WithTimeout(ctx, 60*time.Second)
					defer cancel()
					r := posDrift{block: tip.Number, mN: mJob.Keys()}
					r.mBad, r.mErr = mJob.Run(c)
					if aJob != nil {
						r.ranA, r.aN = true, aJob.Users()
						r.aRes, r.aErr = aJob.Run(c)
					}
					select {
					case posDriftCh <- r:
					case <-ctx.Done():
					}
				}()
			}
			if turn == 2 && caughtUp {
				tip := lastApplied
				d.refreshRates(ctx, tip)
				d.proveAaveMath(ctx, tip)
			}
			if turn != 0 || driftBusy || !caughtUp {
				continue
			}
			driftBusy = true
			tip := lastApplied
			job := osy.PrepareDrift(tip.Hash)
			go func() {
				c, cancel := context.WithTimeout(ctx, 30*time.Second)
				defer cancel()
				r := driftOut{block: tip.Number, n: job.Oracles()}
				r.res, r.err = job.Run(c)
				driftCh <- r
			}()
		case r := <-driftCh:
			driftBusy = false
			if r.err != nil {
				if ctx.Err() == nil {
					logf("drift check: %v", r.err)
				}
				continue
			}
			dOracles += r.n
			dBad += len(r.res.Bad)
			for _, m := range r.res.Bad {
				d.alert("DRIFT", r.block, fmt.Sprintf("%s ours %s, chain %s (switched to polling)", m.What, m.Ours, m.Want)) // + alerts.csv + webhook
			}
			for _, m := range r.res.Moved {
				d.alert("RULE", r.block, fmt.Sprintf("Chainlink feed %s changed its aggregator %s -> %s: new price contract (now polled; check for SVR / OEV by hand)", m.What, m.Ours, m.Want))
			}
			osy.Repair(r.res)
		case <-statusT.C:
			out.Printf("status tip %d · morpho flags live %d (opened %d) · aave live %d (opened %d) · liquidations %s · NET quoted %d\n",
				tracker.Tip().Number, len(d.mTr.Live), d.mTr.Opened, len(d.aTr.Live), d.aTr.Opened, d.classLine(), d.netDone())
		}
	}
	if *posCache { // first thing after the loop (docker compose stop: 30 s grace): the next start catches up from HERE
		savePosCachesAtExit(cfg.ChainID, msy, pairs, mPosPath, as, aaveUsers, aPosPath, logf)
	}
	// drain the W2.6 Aave checks still in flight (up to 5 s)
	for wait := time.After(5 * time.Second); d.aavePending > 0; {
		select {
		case c := <-d.aaveCls:
			d.recordAaveClass(c)
		case <-wait:
			d.aavePending = 0
		}
	}
	stopWorker()
	if nw != nil {
		<-nw.stopped
	}
	if mod != nil {
		<-mod.stopped
		if err := mod.r.SaveState(mod.r.StatePath); err != nil {
			logf("module state not saved: %v", err)
		}
	}
	out.Close()

	// ---- 6. summary + verdict (stdout + report file)
	repPath := filepath.Join(*outDir, "detect_"+stamp+"_report.txt")
	f, ferr := os.Create(repPath)
	var w io.Writer = os.Stdout
	if ferr == nil {
		w = io.MultiWriter(os.Stdout, f)
		defer f.Close()
	}
	fmt.Fprintf(w, "\n== summary (liqbot detect, %s, %s UTC, %s live)\n", d.cfg.Chain, stamp, time.Since(followStart).Round(time.Second))
	fmt.Fprintf(w, "%-34s %d blocks, %d markets with debt, %d Morpho borrowers indexed, %d oracles (OBSERVED)\n",
		"followed", msy.Stats.Blocks, d.lastStats.Markets, idx.Len(), len(osy.S.Oracles))
	fmt.Fprintf(w, "%-34s morpho opened %d, live at exit %d · aave opened %d, live at exit %d\n",
		"liquidatable flags (NEW)", d.mTr.Opened, len(d.mTr.Live), d.aTr.Opened, len(d.aTr.Live))
	if nw != nil {
		fmt.Fprintf(w, "%-34s quoted %d (NET > 0: %d), failed %d, dropped %d\n", "NET (DEX quotes)",
			nw.Done.Load(), nw.Positive.Load(), nw.Failed.Load(), nw.Dropped.Load())
	}
	fmt.Fprintf(w, "%-34s %s\n", "flashblocks (W5.1c, OBSERVED)", d.fb.summary())
	if d.wait != nil {
		fmt.Fprintf(w, "%-34s %s\n", "waiting plans (W5.1b, dry-run)", d.wait.summary())
	}
	if d.svr != nil {
		fmt.Fprintf(w, "%-34s %s\n", "SVR leftovers (W6.6)", d.svr.summary())
	}
	if d.spec != nil {
		fmt.Fprintf(w, "%-34s %d pending pool logs · %d sale quotes at the pending block (OBSERVED)\n", "spec dex (X9)", d.specN, d.bq.Spec.Load())
	}
	if d.book != nil {
		st := d.book.StatsNow()
		fmt.Fprintf(w, "%-34s quotes local %d · to RPC %d (not V3/CL %d · past loaded ticks %d · fee/reload wait %d · pool not loaded yet %d · book not at the block %d · moved %d) · %d pools · %d logs applied · reloads %d (edge %d · bad log %d · dirty %d · failed %d) · fee changes %d (OBSERVED)\n",
			"local dex (X5)", d.bq.Local.Load(), d.bq.Miss.Load(), d.bq.NotCL.Load(), d.bq.Range.Load(), d.bq.Wait.Load(), d.bq.NoPool.Load(), d.bq.Stale.Load(), d.bq.Moved.Load(), len(d.book.Pools()), st.Logs,
			st.Reloads, st.ReloadEdge, st.ReloadBad, st.ReloadDirty, st.ReloadFail, st.FeeChanges)
	}
	if d.cex != nil {
		fmt.Fprintf(w, "%-34s %d symbols · %d prices received · %d bad messages · %d reconnects (OBSERVED; 0 prices = Binance blocked here)\n",
			"cex lead (O2, Binance)", len(d.cex.Symbols), d.cex.Msgs.Load(), d.cex.BadMsgs.Load(), d.cex.Reconnects.Load())
	}
	if mod != nil {
		st := mod.r.Stats()[liquidation.Name]
		fmt.Fprintf(w, "%-34s M1: %d opportunities, %d simulated, %d would be sent (dry-run), %d dropped %v, %d events dropped (busy)\n",
			"modules (W5.0c, dry-run)", st.Detected, st.Simulated, st.DryRun, st.Dropped, mod.actions, mod.dropped.Load())
		if mod.live {
			fmt.Fprintf(w, "%-34s M1: %d sent · %d landed · %d reverted · %d not included · NET today %s, all %s · gas today %s · %d positions cooling (O5)\n",
				"live results (W6, OBSERVED)", st.Sent, st.Landed, st.Reverted, st.Lost, centsUSD(st.NetDayCents), centsUSD(st.NetAllCents),
				centsUSD(st.GasDayCents), st.Cooling)
		}
	}
	fmt.Fprintf(w, "%-34s %d Morpho + %d Aave positions were unhealthy when we started (nobody liquidates them) · %d hits in UNVERIFIED markets · %d dust hits (< $%.0f GROSS): counted, not shown\n",
		"not shown", len(d.stuck), len(d.aStuck), d.nUnverified, d.nDust, d.minGross)
	fmt.Fprintf(w, "%-34s %s\n", "real liquidations (W2.6)", d.classLine())
	fmt.Fprintf(w, "%-34s %s\n", "shadow races (W6.1, dry-run)", d.raceLine())
	if d.mod != nil {
		fmt.Fprintf(w, "%-34s %s\n", "bid audit (W6.1, G4)", d.bidLine())
	}
	fmt.Fprintf(w, "%-34s %d (new markets %d)\n", "alerts (W2.5 + W2.7)", d.alerts, d.newMarkets)
	fmt.Fprintf(w, "%-34s %v (transmitSecondary = SVR auction; OBSERVED)\n", "how our feeds were updated", d.kinds)
	if d.as != nil {
		fmt.Fprintf(w, "%-34s %d blocks where the exact Aave check failed (RPC); passes: %d full (price moved / every 30 blocks), %d touched-only\n",
			"aave check", d.aaveExactFail, d.aaveFull, d.aavePartial)
		fmt.Fprintf(w, "%-34s %s · stage 2: %d users local, %d by eth_call · proof: %d compared, %d mismatches (EXACT)\n",
			"aave math", d.aaveMath, d.aaveLocal, d.aaveRPC, d.aaveProofN, d.aaveProofBad)
	}
	fmt.Fprintf(w, "%-34s %d oracle prices checked, %d mismatches · %d Chainlink SVR price updates followed · %d SVR feeds switched to polling (OBSERVED)\n", "oracle drift", dOracles, dBad, osy.Stats.SVRUpdates, osy.Stats.SVRPolled)
	fmt.Fprintf(w, "%-34s morpho %d checked, %d mismatches · aave %d checked, %d mismatches (OBSERVED)\n", "position drift", pDriftM, pDriftMBad, pDriftA, pDriftABad)
	fmt.Fprintf(w, "%-34s %d refreshes of every IRM borrowRateView · exact IRM rate: %d proven IRMs, %d of %d markets in the last scan (rest ESTIMATED), %d demoted by the re-proof\n",
		"borrow rates", rateRefreshes, d.rates.Proven(), d.exactMarket, d.lastStats.Markets, d.irmDemoted)
	if g := d.gasSamples; len(g) > 0 {
		s := append([]uint64(nil), g...)
		sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
		fmt.Fprintf(w, "%-34s median %d gas PER LIQUIDATION over %d real winner txs (tx gas / its liquidations, OBSERVED; NET + M1 use it from 5 on)\n", "winners' gas", s[len(s)/2], len(s))
	}
	if osy.Stats.Polls > 0 {
		fmt.Fprintf(w, "%-34s logs avg %s per fetch (%d) · oracle poll avg %s (%d polls, %d skipped in catch-up) · %d blocks applied in catch-up batches (OBSERVED)\n",
			"apply: where the time goes", ms(logs.fetchTime/time.Duration(max(1, logs.fetches))), logs.fetches,
			ms(osy.Stats.PollTime/time.Duration(osy.Stats.Polls)), osy.Stats.Polls, osy.Stats.PollSkipped, d.batched)
		fmt.Fprintf(w, "%-34s %d oracles hot (a position within %.0f%% of liquidation) at exit · %d poll groups left for a later block (re-read every %d blocks) (OBSERVED)\n",
			"oracle poll (C4)", len(d.hotOracles), 100*hotBuffer, osy.Stats.PollColdSkipped, *coldEvery)
	}
	if len(st.total) > 0 {
		st.print(w)
		fmt.Fprintf(w, "%-34s avg per block: %.0f markets, %.1f survivors -> %.2f unhealthy (morpho); %.0f aave borrowers -> %.1f candidates -> %.2f exact calls\n",
			"two-stage work (W2.4)", avg(st.markets), avg(st.survivors), avg(st.unhealthy), avg(st.aaveChecked), avg(st.aaveCand), avg(st.aaveCand))
	}
	fmt.Fprintf(w, "%-34s %d blocks over 1 s; rpc 429s hot %d bulk %d; ws reconnects %d; network stalls %d (logs unreachable, retried); output lines dropped %d (OBSERVED)\n", "hiccups",
		slow, hot.Stats.Throttled.Load(), rpc.Stats.Throttled.Load(), ws.Reconnects.Load(), netStalls, out.Dropped.Load())
	if rangeOn {
		fmt.Fprintf(w, "%-34s %d blocks from %d ranged eth_getLogs (%.1f blocks/call) · %d with none of our logs · %d waited for the next poll · %d splits (%d blocks per call now) · %d failed calls (%d retried at once) · %d old ranges / archive refusals sent to the main RPC · %d answers from a node behind (asked again for fewer blocks) · %d reorg checks failed · %d calls re-asked for their newest blocks, %d calls with no answer left for the next poll (A5-1) (OBSERVED)\n",
			"range following", rst.Blocks, rst.Calls, float64(rst.Blocks)/float64(max(rst.Calls, 1)), rst.Empty, rst.Deferred, rst.Split, rst.Chunk, rst.Fails, rst.Retried, rst.Fallback, rst.Lagging, rst.Reorgs, rst.Reasked, rst.Unproven)
	}
	printUsage(w, usageSince(usageBase, rpc, hot, rangeC, pollC, m1Client), time.Since(followStart))
	p95 := time.Duration(0)
	if len(st.total) > 0 {
		_, p95, _ = pct(st.total)
	}
	type check struct {
		name string
		ok   bool
		got  string
	}
	checks := []check{
		{"caught up with the head", caughtUp, fmt.Sprint(caughtUp)},
		{"seen -> decided p95 < 1 s", len(st.total) > 0 && p95 < time.Second, ms(p95)},
		{"oracle prices exact", dOracles > 0 && dBad == 0, fmt.Sprintf("%d / %d", dBad, dOracles)},
		{"positions exact (drift = 0)", pDriftM > 0 && pDriftMBad == 0 && pDriftABad == 0, fmt.Sprintf("morpho %d / %d, aave %d / %d", pDriftMBad, pDriftM, pDriftABad, pDriftA)},
		{"no MISSED liquidation", d.classes[ClsMissed] == 0, fmt.Sprint(d.classes[ClsMissed])},
		{"no UNEXPLAINED liquidation", d.classes[ClsUnexplained] == 0, fmt.Sprint(d.classes[ClsUnexplained])},
	}
	pass := true
	fmt.Fprintf(w, "\n== verdict\n")
	for _, c := range checks {
		mark := "PASS"
		if !c.ok {
			mark, pass = "FAIL", false
		}
		fmt.Fprintf(w, "%-5s %-32s %s\n", mark, c.name, c.got)
	}
	n := 0
	for _, c := range []string{ClsSeen, ClsSameBlock, ClsMissed, ClsUnexplained} {
		n += d.classes[c]
	}
	if n == 0 {
		fmt.Fprintf(w, "%-5s %-32s %s\n", "WARN", "real liquidations seen live", "0: W2.6 not exercised yet; liquidations come in waves - run longer (hours) or on a volatile day")
	}
	if d.fb != nil && d.fb.logs == 0 {
		fmt.Fprintf(w, "%-5s %-32s %s\n", "WARN", "flashblocks stream", "0 pending logs: does this provider support eth_subscribe(\"pendingLogs\")? (-flashblocks=false to switch it off)")
	}
	if d.classes[ClsSameBlock] > 0 {
		fmt.Fprintf(w, "%-5s %-32s %d: the winner liquidated in the SAME block as the price update -> block-by-block data is too late for these; needs Flashblocks / pre-confirmations (R5)\n",
			"INFO", "same-block liquidations", d.classes[ClsSameBlock])
	}
	if ferr == nil {
		fmt.Printf("\nsaved     %s (+ detect_%s_*.csv)\n", repPath, stamp)
	}
	if !pass {
		return 1
	}
	return 0
}

// ---- the detector: everything that runs per block ------------------------

type aaveHit struct {
	Est  liq.AaveEst
	HF   float64 // exact (getUserAccountData), 1.0 = threshold
	Best liq.AaveBest
}

type aaveClass struct {
	block   chain.Header
	user    aave.Addr
	class   string
	hf      float64
	tx      string
	caller  [20]byte
	coll    aave.Addr
	debt    aave.Addr
	covered uint256.Int
}

type detector struct {
	auction            *auctionStats   // 2026-11-19: per-market SVR-auction share (M1 lane priority weight)
	dsh                *dash           // dashboard v2: race rows + winners' fees (nil = no dashboard)
	book               *clmm.Book      // X5: local pool book (nil = off)
	spec               map[string]bool // X9: pending pool logs seen (tx:index); nil = -spec-dex off
	specLogs           []eth.Log
	specN              int
	bq                 *dexquote.BookQuoter
	cex                *cexfeed.Feed // O2: Binance mid prices (nil = off)
	cfg                *chainconf.Config
	rpc, hot           *eth.Client
	mc                 string
	ms                 *morphosync.Syncer
	as                 *aavesync.Syncer
	osy                *oraclesync.Syncer
	idx                *liq.Index
	meta               map[oracle.Addr]tokenMeta
	metaMu             sync.RWMutex // guards meta against the dashboard's reads (learnMeta / dashSym)
	emodes             map[uint8]liq.EMode
	pool, aaveOracle   string
	morphoAddr         string
	out                *asyncOut
	logs               *blockLogs
	nw                 *netWorker
	netMin             float64
	mTr                *liq.Tracker[morpho.PosKey, liq.MorphoHit]
	aTr                *liq.Tracker[aave.Addr, aaveHit]
	quiet              bool
	firstLive          uint64
	classes            map[string]int
	raceN              map[string]int    // W6.1 shadow race report (nil = no module)
	raceBids           []raceBid         // in-time races: our dry-run tip, for the bid audit
	winPrio            map[string]uint64 // winning tx -> its priority fee per gas (wei, OBSERVED)
	aaveCls            chan aaveClass
	aavePending        int
	alerts, newMarkets int
	emodesDirty        bool
	lastStats          liq.ScanStats
	tried              map[morpho.ID]bool // markets we already tried to price (one try each)
	aaveExactFail      int
	hits               []liq.MorphoHit
	est                []liq.AaveEst

	// B1/B2/B8: DefiLlama check (mock tokens), stuck and dust positions
	llama       map[oracle.Addr]pricecheck.Price
	verdicts    map[morpho.ID]pricecheck.Verdict
	llamaCh     chan map[oracle.Addr]pricecheck.Price
	stuck       map[morpho.PosKey]bool // unhealthy already when we started: nobody wants them
	aStuck      map[aave.Addr]bool
	minGross    float64
	nUnverified int // NEW hits in markets whose oracle does not match DefiLlama (not shown, no NET)
	nDust       int // NEW hits below minGross (not shown, no NET)

	// B3: how each oracle update of our feeds was sent (SVR = auction, not a speed race)
	kindCh     chan [2]string // {aggregator, kind}
	kindSeen   map[string]bool
	kinds      map[string]int
	svrAlerted map[string]bool
	svrFeeds   []oracle.Addr // every SVR aggregator seen (saved to svrPath when a new one shows up)
	svrPath    string

	// B5: winners' real gas; B4: borrow-rate refresh; B7: position drift inside detect
	ctx        context.Context // the run's context (background jobs stop with it)
	gasCh      chan winnerInfo
	gasSamples []uint64
	gasSeen    map[string]bool // winner txs already read (a batch tx is classified once per borrower)
	rateCh     chan rateRefresh

	// 3c: exact AdaptiveCurveIrm rate (proven IRMs only; others keep the last known rate)
	rates      *liq.Rates
	irmDemoted int

	// C4: oracles of markets near liquidation (re-read every block)
	hotOracles, hotKnown map[oracle.Addr]bool
	hotBuf               []morpho.Addr
	txBuf                []byte // W3.4: reused calldata buffer

	// W5.0c: strategy modules (dry-run); the block's NEW verified hits are handed off after the scan
	mod    *modRunner
	m1Hits []liq.MorphoHit
	// nowValidity (-m1-now-validity): hits of SVR-priced markets go to M1 as Batch{Now: true}
	nowValidity bool
	nowAll      bool          // -m1-now-all: every NOW hit is a now hit (not only SVR-priced markets)
	fb          *earlyState   // W5.1c Flashblocks (nil = off)
	wait        *waitState    // W5.1b(b) waiting (validity) plans for near positions (nil = off)
	svr         *svrLeftState // W6.6 SVR leftover plans (-m1-svr-leftovers; nil = off)
	mon         *mon          // W5.5 metrics + alerts (nil = off: tests)
	livePx      *livePrices   // W6 live: token prices for the receipt watcher (nil = dry-run)

	batched     int // blocks applied inside a catch-up batch (no own oracle poll)
	exactMarket int // markets accrued exactly in the last scan

	// C3: Aave full pass only when a price moved (or every aaveFullEvery blocks); else touched accounts only
	aaveDirty    map[aave.Addr]bool
	aaveMoved    bool
	aaveLastFull uint64
	aaveFull     int // full passes
	aavePartial  int // touched-only passes

	// B6: exact local Aave HF (variant chosen by the self-test; AaveNone = eth_call)
	aaveMath                 liq.AaveMath
	aaveLocal, aaveRPC       int // stage-2 users decided locally / by eth_call
	aaveProofCh              chan aaveProof
	aaveProofN, aaveProofBad int
}

type aaveProof struct {
	block    uint64
	n, bad   int
	firstBad string
}

// aavePriceExact is the AaveOracle price of an asset at the tip (base units).
func (d *detector) aavePriceExact(a aave.Addr) (*uint256.Int, bool) {
	p := d.osy.S.Aave[oracle.Addr(a)]
	return p, p != nil
}

// aaveSelfTest compares our exact HF (each variant) with the Pool's
// getUserAccountData for up to n borrowers at one block; it returns the
// variant that matches ALL of them (AaveNone if none does or too few users).
func aaveSelfTest(ctx context.Context, d *detector, blockHash string, now uint64, n int) (liq.AaveMath, string) {
	var users []aave.Addr
	for a, u := range d.as.S.Users {
		if u.Borrowing() {
			users = append(users, a)
			if len(users) >= n {
				break
			}
		}
	}
	if len(users) < 30 {
		return liq.AaveNone, fmt.Sprintf("only %d borrowers to test", len(users))
	}
	calls := make([]multicall.Call, len(users))
	for i, u := range users {
		calls[i] = multicall.Call{Target: d.pool, Data: aave.UserAccountDataCall(u)}
	}
	res, err := d.osy.Read(ctx, calls, blockHash)
	if err != nil {
		return liq.AaveNone, "getUserAccountData: " + err.Error()
	}
	report := ""
	for _, v := range []liq.AaveMath{liq.AaveV34, liq.AaveLegacy} {
		match, tested := 0, 0
		for i, u := range users {
			chain, err := aave.ParseHealthFactor(res[i].Data)
			if !res[i].OK || err != nil {
				continue
			}
			ours, ok := liq.AaveHF(d.as.S, d.as.S.Users[u], now, d.emodes, d.aavePriceExact, v)
			if !ok {
				continue // e.g. unknown eMode category: always decided by eth_call
			}
			tested++
			if ours.Eq(&chain) {
				match++
			}
		}
		report += fmt.Sprintf("%s %d/%d · ", v, match, tested)
		if tested >= 30 && match == tested {
			return v, report + "EXACT"
		}
	}
	return liq.AaveNone, report + "no variant matches every user -> eth_call"
}

func (d *detector) alert(kind string, block uint64, what string) {
	d.alerts++
	d.out.Printf("%-6s block %d: %s\n", kind, block, what)
	d.mon.forward(kind, fmt.Sprintf("block %d: %s", block, what))
	d.out.Row("alerts", kind, fmt.Sprint(block), what)
}

func (d *detector) sym(a [20]byte) string {
	if m, ok := d.meta[oracle.Addr(a)]; ok {
		return m.symbol
	}
	return short(a)
}

// learnMeta reads symbol + decimals of tokens the scanner meets while it runs (a new market) into d.meta.
// Review 2026-11-14: the dashboard reads d.meta from its HTTP goroutine (dashSym), so the write is locked. The
// scanner is the only writer: its own reads need no lock. The RPC runs outside the lock (into a fresh map).
func (d *detector) learnMeta(ctx context.Context, read func(context.Context, []multicall.Call, string) ([]multicall.Result, error),
	toks []oracle.Addr, blockHash string) {
	var todo []oracle.Addr
	for _, t := range toks {
		if _, ok := d.meta[t]; !ok {
			todo = append(todo, t)
		}
	}
	if len(todo) == 0 {
		return
	}
	fresh := map[oracle.Addr]tokenMeta{}
	_ = readMeta(ctx, read, todo, blockHash, fresh) // a failed read keeps the address as the symbol (as before)
	d.metaMu.Lock()
	for t, m := range fresh {
		d.meta[t] = m
	}
	d.metaMu.Unlock()
}

// dashSym is sym for the dashboard's HTTP goroutine (never the scanner's map without the lock).
func (d *detector) dashSym(a morpho.Addr) string {
	d.metaMu.RLock()
	defer d.metaMu.RUnlock()
	return d.sym(a)
}

func (d *detector) pair(m *morpho.Market) string {
	return d.sym(m.Params.CollateralToken) + "/" + d.sym(m.Params.LoanToken)
}

// aaveUSD is the AaveOracle price of a token in USD (ESTIMATED for Morpho
// tokens: not the Morpho oracle). NaN when the token is not an Aave reserve.
func (d *detector) aaveUSD(a [20]byte) float64 {
	p := d.osy.S.Aave[oracle.Addr(a)]
	if p == nil || d.osy.AaveUnit.IsZero() {
		return math.NaN()
	}
	return liq.Float(p) / liq.Float(&d.osy.AaveUnit)
}

// usdOf is a token's USD price: DefiLlama first (B8), the AaveOracle as a
// fallback (ESTIMATED either way). NaN = unknown.
func (d *detector) usdOf(a [20]byte) float64 {
	if p, ok := d.llama[oracle.Addr(a)]; ok {
		return p.USD
	}
	return d.aaveUSD(a)
}

// verdict checks a market's oracle against DefiLlama (B1; cached until the
// next price refresh). Unknown token decimals or no price = not verified.
func (d *detector) verdict(id morpho.ID, m *morpho.Market) pricecheck.Verdict {
	if v, ok := d.verdicts[id]; ok {
		return v
	}
	if d.verdicts == nil {
		d.verdicts = map[morpho.ID]pricecheck.Verdict{}
	}
	coll, loan := d.meta[oracle.Addr(m.Params.CollateralToken)], d.meta[oracle.Addr(m.Params.LoanToken)]
	o := d.osy.Markets[id]
	v := pricecheck.Verdict{Reason: "no oracle price / token decimals"}
	if o != nil && o.OK && coll.ok && loan.ok {
		cp, okC := d.llama[oracle.Addr(m.Params.CollateralToken)]
		lp, okL := d.llama[oracle.Addr(m.Params.LoanToken)]
		v = pricecheck.Check(priceFloat(&o.Price, coll, loan), cp, lp, okC, okL)
	}
	d.verdicts[id] = v
	return v
}

// priceFloat is price() as loan tokens per 1 collateral token (display / checks only).
func priceFloat(p *uint256.Int, coll, loan tokenMeta) float64 {
	return liq.Float(p) / 1e36 * math.Pow10(int(coll.decimals)-int(loan.decimals))
}

// applyBlock brings positions and prices to the end of block b, and handles
// the per-block events (W2.5 new markets, W2.6 real liquidations, W2.7 rule
// changes). live = we are past the catch-up.
// errNoLogs: a block's logs could not be fetched (network / RPC timeout). Nothing of that block
// was applied yet, so it can be retried later.
var errNoLogs = errors.New("logs not fetched")

// maxPending: blocks we may fall behind on a network outage / a throttled RPC before we give up. 2026-11-07
// (Oracle, dRPC free, OBSERVED): the first live run stopped with "apply: logs not fetched" while it was still
// catching up after the start-up; 300 blocks (10 min) was too short for a rate-limited free RPC. 3,600 blocks
// (2 h) stays inside the tracker's 4,096-block window, so the parent-hash links still hold.
const maxPending = 3600

// applyBlocks applies blocks in order; with more than one (we were behind),
// their logs are fetched in parallel and oracles are polled at the last one only.
// It returns how many blocks were fully applied.
func (d *detector) applyBlocks(ctx context.Context, bs []chain.Header, live bool) (int, error) {
	if len(bs) > 1 {
		hs := make([]string, len(bs))
		for i, b := range bs {
			hs[i] = b.Hash
		}
		t0 := time.Now()
		d.logs.prefetch(ctx, hs)
		d.batched += len(bs) - 1
		if !live && len(bs) > 2 {
			d.logs.logf("catch-up  logs of %d blocks prefetched in %s (%d held)", len(bs), time.Since(t0).Round(time.Millisecond), len(d.logs.ahead))
		}
	}
	tb := time.Now()
	for i, b := range bs {
		if !live && i > 0 && i%50 == 0 {
			d.logs.logf("catch-up  %d/%d blocks applied (%s)", i, len(bs), time.Since(tb).Round(time.Millisecond))
		}
		d.osy.SkipPoll = i < len(bs)-1
		err := d.applyBlock(ctx, b, live)
		d.osy.SkipPoll = false
		if err != nil {
			return i, err
		}
	}
	return len(bs), nil
}

func (d *detector) applyBlock(ctx context.Context, b chain.Header, live bool) error {
	// X5: Slipstream fees, read while the block's logs are fetched - for the NEWEST block of a batch only
	// (osy.SkipPoll is set for the others). 2026-11-09: one call for EVERY block = 5 calls/s on 200 ms Base blocks
	// against -rps 3: the bulk queue only grew and 70 of 86 decisions hit the 20 s timeout (OBSERVED)
	if d.book != nil && !d.osy.SkipPoll {
		d.book.PrefetchFees(b)
	}
	all, err := d.allLogs(ctx, b.Hash)
	if err != nil {
		return fmt.Errorf("%w: block %d: %v", errNoLogs, b.Number, err)
	}
	// W2.6: keep the state BEFORE this block of every position liquidated in it
	var mLiqs []morphoLiq
	type aLiq struct {
		user, coll, debt aave.Addr
		caller           [20]byte
		covered          uint256.Int
		tx               string
	}
	var aLiqs []aLiq
	svrTx := map[string]bool{} // txs that wrote an SVR price (their liquidations = the auction)
	for _, l := range all {
		if len(l.Topics) > 0 && strings.EqualFold(l.Topics[0], oracle.TopicSecondaryRoundIdUpdated) {
			svrTx[l.TxHash] = true
		}
	}
	for _, l := range all {
		if len(l.Topics) == 0 {
			continue
		}
		t0 := strings.ToLower(l.Topics[0])
		switch {
		case l.Address == d.morphoAddr && t0 == morpho.TopicLiquidate:
			x, ok := parseMorphoLiq(l)
			if !ok {
				continue
			}
			x.auction = svrTx[x.tx]
			if p := d.ms.S.Positions[x.key]; p != nil {
				pc := *p
				x.pre = &pc
			}
			if m := d.ms.S.Markets[x.key.Market]; m != nil {
				x.preM = *m
				x.preRate = d.rates.RateAt(x.key.Market, m)
			}
			if o := d.osy.Markets[x.key.Market]; o != nil {
				x.prePrice, x.preOK = o.Price, o.OK
			}
			mLiqs = append(mLiqs, x)
		case d.as != nil && l.Address == strings.ToLower(d.pool) && t0 == aave.TopicLiquidationCall && len(l.Topics) >= 4 && len(l.Data) >= 96:
			var x aLiq
			for i, a := range []*aave.Addr{&x.coll, &x.debt, &x.user} {
				w := topicWord(l.Topics[i+1])
				copy(a[:], w[12:])
			}
			x.covered.SetBytes32(l.Data[0:32])
			copy(x.caller[:], l.Data[64+12:96])
			x.tx = l.TxHash
			aLiqs = append(aLiqs, x)
		}
	}
	d.followIRM(all)
	d.rules(ctx, all, b)
	d.checkUpdateKinds(ctx, all)
	if d.svr != nil {
		d.svr.collect(all, b) // W6.6: primary rounds + secondary writes of the proven SVR aggregators
	}

	if err := d.ms.ApplyBlock(ctx, b); err != nil {
		return err
	}
	if d.as != nil {
		if err := d.as.ApplyBlock(ctx, b); err != nil {
			return err
		}
		if d.aaveDirty == nil {
			d.aaveDirty = map[aave.Addr]bool{}
		}
		for _, u := range d.as.BlockTouched {
			d.aaveDirty[u] = true
		}
		if len(d.as.S.Reserves) != len(d.osy.AaveAssets) { // a new reserve: price it from now on
			for _, id := range d.as.S.IDs() {
				d.osy.TrackAaveAsset(oracle.Addr(d.as.S.ReserveByID(id).Asset))
			}
		}
	}
	res, err := d.osy.ApplyBlock(ctx, b)
	if err != nil {
		return err
	}
	if d.book != nil { // after the protocols: a retried block never applies twice (the book skips a known block)
		var covered []string
		for a := range d.logs.fetchedFor(b.Hash) {
			covered = append(covered, a)
		}
		if err := d.book.ApplyLogs(ctx, b, all, covered); err != nil {
			d.out.Printf("WARN   local dex: block %d: %v (its pools reload at the next block)\n", b.Number, err)
		}
		if d.spec != nil { // X9: the pending block is sealed now: its logs are in the book
			d.specLogs, d.spec = d.specLogs[:0], map[string]bool{}
			d.bq.Pending.Store(nil)
		}
	}
	if res.AaveChanged > 0 || res.PollErr != nil {
		d.aaveMoved = true // an Aave price moved (or we could not tell): every borrower is re-checked
	}
	if live && !d.quiet {
		for _, u := range res.Updates {
			n := 0
			for _, o := range u.Feed.Oracles {
				n += o.Markets
			}
			d.out.Printf("PRICE  block %d  %-14s %s -> %s (%s), %d markets  [%s after block ts]\n", b.Number, orAddr(u.Feed.Desc, u.Feed.Proxy),
				answer(&u.Old, u.Feed.Decimals), answer(&u.New, u.Feed.Decimals), change(&u.Old, &u.New), n,
				ms(time.Since(time.Unix(int64(b.Timestamp), 0))))
		}
	}
	for _, o := range res.Changed {
		if !o.OK {
			d.alert("RULE", b.Number, fmt.Sprintf("oracle %s price() now REVERTS (%d markets cannot be liquidated until it answers)", o.Addr, o.Markets))
		}
	}
	for _, k := range d.ms.BlockTouched {
		d.idx.Update(k, d.ms.S.Positions[k])
		if o := d.osy.Markets[k.Market]; o == nil && !d.tried[k.Market] { // first borrower of a market we did not price yet
			if m := d.ms.S.Markets[k.Market]; m != nil && !m.TotalBorrowShares.IsZero() {
				d.trackMarket(ctx, k.Market, b, false)
			}
		}
	}
	for _, id := range d.ms.BlockCreated {
		d.trackMarket(ctx, id, b, true)
	}
	if d.emodesDirty && d.as != nil {
		d.emodesDirty = false
		d.emodes = readEModes(ctx, d.osy.Read, d.pool, d.as.S, b.Hash)
	}

	// W2.6 classification (prices now = after this block)
	for _, x := range mLiqs {
		d.classifyMorpho(x, b, live)
	}
	for _, x := range aLiqs {
		d.classifyAave(ctx, b, x.user, x.coll, x.debt, x.caller, x.covered, x.tx, live)
	}
	return nil
}

// checkUpdateKinds reads the tx of every AnswerUpdated of our feeds in the
// background (1 eth_getTransactionByHash each, off the block loop) and
// reports how it was sent. The first transmitSecondary on a feed raises a
// RULE alert: SVR there turns the speed race into an auction (LESSONS).
func (d *detector) checkUpdateKinds(ctx context.Context, all []eth.Log) {
	if d.kindCh == nil {
		return
	}
	for _, l := range all {
		// SVR secondary update on one of our feeds: the auction winner priced it inside its own tx (R2b)
		if len(l.Topics) > 0 && strings.EqualFold(l.Topics[0], oracle.TopicSecondaryRoundIdUpdated) {
			if agg, err := oracle.ParseAddr(l.Address); err == nil && len(d.osy.S.ByAgg[agg]) > 0 {
				d.recordKind([2]string{l.Address, "transmitSecondary"}, l.BlockNumber)
			}
			continue
		}
		if len(l.Topics) == 0 || !strings.EqualFold(l.Topics[0], oracle.TopicAnswerUpdated) || d.kindSeen[l.TxHash] {
			continue
		}
		agg, err := oracle.ParseAddr(l.Address)
		if err != nil || len(d.osy.S.ByAgg[agg]) == 0 {
			continue
		}
		d.kindSeen[l.TxHash] = true
		tx, aggS := l.TxHash, l.Address
		go func() {
			c, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			var t struct {
				Input string `json:"input"`
			}
			kind := "unknown"
			if err := d.rpc.Call(c, "eth_getTransactionByHash", []any{tx}, &t); err == nil {
				if b, err := eth.ParseBytes(t.Input); err == nil {
					kind = updateKind(b)
				}
			}
			select {
			case d.kindCh <- [2]string{aggS, kind}:
			case <-ctx.Done():
			}
		}()
	}
}

func (d *detector) recordKind(k [2]string, block uint64) {
	d.kinds[k[1]]++
	if k[1] != "transmitSecondary" {
		return
	}
	a, err := oracle.ParseAddr(k[0])
	desc := k[0]
	if err == nil { // the name first: PollFeedsOf takes the feeds out of ByAgg (2026-10-28 alerts had no name)
		for _, f := range d.osy.S.ByAgg[a] {
			desc = orAddr(f.Desc, f.Proxy) + " (" + k[0] + ")"
		}
		d.osy.PollFeedsOf(a) // SVR feed: its answer can change without an event -> poll it
	}
	if d.svrAlerted[k[0]] {
		return
	}
	d.svrAlerted[k[0]] = true
	d.alert("RULE", block, fmt.Sprintf("SVR update (transmitSecondary) on our feed %s: liquidations on it may now be an OEV auction, not a speed race - check before trusting its numbers", desc))
	if err == nil && d.svrPath != "" {
		d.svrFeeds = append(d.svrFeeds, a)
		if err := saveSVRFeeds(d.svrPath, d.svrFeeds); err != nil {
			d.out.Printf("WARN   could not save the SVR feed list %s: %v\n", d.svrPath, err)
		}
	}
}

// allLogs is every followed log of the block: the same ONE eth_getLogs the
// syncers read from (cached by block hash).
func (d *detector) allLogs(ctx context.Context, hash string) ([]eth.Log, error) {
	return d.logs.all(ctx, hash)
}

// trackMarket starts pricing a market (W2.5: created now, or got its first
// borrower) and alerts on a new one.
func (d *detector) trackMarket(ctx context.Context, id morpho.ID, b chain.Header, created bool) {
	m := d.ms.S.Markets[id]
	if m == nil {
		return
	}
	if d.tried == nil {
		d.tried = map[morpho.ID]bool{}
	}
	d.tried[id] = true // one try per market: a broken oracle must not cost a call every block
	d.learnMeta(ctx, d.osy.Read, []oracle.Addr{oracle.Addr(m.Params.CollateralToken), oracle.Addr(m.Params.LoanToken)}, b.Hash)
	o, err := d.osy.Track(ctx, oraclesync.MarketRef{ID: id, Oracle: oracle.Addr(m.Params.Oracle)}, b.Hash)
	price := "no oracle"
	if err == nil {
		price = "price() " + map[bool]string{true: "answers", false: "REVERTS"}[o.OK]
		if o.OK {
			coll, loan := d.meta[oracle.Addr(m.Params.CollateralToken)], d.meta[oracle.Addr(m.Params.LoanToken)]
			price += " = " + humanPrice(&o.Price, coll, loan) + " " + loan.symbol + " per " + coll.symbol
		}
	}
	if !created {
		d.out.Printf("TRACK  block %d: market %s %s got debt: now priced (%s)\n", b.Number, d.pair(m), id.String()[:10], price)
		return
	}
	d.newMarkets++
	lif, _ := morpho.LIF(&m.Params.LLTV)
	bonus := (liq.Float(lif)/1e18 - 1) * 100
	d.alert("MARKET", b.Number, fmt.Sprintf("NEW Morpho market %s %s: LLTV %.1f%%, bonus %.2f%%, oracle %s (%s), IRM %s",
		d.pair(m), id.String()[:10], liq.Float(&m.Params.LLTV)/1e16, bonus, m.Params.Oracle, price, m.Params.IRM))
}

// rules prints W2.7 alerts for the governance / risk events in a block.
func (d *detector) rules(ctx context.Context, all []eth.Log, b chain.Header) {
	conf := ""
	if d.as != nil {
		conf = strings.ToLower(d.as.Configurator)
	}
	for _, l := range all {
		if len(l.Topics) == 0 {
			continue
		}
		t0 := strings.ToLower(l.Topics[0])
		asset := func() string {
			if len(l.Topics) < 2 {
				return "?"
			}
			w := topicWord(l.Topics[1])
			var a [20]byte
			copy(a[:], w[12:])
			return d.sym(a)
		}
		word := func(i int) string {
			if len(l.Data) < 32*(i+1) {
				return "?"
			}
			return new(uint256.Int).SetBytes32(l.Data[32*i : 32*i+32]).Dec()
		}
		switch {
		case l.Address == d.aaveOracle && t0 == aave.TopicAssetSourceUpdated:
			src := "?"
			if len(l.Topics) >= 3 {
				w := topicWord(l.Topics[2])
				src = fmt.Sprintf("0x%x", w[12:])
			}
			d.alert("RULE", b.Number, fmt.Sprintf("Aave price source of %s -> %s: a new feed (could be SVR / OEV: check by hand before trusting Aave numbers)", asset(), src))
		case conf != "" && l.Address == conf:
			name, ok := aave.RuleEvents[t0]
			if !ok {
				continue // caps, rate strategy, ...: aavesync reloads reserves anyway
			}
			what := fmt.Sprintf("Aave %s %s", name, asset())
			if t0 == aave.TopicEModeCategoryAdded && len(l.Topics) >= 2 {
				what = fmt.Sprintf("Aave EModeCategoryAdded id %d: LTV %s, liquidation threshold %s, bonus %s (bps)",
					topicWord(l.Topics[1])[31], word(0), word(1), word(2))
			}
			switch t0 {
			case aave.TopicCollateralConfigChg:
				what += fmt.Sprintf(": LTV %s, liquidation threshold %s, bonus %s (bps)", word(0), word(1), word(2))
			case aave.TopicLiqProtocolFeeChanged:
				what += fmt.Sprintf(": protocol fee %s -> %s (bps of the bonus)", word(0), word(1))
			case aave.TopicEModeCollateralChg, aave.TopicEModeCategoryAdded:
				d.emodesDirty = true
			}
			d.alert("RULE", b.Number, what)
		case l.Address == d.morphoAddr && t0 == morpho.TopicEnableLltv && len(l.Data) >= 32:
			d.alert("RULE", b.Number, fmt.Sprintf("Morpho owner enabled a new LLTV %.2f%%: new markets can use it", liq.Float(new(uint256.Int).SetBytes32(l.Data[:32]))/1e16))
		case l.Address == d.morphoAddr && t0 == morpho.TopicEnableIrm:
			d.alert("RULE", b.Number, "Morpho owner enabled a new IRM")
		}
	}
}

// scanStamps: one decision round (the tip of a head).
type scanStamps struct {
	seen, applyStart, scanStart, morphoDone, decided time.Time
	built                                            time.Time // W3.4: calldata for every Morpho hit encoded (zero = no hit)
	txs                                              int
	st                                               liq.ScanStats
	aaveChecked, aaveCand                            int
}

// scan runs both detectors on the state at the end of `tip`.
// hotBuffer: a market is HOT when a position is within this share of its liquidation threshold
// (ASSUMED 10%: polled (non-Chainlink) prices rarely move 10% in the 30 s a cold oracle may wait).
const hotBuffer = 0.10

// updateHot marks the oracles of markets with a position near liquidation (C4): the oracle sync
// re-reads those every block, the others every --cold-every blocks.
func (d *detector) updateHot(now uint64) {
	if d.hotOracles == nil {
		d.hotOracles, d.hotKnown = map[oracle.Addr]bool{}, map[oracle.Addr]bool{}
	}
	clear(d.hotOracles)
	for id, m := range d.ms.S.Markets {
		o := d.osy.Markets[id]
		if o == nil || m.TotalBorrowShares.IsZero() {
			continue
		}
		d.hotKnown[o.Addr] = true
		if !o.OK || o.Price.IsZero() {
			d.hotOracles[o.Addr] = true // no usable price: keep trying every block
			continue
		}
		a, _, err := d.rates.AccrueFast(id, m, now)
		if err != nil {
			d.hotOracles[o.Addr] = true
			continue
		}
		d.hotBuf = d.idx.Above(id, liq.Threshold(&a, &o.Price)*(1-hotBuffer), d.hotBuf[:0])
		if len(d.hotBuf) > 0 {
			d.hotOracles[o.Addr] = true
		}
	}
}

// isHot: unknown oracles (a market tracked since the last scan) are hot until judged.
func (d *detector) isHot(a oracle.Addr) bool {
	return d.hotOracles == nil || d.hotOracles[a] || !d.hotKnown[a]
}

func (d *detector) scan(ctx context.Context, tip chain.Header, seen time.Time, live bool) scanStamps {
	var s scanStamps
	price := func(id morpho.ID) (*uint256.Int, bool) {
		o := d.osy.Markets[id]
		if o == nil || !o.OK {
			return nil, false
		}
		return &o.Price, true
	}
	var st liq.ScanStats
	d.hits, st = liq.ScanMorpho(d.ms.S, d.idx, tip.Timestamp, price, d.rates, d.hits[:0])
	s.st, d.lastStats, d.exactMarket = st, st, st.ExactRate
	s.morphoDone = time.Now()
	d.updateHot(tip.Timestamp) // after the stamp: not on the decision path
	keys := make([]morpho.PosKey, len(d.hits))
	for i := range d.hits {
		keys[i] = d.hits[i].Key
	}
	opened, closed := d.mTr.Update(tip.Number, s.morphoDone, keys, append([]liq.MorphoHit(nil), d.hits...))
	for _, f := range opened {
		d.printMorphoNew(f, tip, seen, live)
	}
	if d.mod != nil && len(d.m1Hits) > 0 { // after printing: the module runs in its own goroutine
		now, rest := d.splitNow(d.m1Hits)
		for _, b := range []struct {
			hits []liq.MorphoHit
			now  bool
		}{{now, true}, {rest, false}} { // "now" first: they are the ones that can still be sent
			if len(b.hits) > 0 {
				d.mod.submit(strategy.Event{Chain: d.cfg.Chain, Kind: strategy.NewBlock, Block: tip.Number, Seen: seen,
					Payload: &liquidation.Batch{Block: tip, Hits: b.hits, Env: d.snapshot(b.hits), Now: b.now}})
			}
		}
		d.m1Hits = nil // handed off: the next block starts a new slice
	}
	d.unstick(closed)
	for _, f := range closed {
		m := d.ms.S.Markets[f.Key.Market]
		why := "healthy again"
		if p := d.ms.S.Positions[f.Key]; p == nil || p.BorrowShares.IsZero() {
			why = "debt gone (liquidated / repaid)"
		}
		d.out.Printf("GONE   morpho %-18s %s after %d blocks: %s\n", d.pair(m), short(f.Key.User), tip.Number-f.FirstBlock, why)
	}

	if d.as != nil {
		aPrice := func(a aave.Addr) (float64, bool) {
			p := d.osy.S.Aave[oracle.Addr(a)]
			if p == nil {
				return 0, false
			}
			return liq.Float(p), true
		}
		var checked int
		// blocks (~10 s): interest alone can push an account over the line (run 2026-10-29: one Aave MISSED
		// between full passes at 30). Stage 2 is local exact math now (B6), so a full pass costs CPU, not RPC
		const aaveFullEvery = 5
		if d.aaveMoved || d.emodesDirty || d.aaveLastFull == 0 || tip.Number >= d.aaveLastFull+aaveFullEvery {
			d.est, checked, _ = liq.EstimateAave(d.as.S, tip.Timestamp, d.emodes, aPrice, d.est[:0])
			d.aaveMoved, d.aaveLastFull = false, tip.Number
			d.aaveFull++
		} else {
			if d.aaveDirty == nil {
				d.aaveDirty = map[aave.Addr]bool{}
			}
			for k := range d.aTr.Live { // flagged accounts stay checked every block (so GONE is seen)
				d.aaveDirty[k] = true
			}
			d.est, checked, _ = liq.EstimateAaveUsers(d.as.S, d.aaveDirty, tip.Timestamp, d.emodes, aPrice, d.est[:0])
			d.aavePartial++
		}
		clear(d.aaveDirty)
		s.aaveChecked, s.aaveCand = checked, len(d.est)
		var aKeys []aave.Addr
		var aHits []aaveHit
		if len(d.est) > 0 {
			// B6: local exact HF when the start-up self-test proved a variant; the
			// Pool's getUserAccountData (1 eth_call) only for users we cannot compute
			var ask []int
			for i := range d.est {
				if d.aaveMath != liq.AaveNone {
					if u := d.as.S.Users[d.est[i].User]; u != nil {
						if hf, ok := liq.AaveHF(d.as.S, u, tip.Timestamp, d.emodes, d.aavePriceExact, d.aaveMath); ok {
							d.aaveLocal++
							if hf.Lt(uint256.NewInt(1e18)) {
								h := aaveHit{Est: d.est[i], HF: liq.Float(&hf) / 1e18}
								h.Best = liq.BestAave(&h.Est, h.HF, liq.Float(&d.osy.AaveUnit))
								aKeys, aHits = append(aKeys, h.Est.User), append(aHits, h)
							}
							continue
						}
					}
				}
				ask = append(ask, i)
			}
			if len(ask) > 0 {
				calls := make([]multicall.Call, len(ask))
				for j, i := range ask {
					calls[j] = multicall.Call{Target: d.pool, Data: aave.UserAccountDataCall(d.est[i].User)}
				}
				c, cancel := context.WithTimeout(ctx, 2*time.Second)
				var res []multicall.Result
				var err error
				for at := 0; at < len(calls) && err == nil; at += 200 { // big multicalls hit the node's eth_call limits
					var r []multicall.Result
					r, err = multicall.Do(c, d.hot, d.mc, calls[at:min(at+200, len(calls))], map[string]any{"blockHash": tip.Hash})
					res = append(res, r...)
				}
				cancel()
				if err != nil {
					d.aaveExactFail++
				} else {
					d.aaveRPC += len(ask)
					for j, r := range res {
						if !r.OK {
							continue
						}
						hf, err := aave.ParseHealthFactor(r.Data)
						if err != nil || !hf.Lt(uint256.NewInt(1e18)) {
							continue
						}
						h := aaveHit{Est: d.est[ask[j]], HF: liq.Float(&hf) / 1e18}
						h.Best = liq.BestAave(&h.Est, h.HF, liq.Float(&d.osy.AaveUnit))
						aKeys, aHits = append(aKeys, h.Est.User), append(aHits, h)
					}
				}
			}
		}
		opened, closed := d.aTr.Update(tip.Number, time.Now(), aKeys, aHits)
		for _, f := range opened {
			if !live || d.firstLive == 0 || tip.Number <= d.firstLive {
				d.aStuck[f.Key] = true
				continue
			}
			h := f.Hit
			if h.Best.BonusUSD < d.minGross {
				d.nDust++
				continue
			}
			d.out.Printf("NEW    aave   %-18s %s HF %.4f (EXACT) · cover %s of %s · GROSS %s (ESTIMATED; Aave Base = Chainlink SVR auction, R2)  block %d\n",
				d.sym(h.Best.Coll)+"/"+d.sym(h.Best.Debt), short(f.Key), h.HF, usd(h.Best.DebtToCover/liq.Float(&d.osy.AaveUnit), true), d.sym(h.Best.Debt),
				usd(h.Best.BonusUSD, true), tip.Number)
			d.out.Row("hits", "aave", "NEW", fmt.Sprint(tip.Number), fmt.Sprint(tip.Timestamp), fmt.Sprint(time.Since(seen).Milliseconds()),
				f.Key.String(), d.sym(h.Best.Coll)+"/"+d.sym(h.Best.Debt), fmt.Sprintf("%.6f", h.HF), "", "", "", "", fmt.Sprintf("%.2f", h.Best.BonusUSD))
		}
		for _, f := range closed {
			delete(d.aStuck, f.Key) // see unstick
			d.out.Printf("GONE   aave   %s after %d blocks\n", short(f.Key), tip.Number-f.FirstBlock)
		}
	}
	s.decided = time.Now()
	d.buildTxs(&s)
	if d.wait != nil && d.mod != nil && live {
		d.anticipate(tip) // after the stamps: not on the decision path of real hits
	}
	if d.svr != nil && d.mod != nil && live {
		d.anticipateSVR(tip) // W6.6: leftover plans for the primary rounds of this scan
	}
	return s
}

// unstick (AUDIT 2026-11-24): "stuck" = unhealthy when we started (left alone by every bot so far), so no plan. It
// was never cleared: a position that later turned healthy (repaid, price up) and came back NEAR liquidation was
// skipped by the waiting planner for the whole run (A1: 5 days, 16 STUCK liquidations by others on Nov 21). A flag
// that closes (healthy again, debt gone) ends it: the next time the position is a normal one.
func (d *detector) unstick(closed []*liq.Flag[morpho.PosKey, liq.MorphoHit]) {
	for _, f := range closed {
		delete(d.stuck, f.Key)
	}
}

// buildTxs (W3.4): encode our Liquidator call for every Morpho hit, as the executor will.
// Not yet in it: the sell route search and signing (W5) - the route is empty here.
func (d *detector) buildTxs(s *scanStamps) {
	if len(d.hits) == 0 {
		return
	}
	deadline := uint64(s.decided.Unix()) + 60
	for i := range d.hits {
		h := &d.hits[i]
		d.txBuf = liqtx.AppendLiquidateMorpho(d.txBuf[:0], &h.Market.Params, h.Key.User,
			&h.Liq.SeizedAssets, &uint256.Int{}, &uint256.Int{}, deadline, nil)
		s.txs++
	}
	s.built = time.Now()
}

func (d *detector) printMorphoNew(f *liq.Flag[morpho.PosKey, liq.MorphoHit], tip chain.Header, seen time.Time, live bool) {
	h := f.Hit
	m := &h.Market
	if !live || d.firstLive == 0 || tip.Number <= d.firstLive {
		d.stuck[f.Key] = true // unhealthy before we watched: left alone by every bot so far
		return
	}
	coll, loan := d.meta[oracle.Addr(m.Params.CollateralToken)], d.meta[oracle.Addr(m.Params.LoanToken)]
	if v := d.verdict(f.Key.Market, m); !v.OK {
		d.nUnverified++
		d.out.Row("hits", "morpho", "UNVERIFIED", fmt.Sprint(tip.Number), fmt.Sprint(tip.Timestamp), "",
			f.Key.Market.String()[:10]+":"+f.Key.User.String(), d.pair(m), "", "", "", "", "", v.Reason)
		return
	}
	loanUSD := d.usdOf(m.Params.LoanToken)
	grossUSD := amount(&h.Liq.Bonus, loan.decimals) * loanUSD
	if !math.IsNaN(grossUSD) && grossUSD < d.minGross {
		d.nDust++
		return
	}
	d.confirmEarly(f.Key, seen) // W5.1c: had we flagged it from a Flashblock already?
	if d.mod != nil {
		d.m1Hits = append(d.m1Hits, h) // a copy: verified, live, not dust
	}
	hf := liq.Float(&h.Health.MaxBorrow) / math.Max(liq.Float(&h.Health.Borrowed), 1)
	kind := "repay all"
	if h.Liq.BySeize {
		kind = "seize all collateral"
		if h.Liq.BadDebt {
			kind += " (+ bad debt)"
		}
	}
	tag := ""
	d.out.Printf("NEW    morpho %-18s %s HF %.4f · debt %s %s · %s: seize %s %s, repay %s %s · GROSS %s %s = %s  block %d%s\n",
		d.pair(m), short(f.Key.User), hf, f6(amount(&h.Health.Borrowed, loan.decimals)), loan.symbol, kind,
		f6(amount(&h.Liq.SeizedAssets, coll.decimals)), coll.symbol, f6(amount(&h.Liq.RepaidAssets, loan.decimals)), loan.symbol,
		f6(amount(&h.Liq.Bonus, loan.decimals)), loan.symbol, usd(grossUSD, !math.IsNaN(grossUSD)), tip.Number, tag)
	key := f.Key.Market.String()[:10] + ":" + f.Key.User.String()
	d.out.Row("hits", "morpho", "NEW", fmt.Sprint(tip.Number), fmt.Sprint(tip.Timestamp), fmt.Sprint(time.Since(seen).Milliseconds()),
		key, d.pair(m), fmt.Sprintf("%.6f", hf), h.Health.Borrowed.Dec(), h.Liq.SeizedAssets.Dec(), h.Liq.RepaidAssets.Dec(),
		h.Liq.Bonus.Dec(), fmt.Sprintf("%.4f", grossUSD))
	if d.nw == nil || (!math.IsNaN(grossUSD) && grossUSD < d.netMin) {
		return
	}
	j := netJob{key: short(f.Key.User), block: tip, label: d.pair(m), coll: dexquote.Addr(m.Params.CollateralToken),
		loan: dexquote.Addr(m.Params.LoanToken), collSym: coll.symbol, collDec: coll.decimals, loanDec: loan.decimals,
		loanUSD: loanUSD, ethUSD: d.usdOf(mustAddr(d.cfg.Addr("weth"))), grossUSD: grossUSD,
		sym: func(a dexquote.Addr) string { return d.sym(a) }}
	for _, bps := range netBps {
		l, err := morpho.LiqPart(&h.Pos, m, &h.Price, &h.Liq, bps)
		if err != nil {
			continue
		}
		j.sizes = append(j.sizes, liq.NetSize{Bps: bps, Seized: l.SeizedAssets, Repaid: l.RepaidAssets})
	}
	if len(j.sizes) > 0 && j.sizes[0].Bps == 10000 {
		d.nw.submit(j)
	}
}

func mustAddr(s string) [20]byte {
	a, _ := dexquote.ParseAddr(s)
	return a
}

// winnerGas reads the gasUsed of a real liquidation tx in the background
// (B5). Their median replaces the ASSUMED gas in NET once 5 are known.
// winnerGas reads a real winning liquidation tx's gas PER LIQUIDATION (B5): tx gasUsed / the number of
// Morpho Liquidate logs in it. Winners batch (run 2026-10-29: whole-tx median 1.9M gas, OBSERVED), and a batch tx
// is classified once per borrower, so each tx is read once (gasSeen) and divided by its liquidation count.
func (d *detector) winnerGas(ctx context.Context, tx string) {
	if d.gasCh == nil || tx == "" {
		return
	}
	if d.gasSeen == nil {
		d.gasSeen = map[string]bool{}
	}
	if d.gasSeen[tx] || len(d.gasSeen) > 100_000 {
		return
	}
	d.gasSeen[tx] = true
	go func() {
		c, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		var r struct {
			GasUsed  string `json:"gasUsed"`
			To       string `json:"to"`
			GasPrice string `json:"effectiveGasPrice"`
			Block    string `json:"blockNumber"`
			Status   string `json:"status"`
			Logs     []struct {
				Address string   `json:"address"`
				Topics  []string `json:"topics"`
			} `json:"logs"`
		}
		if err := d.rpc.Call(c, "eth_getTransactionReceipt", []any{tx}, &r); err != nil || r.Status != "0x1" {
			return
		}
		g, err := strconv.ParseUint(strings.TrimPrefix(r.GasUsed, "0x"), 16, 64)
		if err != nil || g == 0 {
			return
		}
		per := gasPerLiq(g, d.morphoAddr, r.Logs)
		if per == 0 {
			return
		}
		w := winnerInfo{tx: tx, gasUsed: g, perLiq: per, liqs: int(g / per)}
		t0 := make([]string, 0, len(r.Logs))
		for _, l := range r.Logs {
			if len(l.Topics) > 0 {
				t0 = append(t0, l.Topics[0])
			}
		}
		w.auction = isAuctionTx(r.To, t0)
		w.block, _ = strconv.ParseUint(strings.TrimPrefix(r.Block, "0x"), 16, 64)
		// W6.1 bid audit: what the winner paid per gas above the base fee (one block read per winning tx)
		var h struct {
			BaseFee string `json:"baseFeePerGas"`
		}
		if r.Block != "" && d.rpc.Call(c, "eth_getBlockByNumber", []any{r.Block, false}, &h) == nil {
			w.prioWei, w.prioOK = priorityPerGas(r.GasPrice, h.BaseFee)
		}
		select {
		case d.gasCh <- w:
		case <-ctx.Done():
		}
	}()
}

// winnerInfo is one real winning liquidation tx (B5 gas + W6.1 fee), read in the background.
type winnerInfo struct {
	tx      string
	block   uint64
	gasUsed uint64
	perLiq  uint64
	liqs    int
	prioWei uint64 // effectiveGasPrice - base fee (wei per gas)
	prioOK  bool
	auction bool // won by the SVR auction (Atlas / SecondaryRoundIdUpdated in the tx): not a public race
}

// priorityPerGas: effectiveGasPrice - baseFee from hex strings (false when unknown). Pure: tested.
func priorityPerGas(price, base string) (uint64, bool) {
	p, err1 := strconv.ParseUint(strings.TrimPrefix(price, "0x"), 16, 64)
	b, err2 := strconv.ParseUint(strings.TrimPrefix(base, "0x"), 16, 64)
	if err1 != nil || err2 != nil || price == "" || base == "" || p < b {
		return 0, false
	}
	return p - b, true
}

// recordWinner keeps the winner's fee for the bid audit and writes winners.csv (main loop goroutine).
func (d *detector) recordWinner(w winnerInfo) {
	if d.winPrio == nil {
		d.winPrio = map[string]uint64{}
	}
	if w.prioOK && len(d.winPrio) < 200_000 {
		d.winPrio[w.tx] = w.prioWei
	}
	if d.dsh != nil && w.prioOK {
		d.dsh.races.winner(w.tx, float64(w.prioWei)/1e9, w.liqs, w.auction)
	}
	d.auction.onWinner(w.tx, w.auction)
	prio := ""
	if w.prioOK {
		prio = fmt.Sprint(w.prioWei)
	}
	d.out.Row("winners", w.tx, fmt.Sprint(w.block), fmt.Sprint(w.gasUsed), fmt.Sprint(w.liqs), fmt.Sprint(w.perLiq), prio)
}

// gasPerLiq: tx gas / Morpho Liquidate logs in it (0 = none: not a Morpho liquidation tx).
func gasPerLiq(gas uint64, morphoAddr string, logs []struct {
	Address string   `json:"address"`
	Topics  []string `json:"topics"`
}) uint64 {
	n := uint64(0)
	for _, l := range logs {
		if strings.EqualFold(l.Address, morphoAddr) && len(l.Topics) > 0 && strings.EqualFold(l.Topics[0], morpho.TopicLiquidate) {
			n++
		}
	}
	if n == 0 {
		return 0
	}
	return gas / n
}

func (d *detector) recordGas(g uint64) {
	d.gasSamples = append(d.gasSamples, g)
	if d.nw != nil && len(d.gasSamples) >= 5 {
		s := append([]uint64(nil), d.gasSamples...)
		sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
		d.nw.gasObs.Store(s[len(s)/2])
	}
}

// refreshRates re-reads every borrowed market's IRM borrowRateView at the
// tip in the background (B4; every 3rd drift tick = 3 min). Markets of an unproven
// IRM accrue with this last rate between refreshes (ESTIMATED, <= 3 min of
// drift). Markets of a proven IRM (3c) are re-proven with the same reads:
// our AdaptiveRate on a copy of the tip state must equal the IRM's answer.
func (d *detector) refreshRates(ctx context.Context, tip chain.Header) {
	var ids []morpho.ID
	var calls []multicall.Call
	snap := morpho.NewState()
	at := map[morpho.ID]*big.Int{}
	for id, m := range d.ms.S.Markets {
		if m.TotalBorrowAssets.IsZero() || m.Params.IRM == (morpho.Addr{}) {
			continue
		}
		ids = append(ids, id)
		calls = append(calls, multicall.Call{Target: m.Params.IRM.String(), Data: morpho.BorrowRateViewCall(m)})
		if rt := d.rates.RateAt(id, m); rt != nil {
			mc := *m
			snap.Markets[id], at[id] = &mc, new(big.Int).Set(rt)
		}
	}
	go func() {
		c, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		res, err := d.osy.ReadSlow(c, calls, tip.Hash)
		if err != nil {
			return
		}
		out := rateRefresh{block: tip.Number, rates: map[morpho.ID]uint256.Int{}}
		for i, r := range res {
			if r.OK && len(r.Data) >= 32 {
				var v uint256.Int
				v.SetBytes32(r.Data[:32])
				out.rates[ids[i]] = v
			}
		}
		_, out.proof = liq.ProveIRM(snap, at, out.rates, tip.Timestamp)
		select {
		case d.rateCh <- out:
		default:
		}
	}()
}

type rateRefresh struct {
	block uint64
	rates map[morpho.ID]uint256.Int
	proof map[morpho.Addr]liq.IRMProof // re-proof of the proven IRMs at that block
}

// applyIRMProof demotes an IRM whose exact rate stopped matching (a new IRM
// version behind the same address cannot happen - IRMs are immutable - but a
// bug in our event following can): its markets go back to the estimate.
func (d *detector) applyIRMProof(r rateRefresh) {
	for irm, p := range r.proof {
		if p.Match == p.Markets || !d.rates.Exact[irm] {
			continue
		}
		delete(d.rates.Exact, irm)
		d.irmDemoted++
		d.alert("DRIFT", r.block, fmt.Sprintf("exact IRM rate of %s differs from borrowRateView for %d of %d markets (first %x): back to the last known rate", irm, p.Markets-p.Match, p.Markets, p.FirstBad[:4]))
	}
}

// followIRM keeps rateAtTarget exact: every Morpho interest accrual on a
// proven AdaptiveCurveIrm emits BorrowRateUpdate(id, avgRate, rateAtTarget).
func (d *detector) followIRM(all []eth.Log) {
	if d.rates == nil || len(d.rates.Exact) == 0 {
		return
	}
	for _, l := range all {
		if len(l.Topics) == 0 || !strings.EqualFold(l.Topics[0], morpho.TopicBorrowRateUpdate) {
			continue
		}
		a, err := oracle.ParseAddr(l.Address)
		if err != nil || !d.rates.Exact[morpho.Addr(a)] {
			continue
		}
		if id, rt, ok := morpho.ParseBorrowRateUpdate(l.Topics, l.Data); ok {
			if d.rates.At == nil {
				d.rates.At = map[morpho.ID]*big.Int{}
			}
			d.rates.At[id] = rt
		}
	}
}

func (d *detector) classifyMorpho(x morphoLiq, b chain.Header, live bool) {
	m := d.ms.S.Markets[x.key.Market]
	pair := "?"
	if m != nil {
		pair = d.pair(m)
	}
	cls, leadB, leadMs := "", int64(0), int64(0)
	f := d.mTr.Find(x.key)
	switch {
	case d.stuck[x.key]:
		cls = ClsStuck
	case m != nil && !d.verdict(x.key.Market, m).OK:
		cls = ClsUnverified
	case f != nil && f.FirstBlock < b.Number:
		cls, leadB, leadMs = ClsSeen, int64(b.Number-f.FirstBlock), int64(b.Timestamp)*1000-f.FirstSeen.UnixMilli()
	case !live || d.firstLive == 0 || b.Number <= d.firstLive:
		cls = ClsEarly
	case x.pre == nil || !x.preOK:
		cls = ClsUntracked
	default:
		a, err := morpho.Accrued(&x.preM, &x.preM.PrevBorrowRate, b.Timestamp)
		if x.preRate != nil {
			a, err = morpho.AccruedExact(&x.preM, x.preRate, b.Timestamp)
		}
		hBefore, err1 := morpho.CheckHealth(x.pre, &a, &x.prePrice)
		o := d.osy.Markets[x.key.Market]
		switch {
		case err != nil || err1 != nil:
			cls = ClsUnexplained
		case !hBefore.Healthy:
			cls = ClsMissed
		case x.auction:
			cls = ClsAuction
		case o != nil && o.OK:
			if hAfter, err := morpho.CheckHealth(x.pre, &a, &o.Price); err == nil && !hAfter.Healthy {
				cls = ClsSameBlock
			} else {
				cls = ClsUnexplained
			}
		default:
			cls = ClsUnexplained
		}
		if cls == ClsUnexplained && polledPrice(o) {
			cls = ClsPolled
		}
	}
	if cls == ClsMissed && m != nil && d.dustMiss(m.Params.LoanToken, x.repaid) {
		cls = ClsMissedDust
	}
	repUSD, gross := -1.0, -1.0
	if m != nil {
		repUSD = d.amountUSD(m.Params.LoanToken, x.repaid)
		if lif, err := morpho.LIF(&m.Params.LLTV); err == nil && repUSD >= 0 { // GROSS = repaid x (LIF - 1), ESTIMATED USD
			gross = repUSD * (liq.Float(lif)/1e18 - 1)
		}
	}
	d.race(x.key, b, x.tx, cls, gross)
	d.classes[cls]++
	d.mon.liq("morpho", cls, live, fmt.Sprintf("morpho %s %s block %d tx %s ($%.0f repaid)", pair, short(x.key.User), b.Number, x.tx, repUSD), repUSD)
	var loan, coll tokenMeta
	if m != nil {
		loan, coll = d.meta[oracle.Addr(m.Params.LoanToken)], d.meta[oracle.Addr(m.Params.CollateralToken)]
	}
	lead := ""
	if cls == ClsSeen {
		lead = fmt.Sprintf(" %d blocks (%.1f s) before ✓", leadB, float64(leadMs)/1000)
	}
	d.winnerGas(d.ctx, x.tx)
	d.out.Printf("LIQ    morpho %-18s %s block %d by %s: repaid %s %s, seized %s %s · %s%s  tx %s\n", pair, short(x.key.User), b.Number,
		short(x.caller), f6(amount(&x.repaid, loan.decimals)), loan.symbol, f6(amount(&x.seized, coll.decimals)), coll.symbol, cls, lead, x.tx)
	d.out.Row("liquidations", "morpho", fmt.Sprint(b.Number), x.tx, x.key.Market.String()[:10]+":"+x.key.User.String(), pair, cls,
		fmt.Sprint(leadB), fmt.Sprint(leadMs), x.repaid.Dec(), x.seized.Dec(), fmt.Sprintf("0x%x", x.caller))
}

// classifyAave: flagged before -> SEEN; else the Pool's own health factor
// at the PARENT block decides MISSED (< 1 before) vs SAME-BLOCK. Runs in the
// background (one eth_call), the answer comes back on d.aaveCls.
func (d *detector) classifyAave(ctx context.Context, b chain.Header, user, coll, debt aave.Addr, caller [20]byte, covered uint256.Int, tx string, live bool) {
	c := aaveClass{block: b, user: user, tx: tx, caller: caller, coll: coll, debt: debt, covered: covered}
	if d.aStuck[user] {
		c.class = ClsStuck
		d.recordAaveClass(c)
		return
	}
	if f := d.aTr.Find(user); f != nil && f.FirstBlock < b.Number {
		c.class = ClsSeen
		d.recordAaveClass(c)
		return
	}
	if !live || d.firstLive == 0 || b.Number <= d.firstLive {
		c.class = ClsEarly
		d.recordAaveClass(c)
		return
	}
	d.aavePending++
	go func() {
		cx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		res, err := multicall.Do(cx, d.rpc, d.mc, []multicall.Call{{Target: d.pool, Data: aave.UserAccountDataCall(user)}}, map[string]any{"blockHash": b.Parent})
		c.class = ClsUnexplained
		if err == nil && res[0].OK {
			if hf, err := aave.ParseHealthFactor(res[0].Data); err == nil {
				c.hf = liq.Float(&hf) / 1e18
				c.class = ClsSameBlock
				if hf.Lt(uint256.NewInt(1e18)) {
					c.class = ClsMissed
				}
			}
		}
		select {
		case d.aaveCls <- c:
		case <-ctx.Done():
		}
	}()
}

func (d *detector) recordAaveClass(c aaveClass) {
	if c.class != ClsSeen && c.class != ClsEarly && d.aavePending > 0 {
		d.aavePending--
	}
	if c.class == ClsMissed && d.dustMiss(c.debt, c.covered) {
		c.class = ClsMissedDust
	}
	d.classes[c.class]++
	repUSD := d.amountUSD(c.debt, c.covered)
	d.mon.liq("aave", c.class, true, fmt.Sprintf("aave %s block %d tx %s ($%.0f repaid)", short(c.user), c.block.Number, c.tx, repUSD), repUSD)
	extra := ""
	switch c.class {
	case ClsSeen:
		f := d.aTr.Find(c.user)
		extra = fmt.Sprintf(" %d blocks before ✓", c.block.Number-f.FirstBlock)
	case ClsSameBlock, ClsMissed:
		extra = fmt.Sprintf(" (HF at block %d = %.4f, EXACT)", c.block.Number-1, c.hf)
	}
	dec := uint8(0)
	if m, ok := d.meta[oracle.Addr(c.debt)]; ok {
		dec = m.decimals
	}
	d.out.Printf("LIQ    aave   %-18s %s block %d by %s: covered %s %s · %s%s  tx %s\n", d.sym(c.coll)+"/"+d.sym(c.debt), short(c.user),
		c.block.Number, short(c.caller), f6(amount(&c.covered, dec)), d.sym(c.debt), c.class, extra, c.tx)
	d.out.Row("liquidations", "aave", fmt.Sprint(c.block.Number), c.tx, c.user.String(), d.sym(c.coll)+"/"+d.sym(c.debt), c.class,
		"", "", c.covered.Dec(), "", fmt.Sprintf("0x%x", c.caller))
}

// dustMiss: a MISSED liquidation whose bonus cannot reach min-gross-usd. The bonus is at most ~10 % of the
// repaid / covered debt (ASSUMED upper bound: Morpho LIF max 15 % at low LLTV is rare; Aave Base bonuses 5-10 %),
// so 10 % of the debt value below min-gross = dust. Unknown price -> not dust (never hide a real miss).
// amountUSD: a token amount in USD at the DefiLlama price; -1 = unknown token or price.
func (d *detector) amountUSD(token [20]byte, amount uint256.Int) float64 {
	m, ok := d.meta[oracle.Addr(token)]
	px := d.usdOf(token)
	if !ok || !m.ok || !(px > 0) {
		return -1
	}
	return liq.Float(&amount) / math.Pow10(int(m.decimals)) * px
}

func (d *detector) dustMiss(debtToken [20]byte, amount uint256.Int) bool {
	m, ok := d.meta[oracle.Addr(debtToken)]
	px := d.usdOf(debtToken)
	if !ok || !m.ok || !(px > 0) {
		return false
	}
	return liq.Float(&amount)/math.Pow10(int(m.decimals))*px*0.10 < d.minGross
}

// race (W6.1 shadow): a real Morpho liquidation vs what M1 had decided about that position before it.
//
//	in-time   M1 would have sent (dry-run) in an EARLIER block: we would have competed (waiting = validity plan)
//	late      M1's first would-send decision was in the same block or after
//	dropped   M1 saw it but never would have sent (size cap, no route, no margin ... see our_last_action)
//	no-plan   M1 never saw this position (dust, unverified market, not detected)
func (d *detector) race(k morpho.PosKey, b chain.Header, tx, cls string, grossUSD float64) {
	if d.mod == nil || cls == ClsEarly {
		return
	}
	if d.raceN == nil {
		d.raceN = map[string]int{}
	}
	ps, ok := d.mod.lookup(k)
	r := "no-plan"
	switch {
	case !ok:
	case ps.firstSend == 0:
		r = "dropped"
	case ps.firstSend < b.Number:
		r = "in-time"
		if ps.waiting {
			r = "in-time-waiting"
		}
	default:
		r = "late"
	}
	d.raceN[r]++
	d.auction.note(tx, k.Market)
	d.mon.raceVerdict(r)
	if r == "in-time-waiting" && d.dsh != nil && d.dsh.lanes != nil && onLane(d.dsh.lanes(), k) {
		// AUDIT 2026-11-24: "in-time-waiting" = parked at SOME point before the race (maybe days ago, then queued
		// behind other plans). This one counts only a position whose tx sat on a lane when the race was seen.
		d.raceN["waiting-on-lane"]++
		d.mon.raceVerdict("waiting-on-lane")
	}
	if (r == "in-time" || r == "in-time-waiting") && len(d.raceBids) < 200_000 {
		d.raceBids = append(d.raceBids, raceBid{tx: tx, ourTip: ps.tip, waiting: ps.waiting})
	}
	if d.dsh != nil {
		pair := "?"
		if m := d.ms.S.Markets[k.Market]; m != nil {
			pair = d.pair(m)
		}
		d.dsh.races.add(raceView{T: time.Now().UnixMilli(), Block: b.Number, Tx: tx, Pair: pair, GrossUSD: grossUSD, Class: cls, Verdict: r,
			Last: ps.last, OurGwei: float64(ps.tip) / 1e9, NetUSD: float64(ps.net) / 100})
	}
	d.out.Row("races", fmt.Sprint(b.Number), tx, k.Market.String()[:10]+":"+k.User.String(), cls, r, fmt.Sprint(ps.firstSend),
		fmt.Sprint(ps.waiting), ps.last, fmt.Sprint(ps.net), fmt.Sprint(ps.tip), grossCell(grossUSD))
}

// splitNow (-m1-now-validity): the hits whose market is priced by a POLLED feed (SVR: the leftovers of an auction or
// of the fallback, results/57) may go out as "now" validity txs; the others stay normal hits. Off = all normal.
func (d *detector) splitNow(hits []liq.MorphoHit) (now, rest []liq.MorphoHit) {
	if !d.nowValidity {
		return nil, hits
	}
	if d.nowAll {
		return hits, nil
	}
	for _, h := range hits {
		if polledPrice(d.osy.Markets[h.Key.Market]) {
			now = append(now, h)
		} else {
			rest = append(rest, h)
		}
	}
	return now, rest
}

// polledPrice: is this oracle's price read by a poll (a polled oracle, or a feed with no usable event: SVR)? Such a
// price is fresh only at the batch's last block, so a liquidation in an earlier block of the range cannot be judged.
func polledPrice(o *oracle.Oracle) bool {
	if o == nil {
		return false
	}
	if o.Kind == oracle.KindPolled {
		return true
	}
	for _, f := range o.Feeds {
		if f != nil && f.Mode == oracle.FeedPolled {
			return true
		}
	}
	return false
}

// onLane: does a parked validity tx (or the one it replaced, still possibly in the pool) cover position k? Pure.
func onLane(parked []validity.Parked, k morpho.PosKey) bool {
	for _, p := range parked {
		for q := &p; q != nil; q = q.Old {
			if q.Key == "v:"+liquidation.PosGroup(k) { // the lane key of an event-feed plan = its first position
				return true
			}
			if keys, _, _, ok := liquidation.PlanInfo(q.Plan); ok && slices.Contains(keys, k) { // a batch's others
				return true
			}
		}
	}
	return false
}

// grossCell: races.csv gross_usd ("" = unknown: no market or no USD price).
func grossCell(g float64) string {
	if !(g >= 0) {
		return ""
	}
	return strconv.FormatFloat(g, 'f', 4, 64)
}

// raceBid is one in-time race: the tip per gas our dry-run plan would have paid.
type raceBid struct {
	tx      string
	ourTip  uint64
	waiting bool
}

// bidAudit (W6.1): of the in-time races whose winner's fee is known, how often our tip per gas was at least
// the winner's (in a validity race the highest fee per gas is promoted first; a tie's order is unknown).
// Pure: tested.
func bidAudit(bids []raceBid, prio map[string]uint64) (known, beat int, winP50, winP90, ourP50 uint64) {
	var win, ours []uint64
	for _, b := range bids {
		p, ok := prio[b.tx]
		if !ok {
			continue
		}
		known++
		if b.ourTip >= p {
			beat++
		}
		win, ours = append(win, p), append(ours, b.ourTip)
	}
	q := func(xs []uint64, f float64) uint64 {
		if len(xs) == 0 {
			return 0
		}
		sort.Slice(xs, func(i, j int) bool { return xs[i] < xs[j] })
		return xs[min(len(xs)-1, int(f*float64(len(xs))))]
	}
	return known, beat, q(win, 0.5), q(win, 0.9), q(ours, 0.5)
}

func gwei(w uint64) string { return strconv.FormatFloat(float64(w)/1e9, 'f', 4, 64) }

func (d *detector) bidLine() string {
	known, beat, w50, w90, o50 := bidAudit(d.raceBids, d.winPrio)
	if known == 0 {
		return fmt.Sprintf("%d in-time races, no winner fee known yet", len(d.raceBids))
	}
	return fmt.Sprintf("of %d in-time races with the winner's fee known, our tip >= the winner's in %d (%.0f %%) · winners' prio p50 %s / p90 %s gwei · ours p50 %s gwei (OBSERVED winners, our tip = dry-run bid)",
		known, beat, 100*float64(beat)/float64(known), gwei(w50), gwei(w90), gwei(o50))
}

func (d *detector) raceLine() string {
	if d.mod == nil {
		return "off (needs -modules m1)"
	}
	n := 0
	for _, v := range d.raceN {
		n += v
	}
	return fmt.Sprintf("%d real Morpho liquidations · in-time %d (waiting plan %d, on a lane at the race %d) · late %d · dropped %d · no-plan %d (races.csv; OBSERVED)",
		n, d.raceN["in-time"]+d.raceN["in-time-waiting"], d.raceN["in-time-waiting"], d.raceN["waiting-on-lane"], d.raceN["late"], d.raceN["dropped"], d.raceN["no-plan"])
}

func (d *detector) classLine() string {
	var parts []string
	for _, c := range []string{ClsSeen, ClsSameBlock, ClsMissed, ClsMissedDust, ClsUnexplained, ClsUntracked, ClsEarly, ClsStuck, ClsUnverified} {
		parts = append(parts, fmt.Sprintf("%s %d", c, d.classes[c]))
	}
	return strings.Join(parts, " · ")
}

func (d *detector) netDone() int64 {
	if d.nw == nil {
		return 0
	}
	return d.nw.Done.Load()
}

// ---- setup helpers ---------------------------------------------------

// seedRates reads each market's current borrow rate (IRM borrowRateView at
// T). Later AccrueInterest events replace it with the rate actually used.
func seedRates(ctx context.Context, read func(context.Context, []multicall.Call, string) ([]multicall.Result, error), s *morpho.State, blockHash string) (ok, failed int, views map[morpho.ID]uint256.Int) {
	var ids []morpho.ID
	var calls []multicall.Call
	for id, m := range s.Markets {
		if m.TotalBorrowAssets.IsZero() || m.Params.IRM == (morpho.Addr{}) {
			continue
		}
		ids = append(ids, id)
		calls = append(calls, multicall.Call{Target: m.Params.IRM.String(), Data: morpho.BorrowRateViewCall(m)})
	}
	views = map[morpho.ID]uint256.Int{}
	res, err := read(ctx, calls, blockHash)
	if err != nil {
		return 0, len(ids), views
	}
	for i, r := range res {
		if r.OK && len(r.Data) >= 32 {
			s.Markets[ids[i]].PrevBorrowRate.SetBytes32(r.Data[:32])
			views[ids[i]] = s.Markets[ids[i]].PrevBorrowRate
			ok++
		} else {
			failed++
		}
	}
	return ok, failed, views
}

// readRateAtTarget reads AdaptiveCurveIrm.rateAtTarget(id) for every market
// with debt. A market whose IRM has no such getter (another IRM) is left out.
func readRateAtTarget(ctx context.Context, read func(context.Context, []multicall.Call, string) ([]multicall.Result, error), s *morpho.State, blockHash string) map[morpho.ID]*big.Int {
	out := map[morpho.ID]*big.Int{}
	var ids []morpho.ID
	var calls []multicall.Call
	for id, m := range s.Markets {
		if m.TotalBorrowAssets.IsZero() || m.Params.IRM == (morpho.Addr{}) {
			continue
		}
		ids = append(ids, id)
		calls = append(calls, multicall.Call{Target: m.Params.IRM.String(), Data: morpho.RateAtTargetCall(id)})
	}
	res, err := read(ctx, calls, blockHash)
	if err != nil {
		return out
	}
	for i, r := range res {
		if v, ok := morpho.ParseRateAtTarget(r.Data); r.OK && ok && v.Sign() > 0 {
			out[ids[i]] = v
		}
	}
	return out
}

// irmLine is the startup self-test summary of the exact IRM rate (3c).
func irmLine(exact map[morpho.Addr]bool, proof map[morpho.Addr]liq.IRMProof, withRate int) string {
	n, bad := 0, []string{}
	for irm, p := range proof {
		if exact[irm] {
			n += p.Markets
		} else {
			bad = append(bad, fmt.Sprintf("%s %d/%d", irm.String()[:10], p.Match, p.Markets))
		}
	}
	sort.Strings(bad)
	l := fmt.Sprintf("exact AdaptiveCurveIrm rate: %d IRMs proven (our rate == borrowRateView for all %d of their markets, EXACT) · %d markets on other IRMs keep the last known rate (ESTIMATED)",
		len(exact), n, withRate-n)
	if len(bad) > 0 {
		l += fmt.Sprintf(" · NOT proven: %v", bad)
	}
	return l
}

func irmAddrs(exact map[morpho.Addr]bool) []string {
	out := make([]string, 0, len(exact))
	for a := range exact {
		out = append(out, a.String())
	}
	sort.Strings(out)
	return out
}

func countEModes(s *aave.State) int {
	seen := map[uint8]bool{}
	for _, u := range s.Users {
		if u.EMode != 0 {
			seen[u.EMode] = true
		}
	}
	return len(seen)
}

// readEModes reads the collateral config + bitmap of every eMode category
// a borrower uses. A category whose getters revert (older Pool) is left out:
// stage 1 then uses the lower reserve threshold, which only adds candidates.
func readEModes(ctx context.Context, read func(context.Context, []multicall.Call, string) ([]multicall.Result, error), pool string, s *aave.State, blockHash string) map[uint8]liq.EMode {
	out := map[uint8]liq.EMode{}
	var ids []uint8
	seen := map[uint8]bool{}
	for _, u := range s.Users {
		if u.EMode != 0 && !seen[u.EMode] {
			seen[u.EMode] = true
			ids = append(ids, u.EMode)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	var calls []multicall.Call
	for _, id := range ids {
		calls = append(calls, multicall.Call{Target: pool, Data: aave.EModeConfigCall(id)}, multicall.Call{Target: pool, Data: aave.EModeBitmapCall(id)})
	}
	if len(calls) == 0 {
		return out
	}
	res, err := read(ctx, calls, blockHash)
	if err != nil {
		return out
	}
	for i, id := range ids {
		c, b := res[2*i], res[2*i+1]
		if !c.OK || !b.OK || len(c.Data) < 96 || len(b.Data) < 32 {
			continue
		}
		var e liq.EMode
		lt, lb := new(uint256.Int).SetBytes32(c.Data[32:64]), new(uint256.Int).SetBytes32(c.Data[64:96])
		e.LT, e.LB = uint16(lt.Uint64()), uint16(lb.Uint64())
		e.Bitmap.SetBytes32(b.Data[:32])
		out[id] = e
	}
	return out
}

// ---- stage timing -------------------------------------------------------

// detStages: per decided block, OBSERVED wall clock.
//
//	seen ──apply (1 eth_getLogs + 1 multicall + Aave re-reads)──► scanStart
//	     ──morpho two-stage──► morphoDone ──aave pre-filter + exact call──► decided
type detStages struct {
	apply, morpho, aave, total                           []time.Duration
	build                                                []time.Duration // blocks with a Morpho hit only
	txs                                                  int
	markets, survivors, unhealthy, aaveChecked, aaveCand []float64
}

func (t *detStages) add(s scanStamps) {
	t.apply = append(t.apply, s.scanStart.Sub(s.seen))
	t.morpho = append(t.morpho, s.morphoDone.Sub(s.scanStart))
	t.aave = append(t.aave, s.decided.Sub(s.morphoDone))
	t.total = append(t.total, s.decided.Sub(s.seen))
	if !s.built.IsZero() {
		t.build = append(t.build, s.built.Sub(s.decided))
		t.txs += s.txs
	}
	t.markets = append(t.markets, float64(s.st.Markets))
	t.survivors = append(t.survivors, float64(s.st.Survivors))
	t.unhealthy = append(t.unhealthy, float64(s.st.Unhealthy))
	t.aaveChecked = append(t.aaveChecked, float64(s.aaveChecked))
	t.aaveCand = append(t.aaveCand, float64(s.aaveCand))
}

func (t *detStages) print(w io.Writer) {
	fmt.Fprintf(w, "stages over %d blocks (OBSERVED)\n", len(t.total))
	for _, r := range []struct {
		name string
		v    []time.Duration
	}{
		{"  seen -> state applied", t.apply},
		{"  morpho check (2 stages)", t.morpho},
		{"  aave check (+ exact call)", t.aave},
		{"  seen -> decided (total)", t.total},
	} {
		p50, p95, mx := pct(r.v)
		fmt.Fprintf(w, "%-34s p50 %8s  p95 %8s  max %8s\n", r.name, ms(p50), ms(p95), ms(mx))
	}
	if len(t.build) == 0 {
		fmt.Fprintf(w, "%-34s no Morpho hit this run (offline: go test -bench . ./internal/liqtx)\n", "  decided -> tx built (W3.4)")
		return
	}
	p50, p95, mx := pct(t.build)
	fmt.Fprintf(w, "%-34s p50 %8s  p95 %8s  max %8s  (%d txs in %d blocks; calldata only: no route search / signing yet)\n",
		"  decided -> tx built (W3.4)", ms(p50), ms(p95), ms(mx), t.txs, len(t.build))
}

func avg(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := 0.0
	for _, x := range v {
		s += x
	}
	return s / float64(len(v))
}

// proveAaveMath re-checks the local Aave HF against the chain for up to 100
// borrowers at the tip, in the background (every drift tick). Any mismatch
// switches stage 2 back to eth_call.
func (d *detector) proveAaveMath(ctx context.Context, tip chain.Header) {
	if d.as == nil || d.aaveMath == liq.AaveNone {
		return
	}
	type pick struct {
		u    aave.Addr
		ours uint256.Int
	}
	var picks []pick
	for a, u := range d.as.S.Users { // ours computed now, in the state owner goroutine
		if !u.Borrowing() {
			continue
		}
		if hf, ok := liq.AaveHF(d.as.S, u, tip.Timestamp, d.emodes, d.aavePriceExact, d.aaveMath); ok {
			picks = append(picks, pick{a, hf})
		}
		if len(picks) >= 100 {
			break
		}
	}
	calls := make([]multicall.Call, len(picks))
	for i, p := range picks {
		calls[i] = multicall.Call{Target: d.pool, Data: aave.UserAccountDataCall(p.u)}
	}
	go func() {
		c, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		r := aaveProof{block: tip.Number}
		res, err := d.osy.ReadSlow(c, calls, tip.Hash)
		if err != nil {
			return
		}
		for i, x := range res {
			chain, err := aave.ParseHealthFactor(x.Data)
			if !x.OK || err != nil {
				continue
			}
			r.n++
			if !chain.Eq(&picks[i].ours) {
				r.bad++
				if r.firstBad == "" {
					r.firstBad = fmt.Sprintf("%s ours %s chain %s", picks[i].u, picks[i].ours.Dec(), chain.Dec())
				}
			}
		}
		select {
		case d.aaveProofCh <- r:
		case <-ctx.Done():
		}
	}()
}

// onPoolPending (X9): one pending Swap / Mint / Burn of a book pool. Logs of the next block are kept (deduped:
// the stream may repeat one), and the overlay the quoter uses is rebuilt from them (~µs per touched pool).
func (d *detector) onPoolPending(p chain.PendingLog, tip chain.Header) {
	l := p.Log
	if l.BlockNumber != 0 && l.BlockNumber != tip.Number+1 {
		return // an old block's log, or the book is behind the stream
	}
	k := l.TxHash + ":" + fmt.Sprint(l.LogIndex)
	if l.Removed { // the Flashblock was dropped: forget that log
		if !d.spec[k] {
			return
		}
		delete(d.spec, k)
		keep := d.specLogs[:0]
		for _, x := range d.specLogs {
			if x.TxHash+":"+fmt.Sprint(x.LogIndex) != k {
				keep = append(keep, x)
			}
		}
		d.specLogs = keep
	} else {
		if d.spec[k] {
			return
		}
		d.spec[k] = true
		d.specLogs = append(d.specLogs, l)
		d.specN++
	}
	d.bq.Pending.Store(d.book.Speculate(d.specLogs))
}

// m1ModulesLine: the start line with every limit a person checks before going live (docs/W6_DAY1.md step 7).
func m1ModulesLine(live bool, mc strategy.ModuleConfig, normalShare, waitShare uint64, src string) string {
	mode := "DRY-RUN (nothing is ever sent)"
	if live {
		mode = "⚠ LIVE: real transactions"
	}
	return fmt.Sprintf("modules   M1 liquidations %s: validity-only %v, min NET $%.2f, max size $%.0f, gas/day $%.0f, loss/day $%.0f, %d reverts, revert gas %d, cooldown %s after a revert, slip %d bps, +%d gas per extra borrower, bid %d bps of NET (waiting plans %d bps) floor %.2f cap %.2f gwei [limits from %s]",
		mode, mc.ValidityOnly, mc.MinNetUSD, mc.MaxSizeUSD, mc.MaxGasDayUSD, mc.MaxLossDayUSD, mc.MaxReverts, mc.RevertGas, mc.Limits().CooldownAfterRevert,
		mc.SlipBps, mc.GasPerExtraLiq, normalShare, waitShare, mc.BidFloorGwei, mc.BidCapGwei, src)
}
