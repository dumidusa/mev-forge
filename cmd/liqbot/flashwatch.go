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
//	newFlashblocks  every ~200 ms piece of the block: tx hash -> (block, piece, time seen)
//	newHeads        when the finished block reaches us
//	per block       eth_getLogs (AnswerUpdated, Morpho Liquidate, Aave LiquidationCall)
//	                -> join on tx hash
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
	coverEvery := fs.Int("cover-every", 10, "every N blocks, check that every tx of the block was seen in the stream")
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
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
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
		"updates":      {"block", "tx", "aggregator", "flashblock", "txi", "lead_ms"},
		"liquidations": {"proto", "block", "tx", "flashblock", "txi", "class", "update_flashblock", "gap_txs", "delta_ms", "delay_blocks"},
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

	fbCh := make(chan chain.Flashblock, 512)
	headCh := make(chan chain.Header, 256)
	fw := &chain.WSFlashblocks{URL: wsURL, Out: fbCh, Stale: 10 * time.Second, Logf: logf}
	ws := &chain.WSHeads{URL: wsURL, Out: headCh, Stale: 30 * time.Second, Logf: logf}
	go fw.Run(ctx)
	go ws.Run(ctx)

	type fbPos struct {
		block uint64
		index int
		seen  time.Time
	}
	pos := map[string]fbPos{}      // tx hash -> where/when the stream showed it
	payload := map[string]uint64{} // payload_id -> block number (from index 0)
	headSeen := map[uint64]time.Time{}
	lastUpd := map[string]upd{} // aggregator -> its latest update
	feeds := &feedResolver{rpc: rpc, mc: mc, morpho: morphoAddr, aaveOracle: aaveOracle, cache: map[string][]string{}}
	procCh := make(chan chain.Header, 256)
	var fbCount, fbTx, blocks, covBlocks, covTx, covSeen int
	var leads []time.Duration
	classes := map[string]int{}
	var gaps, deltaFb []int
	var deltaMs []time.Duration

	fmt.Printf("flashwatch: watching Flashblocks + heads for %s (Ctrl-C to stop)\n", *dur)
	statusT := time.NewTicker(time.Minute)
	defer statusT.Stop()
loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case f := <-fbCh:
			fbCount++
			if f.Index == 0 && f.Block != 0 {
				payload[f.PayloadID] = f.Block
			}
			b := f.Block
			if b == 0 {
				b = payload[f.PayloadID]
			}
			for _, h := range f.TxHashes {
				fbTx++
				if _, ok := pos[h]; !ok {
					pos[h] = fbPos{b, f.Index, f.SeenAt}
				}
			}
		case h := <-headCh:
			headSeen[h.Number] = h.SeenAt
			hh := h
			time.AfterFunc(1500*time.Millisecond, func() { // logs + last pieces settle
				select {
				case procCh <- hh:
				case <-ctx.Done():
				}
			})
		case h := <-procCh:
			blocks++
			c, cancel := context.WithTimeout(ctx, 10*time.Second)
			logs, err := rpc.GetLogs(c, eth.LogFilter{FromBlock: h.Number, ToBlock: h.Number,
				Topics: [][]string{{oracle.TopicAnswerUpdated, morpho.TopicLiquidate, aave.TopicLiquidationCall}}})
			cancel()
			if err != nil {
				logf("logs of block %d: %v", h.Number, err)
				continue
			}
			sort.Slice(logs, func(i, j int) bool { return logs[i].LogIndex < logs[j].LogIndex })
			for _, l := range logs {
				t0 := strings.ToLower(l.Topics[0])
				p, inStream := pos[strings.ToLower(l.TxHash)]
				switch {
				case t0 == oracle.TopicAnswerUpdated:
					u := upd{block: h.Number, txi: l.TxIndex, fb: -1}
					lead := ""
					if inStream {
						u.fb, u.seen = p.index, p.seen
						if hs, ok := headSeen[h.Number]; ok {
							leads = append(leads, hs.Sub(p.seen))
							lead = fmt.Sprint(hs.Sub(p.seen).Milliseconds())
						}
					}
					lastUpd[l.Address] = u
					csvs["updates"].Write([]string{fmt.Sprint(h.Number), l.TxHash, l.Address, fmt.Sprint(u.fb), fmt.Sprint(l.TxIndex), lead})
				case (t0 == morpho.TopicLiquidate && l.Address == morphoAddr) || (t0 == aave.TopicLiquidationCall && l.Address == pool):
					proto := "morpho"
					if t0 == aave.TopicLiquidationCall {
						proto = "aave"
					}
					aggs := feeds.of(ctx, l, proto)
					// the latest update of this liquidation's feeds, before it
					var best *upd
					for _, a := range aggs {
						if u, ok := lastUpd[a]; ok && (u.block < h.Number || u.txi < l.TxIndex) && (best == nil || u.block > best.block || (u.block == best.block && u.txi > best.txi)) {
							uu := u
							best = &uu
						}
					}
					fbL := -1
					if inStream {
						fbL = p.index
					}
					c := classifyFlash(h.Number, l.TxIndex, fbL, p.seen, len(aggs) > 0, best)
					cls, gap, dfb, dms, delay := c.class, "", "", "", ""
					if c.sameBlock {
						gap, dfb = fmt.Sprint(c.gap), fmt.Sprint(best.fb)
						gaps, deltaFb = append(gaps, c.gap), append(deltaFb, c.dPiece)
					}
					if c.dPiece > 0 {
						deltaMs = append(deltaMs, c.dTime)
						dms = fmt.Sprint(c.dTime.Milliseconds())
					}
					if c.delay > 0 {
						delay = fmt.Sprint(c.delay)
					}
					key := cls
					if strings.HasPrefix(cls, "LATER-PIECE") {
						key = "LATER-PIECE"
					}
					classes[key]++
					fmt.Printf("LIQ    %-6s block %d piece %d tx#%d: %s (update piece %s, +%s txs, %s ms after it)  tx %s\n",
						proto, h.Number, fbL, l.TxIndex, cls, orDash(dfb), orDash(gap), orDash(dms), l.TxHash)
					csvs["liquidations"].Write([]string{proto, fmt.Sprint(h.Number), l.TxHash, fmt.Sprint(fbL), fmt.Sprint(l.TxIndex), cls, dfb, gap, dms, delay})
				}
			}
			if *coverEvery > 0 && blocks%*coverEvery == 0 { // prove the stream saw every tx of the block
				var blk struct {
					Transactions []string `json:"transactions"`
				}
				c, cancel := context.WithTimeout(ctx, 10*time.Second)
				if err := rpc.Call(c, "eth_getBlockByHash", []any{h.Hash, false}, &blk); err == nil {
					covBlocks++
					for _, t := range blk.Transactions {
						covTx++
						if _, ok := pos[strings.ToLower(t)]; ok {
							covSeen++
						}
					}
				}
				cancel()
			}
			if h.Number > 600 { // keep ~20 min of history
				for k, p := range pos {
					if p.block != 0 && p.block+600 < h.Number {
						delete(pos, k)
					}
				}
				for n := range headSeen {
					if n+600 < h.Number {
						delete(headSeen, n)
					}
				}
			}
		case <-statusT.C:
			fmt.Printf("status blocks %d · flashblocks %d (%d txs) · liquidations %v\n", blocks, fbCount, fbTx, classes)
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
	fmt.Fprintf(w, "%-40s %d blocks, %d flashblocks, %d txs in the stream; ws reconnects heads %d, flashblocks %d (OBSERVED)\n",
		"watched", blocks, fbCount, fbTx, ws.Reconnects.Load(), fw.Reconnects.Load())
	if fbCount == 0 {
		e, _ := fw.Err.Load().(string)
		fmt.Fprintf(w, "FAIL  no Flashblock received: does this provider support eth_subscribe(\"newFlashblocks\")? last error: %s\n", e)
	}
	if covTx > 0 {
		fmt.Fprintf(w, "%-40s %d / %d txs of %d checked blocks were in the stream (%.1f%%; proves the tx-hash join)\n",
			"stream coverage", covSeen, covTx, covBlocks, 100*float64(covSeen)/float64(covTx))
	}
	if len(leads) > 0 {
		p50, p95, mx := pct(leads)
		fmt.Fprintf(w, "%-40s p50 %s  p95 %s  max %s over %d updates (OBSERVED)\n", "price update: stream -> finished block lead", ms(p50), ms(p95), ms(mx), len(leads))
	}
	var keys []string
	n := 0
	for k, v := range classes {
		keys = append(keys, k)
		n += v
	}
	sort.Strings(keys)
	fmt.Fprintf(w, "liquidations %d (OBSERVED):\n", n)
	for _, k := range keys {
		fmt.Fprintf(w, "   %-28s %4d  (%.0f%%)\n", k, classes[k], 100*float64(classes[k])/float64(max(n, 1)))
	}
	if len(deltaMs) > 0 {
		p50, p95, mx := pct(deltaMs)
		fmt.Fprintf(w, "%-40s p50 %s  p95 %s  max %s (time a reactive bot had)\n", "LATER-PIECE: update seen -> liq seen", ms(p50), ms(p95), ms(mx))
	}
	if len(gaps) > 0 {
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
