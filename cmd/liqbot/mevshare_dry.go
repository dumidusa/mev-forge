package main

// mevshare-dry (2026-11-23, track #3 step 1): the MEV-Share backrun bot in DRY RUN. It never signs or sends.
//
//	SSE hints ──► swap log VISIBLE on a watched V2 / V3 pool? ──► clone that pair's pools (state at the book's head)
//	                                                              └► hint's swap = tx 0 (V3: the log IS the new state;
//	                                                                 V2: Swap amounts -> new reserves) -> backrun.Replay
//	                                                                 -> best 2-pool cycle: size, GROSS, NET -> "WOULD SEND"
//	blocks ─► receipts ─► book.ApplyLogs (canonical state) + Replay of the real block (the real gap at the user's tx)
//	                  └► landing check: the hint's swap log (pool + topic + data) in this block? -> tx index, and the
//	                     next tx: did it touch the pair (a rival backrun)? who (to / from), what priority fee
//
// NET for us (ESTIMATED) = GROSS - gas x base fee - bid, bid = --bid-share x (GROSS - gas) paid to the builder
// (coinbase transfer; MEV-Share gives most of it back to the user as a refund, that is not our money either way).
// Labels: hints, landings, backruns, rivals = OBSERVED · local pool maths = EXACT on the clone · USD = mid prices from
// our pools (ESTIMATED) · gas 250k and bid share 90 % = ASSUMED until the step 2 fork tests / real bids.

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"math/big"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/chainconf"
	"github.com/dumidu/mev-sim/internal/clmm"
	"github.com/dumidu/mev-sim/internal/dexquote"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/modules/backrun"
	"github.com/dumidu/mev-sim/internal/multicall"
	"github.com/holiman/uint256"
)

var (
	selGetPairV2 = sel4("getPair(address,address)") // UniswapV2Factory / SushiSwap factory
	msV3Fees     = []int64{100, 500, 3000, 10000}   // Uniswap V3 fee tiers on Ethereum
)

// msHint is one hint as the dry run sees it.
type msHint struct {
	recv   time.Time
	ev     msEvent
	parked bool // waited for the book to catch up with a new block (re-checked once, on the fresh state)
}

// msRow is one (hint, pair) evaluation, finished once the landing check is done.
type msRow struct {
	recv             time.Time
	hash             string
	head             uint64 // book block the clone was taken at
	kind, pool, pair string
	buy, sell        string
	in, profit       *uint256.Int
	grossUSD, gasUSD float64
	bidUSD, netUSD   float64
	sizeUSD          float64
	send             bool
	decide           time.Duration // hint received -> decision (incl. queue wait)
	landed           bool
	landBlock        uint64
	landTx           int64
	realUSD          float64 // the real gap at the user's tx in the landed block (-1 = none above --min-usd)
	backrun          bool    // the next tx touched the pair (a rival's backrun)
	backTo, backFrom string
	backPrioUSD      float64 // the next tx's priority fee x gas (a LOWER bound of what it paid: coinbase transfers unseen)
	unverified       bool    // a token not in --tokens (found from the hint): price + transfer behaviour not checked
	pairIdx          int
	matchTopic       string
	matchData        []byte
	matchPool        string
	rawTx            []byte       // -live: our signed tx (for the post-landing mev_simBundle)
	landTxHash       string       // the user's landed tx (its receipt at landTx)
	lag              uint64       // chain tip - book head when decided (blocks): > 0 = the book was stale
	preProfit        *uint256.Int // the same pair's best gap BEFORE the hint (book state): big = not the hint's gap
	opp              *backrun.Opp // the cycle (pools, size, profit) for -live
	// -live
	refused, sendErr     string
	sent, won            bool
	txHash, bundleHash   string
	bidWei, minProfitWei *big.Int
	wonGasWei            *big.Int
	maxBlock             uint64
}

type msDry struct {
	ctx            context.Context
	rpc            *eth.Client
	mc             string
	book           *clmm.Book
	v3Factory      dexquote.Addr
	v2Factories    []dexquote.Addr
	toks           map[dexquote.Addr]ckToken
	listed         map[dexquote.Addr]bool
	pairs          []m3Pair
	pools          []m3Pool
	poolPair       map[string]int // pool -> pair index
	pairKey        map[[2]dexquote.Addr]int
	noPair         map[string]bool // pools / pairs found useless (one pool only, not ours): not looked up again
	usd            map[string]float64
	weth, usdc     string
	maxPools       int
	discover       bool
	discovered     int
	head           chain.Header
	stats          msDryStats
	pending        []*msRow
	done           []*msRow
	csv            *csv.Writer
	csvFile        *os.File
	gas            uint64
	bidShare       float64
	maxUSD         float64
	minUSD         float64
	minNet         float64
	landBlocks     uint64
	quiet          bool
	selftest       bool
	wethFirst      bool            // -live: cycles count in WETH (bid = coinbase transfer from the profit)
	async          bool            // pool lookups run in goroutines (the hint path never waits on RPC)
	looking        map[string]bool // pools with a lookup in flight
	lookups        chan msLookup   // finished lookups -> main loop
	lookSem        chan struct{}   // at most 4 lookups in flight
	live           *msLive         // nil = dry run (sends nothing)
	tip            atomic.Uint64   // newest block the fetcher saw (the book's head may be behind it)
	throttles      *atomic.Int64   // RPC 429 waits (both clients)
	parked         []msHint        // -live: hints that arrived while the book was a block behind (re-run after it catches up)
	liveUnverified bool            // -live: also send on pairs with a token not in --tokens
	drops          atomic.Int64    // hints dropped: the queue was full (written by the stream goroutine)
	// dashboard (mevshare_dash.go)
	lastHintNs   atomic.Int64 // unix ns of the newest hint from the stream (written by the stream goroutine)
	started      time.Time
	recent       []*msRow       // the last msDashRecent WOULD SEND rows (main goroutine)
	wanted       map[string]int // rival backrunner (next tx's to) -> WOULD SEND hints it backran
	wantedLanded int            // WOULD SEND hints whose user tx landed
	wantedBack   int            // ... and the next tx touched the pair
	wouldNetUSD  float64        // sum of predicted NET of every WOULD SEND row (ESTIMATED)
	dashState    atomic.Pointer[msDashState]
}

type msDryStats struct {
	hints, swapHints, hidden, otherDex, unwatched, onePool, evaluated, noGap, wouldSend int
	discoverOK, discoverFail, v2Mismatch, blocks, blockFails, drift, exact              int
	decide                                                                              []time.Duration
	decideLookup                                                                        []time.Duration
	catchUp, fetchDur                                                                   []time.Duration // new block seen -> book applied · header + receipts fetch
	parked, parkedOld                                                                   int             // hints parked while the book caught up · dropped as too old (> 10 s)
	realGaps, realNext                                                                  int
	topHintUSD, topBlockUSD                                                             float64
	topHintPair, topBlockPair                                                           string
}

