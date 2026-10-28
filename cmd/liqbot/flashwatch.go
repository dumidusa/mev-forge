package main

import (
	"context"
	"encoding/csv"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/chainconf"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/multicall"
	"github.com/dumidu/mev-sim/internal/oracle"
	"github.com/dumidu/mev-sim/internal/protocols/aave"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
)

// flashwatch (R5, risk 1) measures the same-block race with live data:
// in WHICH Flashblock does each Chainlink price update land, and in which
// one does the winning liquidation land? Read-only.
//
//	pendingLogs     our logs (AnswerUpdated, Morpho Liquidate, Aave LiquidationCall) of each
//	                ~200 ms Flashblock as it is built: tx hash -> (piece, time seen)
//	newHeads        when the finished block reaches us
//	per block       eth_getLogs of the same topics (a worker, never blocking the stream)
//	                -> join on tx hash
//
// "piece" = burst number: the logs of one Flashblock arrive back to back, the next piece
// ~200 ms later. Equal = same Flashblock; it is not the Flashblock's index (ESTIMATED).
//
// It answers:
//   - lead: how much earlier the Flashblock stream shows a price update than the finished block
//   - for each liquidation after a price update of ITS feeds: same piece right after
//     (= pre-sent / validity tx), a later piece of the same block (= a reactive bot
//     had time), the next block, or later
func cmdFlashwatch(args []string) int {
	fs := flag.NewFlagSet("flashwatch", flag.ExitOnError)
	path := fs.String("config", "config/base.json", "chain config")
	dur := fs.Duration("duration", time.Hour, "how long to watch")
	outDir := fs.String("out-dir", "results/11-same-block", "CSV + report folder")
	fs.Parse(args)

	cfg, err := chainconf.Load(*path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	httpURL, err := cfg.RPCURL()
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	wsURL, err := cfg.WSURL()
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	logf := func(format string, a ...any) { fmt.Fprintln(os.Stderr, cfg.Redact(fmt.Sprintf(format, a...))) }
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM) // SIGTERM = docker stop: still write the report
	defer stop()
	if *dur > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *dur)
		defer cancel()
	}
	rpc := eth.NewClient(httpURL)
	rpc.MaxRetries = 3
	morphoAddr, pool, mc := strings.ToLower(cfg.Addr("morpho_blue")), strings.ToLower(cfg.Addr("aave_v3_pool")), cfg.Addr("multicall3")
	aaveOracle := cfg.Addr("aave_v3_oracle")

	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		logf("error: %v", err)
		return 1
	}
	stamp := time.Now().UTC().Format("20060102-1504")
	csvs := map[string]*csv.Writer{}
	for name, header := range map[string][]string{
		"updates":      {"block", "tx", "aggregator", "piece_burst", "txi", "lead_ms"},
		"liquidations": {"proto", "block", "tx", "piece_burst", "txi", "class", "update_piece_burst", "gap_txs", "delta_ms", "delay_blocks"},
	} {
		f, err := os.Create(filepath.Join(*outDir, fmt.Sprintf("flashwatch_%s_%s.csv", stamp, name)))
		if err != nil {
			logf("error: %v", err)
			return 1
		}
		defer f.Close()
		w := csv.NewWriter(f)
		w.Write(header)
		defer w.Flush()
		csvs[name] = w
	}

	// pendingLogs: only OUR logs (price updates + liquidations) from the newest Flashblock, one per message
	// (base/base rpc/pubsub.rs pending_logs_stream). "newFlashblocks" was dropped: it re-sends the whole
	// pending block with full txs in every piece (run 2026-10-20: heavy, and every reconnect re-counted a block).
	topics := [][]string{{oracle.TopicAnswerUpdated, morpho.TopicLiquidate, aave.TopicLiquidationCall}}
	plCh := make(chan chain.PendingLog, 4096)
	headCh := make(chan chain.Header, 256)
	pl := &chain.WSPendingLogs{URL: wsURL, Topics: topics, Out: plCh, Stale: 5 * time.Minute, Logf: logf} // a quiet minute is normal (only our logs): not a dead link
	ws := &chain.WSHeads{URL: wsURL, Out: headCh, Stale: 30 * time.Second, Logf: logf}
	go pl.Run(ctx)
	go ws.Run(ctx)

	// finished blocks are fetched by ONE worker, in order (lastUpd needs block order), so the stream
	// is never left unread while an RPC call is slow
	type blockRes struct {
		h     chain.Header
		logs  []eth.Log
		feeds map[int][]string // log position -> aggregators read by that liquidation
		err   error
	}
	procCh := make(chan chain.Header, 1024)
	resCh := make(chan blockRes, 64)
	feeds := &feedResolver{rpc: rpc, mc: mc, morpho: morphoAddr, aaveOracle: aaveOracle, cache: map[string][]string{}}
	go func() {
		for {
			var h chain.Header
			select {
			case h = <-procCh:
			case <-ctx.Done():
				return
			}
			c, cancel := context.WithTimeout(ctx, 10*time.Second)
			logs, err := rpc.GetLogs(c, eth.LogFilter{FromBlock: h.Number, ToBlock: h.Number, Topics: topics})
			cancel()
			r := blockRes{h: h, logs: logs, err: err, feeds: map[int][]string{}}
			sort.Slice(r.logs, func(i, j int) bool { return r.logs[i].LogIndex < r.logs[j].LogIndex })
			for i, l := range r.logs {
				t0 := strings.ToLower(l.Topics[0])
				switch {
				case t0 == morpho.TopicLiquidate && l.Address == morphoAddr:
					r.feeds[i] = feeds.of(ctx, l, "morpho")
				case t0 == aave.TopicLiquidationCall && l.Address == pool:
					r.feeds[i] = feeds.of(ctx, l, "aave")
				}
			}
			select {
			case resCh <- r:
			case <-ctx.Done():
				return
			}
		}
	}()

	st := newFlashState(morphoAddr, pool)
	var blocks, logFail int
	fmt.Printf("flashwatch: watching pendingLogs (price updates + liquidations) + heads for %s (Ctrl-C to stop)\n", *dur)
	statusT := time.NewTicker(time.Minute)
	defer statusT.Stop()
	started := time.Now()
loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case p := <-plCh:
			st.onLog(p)
		case h := <-headCh:
			st.headSeen[h.Number] = h.SeenAt
			hh := h
			time.AfterFunc(1500*time.Millisecond, func() { // logs settle
				select {
				case procCh <- hh:
				case <-ctx.Done():
				}
			})
		case r := <-resCh:
			blocks++
			if r.err != nil {
				logFail++
				logf("logs of block %d: %v", r.h.Number, r.err)
				continue
			}
			ups, liqs := st.onBlock(r.h, r.logs, r.feeds)
			for _, u := range ups {
				csvs["updates"].Write(u)
			}
			for _, x := range liqs {
				fmt.Printf("LIQ    %-6s block %d tx#%d: %s (seen in stream %v; update tx#%s, +%s txs, %s ms after it)  tx %s\n",
					x.proto, x.block, x.txi, x.class, x.inStream, orDash(x.updTxi), orDash(x.gap), orDash(x.dms), x.tx)
				csvs["liquidations"].Write(x.csv)
			}
			if blocks%100 == 0 {
				st.prune(r.h.Number)
			}
		case <-statusT.C:
			fmt.Printf("status blocks %d · stream logs %d (%.1f MB) · liquidations %v\n", blocks, st.plCount, float64(pl.Bytes.Load())/1e6, st.classes)
		}
	}
	for _, w := range csvs {
		w.Flush()
	}

	repPath := filepath.Join(*outDir, "flashwatch_"+stamp+"_report.txt")
	rf, ferr := os.Create(repPath)
	var w io.Writer = os.Stdout
	if ferr == nil {
		defer rf.Close()
		w = io.MultiWriter(os.Stdout, rf)
	}
	fmt.Fprintf(w, "\n== flashwatch summary (Base, %s UTC)\n", stamp)
	hours := max(time.Since(started).Hours(), 1e-9)
	fmt.Fprintf(w, "%-40s %d blocks (%d without logs: RPC failed), %d stream logs, %.1f MB in (%.1f MB/h), dropped %d; ws reconnects heads %d, stream %d (OBSERVED)\n",
		"watched", blocks, logFail, st.plCount, float64(pl.Bytes.Load())/1e6, float64(pl.Bytes.Load())/1e6/hours, pl.Dropped.Load(), ws.Reconnects.Load(), pl.Reconnects.Load())
	if st.plCount == 0 {
		e, _ := pl.Err.Load().(string)
		fmt.Fprintf(w, "FAIL  no pending log received: does this provider support eth_subscribe(\"pendingLogs\")? last error: %s\n", e)
	}
	if st.covTx > 0 {
		fmt.Fprintf(w, "%-40s %d / %d price-update + liquidation logs of finished blocks were seen in the stream first (%.1f%%)\n",
			"stream coverage", st.covSeen, st.covTx, 100*float64(st.covSeen)/float64(st.covTx))
	}
	if len(st.leads) > 0 {
		p50, p95, mx := pct(st.leads)
		fmt.Fprintf(w, "%-40s p50 %s  p95 %s  max %s over %d updates (OBSERVED)\n", "price update: stream -> finished block lead", ms(p50), ms(p95), ms(mx), len(st.leads))
	}
	var keys []string
	n := 0
	for k, v := range st.classes {
		keys = append(keys, k)
		n += v
	}
	sort.Strings(keys)
	fmt.Fprintf(w, "liquidations %d (OBSERVED):\n", n)
	for _, k := range keys {
		fmt.Fprintf(w, "   %-28s %4d  (%.0f%%)\n", k, st.classes[k], 100*float64(st.classes[k])/float64(max(n, 1)))
	}
	if len(st.deltaMs) > 0 {
		p50, p95, mx := pct(st.deltaMs)
		fmt.Fprintf(w, "%-40s p50 %s  p95 %s  max %s (time a reactive bot had)\n", "LATER-PIECE: update seen -> liq seen", ms(p50), ms(p95), ms(mx))
	}
	if gaps := st.gaps; len(gaps) > 0 {
		sort.Ints(gaps)
		fmt.Fprintf(w, "%-40s median %d, p10 %d, p90 %d\n", "same block: txs between update and liq", gaps[len(gaps)/2], gaps[len(gaps)/10], gaps[len(gaps)*9/10])
	}
	fmt.Fprintf(w, "\nREAD: SAME-PIECE-NEXT-TX = the winner was waiting (pre-sent / validity tx) -> only a validity tx competes;\n")
	fmt.Fprintf(w, "      LATER-PIECE = a Flashblocks-reactive bot had the time shown above; NEXT/LATER-BLOCK = block-level detection competes.\n")
	if ferr == nil {
		fmt.Printf("saved     %s (+ CSVs)\n", repPath)
	}
	return 0
}

