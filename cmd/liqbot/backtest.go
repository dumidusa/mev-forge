package main

// B1 (docs/FABLE_WEEK.md Part 3): the backtest harness. It replays a PAST block range through the REAL
// detector + M1 + Runner and answers, per real liquidation: our plan, our bid, the winner's bid, would we
// have won, at what NET. It can never send: every RPC call goes through a tape that serves reads only, the
// Runner has no sender, and the module's "live" flag is forced off.
//
//	run 1 (needs an archive RPC)                         run 2..n (no network, minutes)
//	┌──────────┐  miss  ┌──────────┐                     ┌──────────┐
//	│ detector │ ─────► │ real RPC │ ─► tape.jsonl       │ detector │ ─► tape.jsonl ─► same answers
//	│ M1       │ ◄───── └──────────┘                     │ M1       │    change a bid / batch / gas flag,
//	│ Runner   │                                         │ Runner   │    read the new "would win" + NET
//	└──────────┘                                         └──────────┘
//
// What is the same as `detect` (same code, called from here): Morpho snapshot + per-block apply, oracle
// following (events + polls + SVR feeds), the two-stage scan, waiting (validity) plans, M1 Detect / Simulate /
// Build with the DEX quoters AT each plan's block, the Runner's limits, the DECIDE lines, races.csv.
// What is different (say it in every result): no Flashblocks previews (sealed blocks only), blocks arrive in
// fixed -step groups instead of real poll timing, our latency is one number (-delay-blocks, ASSUMED), Aave is
// off by default (M1 = Morpho), token USD prices are DefiLlama's at the START of the range.
//
// This file only ADDS a command: detect.go and the live path are not changed.

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/dumidu/mev-sim/internal/aavesync"
	"github.com/dumidu/mev-sim/internal/bid"
	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/chainconf"
	"github.com/dumidu/mev-sim/internal/dexquote"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/hypersync"
	"github.com/dumidu/mev-sim/internal/liq"
	"github.com/dumidu/mev-sim/internal/modules/liquidation"
	"github.com/dumidu/mev-sim/internal/morphosync"
	"github.com/dumidu/mev-sim/internal/oracle"
	"github.com/dumidu/mev-sim/internal/oraclesync"
	"github.com/dumidu/mev-sim/internal/pricecheck"
	"github.com/dumidu/mev-sim/internal/protocols/aave"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/dumidu/mev-sim/internal/rpctape"
	"github.com/dumidu/mev-sim/internal/strategy"
	"github.com/dumidu/mev-sim/internal/validity"
)

// btTap sits between the Runner and M1 and writes down every plan the Runner lets through (Build is only
// called after all limits passed; in dry-run that IS the "would send" decision). It changes nothing.
type btTap struct {
	strategy.Strategy
	mu    sync.Mutex
	block uint64
	seq   int
	sends map[string][]btSend // by position key (races.csv format)
	n     atomic.Int64
}

func (t *btTap) Detect(ctx context.Context, ev strategy.Event) []strategy.Opportunity {
	t.mu.Lock()
	t.block = ev.Block
	t.mu.Unlock()
	return t.Strategy.Detect(ctx, ev)
}

func (t *btTap) Build(ctx context.Context, p strategy.Plan) (strategy.Tx, error) {
	tx, err := t.Strategy.Build(ctx, p)
	if err != nil || tx.Deadline == 0 {
		return tx, err
	}
	keys, tip, waiting, ok := liquidation.PlanInfo(p)
	if !ok {
		return tx, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.seq++
	t.n.Add(1)
	s := btSend{Seq: t.seq, Block: t.block, Key: p.Opp.Key, Waiting: waiting, Liqs: len(keys), NetCents: p.NetCents, SizeCents: p.SizeCents,
		GasCents: p.GasCostCents, TipCents: p.TipCents, TipWei: tip, GasUnits: p.GasUnits, Deadline: tx.Deadline}
	if agg, r, ok := liquidation.SVRInfo(p); ok {
		s.SVRKey = svrFireKey(agg, r)
	}
	if c, ok := tx.Cond.(*validity.Cond); ok && c != nil {
		s.Priority, s.PlanTs = c.Priority, c.Head.Timestamp
	}
	if len(keys) > 0 {
		s.FirstPos = raceKey(keys[0])
	}
	for _, k := range keys {
		pk := raceKey(k)
		if len(t.sends[pk]) < 4096 { // bounded: a position re-planned for hours
			t.sends[pk] = append(t.sends[pk], s)
		}
	}
	return tx, err
}

func raceKey(k morpho.PosKey) string { return k.Market.String()[:10] + ":" + k.User.String() }

// btRange reads the block range of a races.csv / liquidations.csv (column "block").
func btRange(path string) (lo, hi uint64, n int, err error) {
	rows, err := readCSV(path)
	if err != nil {
		return 0, 0, 0, err
	}
	for _, r := range rows {
		b, e := strconv.ParseUint(r["block"], 10, 64)
		if e != nil || b == 0 {
			continue
		}
		if lo == 0 || b < lo {
			lo = b
		}
		hi = max(hi, b)
		n++
	}
	if n == 0 {
		return 0, 0, 0, fmt.Errorf("%s: no row with a block", path)
	}
	return lo, hi, n, nil
}

// readCSV: rows as header -> value maps (a short row keeps what it has).
func readCSV(path string) ([]map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r := csv.NewReader(f)
	r.FieldsPerRecord = -1
	all, err := r.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(all) == 0 {
		return nil, nil
	}
	out := make([]map[string]string, 0, len(all)-1)
	for _, rec := range all[1:] {
		m := make(map[string]string, len(rec))
		for i, v := range rec {
			if i < len(all[0]) {
				m[all[0][i]] = v
			}
		}
		out = append(out, m)
	}
	return out, nil
}

func readDecisions(path string) ([]btDecision, error) {
	rows, err := readCSV(path)
	if err != nil {
		return nil, err
	}
	out := make([]btDecision, 0, len(rows))
	for _, r := range rows {
		b, _ := strconv.ParseUint(r["block"], 10, 64)
		n, _ := strconv.ParseInt(r["net_cents"], 10, 64)
		out = append(out, btDecision{Block: b, Key: r["key"], Action: r["action"], NetCents: n})
	}
	return out, nil
}

// llamaAt: DefiLlama prices at a past timestamp, kept in the tape folder (the same file answers every replay).
func llamaAt(ctx context.Context, chainName string, tokens []oracle.Addr, ts uint64, path string, offline bool) (map[oracle.Addr]pricecheck.Price, string, error) {
	out := map[oracle.Addr]pricecheck.Price{}
	if b, err := os.ReadFile(path); err == nil {
		var m map[string]pricecheck.Price
		if err := json.Unmarshal(b, &m); err != nil {
			return nil, "", fmt.Errorf("%s: %w", path, err)
		}
		for k, v := range m {
			if a, err := oracle.ParseAddr(k); err == nil {
				out[a] = v
			}
		}
		return out, "tape", nil
	}
	if offline {
		return nil, "", fmt.Errorf("no saved prices (%s) and -offline: run once with network", path)
	}
	seen := map[oracle.Addr]bool{}
	var uniq []oracle.Addr
	for _, t := range tokens {
		if !seen[t] {
			seen[t] = true
			uniq = append(uniq, t)
		}
	}
	hc := &http.Client{Timeout: 20 * time.Second}
	for at := 0; at < len(uniq); at += 40 {
		part := uniq[at:min(at+40, len(uniq))]
		keys := make([]string, len(part))
		for i, t := range part {
			keys[i] = chainName + ":" + strings.ToLower(t.String())
		}
		var body struct {
			Coins map[string]struct {
				Price      float64 `json:"price"`
				Symbol     string  `json:"symbol"`
				Confidence float64 `json:"confidence"`
			} `json:"coins"`
		}
		var err error
		for try := 0; try < 3; try++ { // bounded: a batch that still fails stops the run (prices decide what is VERIFIED)
			var req *http.Request
			req, _ = http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("https://coins.llama.fi/prices/historical/%d/%s?searchWidth=4h", ts, strings.Join(keys, ",")), nil)
			var resp *http.Response
			if resp, err = hc.Do(req); err == nil {
				if resp.StatusCode != 200 {
					err = fmt.Errorf("defillama HTTP %d", resp.StatusCode)
				} else {
					err = json.NewDecoder(resp.Body).Decode(&body)
				}
				resp.Body.Close()
			}
			if err == nil || ctx.Err() != nil {
				break
			}
			time.Sleep(time.Duration(try+1) * time.Second)
		}
		if err != nil {
			return nil, "", fmt.Errorf("defillama historical prices: %w", err)
		}
		for i, t := range part {
			if v, ok := body.Coins[keys[i]]; ok && v.Price > 0 {
				out[t] = pricecheck.Price{USD: v.Price, Symbol: v.Symbol, Confidence: v.Confidence}
			}
		}
	}
	m := make(map[string]pricecheck.Price, len(out))
	for a, p := range out {
		m[a.String()] = p
	}
	b, _ := json.MarshalIndent(m, "", " ")
	if err := os.WriteFile(path, b, 0o644); err != nil {
		return nil, "", err
	}
	return out, "coins.llama.fi historical", nil
}