func cmdMevShareDry(args []string) int {
	fs := flag.NewFlagSet("mevshare-dry", flag.ExitOnError)
	cfgPath := fs.String("config", "config/ethereum_dex.json", "chain config (multicall3, univ3_quoter_v2, univ2/sushi factories, tokens)")
	url := fs.String("url", "https://mev-share.flashbots.net", "MEV-Share SSE hint stream (public, read-only)")
	hintsFile := fs.String("hints-file", "", "read hints from this JSONL(.gz) file instead of the stream (tests / smoke)")
	rpcURL := fs.String("rpc", "https://ethereum-rpc.publicnode.com", "RPC for headers + eth_call (public, no key)")
	logsURL := fs.String("logs-rpc", "https://ethereum-rpc.publicnode.com", "RPC for eth_getBlockReceipts")
	rps := fs.Float64("rps", 8, "max requests per second per RPC")
	tokens := fs.String("tokens", "weth,usdc,usdt,wbtc,dai,wsteth", "tokens (config name or name=0xaddress): every pair is watched")
	discover := fs.Bool("discover", true, "a hint on an unknown V2 / V3 pool: load its pair's pools on the fly (tokens = UNVERIFIED)")
	maxPools := fs.Int("max-pools", 600, "stop discovering past this many pools (RPC + memory budget)")
	d := fs.Duration("duration", 24*time.Hour, "how long to run")
	maxUSD := fs.Float64("max-usd", 50000, "largest arb input searched, USD (flash loan size cap)")
	minUSD := fs.Float64("min-usd", 0.50, "log gaps worth at least this GROSS, USD")
	minNet := fs.Float64("min-net", 0.10, "WOULD SEND when NET >= this, USD (first-dollar mode)")
	gas := fs.Uint64("gas", 350000, "gas of our backrun tx (fork test 2026-11-24: 308k-474k call + 21k base; was 250k ASSUMED)")
	bidShare := fs.Float64("bid-share", 0.90, "share of (GROSS - gas) paid to the builder to win (ASSUMED)")
	landBlocks := fs.Uint64("land-blocks", 3, "a hint not landed within this many blocks = not landed")
	span := fs.Int("span", 3, "bitmap words loaded each side of the price word")
	outDir := fs.String("out-dir", "results/75-mevshare-dry", "CSV + raw hints")
	every := fs.Duration("report-every", 10*time.Minute, "print a running report this often")
	dashAddr := fs.String("dash-addr", "127.0.0.1:9118", "read-only dashboard (GET /dash, /state); \"\" = off. Docker: 0.0.0.0:9118 + -p 127.0.0.1:9118:9118")
	lf := msLiveFlagSet(fs)
	headPoll := fs.Duration("head-poll", time.Second, "eth_blockNumber poll while waiting for the next block (shorter = less stale time, more RPC calls: 1 s = 86k/day)")
	wethFirst := fs.Bool("weth-first", false, "count cycles in WETH where the pair has WETH (= what -live sends; on with -live)")
	asyncLookups := fs.Bool("lookup-async", false, "pool lookups in the background (always on with -live: the hint path never waits)")
	liveUnverified := fs.Bool("live-unverified", false, "-live: also send on pairs with a token found from a hint (* = unverified; a bad token makes the tx revert = bundle dropped)")
	rawMaxGB := fs.Float64("raw-max-gb", 3, "stop saving raw hints past this much on disk (gzip; ~1.25M hints/day)")
	keepRaw := fs.Bool("keep-raw", true, "also save every raw hint (gzip JSONL per UTC day, cap -raw-max-gb)")
	selftest := fs.Bool("selftest", false, "no stream: the first swap tx per pair of each new block is a fake hint, decided on the "+
		"pre-block state (end-to-end check: real gap / predicted must be 1.00)")
	_ = fs.Parse(args)

	cfg, err := chainconf.Load(*cfgPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "mevshare-dry:", err)
		return 1
	}
	if *bidShare < 0 || *bidShare >= 1 {
		fmt.Fprintln(os.Stderr, "mevshare-dry: --bid-share must be in [0, 1)")
		return 2
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() { <-sig; cancel() }()

	rpc, lrpc := eth.NewClient(*rpcURL), eth.NewClient(*logsURL)
	throttles := new(atomic.Int64)
	for _, c := range []*eth.Client{rpc, lrpc} {
		c.MaxRetries = 3
		c.SetRPS(*rps)
		c.MaxThrottleRetries, c.MaxThrottleWait = 4, 8*time.Second
		c.OnThrottle = func(string, time.Duration) { throttles.Add(1) }
	}
	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "mevshare-dry:", err)
		return 1
	}
	dr := &msDry{ctx: ctx, rpc: rpc, mc: cfg.Addr("multicall3"), toks: map[dexquote.Addr]ckToken{}, listed: map[dexquote.Addr]bool{},
		poolPair: map[string]int{}, pairKey: map[[2]dexquote.Addr]int{}, noPair: map[string]bool{},
		looking: map[string]bool{}, lookups: make(chan msLookup, 16), lookSem: make(chan struct{}, 4),
		weth: strings.ToLower(cfg.Addr("weth")), usdc: strings.ToLower(cfg.Addr("usdc")), maxPools: *maxPools,
		discover: *discover, gas: *gas, bidShare: *bidShare, maxUSD: *maxUSD, minUSD: *minUSD, minNet: *minNet,
		landBlocks: *landBlocks, selftest: *selftest, async: *asyncLookups || *lf.live == "on", wethFirst: *wethFirst || *lf.live == "on",
		liveUnverified: *liveUnverified, wanted: map[string]int{}, started: time.Now(), throttles: throttles}
	if *dashAddr != "" { // up during the set-up too: the page says "starting" until the book is loaded
		msServeDash(ctx, *dashAddr, dr)
		fmt.Printf("dash: http://%s/dash (read-only)\n", *dashAddr)
	}
	if *lf.live == "on" && (*selftest || *hintsFile != "") {
		fmt.Fprintln(os.Stderr, "mevshare-dry: -live needs the real stream (no -selftest / -hints-file)")
		return 2
	}
	if dr.live, err = newLive(ctx, lf, cfg, rpc, *gas, *bidShare, *outDir); err != nil { // every live gate BEFORE the slow set-up
		fmt.Fprintln(os.Stderr, "mevshare-dry: LIVE refused:", err)
		return 1
	}
	if err := dr.setup(ctx, cfg, lrpc, *tokens, *span); err != nil {
		fmt.Fprintln(os.Stderr, "mevshare-dry:", err)
		return 1
	}
	ctx, cancelRun := context.WithTimeout(ctx, *d) // the duration counts from the end of the set-up
	defer cancelRun()
	dr.ctx = ctx
	var liveResults chan msSendResult // nil channel = never ready (dry run)
	var liveSims chan msSimResult
	if dr.live != nil {
		liveResults, liveSims = dr.live.results, dr.live.sims
		fmt.Printf("LIVE ON: contract %x · bot %s · relay %s · builders %v · blocks N+1..N+%d · caps: size $%.0f, %d bundles/day, gas %.4f ETH/day, bot floor %.4f ETH · kill file %s\n",
			dr.live.contract, dr.live.botHex, *lf.relay, dr.live.builders, 1+dr.live.ahead, *lf.maxSizeUSD, *lf.maxBundlesDay,
			*lf.maxGasEthDay, *lf.minBotEth, *lf.killFile)
		dr.live.notify.Alert("MEVSHARE_LIVE", fmt.Sprintf("live sending started (bot %s)", dr.live.botHex))
	}
	path := filepath.Join(*outDir, fmt.Sprintf("mevshare_dry_%d.csv", dr.head.Number))
	f, err := os.Create(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "mevshare-dry:", err)
		return 1
	}
	defer f.Close()
	dr.csvFile, dr.csv = f, csv.NewWriter(f)
	_ = dr.csv.Write(msCSVHeader)
	dr.csv.Flush()

	// hints -> channel (the stream goroutine never waits on the block loop)
	hints := make(chan msHint, 4096)
	var raw *rawLog
	if *keepRaw && *hintsFile == "" {
		raw = &rawLog{dir: *outDir, maxBytes: int64(*rawMaxGB * 1e9)}
		defer raw.close()
	}
	push := func(p []byte) {
		var e msEvent
		if json.Unmarshal(p, &e) != nil {
			return
		}
		now := time.Now()
		dr.lastHintNs.Store(now.UnixNano())
		if raw != nil {
			_ = raw.write(stampLine(p, now)) // only this goroutine writes it
		}
		select {
		case hints <- msHint{recv: now, ev: e}:
		default:
			dr.drops.Add(1)
		}
	}
	if *selftest {
		// no hint source: followBlocks makes them from each block
	} else if *hintsFile != "" {
		go func() {
			if err := readHintsFile(*hintsFile, push); err != nil {
				fmt.Fprintln(os.Stderr, "mevshare-dry: hints file:", err)
			}
		}()
	} else {
		go msStream(ctx, *url, push)
	}
	src := *url
	if *hintsFile != "" {
		src = *hintsFile
	} else if *selftest {
		src = "SELFTEST (each block's first swap per pair)"
	}
	mode := "DRY RUN, sends nothing"
	if dr.live != nil {
		mode = "⚠️ LIVE: sends bundles"
	}
	fmt.Printf("mevshare-dry: block %d · %d pools on %d pairs · hints from %s · gas %d (fork test) · bid %.0f %% of GROSS-gas (ASSUMED) · %s\n",
		dr.head.Number, len(dr.pools), len(dr.pairs), src, dr.gas, 100*dr.bidShare, mode)
	fmt.Println("csv:", path)

	t0 := time.Now()
	dr.started = t0
	dr.publishDash("running")
	nextReport := t0.Add(*every)
	poll := time.NewTicker(time.Second)
	defer poll.Stop()
	blocks := make(chan msBlock, 8)
	go msFetchBlocks(ctx, dr.rpc, lrpc, dr.head.Number, blocks, &dr.tip, *headPoll) // RPC off the hint path: hints wait only for applies
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
		case h := <-hints:
			dr.onHint(h)
		case lr := <-dr.lookups:
			dr.onLookup(lr)
		case sr := <-liveResults:
			dr.live.onResult(sr)
		case sm := <-liveSims:
			dr.live.onSim(sm)
		case b := <-blocks:
			if b.err != nil {
				dr.stats.blockFails++
				continue
			}
			dr.applyBlock(ctx, b.h, b.rs)
			if !b.seen.IsZero() {
				dr.stats.catchUp = append(dr.stats.catchUp, time.Since(b.seen))
				dr.stats.fetchDur = append(dr.stats.fetchDur, b.fetch)
			}
			dr.drainParked()
		case <-poll.C:
			dr.publishDash("running")
			if time.Now().After(nextReport) {
				dr.report(os.Stdout, time.Since(t0), false)
				nextReport = time.Now().Add(*every)
			}
		}
	}
	for _, r := range dr.pending { // still waiting at the end: written as not landed (yet)
		dr.finish(r)
	}
	dr.pending = nil
	dr.csv.Flush()
	dr.publishDash("finished")
	dr.report(os.Stdout, time.Since(t0), true)
	if dr.stats.drift > 0 {
		fmt.Println("verdict: ❌ the replay's end state differed from the book: numbers not trusted")
		return 1
	}
	return 0
}