// upd is one Chainlink price update as the stream and the block showed it.
type upd struct {
	block uint64
	txi   uint64
	fb    int // Flashblock index, -1 = not seen in the stream
	seen  time.Time
}

type flashClass struct {
	class     string
	sameBlock bool          // update and liquidation in the same block, both pieces known
	gap       int           // txs between them (same block)
	dPiece    int           // liquidation piece - update piece
	dTime     time.Duration // stream time between them (dPiece > 0)
	delay     uint64        // blocks after the update (different block)
}

// classifyFlash places one liquidation relative to the latest earlier
// price update of its own feeds (best; nil = none seen).
func classifyFlash(block, txi uint64, piece int, seen time.Time, feedsKnown bool, best *upd) flashClass {
	switch {
	case !feedsKnown:
		return flashClass{class: "FEEDS-UNKNOWN"}
	case best == nil:
		return flashClass{class: "NO-RECENT-UPDATE"} // interest / position change, or the update was before we started
	case best.block < block:
		c := flashClass{class: "NEXT-BLOCK", delay: block - best.block}
		if c.delay > 1 {
			c.class = "LATER-BLOCK"
		}
		return c
	case piece < 0 || best.fb < 0:
		return flashClass{class: "SAME-BLOCK (piece unknown)"}
	}
	c := flashClass{sameBlock: true, gap: int(txi - best.txi), dPiece: piece - best.fb}
	switch {
	case c.dPiece == 0 && c.gap <= 3:
		c.class = "SAME-PIECE-NEXT-TX"
	case c.dPiece == 0:
		c.class = "SAME-PIECE"
	default:
		c.class = fmt.Sprintf("LATER-PIECE(+%d)", c.dPiece)
		c.dTime = seen.Sub(best.seen)
	}
	return c
}

// flashState joins the pendingLogs stream (when each tx was first seen, in which burst) with the
// finished blocks' logs, and classifies every liquidation. No I/O: the main loop feeds it.
type flashState struct {
	morphoAddr, pool string
	pos              map[string]fbPos // tx hash -> where/when the stream showed it first
	headSeen         map[uint64]time.Time
	lastUpd          map[string]upd // aggregator -> its latest update
	burst            int
	lastMsg          time.Time
	plCount          int
	covTx, covSeen   int
	leads            []time.Duration
	classes          map[string]int
	gaps, deltaFb    []int
	deltaMs          []time.Duration
}