func cmdBacktest(args []string) int {
	fs := flag.NewFlagSet("backtest", flag.ExitOnError)
	path := fs.String("config", "config/base.json", "chain config")
	from := fs.Uint64("from", 0, "first block to replay (the state is loaded at from-1)")
	to := fs.Uint64("to", 0, "last block to replay")
	racesIn := fs.String("races", "", "a races.csv / liquidations.csv of a recorded dry run: replay its block range (instead of -from / -to)")
	warmup := fs.Uint64("warmup", 1500, "with -races: start this many blocks before the first race, so waiting plans exist before it (1500 = 5 min of Base)")
	tapeDir := fs.String("tape", "", "folder of the RPC recording (default data/backtest/<chain>_<from>_<to>)")
	offline := fs.Bool("offline", false, "never touch the network: everything must come from the tape (a miss is counted and reported)")
	outDir := fs.String("out-dir", "results/55-backtest", "CSV + report folder")
	step := fs.Uint64("step", 5, "blocks handed to the bot at once = how often it polls (5 = the 1 s poll of the W6 run at 200 ms blocks; 1 = every block, ~5x the RPC calls on the first run)")
	delay := fs.Uint64("delay-blocks", 2, "ASSUMED: blocks between our decision and our tx being in the sequencer (2 = ~400 ms: seen->decided p50 395 ms, OBSERVED 2026-10-29)")
	rangeBlocks := fs.Int("range-blocks", 10, "max blocks per eth_getLogs on the first run (Alchemy free: 10)")
	rangeWhole := fs.Bool("range-whole", false, "ask for every log of the range (no address list), filtered here: for providers with an address cap (publicnode: 10). Bigger tape (~60 KB per block)")
	rangeAddrs := fs.Int("range-addrs", 0, "max addresses per eth_getLogs: a longer list is split into several calls and merged (publicnode: 10); 0 = one call")
	rateEvery := fs.Uint64("rate-every", 900, "re-read the IRM borrow rates every N blocks (900 = the 3 min of the live bot)")
	rps := fs.Float64("rps", 0, "max requests per second to the real RPC on the first run (0 = no limit)")
	useAave := fs.Bool("aave", false, "also follow Aave V3 (slow to load; M1 is Morpho only)")
	batch := fs.Int("batch", 300, "view calls per multicall")
	cachePath := fs.String("cache", "", "Morpho discovery cache (default data/morpho_<chain>_discovery.json)")
	aaveCache := fs.String("aave-cache", "", "Aave discovery cache (default data/aave_<chain>_discovery.json)")
	gasUsed := fs.Uint64("gas-used", 750_000, "gas of OUR liquidate + swap (fork-replay p50 734k OBSERVED; never the winners' gas: AUDIT R-GAS)")
	gasBase := fs.Uint64("gas-base", 0, "W6.7: gas without the swap; on = plans priced at gas-base + the quoter's swap estimate (0 = off)")
	txBytes := fs.Uint64("tx-bytes", 600, "ASSUMED signed tx size, for the L1 data fee")
	keep := fs.Uint64("match-blocks", 300, "blocks a closed flag is kept to match a later Liquidate event")
	coldEvery := fs.Int("cold-every", 150, "re-read cold oracles every N blocks (as detect)")
	minGross := fs.Float64("min-gross-usd", 1, "hits below this GROSS bonus are dust")
	m1MinNet := fs.Float64("m1-min-net-usd", 1, "M1: skip plans below this NET (USD)")
	m1MaxSize := fs.Float64("m1-max-size-usd", 50_000, "M1: max repaid debt per liquidation (USD)")
	m1MaxGasDay := fs.Float64("m1-max-gas-day-usd", 20, "M1: gas budget per UTC day (USD)")
	m1MaxLossDay := fs.Float64("m1-max-loss-day-usd", 50, "M1: kill switch above this loss per UTC day (USD)")
	m1MaxReverts := fs.Int("m1-max-reverts", 3, "M1: kill switch after more reverts in a row than this")
	m1Slip := fs.Uint64("m1-slip-bps", 50, "M1: minProfit = expected profit - this share of the sale")
	m1PerLiq := fs.Uint64("m1-gas-per-extra-liq", 150_000, "M1 batch: gas for each extra borrower in one tx (ASSUMED)")
	m1Wait := fs.Bool("m1-wait", true, "M1: plan WAITING (validity) liquidations")
	waitBatch := fs.Bool("m1-wait-batch", false, "X6 / B4: waiting positions of one market on the same feed round share ONE parked tx")
	laneModel := fs.String("m1-lane-model", "closeness", "X4: closeness or first-passage")
	m1WaitEvery := fs.Uint64("m1-wait-every", 1500, "M1 waiting plans: re-price an unchanged plan after this many blocks")
	m1WaitMax := fs.Int("m1-wait-max", 10, "M1 waiting plans handed per scan")
	m1Near := fs.Float64("m1-wait-near", 0.02, "M1 waiting plans: positions within this share of liquidation")
	m1SVR := fs.Bool("m1-svr-leftovers", false, "W6.6: also plan SVR leftover txs (park on slot13[80..111] == the new primary round, proven aggregators only)")
	lanes := fs.Int("lanes", 0, "W6.6: model this many validity lanes (W6 = 1): a waiting win counts only for a plan holding a lane at its fire block (0 = not modelled)")
	blockMs := fs.Uint64("block-ms", 200, "block time for -lanes (plan life = deadline - plan time; Base 200 ms, OBSERVED 2026-11-07)")
	winPaths := fs.String("m1-winp", "", "W6.6 step 4: comma list of detect_*_races.csv (with gross_usd) and/or svr_public groups.csv: lane priority x P(win at our tip) from the OBSERVED winners' fees; off = \"\" (old ranking)")
	svrSkip := fs.Int("m1-svr-skip-top", svrAuctionTakes, "W6.6: per market and round, skip this many biggest-GROSS positions (the auction tx takes them; results/61: <= 30, OBSERVED)")
	svrMax := fs.Int("m1-svr-max", 0, "W6.6: SVR leftover plans per primary round, biggest GROSS first (0 = -m1-wait-max)")
	svrProvenPath := fs.String("svr-proven", "", "W6.6 allowlist of SVR aggregators with a proven slot (default config/<chain>_svr_slot_proven.json)")
	modulesCfg := fs.String("modules-config", "", "module limits file (default config/<chain>_modules.json; its \"live\" flag is ignored: a backtest never sends)")
	bidFloor := fs.Float64("bid-floor-gwei", -1, "override the file's bid floor (gwei); -1 = keep")
	bidCap := fs.Float64("bid-cap-gwei", -1, "override the file's bid cap (gwei); -1 = keep")
	bidWait := fs.Int64("bid-waiting-bps", -1, "override the file's waiting-plan bid share (bps of NET); -1 = keep")
	compare := fs.String("compare", "", "decisions.csv of the LIVE dry run on the same blocks: report how well the replay matches its DECIDE lines")
	compareTol := fs.Uint64("compare-blocks", 50, "a live and a replayed decision of the same key match when their blocks are this close (50 = 10 s)")
	show := fs.Int("show", 0, "print at most this many RACE lines (0 = all; the report file always has all)")
	fs.Parse(args)
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })

	cfg, err := chainconf.Load(*path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	logf := func(format string, a ...any) { fmt.Fprintln(os.Stderr, cfg.Redact(fmt.Sprintf(format, a...))) }
	fail := func(what string, err error) int { logf("error: %s: %v", what, err); return 1 }
	if *racesIn != "" {
		lo, hi, n, err := btRange(*racesIn)
		if err != nil {
			return fail("-races", err)
		}
		*from, *to = lo-min(lo-1, *warmup), hi+2
		fmt.Printf("range     %d rows in %s: blocks %d..%d -> replay %d..%d (warm-up %d blocks)\n", n, *racesIn, lo, hi, *from, *to, *warmup)
	}
	if *from < 2 || *to < *from {
		return fail("range", errors.New("give -from and -to (blocks), or -races <a recorded races.csv>"))
	}
	if *step < 1 {
		*step = 1
	}
	if !cfg.Validity() {
		*m1Wait, *m1SVR = false, false
	}
	if *useAave && !cfg.HasAave() {
		*useAave = false
	}
	if *laneModel != "closeness" && *laneModel != "first-passage" {
		return fail("-m1-lane-model", fmt.Errorf("%q: use closeness or first-passage", *laneModel))
	}
	for _, c := range []string{"multicall3", "morpho_blue"} {
		if _, ok := cfg.Contracts[c]; !ok {
			return fail("config", fmt.Errorf("no contracts.%s", c))
		}
	}
	if *tapeDir == "" {
		*tapeDir = filepath.Join("data", "backtest", fmt.Sprintf("%s_%d_%d", cfg.Chain, *from, *to))
	}
	if *cachePath == "" {
		*cachePath = filepath.Join("data", "morpho_"+cfg.Chain+"_discovery.json")
	}
	if *aaveCache == "" {
		*aaveCache = filepath.Join("data", "aave_"+cfg.Chain+"_discovery.json")
	}
	morphoAddr, mc := cfg.Addr("morpho_blue"), cfg.Addr("multicall3")

	// ---- the tape: every RPC read goes through it; nothing else can leave this process
	tape, err := rpctape.Open(*tapeDir)
	if err != nil {
		return fail("tape", err)
	}
	defer tape.Close()
	tape.Offline, tape.Multicall = *offline, mc
	httpURL := "http://tape.invalid"
	if !*offline {
		if httpURL, err = cfg.RPCURL(); err != nil {
			return fail("rpc (the first run needs an ARCHIVE RPC; with a full tape use -offline)", err)
		}
	}
	newClient := func() *eth.Client {
		c := eth.NewClient(httpURL)
		c.HTTP = &http.Client{Timeout: 60 * time.Second, Transport: tape}
		c.MaxRetries, c.MaxThrottleRetries = 3, 20
		if *offline {
			c.MaxRetries, c.MaxThrottleRetries = 0, 0
		} else if *rps > 0 {
			c.SetRPS(*rps)
		}
		return c
	}
	rpc, hot := newClient(), newClient()
	fmt.Printf("tape      %s: %d answers on it · %s\n", *tapeDir, tape.Len(),
		map[bool]string{true: "OFFLINE (no network)", false: "misses go to " + cfg.Provider() + " and are recorded"}[*offline])

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if id, err := rpc.ChainID(ctx); err != nil {
		return fail("chain id", err)
	} else if id != cfg.ChainID {
		return fail("chain id", fmt.Errorf("the RPC serves chain %d, the config says %d", id, cfg.ChainID))
	}
	snap, err := chain.HeaderBy(ctx, rpc, "eth_getBlockByNumber", eth.Qty(*from-1))
	if err != nil {
		return fail("snapshot header", err)
	}
	fmt.Printf("snapshot  block %d (%s, %s UTC) · replay %d..%d = %d blocks in steps of %d\n", snap.Number, snap.Hash[:10],
		time.Unix(int64(snap.Timestamp), 0).UTC().Format("2006-01-02 15:04:05"), *from, *to, *to-*from+1, *step)

	// ---- 1. discovery: frozen in the tape folder after the first run (a growing shared cache would ask new reads)
	frozen := filepath.Join(*tapeDir, "morpho_discovery.json")
	var disc *morphosync.Discovery
	var pairs []morpho.PosKey
	if _, e := os.Stat(frozen); e == nil {
		if disc, err = morphosync.LoadDiscovery(frozen, cfg.ChainID, morphoAddr); err == nil {
			pairs, err = disc.Keys()
		}
		if err != nil {
			return fail("discovery (tape copy)", err)
		}
	} else {
		if *offline {
			return fail("discovery", fmt.Errorf("%s is missing and -offline: run once with network", frozen))
		}
		probe, err := morphosync.LoadDiscovery(*cachePath, cfg.ChainID, morphoAddr)
		if err != nil {
			return fail("discovery cache", err)
		}
		token := os.Getenv(cfg.HyperSync.TokenEnv)
		if (probe.ToBlock == 0 || probe.NextFrom() <= snap.Number) && token == "" {
			return fail("discovery", fmt.Errorf("%s does not cover block %d and env %s is not set (run `liqbot positions` once, or set the token)",
				*cachePath, snap.Number, cfg.HyperSync.TokenEnv))
		}
		hs := hypersync.New(cfg.HyperSync.URL, token)
		full, _, err := discover(ctx, cfg.ChainID, rpc, hs, morphoAddr, *cachePath, snap.Number, logf)
		if err != nil {
			return fail("discover morpho", err)
		}
		// markets created AFTER the snapshot come back through their CreateMarket log during the replay
		disc = &morphosync.Discovery{ChainID: full.ChainID, Morpho: full.Morpho, FromBlock: full.FromBlock, ToBlock: snap.Number, Pairs: full.Pairs}
		for _, l := range full.CreateLogs {
			if l.BlockNumber == 0 || l.BlockNumber <= snap.Number {
				disc.CreateLogs = append(disc.CreateLogs, l)
			}
		}
		if err := disc.Save(frozen); err != nil {
			return fail("save discovery copy", err)
		}
		if pairs, err = disc.Keys(); err != nil {
			return fail("discovery", err)
		}
	}
	var aaveUsers []aave.Addr
	poolAddr, aaveOracle := "", ""
	if *useAave {
		poolAddr, aaveOracle = cfg.Addr("aave_v3_pool"), strings.ToLower(cfg.Addr("aave_v3_oracle"))
		hs := hypersync.New(cfg.HyperSync.URL, os.Getenv(cfg.HyperSync.TokenEnv))
		if aaveUsers, err = discoverAave(ctx, cfg.ChainID, rpc, hs, poolAddr, *aaveCache, snap.Number, logf); err != nil {
			return fail("discover aave (-aave needs the cache or the HyperSync token on every run)", err)
		}
	}

	// ---- 2. state at the snapshot block (the same loaders as detect)
	logs := &blockLogs{hot: hot, logf: logf, WholeBlock: true}
	msy := &morphosync.Syncer{S: morpho.NewState(), RPC: rpc, Morpho: morphoAddr, Multicall: mc, Batch: *batch, Parallel: 4,
		Logs: func(c context.Context, hash string) ([]eth.Log, error) { return logs.of(c, hash, morphoAddr) }}
	logs.addrs = append(logs.addrs, func() []string { return []string{morphoAddr} })
	t0 := time.Now()
	if err := msy.Snapshot(ctx, disc.CreateLogs, pairs, snap.Hash, nil); err != nil {
		return fail("snapshot morpho", err)
	}
	mb, mc0 := countPositions(msy.S)
	fmt.Printf("morpho    %d markets, %d borrowers, %d collateral-only  [%s, EXACT at block %d]\n", len(msy.S.Markets), mb, mc0, time.Since(t0).Round(time.Second), snap.Number)
	var as *aavesync.Syncer
	if *useAave {
		as = &aavesync.Syncer{S: aave.NewState(), RPC: rpc, Hot: hot, Pool: poolAddr,
			Provider: cfg.Addr("aave_v3_pool_addresses_provider"), Multicall: mc, Batch: *batch, Parallel: 4, Logf: logf}
		as.Logs = func(c context.Context, hash string) ([]eth.Log, error) { return logs.of(c, hash, as.Addresses()...) }
		logs.addrs = append(logs.addrs, as.Addresses, func() []string { return []string{aaveOracle} })
		if _, err := as.Snapshot(ctx, aaveUsers, snap.Hash, nil); err != nil {
			return fail("snapshot aave", err)
		}
	}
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
	rep, err := osy.Load(ctx, refs, snap.Hash)
	if err != nil {
		return fail("load oracles", err)
	}
	fmt.Printf("oracles   %d oracles for %d markets with debt: %d formula (%d event feeds), %d polled, %d revert\n",
		rep.Oracles, len(refs), rep.ChainlinkV2, rep.EventFeeds, rep.Polled, rep.Reverting)
	// SVR feeds known TODAY are polled from the start: "how would today's bot have done", not the bot of that night
	svrFeeds, err := loadSVRFeeds(filepath.Join("config", cfg.Chain+"_svr_feeds.json"), filepath.Join("data", "svr_feeds_"+cfg.Chain+".json"))
	if err != nil {
		return fail("SVR feed list", err)
	}
	nSVR := 0
	for _, a := range svrFeeds {
		nSVR += osy.PollFeedsOf(a)
	}
	fmt.Printf("svr feeds %d known SVR aggregators -> %d of our feeds polled from the start (new ones found in the replay are NOT saved)\n", len(svrFeeds), nSVR)
	logs.addrs = append(logs.addrs, osy.S.Aggregators)
	var svrLeft *svrLeftState
	if *m1SVR {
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
		fmt.Printf("svr left  W6.6 ON: %d proven SVR aggregators (%s, %s): leftover plans park on slot13[80..111] == the primary round\n",
			len(allow), *svrProvenPath, src)
	}
	osy.Logs = func(c context.Context, hash string) ([]eth.Log, error) {
		aggs := osy.S.Aggregators()
		if len(aggs) == 0 {
			return nil, nil
		}
		return logs.of(c, hash, aggs...)
	}
	seeded, rateFail, views := seedRates(ctx, osy.Read, msy.S, snap.Hash)
	rates := &liq.Rates{At: readRateAtTarget(ctx, osy.Read, msy.S, snap.Hash)}
	var proof map[morpho.Addr]liq.IRMProof
	rates.Exact, proof = liq.ProveIRM(msy.S, rates.At, views, snap.Timestamp)
	fmt.Printf("rates     %d markets seeded, %d without · irm %s\n", seeded, rateFail, irmLine(rates.Exact, proof, len(views)))
	logs.addrs = append(logs.addrs, func() []string { return irmAddrs(rates.Exact) })
	emodes := map[uint8]liq.EMode{}
	if *useAave {
		emodes = readEModes(ctx, osy.Read, poolAddr, as.S, snap.Hash)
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
	llama, src, err := llamaAt(ctx, cfg.Chain, append(append([]oracle.Addr{}, toks...), oracle.Addr(mustAddr(cfg.Addr("weth")))), snap.Timestamp,
		filepath.Join(*tapeDir, "llama_prices.json"), *offline)
	if err != nil {
		return fail("prices", err)
	}
	idx := liq.NewIndex()
	idx.Rebuild(msy.S)

	// ---- 3. output, M1, Runner (no sender), the tap
	stamp := time.Now().UTC().Format("20060102-150405")
	out, err := newAsyncOut(*outDir, stamp, map[string][]string{
		"hits":         {"proto", "event", "block", "ts", "seen_ms", "key", "pair", "hf", "debt", "seize", "repay", "gross_loan_units", "gross_usd"},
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
	if *modulesCfg == "" {
		*modulesCfg = filepath.Join("config", cfg.Chain+"_modules.json")
	}
	mc1, cfgSrc, err := m1Config(*modulesCfg, set, strategy.ModuleConfig{Enabled: true, MinNetUSD: *m1MinNet, MaxSizeUSD: *m1MaxSize,
		MaxGasDayUSD: *m1MaxGasDay, MaxLossDayUSD: *m1MaxLossDay, MaxReverts: *m1MaxReverts, SlipBps: *m1Slip, GasPerExtraLiq: *m1PerLiq}, true)
	if err != nil {
		return fail("module limits", err)
	}
	if mc1.Live {
		cfgSrc += " (its \"live\": true is ignored here)"
	}
	mc1.Live = false // a backtest never sends
	if *bidFloor >= 0 {
		mc1.BidFloorGwei = *bidFloor
	}
	if *bidCap >= 0 {
		mc1.BidCapGwei = *bidCap
	}
	if *bidWait >= 0 {
		mc1.BidWaitingShareBps = uint64(*bidWait)
	}
	venues, err := dexquote.BaseVenues(cfg.Addr)
	if err != nil || cfg.Addr("weth") == "" || cfg.Addr("usdc") == "" {
		return fail("the config has no DEX quoter addresses", err)
	}
	weth, _ := dexquote.ParseAddr(cfg.Addr("weth"))
	usdc, _ := dexquote.ParseAddr(cfg.Addr("usdc"))
	nw := &netWorker{out: out, ch: make(chan netJob), stopped: make(chan struct{})} // not started: only holds the winners' median gas (as live)
	g := m1Gas{rpc: rpc, mc: mc, gasOracle: cfg.Addr("op_gas_price_oracle"), gasUsed: *gasUsed, txBytes: *txBytes,
		perLiq: mc1.GasPerExtraLiq, perLiqTx: 96, l1: &l1FeeCache{}} // no observed: M1 prices OUR gas (AUDIT R-GAS)
	var liquidator morpho.Addr
	if a := cfg.Addr("liquidator"); a != "" {
		liquidator = mustAddr(a)
	}
	normalBid := bid.Rule{ShareBps: mc1.BidShareBps, FloorWei: uint64(math.Round(mc1.BidFloorGwei * 1e9)), CapWei: uint64(math.Round(mc1.BidCapGwei * 1e9))}
	waitBid := bid.Rule{}
	if mc1.BidWaitingShareBps > 0 {
		waitBid = normalBid
		waitBid.ShareBps = mc1.BidWaitingShareBps
	}
	pools := &dexquote.PoolRouter{RPC: rpc, Multicall: mc}
	// LoanOK (audit A1-1) reads TODAY's allowance of the deployed Liquidator: not a fact of the replayed night -> off
	winP, winNote, err := winPFrom(*winPaths)
	if err != nil {
		return fail("-m1-winp", err)
	}
	fmt.Println("winp      " + winNote)
	m1 := liquidation.New(liquidation.Config{Liquidator: liquidator, MinGrossUSD: *minGross, GasFirst: *gasUsed, GasBase: *gasBase, SlipBps: mc1.SlipBps, WinP: winP,
		GasPerExtra: mc1.GasPerExtraLiq, Bid: normalBid, BidWaiting: waitBid, BidLevels: mc1.BidWaitingLevelsBps, LaneModel: *laneModel,
		WaitBatch: *waitBatch, MaxSizeCents: mc1.Limits().MaxSizeCents},
		nil, m1Quoter{q: &dexquote.Quoter{RPC: rpc, Multicall: mc, Venues: venues, Mids: []dexquote.Addr{weth, usdc}, Chunk: 40, Keep: 3}}, g, pools)
	var clock atomic.Uint64 // the Runner's day limits and cooldowns run on BLOCK time
	clock.Store(snap.Timestamp)
	r := strategy.NewRunner(nil, func() time.Time { return time.Unix(int64(clock.Load()), 0) }, func(m, msg string) { out.Printf("ALERT  %s: %s\n", m, msg) })
	tap := &btTap{Strategy: m1, sends: map[string][]btSend{}}
	if err := r.Add(tap, mc1.Limits()); err != nil {
		return fail("modules", err)
	}
	m1.SetCooling(func(g string) bool { _, c := r.Cooling(liquidation.Name, g); return c })
	wctx, stopWorker := context.WithCancel(ctx)
	defer stopWorker()
	mod := &modRunner{r: r, ch: make(chan strategy.Event, 64), out: out, stopped: make(chan struct{}), actions: map[string]int{}}
	go mod.run(wctx)
	waitShare := normalBid.ShareBps
	if waitBid.ShareBps > 0 {
		waitShare = waitBid.ShareBps
	}
	fmt.Printf("modules   M1 DRY (no sender exists): min NET $%.2f, max size $%.0f, validity-only %v, slip %d bps, gas %d (+%d per extra), bid %d bps (waiting %d bps) floor %.2f cap %.2f gwei, wait-batch %v [%s]\n",
		mc1.MinNetUSD, mc1.MaxSizeUSD, mc1.ValidityOnly, mc1.SlipBps, *gasUsed, mc1.GasPerExtraLiq, normalBid.ShareBps, waitShare, mc1.BidFloorGwei, mc1.BidCapGwei, *waitBatch, cfgSrc)

	d := &detector{cfg: cfg, rpc: rpc, hot: hot, mc: mc, ms: msy, as: as, osy: osy, idx: idx, meta: meta, emodes: emodes, mod: mod,
		pool: poolAddr, aaveOracle: aaveOracle, morphoAddr: strings.ToLower(morphoAddr), out: out, logs: logs, nw: nw, netMin: math.Inf(1),
		svrFeeds: svrFeeds, svrPath: "", // never write the live SVR list from a replay
		mTr: liq.NewTracker[morpho.PosKey, liq.MorphoHit](*keep), aTr: liq.NewTracker[aave.Addr, aaveHit](*keep),
		quiet: true, classes: map[string]int{}, aaveCls: make(chan aaveClass, 64),
		llama: llama, llamaCh: make(chan map[oracle.Addr]pricecheck.Price, 1), stuck: map[morpho.PosKey]bool{},
		aStuck: map[aave.Addr]bool{}, minGross: *minGross,
		kindCh: make(chan [2]string, 4096), kindSeen: map[string]bool{}, kinds: map[string]int{}, svrAlerted: map[string]bool{},
		gasCh: make(chan winnerInfo, 4096), gasSeen: map[string]bool{}, rateCh: make(chan rateRefresh, 1), aaveProofCh: make(chan aaveProof, 1), rates: rates}
	d.ctx = ctx
	d.svr = svrLeft
	osy.HotOracle, osy.ColdEvery = d.isHot, *coldEvery
	for _, a := range svrFeeds {
		d.svrAlerted[strings.ToLower(a.String())] = true
	}
	if as != nil {
		v, why := aaveSelfTest(ctx, d, snap.Hash, snap.Timestamp, 300)
		d.aaveMath = v
		fmt.Printf("aave math %s\n", why)
	}
	nOK, nBad := 0, 0
	for _, x := range refs {
		if d.verdict(x.ID, msy.S.Markets[x.ID]).OK {
			nOK++
		} else {
			nBad++
		}
	}
	fmt.Printf("prices    %d tokens (DefiLlama at the snapshot time, from %s; fixed for the whole replay) · markets with debt: %d verified, %d UNVERIFIED (no plans there)\n",
		len(llama), src, nOK, nBad)
	if nOK == 0 {
		return fail("prices", errors.New("no market is verified: M1 would plan nothing"))
	}
	if *m1Wait {
		d.wait = newWaitState(*m1Near, *m1WaitMax, *m1WaitEvery)
		aggs := eventAggs(osy.Markets)
		for _, a := range aggs { // proven here, in order, at the snapshot block (live: in the background at the head)
			c, cancel := context.WithTimeout(ctx, 30*time.Second)
			base, round, _, _, e := findTransmissionSlot(c, rpc, a, snap.Number)
			cancel()
			if e != nil {
				d.wait.failed[a] = e.Error()
				continue
			}
			d.wait.bases[a] = base
			for _, f := range osy.S.ByAgg[a] {
				if f.Round == 0 {
					f.Round = round
				}
			}
		}
		fmt.Printf("waiting   plans for positions within %.1f%% of liquidation on %d event feeds (%d slots proven, %d failed)\n",
			100**m1Near, len(aggs), len(d.wait.bases), len(d.wait.failed))
	}

	// ---- 4. replay
	// settle: everything the live bot does in the background must be finished before the next blocks are
	// applied, so two replays of one tape give the same answer. The module goroutine is drained with a marker
	// event (its queue is FIFO); receipt / tx readers are counted (each started one sends one answer, or the
	// tape goes quiet when one gave up).
	kindDone, gasDone, gaveUp := 0, 0, 0
	drain := func(tip chain.Header) bool {
		got := false
		for {
			select {
			case k := <-d.kindCh:
				kindDone++
				d.recordKind(k, tip.Number)
			case w := <-d.gasCh:
				gasDone++
				d.recordGas(w.perLiq)
				d.recordWinner(w)
			case c := <-d.aaveCls:
				d.recordAaveClass(c)
			default:
				return got
			}
			got = true
		}
	}
	quietPolls := 20 // x 250 us = 5 ms
	if !*offline && *rps > 0 {
		quietPolls = max(20, int(3/(*rps)*4000)) // a rate-limited client waits its turn BEFORE the call is seen: 3 turns
	}
	quiet := func() bool { // no RPC call running and none started for ~5 ms
		for i := 0; i < quietPolls; i++ {
			n := tape.Stats.Requests.Load()
			time.Sleep(250 * time.Microsecond)
			if tape.Stats.InFlight.Load() != 0 || tape.Stats.Requests.Load() != n {
				return false
			}
		}
		return true
	}
	settle := func(tip chain.Header) {
		mod.submit(strategy.Event{Chain: cfg.Chain, Kind: strategy.NewBlock, Block: tip.Number}) // marker: no payload, no decision
		for len(mod.ch) > 0 && ctx.Err() == nil {
			time.Sleep(50 * time.Microsecond)
		}
		deadline := time.Now().Add(30 * time.Second)
		for ctx.Err() == nil {
			got := drain(tip)
			if kindDone >= len(d.kindSeen) && gasDone+gaveUp >= len(d.gasSeen) && d.aavePending == 0 {
				return
			}
			if got {
				continue
			}
			if quiet() && !drain(tip) || time.Now().After(deadline) { // a reader gave up (receipt not served): move on, counted
				gaveUp = len(d.gasSeen) - gasDone
				kindDone = len(d.kindSeen)
				d.aavePending = 0
				return
			}
		}
	}
	getRange := func(c context.Context, a, z uint64, addrs []string) ([]eth.Log, error) {
		if *rangeWhole {
			addrs = nil
		}
		if *rangeAddrs <= 0 || len(addrs) <= *rangeAddrs {
			return rpc.GetLogs(c, eth.LogFilter{FromBlock: a, ToBlock: z, Addresses: addrs})
		}
		sorted := append([]string(nil), addrs...) // the same groups on every run: the same tape keys
		sort.Strings(sorted)
		var all []eth.Log
		for at := 0; at < len(sorted); at += *rangeAddrs {
			part, err := rpc.GetLogs(c, eth.LogFilter{FromBlock: a, ToBlock: z, Addresses: sorted[at:min(at+*rangeAddrs, len(sorted))]})
			if err != nil {
				return nil, err
			}
			all = append(all, part...)
		}
		return all, nil
	}
	var rst rangeStats
	d.scan(ctx, snap, time.Now(), false) // positions already unhealthy at the snapshot = "stuck", as at a live start
	d.firstLive = snap.Number
	settle(snap)
	fmt.Printf("replaying %d blocks · NEW = became liquidatable · DECIDE = the Runner's decision · LIQ = a real liquidation\n\n", *to-*from+1)
	startRun, lastNote, lastRates := time.Now(), time.Now(), snap.Number
	tip, reach := snap, snap.Number
	stalls := 0
	for tip.Number < *to && ctx.Err() == nil {
		reach = min(reach+*step, *to)
		head, err := chain.HeaderBy(ctx, rpc, "eth_getBlockByNumber", eth.Qty(reach))
		if err != nil {
			return btStop(fail("header", err), out, stopWorker, mod, tape)
		}
		head.SeenAt = time.Now()
		unproven := rst.Unproven
		hs, err := logs.rangeFollow(ctx, tip, head, *rangeBlocks, rangeBeacons[cfg.ChainID], getRange, &rst)
		if err != nil {
			if stalls++; stalls > 5 || ctx.Err() != nil {
				return btStop(fail("logs", err), out, stopWorker, mod, tape)
			}
			reach = tip.Number // ask for the same blocks again
			continue
		}
		stalls = 0
		if len(hs) == 0 { // none of our logs up to `reach`: those blocks come with the next step
			// A5-1: a round that stopped at a call with no answer proves nothing yet: ask again, never end the replay on it
			if reach == *to && rst.Unproven == unproven {
				break
			}
			continue
		}
		if _, err := d.applyBlocks(ctx, hs, true); err != nil {
			return btStop(fail("apply", err), out, stopWorker, mod, tape)
		}
		tip = hs[len(hs)-1]
		clock.Store(tip.Timestamp)
		d.scan(ctx, tip, head.SeenAt, true)
		settle(tip)
		if tip.Number >= lastRates+*rateEvery { // the live bot's 3-minute borrow-rate refresh + IRM re-proof
			lastRates = tip.Number
			d.refreshRates(ctx, tip)
			applyRates := func(rs rateRefresh) {
				for id, x := range rs.rates {
					if m := msy.S.Markets[id]; m != nil {
						m.PrevBorrowRate = x
					}
				}
				d.applyIRMProof(rs)
			}
			for end := time.Now().Add(35 * time.Second); time.Now().Before(end) && ctx.Err() == nil; {
				select {
				case rs := <-d.rateCh:
					applyRates(rs)
					end = time.Time{}
				default:
					if quiet() { // the reader finished (or failed): take its answer if there is one, then go on
						select {
						case rs := <-d.rateCh:
							applyRates(rs)
						default:
						}
						end = time.Time{}
					}
				}
			}
		}
		if tip.Number > 4096 {
			msy.S.Forget(tip.Number - 4096)
			osy.S.Forget(tip.Number - 4096)
			if as != nil {
				as.S.Forget(tip.Number - 4096)
			}
		}
		if time.Since(lastNote) > 10*time.Second {
			lastNote = time.Now()
			done := tip.Number - snap.Number
			logf("progress  block %d · %d / %d blocks (%.0f %%) in %s · tape: %d from disk, %d from the RPC · races %d · plans %d",
				tip.Number, done, *to-snap.Number, 100*float64(done)/float64(*to-snap.Number), time.Since(startRun).Round(time.Second),
				tape.Stats.Hits.Load(), tape.Stats.Fetched.Load(), len(d.gasSeen), tap.n.Load())
			tape.Flush()
		}
	}
	interrupted := ctx.Err() != nil
	stopWorker()
	<-mod.stopped
	out.Close()
	if err := tape.Flush(); err != nil {
		logf("tape not saved: %v", err)
	}

	// ---- 5. the answer: every real liquidation vs our plan
	prefix := filepath.Join(*outDir, "detect_"+stamp+"_")
	raceRows, err := readCSV(prefix + "races.csv")
	if err != nil {
		return fail("races.csv", err)
	}
	liqRows, _ := readCSV(prefix + "liquidations.csv")
	pairOf := map[string]string{}
	for _, l := range liqRows {
		pairOf[l["tx"]+"|"+l["key"]] = l["pair"]
	}
	bg := context.Background() // the receipts are on the tape already (the detector read them); a Ctrl-C must not lose the report
	winners := map[string]btWinner{}
	var results []btResult
	// the aggregators behind each market's oracle: a winner tx is an SVR win for THIS race only when it carries the
	// secondary update of one of them (a batch tx liquidates in several markets at once)
	aggsOf := map[string]map[string]bool{}
	for id, o := range osy.Markets {
		if o == nil {
			continue
		}
		set := map[string]bool{}
		for _, f := range o.Feeds {
			if f != nil {
				set[strings.ToLower(f.Aggregator.String())] = true
			}
		}
		aggsOf[morpho.ID(id).String()[:10]] = set
	}
	var svrFires map[string]svrFire
	if d.svr != nil {
		svrFires = d.svr.fires
	}
	for _, row := range raceRows {
		b, _ := strconv.ParseUint(row["block"], 10, 64)
		rc := btRace{Block: b, Tx: row["tx"], Key: row["key"], Class: row["class"], Race: row["race"], LastAction: row["our_last_action"], Pair: pairOf[row["tx"]+"|"+row["key"]]}
		w, ok := winners[rc.Tx]
		if !ok {
			w = readWinner(bg, rpc, rc.Tx, d.morphoAddr)
			winners[rc.Tx] = w
		}
		w.SVR = false
		for _, a := range w.SVRAggs {
			if i := strings.Index(rc.Key, ":"); i > 0 && aggsOf[rc.Key[:i]][a] {
				w.SVR = true
			}
		}
		tap.mu.Lock()
		sends := append([]btSend(nil), tap.sends[rc.Key]...)
		tap.mu.Unlock()
		results = append(results, judge(rc, sends, w, *delay, svrFires))
	}
	sort.SliceStable(results, func(i, j int) bool { return results[i].Race.Block < results[j].Race.Block })
	var laneLost []string
	if *lanes > 0 { // every plan the Runner let through competes for the lanes, not only the ones a race picked
		first := map[string]uint64{}
		for _, x := range results {
			if b := first[x.Race.Key]; b == 0 || x.Race.Block < b {
				first[x.Race.Key] = x.Race.Block
			}
		}
		bySeq := map[int]btSend{}
		tap.mu.Lock()
		for _, ss := range tap.sends {
			for _, x := range ss {
				x.GoneBlock = first[x.FirstPos]
				bySeq[x.Seq] = x
			}
		}
		tap.mu.Unlock()
		all := make([]btSend, 0, len(bySeq))
		for _, x := range bySeq {
			all = append(all, x)
		}
		sort.Slice(all, func(i, j int) bool { return all[i].Seq < all[j].Seq })
		before := results
		results = applyLanes(results, all, *lanes, *delay, *blockMs, svrFires)
		for i := range results { // who held the lane instead (report)
			if results[i].Verdict != vNoLane || before[i].Verdict == vNoLane {
				continue
			}
			f := laneBlock(&results[i], *delay, svrFires)
			for _, h := range laneHolders(all, *lanes, *delay, *blockMs, f) {
				laneLost = append(laneLost, fmt.Sprintf("block %d %s (would win %s, prio %d) lost the lane to %s (prio %d, NET %s, planned @%d, gone %d)",
					f, results[i].Race.Key, usdCents(results[i].Plan.NetCents), results[i].Plan.Priority, h.Key, h.Priority, usdCents(h.NetCents), h.Block, h.GoneBlock))
			}
		}
	}
	tape.Flush()

	repPath := filepath.Join(*outDir, "backtest_"+stamp+"_report.txt")
	rf, ferr := os.Create(repPath)
	var file io.Writer = io.Discard
	if ferr == nil {
		file = rf
		defer rf.Close()
	}
	both := io.MultiWriter(os.Stdout, file)
	fmt.Fprintf(both, "\n== races (liqbot backtest, %s, blocks %d..%d)\n", cfg.Chain, *from, tip.Number)
	for i, x := range results {
		w := both
		if *show > 0 && i >= *show {
			w = file
		}
		fmt.Fprintln(w, x.line())
	}
	if *show > 0 && len(results) > *show {
		fmt.Printf("… %d more RACE lines in %s\n", len(results)-*show, repPath)
	}
	if cf, err := os.Create(filepath.Join(*outDir, "backtest_"+stamp+"_races.csv")); err == nil {
		cw := csv.NewWriter(cf)
		cw.Write([]string{"block", "tx", "key", "pair", "class", "race", "verdict", "would_win", "plan_block", "plan_waiting", "plan_liqs", "plan_seq",
			"our_tip_wei", "winner_prio_wei", "winner", "winner_liqs", "winner_gas", "winner_svr", "net_cents", "size_cents", "gas_cents", "tip_cents", "plan_svr"})
		for _, x := range results {
			p := btSend{}
			if x.Plan != nil {
				p = *x.Plan
			}
			prio := ""
			if x.Win.PrioOK {
				prio = fmt.Sprint(x.Win.PrioWei)
			}
			cw.Write([]string{fmt.Sprint(x.Race.Block), x.Race.Tx, x.Race.Key, x.Race.Pair, x.Race.Class, x.Race.Race, x.Verdict, fmt.Sprint(x.Won),
				fmt.Sprint(p.Block), fmt.Sprint(p.Waiting), fmt.Sprint(p.Liqs), fmt.Sprint(p.Seq), fmt.Sprint(p.TipWei), prio, x.Win.From,
				fmt.Sprint(x.Win.Liqs), fmt.Sprint(x.Win.Gas), fmt.Sprint(x.Win.SVR), fmt.Sprint(p.NetCents), fmt.Sprint(p.SizeCents), fmt.Sprint(p.GasCents), fmt.Sprint(p.TipCents), p.SVRKey})
		}
		cw.Flush()
		cf.Close()
	}

	s := summarize(results)
	st := r.Stats()[liquidation.Name]
	pc := func(a, b int) float64 { return 100 * float64(a) / float64(max(b, 1)) }
	fmt.Fprintf(both, "\n== summary (backtest %s UTC, %d blocks replayed in %s)\n", stamp, tip.Number-snap.Number, time.Since(startRun).Round(time.Second))
	row := func(k, v string) { fmt.Fprintf(both, "%-30s %s\n", k, v) }
	row("real Morpho liquidations", fmt.Sprintf("%d (OBSERVED) · detector: %s", s.Races, d.classLine()))
	row("the bot's own race log", d.raceLine())
	row("M1 (the real module)", fmt.Sprintf("%d opportunities, %d simulated, %d would be sent, %d dropped %v · %d events dropped (busy)",
		st.Detected, st.Simulated, st.DryRun, st.Dropped, mod.actions, mod.dropped.Load()))
	if d.wait != nil {
		row("waiting plans", d.wait.summary())
	}
	if d.svr != nil {
		row("SVR leftovers", d.svr.summary())
		svrPlans, svrWon, svrNet := 0, 0, int64(0)
		seenSVR := map[int]bool{}
		for _, x := range results {
			if x.Plan == nil || x.Plan.SVRKey == "" {
				continue
			}
			svrPlans++
			if x.Won && !seenSVR[x.Plan.Seq] {
				seenSVR[x.Plan.Seq] = true
				svrWon++
				svrNet += x.Plan.NetCents
			}
		}
		row("  of the races", fmt.Sprintf("%d judged on an SVR leftover plan · %d won by one (%s NET, in the totals below)", svrPlans, svrWon, usdCents(svrNet)))
	}
	var vs []string
	for _, v := range []string{vWinFirst, vWinBid, vTie, vOutbid, vSVR, vSVRNoFire, vNoLane, vUnknown, vLate, vDropped, vNoPlan} {
		if n := s.ByVerdict[v]; n > 0 {
			vs = append(vs, fmt.Sprintf("%s %d", v, n))
		}
	}
	row("verdicts", strings.Join(vs, " · "))
	for _, l := range laneLost {
		row("  no lane", l)
	}
	laneNote := "lanes not modelled"
	if *lanes > 0 {
		laneNote = fmt.Sprintf("%d lane(s) modelled", *lanes)
	}
	row("WOULD WIN", fmt.Sprintf("%d of %d races (%.1f %%) with %d plans (ESTIMATED, UPPER bound; our delay %d blocks ASSUMED; %s)", s.Won, s.Races, pc(s.Won, s.Races), s.Plans, *delay, laneNote))
	row("NET of those plans", fmt.Sprintf("%s total · per plan p10 %s / median %s / p90 %s (after the collateral sale at the plan's block, gas and our bid)",
		usdCents(s.NetCents), usdCents(s.P10), usdCents(s.P50), usdCents(s.P90)))
	if s.NetCents > 0 {
		warn := ""
		if s.TopMarketShare > 0.5 || s.TopPlanShare > 0.5 {
			warn = "  ⚠ concentrated"
		}
		row("concentration", fmt.Sprintf("top market %s = %.0f %% of the NET · biggest single plan = %.0f %%%s", s.TopMarket, 100*s.TopMarketShare, 100*s.TopPlanShare, warn))
	}
	if s.FeeRaces > 0 {
		row("fee races (same block)", fmt.Sprintf("%d: our bid above the winner's in %d (%.0f %%) · ours p50 %s gwei · winners p50 %s / p90 %s gwei (OBSERVED winners)",
			s.FeeRaces, s.Beat, pc(s.Beat, s.FeeRaces), gwei(s.OurTipP50), gwei(s.WinPrioP50), gwei(s.WinPrioP90)))
	}
	if s.GasWinP50 > 0 {
		row("winners' gas per liquidation", fmt.Sprintf("median %d (OBSERVED) vs our %d + %d per extra (ASSUMED until 5 winners are seen)", s.GasWinP50, *gasUsed, mc1.GasPerExtraLiq))
	}
	clean := tape.Stats.Fetched.Load() == 0 && tape.Stats.Missing.Load() == 0
	row("tape", fmt.Sprintf("%d answers from disk · %d from the RPC (now recorded) · %d missing %s· %d reads with the \"latest\" tag · %d sends refused · %d winner receipts not read",
		tape.Stats.Hits.Load(), tape.Stats.Fetched.Load(), tape.Stats.Missing.Load(), map[bool]string{true: "", false: "(" + tape.MissingByMethod() + ") "}[tape.Stats.Missing.Load() == 0],
		tape.Stats.Latest.Load(), tape.Stats.Refused.Load(), gaveUp))
	row("range following", fmt.Sprintf("%d blocks from %d eth_getLogs · %d empty for us · %d failed calls", rst.Blocks, rst.Calls, rst.Empty, rst.Fails))
	switch {
	case interrupted:
		row("⚠ run", fmt.Sprintf("stopped at block %d of %d: numbers cover only that part", tip.Number, *to))
	case tape.Stats.Missing.Load() > 0:
		row("⚠ run", "reads were missing on the tape: decisions that needed them are wrong. Run once WITHOUT -offline to record them")
	case !clean:
		row("run", "first pass (RPC answers recorded, timeouts possible). Run the same command again with -offline: that result is the repeatable one")
	default:
		row("run", "CLEAN replay: every read from the tape, repeatable")
	}
	row("not modelled", "Flashblocks previews · real poll timing (blocks arrive in steps of "+fmt.Sprint(*step)+") · rivals bidding higher against us · our lanes / nonce limits · day limits (dry-run never spends) · the sale price moving between plan and landing (slip guard only)")

	code := 0
	if *compare != "" {
		live, err1 := readDecisions(*compare)
		bt, err2 := readDecisions(prefix + "decisions.csv")
		if err1 != nil || err2 != nil {
			logf("compare: %v %v", err1, err2)
			code = 1
		} else {
			c := compareDecisions(live, bt, *from, tip.Number, *compareTol)
			fmt.Fprintf(both, "\n== match with the live dry run (%s)\n", *compare)
			row("live decisions in the range", fmt.Sprint(c.Live))
			row("found in the replay", fmt.Sprintf("%d (%.1f %%) same key within %d blocks", c.Matched, pc(c.Matched, c.Live), *compareTol))
			row("same action", fmt.Sprintf("%d (%.1f %% of the live ones)", c.SameAction, pc(c.SameAction, c.Live)))
			row("NET difference", fmt.Sprintf("median %s · p90 %s over %d would-send pairs", usdCents(c.NetDiffP50), usdCents(c.NetDiffP90), c.NetPairs))
			for _, e := range c.Examples {
				row("  differs", e)
			}
			ok := c.Live > 0 && pc(c.SameAction, c.Live) >= 90
			row(map[bool]string{true: "PASS", false: "FAIL"}[ok], "replay matches the live DECIDE lines (>= 90 % same action, ASSUMED bar; live extras: Flashblocks, busy drops, timeouts, current prices)")
			if !ok {
				code = 1
			}
		}
	}
	if ferr == nil {
		fmt.Printf("\nsaved     %s (+ backtest_%s_races.csv, detect_%s_*.csv)\n", repPath, stamp, stamp)
	}
	if tape.Stats.Missing.Load() > 0 {
		code = 1
	}
	return code
}

// btStop: an error in the middle of the replay still closes the outputs and saves the tape (the next run continues from it).
func btStop(code int, out *asyncOut, stopWorker func(), mod *modRunner, tape *rpctape.Tape) int {
	stopWorker()
	<-mod.stopped
	out.Close()
	tape.Flush()
	return code
}

func usdCents(c int64) string { return fmt.Sprintf("$%.2f", float64(c)/100) }

// readWinner reads the winning tx's receipt (the same request the detector made: on the tape) and its block's
// base fee. OBSERVED: who, fee per gas above the base fee, gas, how many Morpho liquidations, SVR or not.
func readWinner(ctx context.Context, rpc *eth.Client, tx, morphoAddr string) btWinner {
	var w btWinner
	if tx == "" {
		return w
	}
	c, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var rc struct {
		From     string `json:"from"`
		GasUsed  string `json:"gasUsed"`
		GasPrice string `json:"effectiveGasPrice"`
		Block    string `json:"blockNumber"`
		Status   string `json:"status"`
		Logs     []struct {
			Address string   `json:"address"`
			Topics  []string `json:"topics"`
		} `json:"logs"`
	}
	if err := rpc.Call(c, "eth_getTransactionReceipt", []any{tx}, &rc); err != nil || rc.Status != "0x1" {
		return w
	}
	w.Known, w.From = true, strings.ToLower(rc.From)
	w.Gas, _ = strconv.ParseUint(strings.TrimPrefix(rc.GasUsed, "0x"), 16, 64)
	for _, l := range rc.Logs {
		if len(l.Topics) == 0 {
			continue
		}
		switch {
		case strings.EqualFold(l.Address, morphoAddr) && strings.EqualFold(l.Topics[0], morpho.TopicLiquidate):
			w.Liqs++
		case strings.EqualFold(l.Topics[0], oracle.TopicSecondaryRoundIdUpdated):
			w.SVRAggs = append(w.SVRAggs, strings.ToLower(l.Address))
		}
	}
	var h struct {
		BaseFee string `json:"baseFeePerGas"`
	}
	if rc.Block != "" && rpc.Call(c, "eth_getBlockByNumber", []any{rc.Block, false}, &h) == nil {
		w.PrioWei, w.PrioOK = priorityPerGas(rc.GasPrice, h.BaseFee)
	}
	return w
}