// readHintsFile feeds a JSONL (optionally gzip) file of raw hints, one per line, as fast as it reads.
func readHintsFile(path string, push func([]byte)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	var r io.Reader = f
	if strings.HasSuffix(path, ".gz") {
		gz, err := gzip.NewReader(f)
		if err != nil {
			return err
		}
		defer gz.Close()
		r = gz
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 8*1024*1024)
	for sc.Scan() {
		if l := bytes.TrimSpace(sc.Bytes()); len(l) > 0 {
			push(append([]byte(nil), l...))
		}
	}
	return sc.Err()
}

// setup: tokens, the V3 factory (from the quoter) + the V2 factories, every pair of the listed tokens, the book.
func (dr *msDry) setup(ctx context.Context, cfg *chainconf.Config, lrpc *eth.Client, tokens string, span int) error {
	headN, err := dr.rpc.BlockNumber(ctx)
	if err != nil {
		return fmt.Errorf("block number: %w", err)
	}
	// one block behind the tip: a load-balanced public RPC answers "block not found" for the newest hash on a lagging
	// backend (2026-11-23: the USDC/WETH 0.05 % pool was skipped that way)
	if dr.head, err = chain.HeaderBy(ctx, dr.rpc, "eth_getBlockByNumber", eth.Qty(headN-1)); err != nil {
		return fmt.Errorf("header: %w", err)
	}
	dr.book = &clmm.Book{RPC: dr.rpc, Multicall: dr.mc, Span: span,
		Logs: func(ctx context.Context, hash string, addrs []string) ([]eth.Log, error) {
			return chunkedLogs(ctx, lrpc, hash, addrs)
		}}
	dr.book.Start(dr.head)
	defer func() { // after the set-up: reloads + fee reads in the background, so the block loop never waits on them
		// (2026-11-27 live: the book fell 12 blocks behind the chain; a result is used only if still at its block)
		dr.book.Async = func(f func()) { go f() }
	}()
	venues, err := dexquote.BaseVenues(cfg.Addr)
	if err != nil {
		return err
	}
	pr := &dexquote.PoolRouter{RPC: dr.rpc, Multicall: dr.mc}
	for vi := range venues {
		if venues[vi].Kind == dexquote.V3 {
			if dr.v3Factory, err = pr.Factory(ctx, &venues[vi]); err != nil {
				return err
			}
		}
	}
	for _, name := range []string{"univ2_factory", "sushiswap_factory"} {
		if a := cfg.Addr(name); a != "" {
			fa, err := dexquote.ParseAddr(a)
			if err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			dr.v2Factories = append(dr.v2Factories, fa)
		}
	}
	if dr.v3Factory == (dexquote.Addr{}) && len(dr.v2Factories) == 0 {
		return errors.New("no DEX factory in the config (univ3_quoter_v2 / univ2_factory / sushiswap_factory)")
	}
	var list []dexquote.Addr
	for _, t := range strings.Split(tokens, ",") {
		name, addr, found := strings.Cut(strings.TrimSpace(t), "=")
		if !found {
			addr = cfg.Addr(name)
		}
		a, err := dexquote.ParseAddr(addr)
		if err != nil {
			return fmt.Errorf("token %q: %w", t, err)
		}
		list = append(list, a)
		dr.listed[a] = true
	}
	if err := dr.loadTokens(ctx, list); err != nil {
		return err
	}
	for i := range list {
		for j := i + 1; j < len(list); j++ {
			if _, err := dr.addPair(ctx, list[i], list[j]); err != nil {
				return err
			}
		}
	}
	dr.usd = m3Prices(dr.book, dr.pools, dr.pairs, dr.weth, dr.usdc)
	if len(dr.pairs) == 0 {
		return errors.New("no pair with 2+ pools")
	}
	return nil
}

// loadTokens reads symbol + decimals (also proves each address is a token).
func (dr *msDry) loadTokens(ctx context.Context, as []dexquote.Addr) error {
	var need []dexquote.Addr
	for _, a := range as {
		if _, ok := dr.toks[a]; !ok {
			need = append(need, a)
		}
	}
	if len(need) == 0 {
		return nil
	}
	got, err := dr.readTokens(ctx, need)
	for a, t := range got {
		dr.toks[a] = t
	}
	return err
}

// readTokens: symbol + decimals of `need` (RPC only: safe from a lookup goroutine; dr.listed is read-only after setup).
func (dr *msDry) readTokens(ctx context.Context, need []dexquote.Addr) (map[dexquote.Addr]ckToken, error) {
	var calls []multicall.Call
	for _, a := range need {
		calls = append(calls, multicall.Call{Target: a.String(), Data: sel4("symbol()")}, multicall.Call{Target: a.String(), Data: sel4("decimals()")})
	}
	res, err := mcChunked(ctx, dr.rpc, dr.mc, calls, "latest")
	if err != nil {
		return nil, fmt.Errorf("symbols: %w", err)
	}
	out := map[dexquote.Addr]ckToken{}
	for i, a := range need {
		t := ckToken{a: a, sym: abiString(res[2*i])}
		if r := res[2*i+1]; r.OK && len(r.Data) >= 32 {
			t.dec = int(new(uint256.Int).SetBytes32(r.Data[:32]).Uint64())
		}
		if t.sym == "" {
			if dr.listed[a] {
				return out, fmt.Errorf("%s has no symbol(): not a token?", a)
			}
			t.sym = a.String()[:8]
		}
		if !dr.listed[a] {
			t.sym += "*" // * = found from a hint: price / transfer behaviour (fee-on-transfer?) NOT checked
		}
		t.name = t.sym
		out[a] = t
	}
	return out, nil
}

// addPair loads every pool of (a, b) on our venues (4 V3 tiers + each V2 factory) into the book; a pair needs 2+
// non-empty pools to be watched. Returns the pair index or -1.
func (dr *msDry) addPair(ctx context.Context, a, b dexquote.Addr) (int, error) {
	if strings.ToLower(b.String()) < strings.ToLower(a.String()) {
		a, b = b, a
	}
	k := [2]dexquote.Addr{a, b}
	if i, ok := dr.pairKey[k]; ok {
		return i, nil
	}
	dr.pairKey[k] = -1
	t0, t1 := dr.toks[a], dr.toks[b]
	got, err := dr.lookupPools(ctx, a, b, t0.sym+"/"+t1.sym, dr.head)
	if err != nil {
		return -1, err
	}
	return dr.registerPair(t0, t1, got), nil
}