type fbPos struct {
	piece int // burst number: logs of one Flashblock arrive back to back; a new piece >= ~200 ms later
	seen  time.Time
}

// burstGap: pieces are ~200 ms apart, logs of one piece arrive < 1 ms apart (ASSUMED).
const burstGap = 60 * time.Millisecond

type liqRow struct {
	proto, class, tx, gap, dms, updTxi string
	block, txi                         uint64
	inStream                           bool
	csv                                []string
}

func newFlashState(morphoAddr, pool string) *flashState {
	return &flashState{morphoAddr: morphoAddr, pool: pool, pos: map[string]fbPos{}, headSeen: map[uint64]time.Time{},
		lastUpd: map[string]upd{}, classes: map[string]int{}}
}

func (s *flashState) onLog(p chain.PendingLog) {
	s.plCount++
	if p.SeenAt.Sub(s.lastMsg) > burstGap {
		s.burst++
	}
	s.lastMsg = p.SeenAt
	if _, ok := s.pos[p.Log.TxHash]; !ok {
		s.pos[p.Log.TxHash] = fbPos{s.burst, p.SeenAt}
	}
}

// onBlock handles one finished block's logs (sorted by log index); feeds[i] = aggregators of the
// liquidation at logs[i]. Returns the CSV rows of the price updates and the liquidations.
func (s *flashState) onBlock(h chain.Header, logs []eth.Log, feeds map[int][]string) (ups [][]string, liqs []liqRow) {
	for i, l := range logs {
		if len(l.Topics) == 0 {
			continue
		}
		t0 := strings.ToLower(l.Topics[0])
		p, inStream := s.pos[l.TxHash]
		isLiq := (t0 == morpho.TopicLiquidate && l.Address == s.morphoAddr) || (t0 == aave.TopicLiquidationCall && l.Address == s.pool)
		if t0 != oracle.TopicAnswerUpdated && !isLiq {
			continue
		}
		s.covTx++
		if inStream {
			s.covSeen++
		}
		if t0 == oracle.TopicAnswerUpdated {
			u := upd{block: h.Number, txi: l.TxIndex, fb: -1}
			lead := ""
			if inStream {
				u.fb, u.seen = p.piece, p.seen
				if hs, ok := s.headSeen[h.Number]; ok {
					s.leads = append(s.leads, hs.Sub(p.seen))
					lead = fmt.Sprint(hs.Sub(p.seen).Milliseconds())
				}
			}
			s.lastUpd[l.Address] = u
			ups = append(ups, []string{fmt.Sprint(h.Number), l.TxHash, l.Address, fmt.Sprint(u.fb), fmt.Sprint(l.TxIndex), lead})
			continue
		}
		proto := "morpho"
		if t0 == aave.TopicLiquidationCall {
			proto = "aave"
		}
		aggs := feeds[i]
		var best *upd // the latest update of this liquidation's feeds, before it
		for _, a := range aggs {
			if u, ok := s.lastUpd[a]; ok && (u.block < h.Number || u.txi < l.TxIndex) && (best == nil || u.block > best.block || (u.block == best.block && u.txi > best.txi)) {
				uu := u
				best = &uu
			}
		}
		fbL := -1
		if inStream {
			fbL = p.piece
		}
		c := classifyFlash(h.Number, l.TxIndex, fbL, p.seen, len(aggs) > 0, best)
		x := liqRow{proto: proto, class: c.class, tx: l.TxHash, block: h.Number, txi: l.TxIndex, inStream: inStream, updTxi: bestTxi(best)}
		dfb, delay := "", ""
		if c.sameBlock {
			x.gap, dfb = fmt.Sprint(c.gap), fmt.Sprint(best.fb)
			s.gaps, s.deltaFb = append(s.gaps, c.gap), append(s.deltaFb, c.dPiece)
		}
		if c.dPiece > 0 {
			s.deltaMs = append(s.deltaMs, c.dTime)
			x.dms = fmt.Sprint(c.dTime.Milliseconds())
		}
		if c.delay > 0 {
			delay = fmt.Sprint(c.delay)
		}
		key := c.class
		if strings.HasPrefix(key, "LATER-PIECE") {
			key = "LATER-PIECE"
		}
		s.classes[key]++
		x.csv = []string{proto, fmt.Sprint(h.Number), l.TxHash, fmt.Sprint(fbL), fmt.Sprint(l.TxIndex), c.class, dfb, x.gap, x.dms, delay}
		liqs = append(liqs, x)
	}
	return ups, liqs
}