// pairFor: the pair record; the cycle counts in USDC, else WETH, else token0 (-live: WETH first, so the bid can be
// paid from the profit as a coinbase transfer).
func (dr *msDry) pairFor(t0, t1 ckToken) m3Pair {
	p := m3Pair{name: t0.sym + "/" + t1.sym, t0: t0, t1: t1, y: t0, yIs0: true}
	order := []string{dr.usdc, dr.weth}
	if dr.wethFirst {
		order = []string{dr.weth, dr.usdc}
	}
	for _, pick := range order {
		if strings.ToLower(t1.a.String()) == pick {
			p.y, p.yIs0 = t1, false
			break
		}
		if strings.ToLower(t0.a.String()) == pick {
			break
		}
	}
	return p
}

// registerPair (main goroutine only): a pair with 2+ usable pools becomes watched. Returns its index or -1.
func (dr *msDry) registerPair(t0, t1 ckToken, got []m3Pool) int {
	k := [2]dexquote.Addr{t0.a, t1.a}
	if i, ok := dr.pairKey[k]; ok && i >= 0 {
		return i
	}
	if len(got) < 2 {
		dr.pairKey[k] = -1
		for _, c := range got {
			dr.noPair[c.addr] = true
		}
		return -1
	}
	pi := len(dr.pairs)
	dr.pairs = append(dr.pairs, dr.pairFor(t0, t1))
	dr.pairKey[k] = pi
	for _, c := range got {
		c.pair = pi
		dr.pools = append(dr.pools, c)
		dr.poolPair[c.addr] = pi
	}
	return pi
}

// lookupPools: the pools of (a, b) on our venues, loaded into the book (RPC + the book's own lock only: safe from a
// lookup goroutine). Empty pools are left out.
func (dr *msDry) lookupPools(ctx context.Context, a, b dexquote.Addr, name string, head chain.Header) ([]m3Pool, error) {
	var calls []multicall.Call
	var cands []m3Pool
	if dr.v3Factory != (dexquote.Addr{}) {
		for _, fee := range msV3Fees {
			calls = append(calls, dexquote.PoolCall(dexquote.V3, dr.v3Factory, dexquote.Hop{In: a, Out: b, Param: fee}))
			cands = append(cands, m3Pool{label: fmt.Sprintf("univ3 %s %d", name, fee)})
		}
	}
	for i, f := range dr.v2Factories {
		data := append(append(append([]byte{}, selGetPairV2...), addrWord(a)...), addrWord(b)...)
		calls = append(calls, multicall.Call{Target: f.String(), Data: data})
		venue := "univ2"
		if i > 0 {
			venue = "sushi"
		}
		cands = append(cands, m3Pool{label: venue + " " + name, v2: true})
	}
	res, err := multicall.Do(ctx, dr.rpc, dr.mc, calls, map[string]any{"blockHash": head.Hash})
	if err != nil {
		return nil, fmt.Errorf("pools of %s: %w", name, err)
	}
	var got []m3Pool
	for i, r := range res {
		pa, ok := dexquote.PoolAt(r)
		if !ok {
			continue
		}
		c := cands[i]
		c.addr = strings.ToLower(pa.String())
		for try := 0; try < 3; try++ { // bounded: a lagging backend / 429 heals in a second or two
			if try > 0 {
				time.Sleep(time.Duration(try) * time.Second)
			}
			if c.v2 {
				err = dr.book.AddV2Classic(ctx, c.addr, 30) // Uniswap V2 + Sushi: 0.3 % in the pair code
			} else {
				err = dr.book.AddPool(ctx, c.addr, false)
			}
			if err == nil || ctx.Err() != nil {
				break
			}
		}
		if err != nil {
			fmt.Printf("  skip %s: %v\n", c.label, err)
			continue
		}
		if s, v := dr.book.Snapshot(c.addr), dr.book.V2Snapshot(c.addr); (s != nil && s.Liquidity.IsZero()) ||
			(v != nil && (v.R0.IsZero() || v.R1.IsZero())) || (s == nil && v == nil) {
			continue // empty pool: no gap can be taken there (it stays in the book, unused)
		}
		got = append(got, c)
	}
	return got, nil
}

func addrWord(a dexquote.Addr) []byte { var w [32]byte; copy(w[12:], a[:]); return w[:] }

// discoverPool: an unknown pool in a hint -> its tokens -> addPair. Only pools of our factories end up watched.
func (dr *msDry) discoverPool(pool string) int {
	if !dr.discover || dr.noPair[pool] || len(dr.pools) >= dr.maxPools {
		return -1
	}
	ctx, cancel := context.WithTimeout(dr.ctx, 8*time.Second)
	defer cancel()
	res, err := multicall.Do(ctx, dr.rpc, dr.mc, []multicall.Call{{Target: pool, Data: sel4("token0()")},
		{Target: pool, Data: sel4("token1()")}}, map[string]any{"blockHash": dr.head.Hash})
	dr.noPair[pool] = true // one try per pool (a failure is not retried: RPC budget)
	if err != nil {
		dr.stats.discoverFail++
		return -1
	}
	a, ok1 := dexquote.PoolAt(res[0])
	b, ok2 := dexquote.PoolAt(res[1])
	if !ok1 || !ok2 {
		dr.stats.discoverFail++
		return -1
	}
	if err := dr.loadTokens(ctx, []dexquote.Addr{a, b}); err != nil {
		dr.stats.discoverFail++
		return -1
	}
	if _, err := dr.addPair(ctx, a, b); err != nil {
		dr.stats.discoverFail++
		return -1
	}
	pi, ok := dr.poolPair[pool]
	if !ok { // the pair has 2+ pools on our venues, but THIS pool is another DEX's (a fork): not ours to model
		return -1
	}
	delete(dr.noPair, pool)
	dr.stats.discoverOK++
	dr.discovered++
	dr.usd = m3Prices(dr.book, dr.pools, dr.pairs, dr.weth, dr.usdc)
	return pi
}

// msLookup: a finished background pool lookup.
type msLookup struct {
	pool string
	toks map[dexquote.Addr]ckToken
	a, b dexquote.Addr
	got  []m3Pool
	err  error
}

// lookupAsync starts a background lookup of an unknown pool (one try per pool, at most 4 in flight).
func (dr *msDry) lookupAsync(pool string) {
	if !dr.discover || dr.noPair[pool] || dr.looking[pool] || len(dr.pools) >= dr.maxPools {
		return
	}
	select {
	case dr.lookSem <- struct{}{}:
	default:
		return // busy: a later hint on this pool tries again
	}
	dr.looking[pool] = true
	head := dr.head
	go func() {
		defer func() { <-dr.lookSem }()
		ctx, cancel := context.WithTimeout(dr.ctx, 10*time.Second)
		defer cancel()
		r := msLookup{pool: pool}
		res, err := multicall.Do(ctx, dr.rpc, dr.mc, []multicall.Call{{Target: pool, Data: sel4("token0()")},
			{Target: pool, Data: sel4("token1()")}}, map[string]any{"blockHash": head.Hash})
		var ok1, ok2 bool
		if err == nil {
			r.a, ok1 = dexquote.PoolAt(res[0])
			r.b, ok2 = dexquote.PoolAt(res[1])
			if !ok1 || !ok2 {
				err = errors.New("not a pair")
			}
		}
		if err == nil {
			if strings.ToLower(r.b.String()) < strings.ToLower(r.a.String()) {
				r.a, r.b = r.b, r.a
			}
			r.toks, err = dr.readTokens(ctx, []dexquote.Addr{r.a, r.b})
		}
		if err == nil {
			r.got, err = dr.lookupPools(ctx, r.a, r.b, r.toks[r.a].sym+"/"+r.toks[r.b].sym, head)
		}
		r.err = err
		select {
		case dr.lookups <- r:
		case <-dr.ctx.Done():
		}
	}()
}

// onLookup (main goroutine): register what a background lookup found.
func (dr *msDry) onLookup(r msLookup) {
	delete(dr.looking, r.pool)
	dr.noPair[r.pool] = true
	if r.err != nil {
		dr.stats.discoverFail++
		return
	}
	for a, t := range r.toks {
		if _, ok := dr.toks[a]; !ok {
			dr.toks[a] = t
		}
	}
	dr.registerPair(dr.toks[r.a], dr.toks[r.b], r.got)
	if _, ok := dr.poolPair[r.pool]; !ok {
		return // the pair has 2+ pools on our venues, but THIS pool is another DEX's: not ours to model
	}
	delete(dr.noPair, r.pool)
	dr.stats.discoverOK++
	dr.discovered++
	dr.usd = m3Prices(dr.book, dr.pools, dr.pairs, dr.weth, dr.usdc)
}

// hintSwap: one visible V2 / V3 swap of a hint, as the log to apply (V2: a Sync built from the clone's reserves).
type hintSwap struct {
	kind  string
	pool  string
	topic string
	data  []byte // the hint's own log data (for the landing match)
}

// msHintSwaps: the hint's swap logs, split into usable (V2 / V3 with visible amounts) and the rest. Pure: tested.
func msHintSwaps(e msEvent) (use []hintSwap, hidden, other int) {
	for _, l := range e.Logs {
		if len(l.Topics) == 0 {
			continue
		}
		t := strings.ToLower(l.Topics[0])
		k, ok := swapKinds[t]
		if !ok {
			continue
		}
		if k != "univ2" && k != "univ3" {
			other++
			continue
		}
		data, err := eth.ParseBytes(l.Data)
		if err != nil || !dataVisible(l.Data) || (k == "univ2" && len(data) < 128) || (k == "univ3" && len(data) < 160) {
			hidden++
			continue
		}
		use = append(use, hintSwap{kind: k, pool: strings.ToLower(l.Address), topic: t, data: data})
	}
	return use, hidden, other
}

// v2SwapToSync: the reserves after a Uniswap V2 Swap(amount0In, amount1In, amount0Out, amount1Out) on (r0, r1), as
// a Sync(uint112,uint112) log (the pair sets reserves = balances: r + in - out). An output above the reserve = the
// hint was simulated on another state: error. Pure: tested.
func v2SwapToSync(pool string, data []byte, r0, r1 *uint256.Int) (eth.Log, error) {
	if len(data) < 128 {
		return eth.Log{}, errors.New("v2 swap: short data")
	}
	w := func(i int) *uint256.Int { return new(uint256.Int).SetBytes32(data[32*i : 32*i+32]) }
	n0, n1 := new(uint256.Int).Add(r0, w(0)), new(uint256.Int).Add(r1, w(1))
	if n0.Lt(w(2)) || n1.Lt(w(3)) {
		return eth.Log{}, errors.New("v2 swap: output above the reserve (other state)")
	}
	n0.Sub(n0, w(2))
	n1.Sub(n1, w(3))
	if n0.BitLen() > 112 || n1.BitLen() > 112 {
		return eth.Log{}, errors.New("v2 swap: reserve overflow")
	}
	b0, b1 := n0.Bytes32(), n1.Bytes32()
	return eth.Log{Address: pool, Topics: []string{clmm.TopicSyncClassic}, Data: append(b0[:], b1[:]...)}, nil
}

// onHint: evaluate one hint now, on clones of the book's pools.
func (dr *msDry) onHint(h msHint) {
	// -live, 2026-11-28 (33 of 67 would-sends refused "book behind the chain"): a hint that comes in the ~1 s
	// between "the chain has a new block" and "our book applied it" waits and is decided on the fresh state, instead
	// of being dropped. The user's tx is still pending, so the backrun is still valid then.
	if dr.live != nil && !h.parked && dr.tip.Load() > dr.head.Number {
		h.parked = true
		dr.stats.parked++
		if len(dr.parked) < 1024 {
			dr.parked = append(dr.parked, h)
		} else {
			dr.stats.parkedOld++
		}
		return
	}
	dr.stats.hints++
	kind, _ := classify(h.ev)
	if kind != "swap" {
		return
	}
	dr.stats.swapHints++
	use, hidden, other := msHintSwaps(h.ev)
	if len(use) == 0 {
		if hidden > 0 {
			dr.stats.hidden++
		} else if other > 0 {
			dr.stats.otherDex++
		}
		return
	}
	pairsHit := map[int]bool{}
	looked := false // an RPC lookup (discovery) ran for this hint: its decision time is not the hot path's
	for _, s := range use {
		pi, ok := dr.poolPair[s.pool]
		if !ok && dr.async {
			dr.lookupAsync(s.pool) // this hint goes on without it; the next hint on this pool finds it
			continue
		}
		if !ok {
			looked = looked || (dr.discover && !dr.noPair[s.pool] && len(dr.pools) < dr.maxPools)
			pi = dr.discoverPool(s.pool)
		}
		if pi >= 0 {
			pairsHit[pi] = true
		}
	}
	if len(pairsHit) == 0 {
		dr.stats.unwatched++
		return
	}
	rows, mismatch := dr.evaluate(h, use, pairsHit)
	if mismatch {
		dr.stats.v2Mismatch++
	}
	dr.stats.evaluated++
	if len(rows) == 0 {
		dr.stats.noGap++
	}
	dec := time.Since(h.recv)
	if looked {
		dr.stats.decideLookup = append(dr.stats.decideLookup, dec)
	} else {
		dr.stats.decide = append(dr.stats.decide, dec)
	}
	for _, r := range rows {
		r.decide = dec
		if r.send {
			dr.stats.wouldSend++
			dr.wouldNetUSD += r.netUSD
			if dr.recent = append(dr.recent, r); len(dr.recent) > msDashRecent {
				dr.recent = append(dr.recent[:0:0], dr.recent[len(dr.recent)-msDashRecent:]...)
			}
			if !dr.quiet {
				fmt.Printf("  WOULD SEND  hint %.12s head %d %-18s GROSS $%.2f gas $%.2f bid $%.2f NET $%.2f size $%.0f  %s -> %s  (decided in %v)\n",
					r.hash, r.head, r.pair, r.grossUSD, r.gasUSD, r.bidUSD, r.netUSD, r.sizeUSD, r.buy, r.sell, dec.Round(time.Microsecond))
			}
			if dr.live != nil {
				if why := dr.live.trySend(dr, r); why != "" && !dr.quiet {
					fmt.Printf("    not sent: %s\n", why)
				}
			}
		}
		dr.pending = append(dr.pending, r)
	}
	if len(rows) == 0 { // keep the landing check even with no gap: did someone else see one?
		s := use[0]
		for _, u := range use {
			if _, ok := dr.poolPair[u.pool]; ok {
				s = u
				break
			}
		}
		dr.pending = append(dr.pending, &msRow{recv: h.recv, hash: h.ev.Hash, head: dr.head.Number, kind: s.kind, pool: s.pool,
			pair: dr.pairs[dr.poolPair[s.pool]].name, pairIdx: dr.poolPair[s.pool], realUSD: -1, landTx: -1,
			matchTopic: s.topic, matchData: s.data, matchPool: s.pool, decide: dec, in: new(uint256.Int), profit: new(uint256.Int)})
	}
}

// evaluate: clone the hit pairs' pools, apply the hint's swaps as tx 0, replay -> the best gap per pair.
func (dr *msDry) evaluate(h msHint, use []hintSwap, pairsHit map[int]bool) ([]*msRow, bool) {
	return dr.evaluateOn(dr.newReplay(pairsHit), h, use)
}