// prune keeps ~20 min of history.
func (s *flashState) prune(tip uint64) {
	for k, p := range s.pos {
		if time.Since(p.seen) > 20*time.Minute {
			delete(s.pos, k)
		}
	}
	for n := range s.headSeen {
		if n+600 < tip {
			delete(s.headSeen, n)
		}
	}
}

func bestTxi(u *upd) string {
	if u == nil {
		return ""
	}
	return fmt.Sprint(u.txi)
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// feedResolver maps a liquidation to the Chainlink aggregators its price
// reads (Morpho: market -> oracle -> 4 feed getters -> proxy.aggregator();
// Aave: AaveOracle.getSourceOfAsset(collateral, debt) -> aggregator()).
// Cached; only runs when a liquidation happens.
type feedResolver struct {
	rpc        *eth.Client
	mc         string
	morpho     string
	aaveOracle string
	cache      map[string][]string
}

// selector of getSourceOfAsset(address), checked with pycryptodome: 0x92bf2be0.
var selGetSourceOfAsset = []byte{0x92, 0xbf, 0x2b, 0xe0}

func (r *feedResolver) call(ctx context.Context, calls []multicall.Call) []multicall.Result {
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	res, err := multicall.Do(c, r.rpc, r.mc, calls, "latest")
	if err != nil {
		return make([]multicall.Result, len(calls))
	}
	return res
}

func (r *feedResolver) aggregators(ctx context.Context, proxies []oracle.Addr) []string {
	var calls []multicall.Call
	for _, p := range proxies {
		calls = append(calls, multicall.Call{Target: p.String(), Data: oracle.SelAggregator})
	}
	var out []string
	for i, res := range r.call(ctx, calls) {
		if a, err := oracle.AddrWord(res.Data); res.OK && err == nil && !a.IsZero() {
			out = append(out, a.String())
		} else if !proxies[i].IsZero() {
			out = append(out, proxies[i].String()) // not a proxy: the feed itself emits AnswerUpdated
		}
	}
	return out
}

func (r *feedResolver) of(ctx context.Context, l eth.Log, proto string) []string {
	var key string
	var proxies []oracle.Addr
	if proto == "morpho" {
		if len(l.Topics) < 2 {
			return nil
		}
		key = "m" + l.Topics[1]
		if v, ok := r.cache[key]; ok {
			return v
		}
		w := topicWord(l.Topics[1])
		var id morpho.ID
		copy(id[:], w[:])
		res := r.call(ctx, []multicall.Call{{Target: r.morpho, Data: morpho.ParamsCall(id)}})
		p, err := morpho.ParseParams(res[0].Data)
		if !res[0].OK || err != nil {
			r.cache[key] = nil
			return nil
		}
		o := oracle.Addr(p.Oracle).String()
		getters := [][]byte{oracle.SelBaseFeed1, oracle.SelBaseFeed2, oracle.SelQuoteFeed1, oracle.SelQuoteFeed2}
		var calls []multicall.Call
		for _, g := range getters {
			calls = append(calls, multicall.Call{Target: o, Data: g})
		}
		for _, res := range r.call(ctx, calls) {
			if a, err := oracle.AddrWord(res.Data); res.OK && err == nil && !a.IsZero() {
				proxies = append(proxies, a)
			}
		}
	} else {
		if len(l.Topics) < 3 {
			return nil
		}
		key = "a" + l.Topics[1] + l.Topics[2]
		if v, ok := r.cache[key]; ok {
			return v
		}
		var calls []multicall.Call
		for _, t := range l.Topics[1:3] { // collateral asset, debt asset
			w := topicWord(t)
			calls = append(calls, multicall.Call{Target: r.aaveOracle, Data: append(append([]byte{}, selGetSourceOfAsset...), w[:]...)})
		}
		for _, res := range r.call(ctx, calls) {
			if a, err := oracle.AddrWord(res.Data); res.OK && err == nil && !a.IsZero() {
				proxies = append(proxies, a)
			}
		}
	}
	out := r.aggregators(ctx, proxies)
	for i := range out {
		out[i] = strings.ToLower(out[i])
	}
	r.cache[key] = out
	return out
}