// evaluateOn: the same on a given replay (its pools are changed: they end in the post-hint state). Tested.
func (dr *msDry) evaluateOn(rp *backrun.Replay, h msHint, use []hintSwap) ([]*msRow, bool) {
	by := map[string]*backrun.Pool{}
	for _, q := range rp.Pools {
		by[q.Addr] = q
	}
	var logs []eth.Log
	mismatch := false
	for i, s := range use {
		q := by[s.pool]
		if q == nil {
			continue // a pool of another pair we do not watch (multi-hop): its leg is not ours
		}
		l := eth.Log{Address: s.pool, Topics: []string{s.topic}, Data: s.data}
		if s.kind == "univ2" {
			if q.V2 == nil {
				continue
			}
			var err error
			if l, err = v2SwapToSync(s.pool, s.data, &q.V2.R0, &q.V2.R1); err != nil {
				mismatch = true
				continue
			}
		} else if q.CL == nil {
			continue
		}
		l.TxIndex, l.LogIndex, l.TxHash = 0, uint64(i), h.ev.Hash
		logs = append(logs, l)
	}
	opps, _ := rp.Block(dr.head.Number+1, logs)
	var pre map[int]*uint256.Int
	if len(opps) > 0 && dr.book != nil { // the gap the book had BEFORE the hint (fresh clones: the book is untouched)
		hit := map[int]bool{}
		for _, o := range opps {
			hit[o.Pair] = true
		}
		pre = msPreGap(dr.newReplay(hit))
	}
	for pi, t := range rp.Top { // the biggest gap any search found, even below --min-usd (is the search alive?)
		if py := dr.usd[strings.ToLower(dr.pairs[pi].y.a.String())]; t != nil && toF(t)*py > dr.stats.topHintUSD {
			dr.stats.topHintUSD, dr.stats.topHintPair = toF(t)*py, dr.pairs[pi].name
		}
	}
	best := map[int]*backrun.Opp{}
	for _, o := range opps {
		if b := best[o.Pair]; b == nil || o.Profit.Gt(b.Profit) {
			best[o.Pair] = o
		}
	}
	gasUSD := float64(dr.gas) * float64(dr.head.BaseFee) * dr.usd[dr.weth]
	var rows []*msRow
	for pi, o := range best {
		pa := dr.pairs[pi]
		py := dr.usd[strings.ToLower(pa.y.a.String())]
		g := toF(o.Profit) * py
		bid, net := msNet(g, gasUSD, dr.bidShare)
		s := use[0]
		for _, u := range use {
			if dr.poolPair[u.pool] == pi {
				s = u
				break
			}
		}
		var lag uint64
		if t := dr.tip.Load(); t > dr.head.Number {
			lag = t - dr.head.Number
		}
		rows = append(rows, &msRow{lag: lag, preProfit: pre[pi], recv: h.recv, hash: h.ev.Hash, head: dr.head.Number, kind: s.kind, pool: s.pool, pair: pa.name,
			buy: labelOf(dr.pools, o.Buy), sell: labelOf(dr.pools, o.Sell), in: o.In, profit: o.Profit, grossUSD: g, gasUSD: gasUSD,
			bidUSD: bid, netUSD: net, sizeUSD: toF(o.In) * py, send: net >= dr.minNet, pairIdx: pi, realUSD: -1, landTx: -1, opp: o,
			unverified: !dr.listed[pa.t0.a] || !dr.listed[pa.t1.a], matchTopic: s.topic, matchData: s.data, matchPool: s.pool})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].pairIdx < rows[j].pairIdx })
	return rows, mismatch
}

// msPreGap: per pair, the best 2-pool profit on these pools AS THEY ARE (no hint applied). Pure: tested.
func msPreGap(rp *backrun.Replay) map[int]*uint256.Int {
	leg := func(p *backrun.Pool, zeroForOne bool) backrun.Leg {
		if p.V2 != nil {
			return backrun.V2Leg(p.V2, zeroForOne)
		}
		return backrun.CLLeg(p.CL, zeroForOne)
	}
	out := map[int]*uint256.Int{}
	for _, b := range rp.Pools {
		for _, s := range rp.Pools {
			if b == s || b.Pair != s.Pair {
				continue
			}
			pr := rp.Pairs[b.Pair]
			if pr.Max == nil || pr.Max.IsZero() {
				continue
			}
			res := backrun.Best(leg(b, pr.YIs0), leg(s, !pr.YIs0), pr.Max)
			if cur := out[b.Pair]; cur == nil || res.Profit.Gt(cur) {
				out[b.Pair] = res.Profit
			}
		}
	}
	return out
}

// msNet: bid = share x (GROSS - gas), NET = GROSS - gas - bid (a gap below its gas: no bid, NET < 0). Pure: tested.
func msNet(grossUSD, gasUSD, share float64) (bid, net float64) {
	after := grossUSD - gasUSD
	if after <= 0 {
		return 0, after
	}
	bid = share * after
	return bid, after - bid
}

// newReplay: a Replay over clones of the pools of `only` (nil = every watched pair) at the book's head.
func (dr *msDry) newReplay(only map[int]bool) *backrun.Replay {
	rp := &backrun.Replay{}
	for _, pa := range dr.pairs {
		py := dr.usd[strings.ToLower(pa.y.a.String())]
		bp := &backrun.Pair{Name: pa.name, YIs0: pa.yIs0}
		if py > 0 {
			bp.Probe, bp.Max, bp.MinGross = units(5, py), units(dr.maxUSD, py), units(dr.minUSD, py)
		} else {
			bp.Max = new(uint256.Int) // no USD price: nothing searched
		}
		rp.Pairs = append(rp.Pairs, bp)
	}
	for _, p := range dr.pools {
		if only != nil && !only[p.pair] {
			continue
		}
		q := &backrun.Pool{Addr: p.addr, Label: p.label, Pair: p.pair}
		if p.v2 {
			q.V2 = dr.book.V2Snapshot(p.addr)
		} else {
			q.CL = dr.book.Snapshot(p.addr)
		}
		if q.V2 != nil || q.CL != nil {
			rp.Pools = append(rp.Pools, q)
		}
	}
	return rp
}

type msBlock struct {
	h     chain.Header
	rs    []eth.Receipt
	err   error
	seen  time.Time     // when the fetcher first saw the chain at this block (eth_blockNumber)
	fetch time.Duration // header + receipts
}

// drainParked: once the book is at the chain tip, decide the hints that waited for it (older than 10 s: dropped).
func (dr *msDry) drainParked() {
	if len(dr.parked) == 0 || dr.tip.Load() > dr.head.Number {
		return
	}
	ph := dr.parked
	dr.parked = nil
	for _, h := range ph {
		if time.Since(h.recv) > 10*time.Second {
			dr.stats.parkedOld++
			continue
		}
		dr.onHint(h)
	}
}

// msFetchBlocks: header + receipts of every block after `from`, in order, into out (its own goroutine: the main
// loop never waits on block RPC). A failed block is retried after a second (and reported as one failure).
func msFetchBlocks(ctx context.Context, rpc, lrpc *eth.Client, from uint64, out chan<- msBlock, tipSeen *atomic.Uint64, poll time.Duration) {
	next := from + 1
	seenAt := map[uint64]time.Time{}
	for ctx.Err() == nil {
		tip, err := rpc.BlockNumber(ctx)
		if err == nil && tip > tipSeen.Load() {
			tipSeen.Store(tip)
			for b := next; b <= tip; b++ {
				if _, ok := seenAt[b]; !ok {
					seenAt[b] = time.Now()
				}
			}
		}
		if err != nil || tip < next {
			select {
			case <-ctx.Done():
			case <-time.After(poll):
			}
			continue
		}
		for ; next <= tip && ctx.Err() == nil; next++ {
			t0 := time.Now()
			nh, err := chain.HeaderBy(ctx, rpc, "eth_getBlockByNumber", eth.Qty(next))
			var rs []eth.Receipt
			if err == nil {
				rs, err = lrpc.BlockReceipts(ctx, next)
			}
			if err == nil && len(rs) > 0 && len(rs[0].Logs) > 0 && rs[0].Logs[0].BlockHash != nh.Hash {
				err = fmt.Errorf("block %d: receipts of another block (reorg / lagging node)", next)
			}
			if err != nil {
				select {
				case out <- msBlock{err: err}:
				case <-ctx.Done():
				}
				time.Sleep(time.Second)
				break // retry `next` on the next round
			}
			select {
			case out <- msBlock{h: nh, rs: rs, seen: seenAt[next], fetch: time.Since(t0)}:
				delete(seenAt, next)
			case <-ctx.Done():
				return
			}
		}
	}
}

// applyBlock: one fetched block -> landing checks, the real block's replay, the book.
func (dr *msDry) applyBlock(ctx context.Context, nh chain.Header, rs []eth.Receipt) {
	m := nh.Number
	if m <= dr.head.Number {
		return
	}
	{
		if nh.Parent != dr.head.Hash {
			fmt.Printf("  reorg (or a gap) at %d\n", m)
			dr.book.Revert([]chain.Header{dr.head})
		}
		ours := map[string]bool{}
		addrs := dr.book.Pools()
		for _, a := range addrs {
			ours[a] = true
		}
		logs, err := poolLogs(rs, nh, ours)
		if err != nil {
			dr.stats.blockFails++
			return
		}
		if dr.selftest {
			for _, h := range msSelftestHints(rs, dr.poolPair) {
				dr.onHint(h) // decided on the pre-block state, like a hint before its block
			}
		}
		rp := dr.newReplay(nil) // pre-block clones: the real block's gaps, tx by tx
		if err := dr.book.ApplyLogs(ctx, nh, logs, addrs); err != nil {
			fmt.Printf("  block %d: book: %v\n", m, err)
		}
		opps, _ := rp.Block(nh.Number, logs)
		for _, q := range rp.Pools { // the replay's end state must be the book's (exactness)
			if q.V2 != nil {
				if v := dr.book.V2Snapshot(q.Addr); v != nil {
					if v.R0.Eq(&q.V2.R0) && v.R1.Eq(&q.V2.R1) {
						dr.stats.exact++
					} else {
						dr.stats.drift++
					}
				}
			} else if s := dr.book.Snapshot(q.Addr); s != nil {
				if dd := q.CL.Diff(s); len(dd) == 0 {
					dr.stats.exact++
				} else if dr.stats.drift++; dr.stats.drift <= 5 {
					fmt.Printf("  DRIFT block %d %s: %v\n", m, q.Label, dd[:min(3, len(dd))])
				}
			}
		}
		for pi, t := range rp.Top {
			if py := dr.usd[strings.ToLower(dr.pairs[pi].y.a.String())]; t != nil && toF(t)*py > dr.stats.topBlockUSD {
				dr.stats.topBlockUSD, dr.stats.topBlockPair = toF(t)*py, dr.pairs[pi].name
			}
		}
		real := map[[2]int64]*backrun.Opp{} // (tx index, pair) -> the biggest gap that tx opened
		for _, o := range opps {
			dr.stats.realGaps++
			if o.ClosedNext && o.ClosedBlock == o.Block {
				dr.stats.realNext++
			}
			k := [2]int64{int64(o.TxIndex), int64(o.Pair)}
			if b := real[k]; b == nil || o.Profit.Gt(b.Profit) {
				real[k] = o
			}
		}
		dr.head = nh
		dr.stats.blocks++
		dr.usd = m3Prices(dr.book, dr.pools, dr.pairs, dr.weth, dr.usdc)
		dr.land(nh, rs, real)
		if dr.live != nil {
			dr.live.onBlock(nh, rs)
		}
	}
}

// msSelftestHints: a fake hint (hash = tx hash, its V2 / V3 Swap logs on watched pools) for every tx whose watched
// pairs no earlier tx of the block touched and that only swaps on them (a Mint / Burn first would make the pre-block
// state wrong for it). Pure: tested.
func msSelftestHints(rs []eth.Receipt, poolPair map[string]int) []msHint {
	seen := map[int]bool{}
	var out []msHint
	for _, r := range rs {
		var ev msEvent
		ok := true
		touched := map[int]bool{}
		for _, l := range r.Logs {
			pi, watched := poolPair[l.Address]
			if !watched || len(l.Topics) == 0 {
				continue
			}
			touched[pi] = true
			ok = ok && !seen[pi]
			switch t := strings.ToLower(l.Topics[0]); t {
			case topicV2Swap, topicV3Swap:
				ev.Logs = append(ev.Logs, msLog{Address: l.Address, Topics: l.Topics, Data: "0x" + hex.EncodeToString(l.Data)})
			case clmm.TopicSyncClassic: // a V2 swap's own Sync: a hint carries the Swap only
			default:
				ok = false // Mint / Burn / other: not a pure swap
			}
		}
		if ok && len(ev.Logs) > 0 {
			ev.Hash = r.TxHash
			out = append(out, msHint{recv: time.Now(), ev: ev})
		}
		for pi := range touched {
			seen[pi] = true
		}
	}
	return out
}

// land: the landing check of every pending row against this block's receipts. Rows are finished when they land or
// when --land-blocks blocks passed.
func (dr *msDry) land(nh chain.Header, rs []eth.Receipt, real map[[2]int64]*backrun.Opp) {
	byIdx := make(map[uint64]*eth.Receipt, len(rs))
	for i := range rs {
		byIdx[rs[i].TxIndex] = &rs[i]
	}
	keep := dr.pending[:0]
	for _, r := range dr.pending {
		if idx, ok := msFindLog(rs, r.matchPool, r.matchTopic, r.matchData); ok {
			r.landed, r.landBlock, r.landTx = true, nh.Number, int64(idx)
			if rc := byIdx[idx]; rc != nil {
				r.landTxHash = rc.TxHash
			}
			if o := real[[2]int64{int64(idx), int64(r.pairIdx)}]; o != nil {
				r.realUSD = toF(o.Profit) * dr.usd[strings.ToLower(dr.pairs[r.pairIdx].y.a.String())]
			}
			if nx := byIdx[idx+1]; nx != nil {
				r.backTo, r.backFrom = nx.To, nx.From
				r.backrun = msTouches(nx, dr.pairPools(r.pairIdx))
				if nx.EffectiveGasPrice != nil && nx.EffectiveGasPrice.IsUint64() && nx.EffectiveGasPrice.Uint64() > nh.BaseFee {
					r.backPrioUSD = float64(nx.EffectiveGasPrice.Uint64()-nh.BaseFee) * float64(nx.GasUsed) * dr.usd[dr.weth]
				}
			}
			dr.finish(r)
			continue
		}
		if nh.Number >= r.head+dr.landBlocks {
			dr.finish(r)
			continue
		}
		keep = append(keep, r)
	}
	dr.pending = keep
}

func (dr *msDry) pairPools(pi int) map[string]bool {
	out := map[string]bool{}
	for _, p := range dr.pools {
		if p.pair == pi {
			out[p.addr] = true
		}
	}
	return out
}

// isV2: the pool is a Uniswap V2 / Sushi pair in our list.
func (dr *msDry) isV2(addr string) bool {
	for _, p := range dr.pools {
		if p.addr == addr {
			return p.v2
		}
	}
	return false
}

// msFindLog: the tx index of the first log with this pool + topic0 + data (the hint hash is NOT the tx hash).
func msFindLog(rs []eth.Receipt, pool, topic string, data []byte) (uint64, bool) {
	for _, r := range rs {
		for _, l := range r.Logs {
			if l.Address == pool && len(l.Topics) > 0 && strings.EqualFold(l.Topics[0], topic) && bytes.Equal(l.Data, data) {
				return r.TxIndex, true
			}
		}
	}
	return 0, false
}

// msTouches: the receipt has a swap / sync / mint / burn on one of these pools.
func msTouches(r *eth.Receipt, pools map[string]bool) bool {
	for _, l := range r.Logs {
		if !pools[l.Address] || len(l.Topics) == 0 {
			continue
		}
		switch strings.ToLower(l.Topics[0]) {
		case clmm.TopicSwap, clmm.TopicSyncClassic, topicV2Swap, clmm.TopicMint, clmm.TopicBurn:
			return true
		}
	}
	return false
}

var msCSVHeader = []string{"recv_utc", "hint_hash", "head_block", "kind", "pool", "pair", "unverified", "buy", "sell", "in_raw",
	"profit_raw", "gross_usd", "gas_usd", "bid_usd", "net_usd", "size_usd", "would_send", "decide_us", "landed", "land_block",
	"land_tx", "real_gross_usd", "backrun_next_tx", "backrun_to", "backrun_from", "backrun_prio_usd",
	"sent", "not_sent_why", "tx_hash", "bundle_hash", "send_err", "bid_wei", "min_profit_wei", "won", "won_gas_wei",
	"lag_blocks", "pre_profit_raw"}

func u256Str(v *uint256.Int) string {
	if v == nil {
		return ""
	}
	return v.Dec()
}

func bigStr(b *big.Int) string {
	if b == nil {
		return ""
	}
	return b.String()
}

func (dr *msDry) finish(r *msRow) {
	dr.done = append(dr.done, r)
	if dr.live != nil && r.sent {
		dr.live.afterFinish(r) // read-only diagnostics: simulate [user tx, our tx] once the user's tx is on-chain
	}
	if r.send && r.landed {
		dr.wantedLanded++
		if r.backrun {
			dr.wantedBack++
			if dr.wanted != nil {
				dr.wanted[strings.ToLower(r.backTo)]++
			}
		}
	}
	_ = dr.csv.Write([]string{r.recv.UTC().Format(time.RFC3339Nano), r.hash, fmt.Sprint(r.head), r.kind, r.pool, r.pair,
		fmt.Sprint(r.unverified), r.buy, r.sell, r.in.Dec(), r.profit.Dec(), fmt.Sprintf("%.4f", r.grossUSD),
		fmt.Sprintf("%.4f", r.gasUSD), fmt.Sprintf("%.4f", r.bidUSD), fmt.Sprintf("%.4f", r.netUSD), fmt.Sprintf("%.2f", r.sizeUSD),
		fmt.Sprint(r.send), fmt.Sprint(r.decide.Microseconds()), fmt.Sprint(r.landed), fmt.Sprint(r.landBlock), fmt.Sprint(r.landTx),
		fmt.Sprintf("%.4f", r.realUSD), fmt.Sprint(r.backrun), r.backTo, r.backFrom, fmt.Sprintf("%.4f", r.backPrioUSD),
		fmt.Sprint(r.sent), r.refused, r.txHash, r.bundleHash, r.sendErr, bigStr(r.bidWei), bigStr(r.minProfitWei), fmt.Sprint(r.won),
		bigStr(r.wonGasWei), fmt.Sprint(r.lag), u256Str(r.preProfit)})
	dr.csv.Flush()
}

func (dr *msDry) report(w io.Writer, el time.Duration, final bool) {
	title := "running"
	if final {
		title = "FINAL"
	}
	s := dr.stats
	fmt.Fprintf(w, "\n── mevshare-dry (%s, %v, OBSERVED unless marked) ──\n", title, el.Round(time.Second))
	if dr.live != nil {
		fmt.Fprintln(w, dr.live.report())
	}
	fmt.Fprintf(w, "hints %d · swap hints %d · V2/V3 amounts hidden %d · other DEX only %d · pool not watched %d · evaluated %d (no gap ≥ $%.2f: %d) · queue drops %d\n",
		s.hints, s.swapHints, s.hidden, s.otherDex, s.unwatched, s.evaluated, dr.minUSD, s.noGap, dr.drops.Load())
	fmt.Fprintf(w, "book: %d pools on %d pairs (discovered %d, lookups failed %d) · blocks %d (fails %d) · replay end state exact %d / %d · V2 hint off-state %d\n",
		len(dr.pools), len(dr.pairs), s.discoverOK, s.discoverFail, s.blocks, s.blockFails, s.exact, s.exact+s.drift, s.v2Mismatch)
	fmt.Fprintf(w, "real blocks (all txs on our pools, any sender): gaps ≥ $%.2f %d · closed by the next tx on the pair %d · biggest gap seen $%.4f (%s) · biggest after a hint $%.4f (%s)\n",
		dr.minUSD, s.realGaps, s.realNext, s.topBlockUSD, s.topBlockPair, s.topHintUSD, s.topHintPair)
	if len(s.catchUp) > 0 {
		cu := append([]time.Duration(nil), s.catchUp...)
		fd := append([]time.Duration(nil), s.fetchDur...)
		sort.Slice(cu, func(i, j int) bool { return cu[i] < cu[j] })
		sort.Slice(fd, func(i, j int) bool { return fd[i] < fd[j] })
		p := func(d []time.Duration, q float64) time.Duration {
			return d[int(q*float64(len(d)-1))].Round(time.Millisecond)
		}
		fmt.Fprintf(w, "block catch-up (new block seen -> book applied): p50 %v p90 %v max %v · fetch (header + receipts) p50 %v p90 %v · hints parked %d (too old %d)\n",
			p(cu, 0.5), p(cu, 0.9), p(cu, 1), p(fd, 0.5), p(fd, 0.9), s.parked, s.parkedOld)
	}
	var lags []float64
	for _, r := range append(append([]*msRow(nil), dr.done...), dr.pending...) {
		if !r.profit.IsZero() {
			lags = append(lags, float64(r.lag))
		}
	}
	if len(lags) > 0 || dr.throttles != nil {
		sort.Float64s(lags)
		th := int64(0)
		if dr.throttles != nil {
			th = dr.throttles.Load()
		}
		fmt.Fprintf(w, "book lag at decision (chain tip - book head, gap rows): p50 %.0f · max %.0f blocks (live sends only at 0) · RPC 429 waits %d\n",
			q(lags, 0.5), q(lags, 1), th)
	}
	for _, x := range []struct {
		name string
		d    []time.Duration
	}{{"known pools", s.decide}, {"after a pool lookup (RPC)", s.decideLookup}} {
		if len(x.d) == 0 {
			continue
		}
		d := append([]time.Duration(nil), x.d...)
		sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
		fmt.Fprintf(w, "decision time, %s (hint received -> decided, incl. queue): n %d p50 %v p90 %v max %v\n", x.name, len(d),
			d[len(d)/2].Round(time.Microsecond), d[len(d)*9/10].Round(time.Microsecond), d[len(d)-1].Round(time.Microsecond))
	}
	var gross, net, ratio []float64
	var sumG, sumN float64
	var landed, back, sendLanded, sendBack, gaps, sendWeth int
	var sumWeth float64
	rivals := map[string]int{}
	for _, r := range dr.done {
		if r.landed {
			landed++
			if r.backrun {
				back++
				rivals[r.backTo]++
			}
		}
		if r.profit.IsZero() {
			continue
		}
		gaps++
		gross = append(gross, r.grossUSD)
		sumG += r.grossUSD
		if r.landed && r.realUSD >= 0 && r.grossUSD > 0 {
			ratio = append(ratio, r.realUSD/r.grossUSD)
		}
		if !r.send {
			continue
		}
		net = append(net, r.netUSD)
		sumN += r.netUSD
		if r.pairIdx < len(dr.pairs) && strings.EqualFold(dr.pairs[r.pairIdx].y.a.String(), dr.weth) {
			sendWeth++ // -live sends only these (the bid is a WETH coinbase transfer)
			sumWeth += r.netUSD
		}
		if r.landed {
			sendLanded++
			if r.backrun {
				sendBack++
			}
		}
	}
	n := len(dr.done)
	if n == 0 {
		fmt.Fprintln(w, "finished rows: none yet")
		return
	}
	pc := func(a, b int) float64 { return 100 * float64(a) / math.Max(float64(b), 1) }
	fmt.Fprintf(w, "finished rows %d · landed %d (%.0f %%) · next tx touched the pair (a rival backrun) %d (%.0f %% of landed)\n",
		n, landed, pc(landed, n), back, pc(back, landed))
	sort.Float64s(gross)
	sort.Float64s(net)
	sort.Float64s(ratio)
	if gaps > 0 {
		fmt.Fprintf(w, "gaps after the hint (EXACT on the clone, USD ESTIMATED): %d · GROSS p50 $%.2f p90 $%.2f max $%.2f sum $%.2f\n",
			gaps, q(gross, 0.5), q(gross, 0.9), gross[len(gross)-1], sumG)
	}
	if len(net) > 0 {
		fmt.Fprintf(w, "WOULD SEND %d · NET (ESTIMATED, bid %.0f %%) p50 $%.2f p90 $%.2f sum $%.2f · landed %d · a rival took the next tx %d (%.0f %%)\n",
			len(net), 100*dr.bidShare, q(net, 0.5), q(net, 0.9), sumN, sendLanded, sendBack, pc(sendBack, sendLanded))
		day := 86400 / math.Max(el.Seconds(), 1)
		fmt.Fprintf(w, "per day (ESTIMATED, this window x %.1f): NET if we win every one $%.0f · at 10 %% $%.1f · 30 %% $%.1f\n",
			day, sumN*day, sumN*day*0.1, sumN*day*0.3)
		fmt.Fprintf(w, "  of which WETH-counted cycles (what -live sends): %d · NET sum $%.2f (run with -weth-first to count all pairs this way)\n",
			sendWeth, sumWeth)
	}
	if len(ratio) > 0 {
		fmt.Fprintf(w, "prediction check (every landed gap): real gap at the user's tx / our predicted GROSS: p10 %.2f p50 %.2f p90 %.2f (1.00 = exact; n %d)\n",
			q(ratio, 0.1), q(ratio, 0.5), q(ratio, 0.9), len(ratio))
	}
	type kv struct {
		k string
		n int
	}
	var top []kv
	for k, v := range rivals {
		top = append(top, kv{k, v})
	}
	sort.Slice(top, func(i, j int) bool { return top[i].n > top[j].n || (top[i].n == top[j].n && top[i].k < top[j].k) })
	for i, t := range top {
		if i == 5 {
			break
		}
		fmt.Fprintf(w, "  rival backrunner (tx.to) %s  %d (%.0f %% of backruns)\n", t.k, t.n, pc(t.n, back))
	}
	if len(top) > 0 && pc(top[0].n, back) > 50 {
		fmt.Fprintf(w, "  ⚠️ concentration: one backrunner = %.0f %% of the backruns we saw\n", pc(top[0].n, back))
	}
}
