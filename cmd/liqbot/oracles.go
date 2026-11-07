package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"math/big"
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
	"github.com/dumidu/mev-sim/internal/hypersync"
	"github.com/dumidu/mev-sim/internal/morphosync"
	"github.com/dumidu/mev-sim/internal/multicall"
	"github.com/dumidu/mev-sim/internal/oracle"
	"github.com/dumidu/mev-sim/internal/oraclesync"
	"github.com/dumidu/mev-sim/internal/protocols/aave"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/holiman/uint256"
)

// oracles (W2.1) keeps the price of every Morpho market with debt (and
// every Aave V3 asset) in memory, exact, block by block. Read-only.
//
//  1. markets   Morpho markets from the discovery cache; keep those with debt at block T
//  2. load      per oracle: price() + ChainlinkOracleV2 getters -> feeds, vaults;
//     computed price must equal price() at T (else: poll price() each block)
//  3. follow    per block: AnswerUpdated logs of the feeds' aggregators (no RPC per feed)
//     + ONE multicall (vault rates, custom oracles, Aave prices) in parallel
//  4. prove     every --drift: price() of EVERY oracle at the tip == ours
func cmdOracles(args []string) int {
	fs := flag.NewFlagSet("oracles", flag.ExitOnError)
	path := fs.String("config", "config/base.json", "chain config")
	dur := fs.Duration("duration", 30*time.Minute, "how long to follow live (0 = until Ctrl-C)")
	driftEvery := fs.Duration("drift", time.Minute, "how often to compare every price with price() on chain")
	useAave := fs.Bool("aave", true, "also follow Aave V3 asset prices (polled getAssetsPrices)")
	batch := fs.Int("batch", 200, "view calls per multicall (price() of custom oracles can be heavy)")
	top := fs.Int("top", 15, "markets shown in the table (by debt)")
	quiet := fs.Bool("quiet", false, "do not print every feed update")
	cachePath := fs.String("cache", "", "Morpho discovery cache (default data/morpho_<chain>_discovery.json)")
	fs.Parse(args)

	cfg, err := chainconf.Load(*path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	if *cachePath == "" {
		*cachePath = filepath.Join("data", "morpho_"+cfg.Chain+"_discovery.json")
	}
	need := []string{"multicall3", "morpho_blue"}
	if *useAave {
		need = append(need, "aave_v3_pool", "aave_v3_oracle")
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
	logf := func(format string, a ...any) { fmt.Fprintln(os.Stderr, cfg.Redact(fmt.Sprintf(format, a...))) }
	fail := func(what string, err error) int { logf("error: %s: %v", what, err); return 1 }

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM) // SIGTERM = docker stop: still write the report
	defer stop()
	// same two-client split as `positions`: a 429 pause on bulk reads must
	// never hold up the per-block reads
	rpc := eth.NewClient(httpURL)
	rpc.MaxRetries = 3
	hot := eth.NewClient(httpURL)
	hot.MaxRetries, hot.MaxThrottleRetries = 3, 20
	hot.BaseThrottleWait, hot.MaxThrottleWait = 100*time.Millisecond, time.Second
	morphoAddr, mc := cfg.Addr("morpho_blue"), cfg.Addr("multicall3")

	// ---- 1. markets with debt at block T
	head, err := chain.HeaderBy(ctx, rpc, "eth_getBlockByNumber", "latest")
	if err != nil {
		return fail("rpc head", err)
	}
	hsH, _, err := hsHeight(ctx, cfg.HyperSync.URL, token)
	if err != nil {
		return fail("hypersync height", err)
	}
	snapN := min(head.Number, hsH) - 2
	hs := hypersync.New(cfg.HyperSync.URL, token)
	t0 := time.Now()
	disc, _, err := discover(ctx, cfg.ChainID, rpc, hs, morphoAddr, *cachePath, snapN, logf)
	if err != nil {
		return fail("discover morpho", err)
	}
	// the cache scan may have taken a while: read state at a fresh block
	if head, err = chain.HeaderBy(ctx, rpc, "eth_getBlockByNumber", "latest"); err != nil {
		return fail("rpc head", err)
	}
	snap, err := chain.HeaderBy(ctx, rpc, "eth_getBlockByNumber", eth.Qty(head.Number-2))
	if err != nil {
		return fail("snapshot header", err)
	}
	ms0 := &morphosync.Syncer{S: morpho.NewState(), RPC: rpc, Morpho: morphoAddr, Multicall: mc, Batch: *batch, Parallel: 4}
	if err := ms0.Snapshot(ctx, disc.CreateLogs, nil, snap.Hash, nil); err != nil {
		return fail("market totals", err)
	}
	var refs []oraclesync.MarketRef
	for id, m := range ms0.S.Markets {
		if !m.TotalBorrowAssets.IsZero() {
			o := oracle.Addr(m.Params.Oracle)
			refs = append(refs, oraclesync.MarketRef{ID: id, Oracle: o})
		}
	}
	fmt.Printf("markets   morpho %d markets, %d with debt at block %d  [%s, EXACT]\n",
		len(ms0.S.Markets), len(refs), snap.Number, time.Since(t0).Round(time.Second))

	// ---- 2. load oracles (+ Aave reserves) at T
	y := &oraclesync.Syncer{S: oracle.NewState(), RPC: rpc, Hot: hot, Multicall: mc, Batch: *batch, Parallel: 4, Logf: logf}
	if *useAave {
		r, err := multicall.Do(ctx, rpc, mc, []multicall.Call{{Target: cfg.Addr("aave_v3_pool"), Data: aave.SelectorGetReservesList}},
			map[string]any{"blockHash": snap.Hash})
		if err != nil || !r[0].OK {
			return fail("aave getReservesList", fmt.Errorf("%v (ok=%v)", err, err == nil && r[0].OK))
		}
		if y.AaveAssets, err = parseAddrArray(r[0].Data); err != nil {
			return fail("aave getReservesList", err)
		}
		y.AaveOracle = cfg.Addr("aave_v3_oracle")
	}
	t1 := time.Now()
	rep, err := y.Load(ctx, refs, snap.Hash)
	if err != nil {
		return fail("load oracles", err)
	}
	fmt.Printf("oracles   %d oracles: %d ChainlinkV2 formula (%d with an ERC-4626 vault), %d polled price(), %d revert now  [%s, EXACT at block %d]\n",
		rep.Oracles, rep.ChainlinkV2, rep.WithVault, rep.Polled, rep.Reverting, time.Since(t1).Round(time.Second), snap.Number)
	fmt.Printf("feeds     %d feeds: %d event (AnswerUpdated, no RPC), %d polled latestRoundData()\n",
		rep.EventFeeds+rep.PolledFeeds, rep.EventFeeds, rep.PolledFeeds)
	fmt.Printf("check     computed price == price() on chain for %d / %d formula oracles  [EXACT at block %d]\n",
		rep.ChainlinkV2, rep.ChainlinkV2+rep.NotFormula, snap.Number)
	for _, n := range rep.Notes {
		fmt.Printf("note      %s\n", n)
	}
	if *useAave {
		fmt.Printf("aave      %d asset prices (polled getAssetsPrices, unit %s)\n", len(y.S.Aave), y.AaveUnit.Dec())
	}
	fmt.Printf("per block %d calls in one multicall, in parallel with eth_getLogs of %d aggregators\n",
		y.PollSize(), len(y.S.ByAgg))

	// token names + decimals, for the table and the update lines
	meta, err := readTokens(ctx, y, ms0.S, refs, snap.Hash)
	if err != nil {
		return fail("token metadata", err)
	}
	printMarketTable(ms0.S, y, refs, meta, *top)

	// ---- 3. follow live
	if *dur > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *dur)
		defer cancel()
	}
	logs := &blockLogs{hot: hot, logf: logf}
	logs.addrs = append(logs.addrs, y.S.Aggregators)
	y.Logs = func(c context.Context, hash string) ([]eth.Log, error) {
		aggs := y.S.Aggregators()
		if len(aggs) == 0 {
			return nil, nil // an empty address list would return EVERY log of the block
		}
		return logs.of(c, hash, aggs...)
	}
	const keep = 4096
	tracker := chain.NewTracker(keep, func(c context.Context, hash string) (chain.Header, error) {
		c, cancel := context.WithTimeout(c, 3*time.Second)
		defer cancel()
		return chain.HeaderBy(c, hot, "eth_getBlockByHash", hash)
	})
	tracker.FetchByNumber = func(c context.Context, n uint64) (chain.Header, error) { // a gap (slow start-up): by number, 4 at a time
		c, cancel := context.WithTimeout(c, 5*time.Second)
		defer cancel()
		return chain.HeaderBy(c, hot, "eth_getBlockByNumber", eth.Qty(n))
	}
	tracker.Add(ctx, snap)
	headCh := make(chan chain.Header, 256)
	ws := &chain.WSHeads{URL: wsURL, Out: headCh, Stale: 30 * time.Second, Logf: logf}
	go ws.Run(ctx)
	go chain.Poll(ctx, rpc, time.Second, headCh, logf)

	var lat, updLat []time.Duration // head seen -> prices updated (all blocks / blocks with a feed update)
	var caughtUp bool
	var caughtUpAt time.Time
	var catchUpBlocks, slow, pollErrShown int
	followStart := time.Now()
	type driftOut struct {
		block  uint64
		took   time.Duration
		nO, nF int
		nA     int
		res    oraclesync.DriftResult
		err    error
	}
	driftCh := make(chan driftOut, 1)
	driftBusy := false
	var dChecks, dOracles, dBad, dMoved, dAave, dAaveBad int
	driftT := time.NewTicker(*driftEvery)
	statusT := time.NewTicker(30 * time.Second)
	defer driftT.Stop()
	defer statusT.Stop()
	fmt.Printf("following live for %s (Ctrl-C to stop)\n", *dur)
loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case h := <-headCh:
			ch, err := tracker.Add(ctx, h)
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
				changed := y.Revert(ch.Reverted)
				fmt.Printf("REORG  undo %d blocks, %d oracles repriced back\n", len(ch.Reverted), len(changed))
			}
			nUpd := 0
			for _, b := range ch.Applied {
				res, err := y.ApplyBlock(ctx, b)
				if err != nil {
					if ctx.Err() != nil {
						break loop
					}
					return fail("apply", err)
				}
				if res.PollErr != nil && pollErrShown < 5 {
					pollErrShown++
					logf("      poll of block %d failed (polled values stay one block old): %v", b.Number, res.PollErr)
				}
				nUpd += len(res.Updates)
				if caughtUp && !*quiet {
					printUpdates(b, res, meta, y)
				}
			}
			if !caughtUp {
				catchUpBlocks += len(ch.Applied)
				if caughtUp = len(ch.Applied) <= 2 && catchUpBlocks > 0; caughtUp {
					caughtUpAt = time.Now()
					fmt.Printf("caught up %d blocks behind the head in %s; latency measured from now\n",
						catchUpBlocks, time.Since(followStart).Round(time.Second))
				}
			} else if len(ch.Applied) > 0 && h.SeenAt.After(caughtUpAt) {
				l := time.Since(h.SeenAt)
				lat = append(lat, l)
				if nUpd > 0 {
					updLat = append(updLat, l)
				}
				if l > time.Second {
					slow++
					fmt.Printf("SLOW   block %d: head seen -> prices updated %s (%d blocks)\n", h.Number, ms(l), len(ch.Applied))
				}
			}
			if len(ch.Applied) > 0 {
				if tip := tracker.Tip().Number; tip > keep {
					y.S.Forget(tip - keep)
				}
			}
		case <-driftT.C:
			if driftBusy || !caughtUp {
				continue
			}
			driftBusy = true
			tip := tracker.Tip()
			job := y.PrepareDrift(tip.Hash)
			go func() {
				c, cancel := context.WithTimeout(ctx, 30*time.Second)
				defer cancel()
				t0 := time.Now()
				r := driftOut{block: tip.Number, nO: job.Oracles(), nF: job.Feeds(), nA: job.Aave()}
				r.res, r.err = job.Run(c)
				r.took = time.Since(t0)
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
			dChecks++
			dOracles += r.nO
			dBad += len(r.res.Bad)
			dMoved += len(r.res.Moved)
			dAave += r.nA
			dAaveBad += len(r.res.AaveBad)
			if len(r.res.Bad)+len(r.res.AaveBad) == 0 {
				fmt.Printf("DRIFT  %d oracle prices + %d aave prices at block %d: all exact ✓  [%s]\n", r.nO, r.nA, r.block, ms(r.took))
			} else {
				fmt.Printf("DRIFT  block %d: %d oracle + %d aave MISMATCH ✗ (switched to polling)\n", r.block, len(r.res.Bad), len(r.res.AaveBad))
				for i, m := range append(r.res.Bad, r.res.AaveBad...) {
					if i == 5 {
						break
					}
					fmt.Printf("       %s: ours %s, chain %s\n", m.What, m.Ours, m.Want)
				}
			}
			for _, m := range r.res.Moved {
				fmt.Printf("RULE   %s changed: %s -> %s (now polled; W2.7 alert)\n", m.What, m.Ours, m.Want)
			}
			y.Repair(r.res)
		case <-statusT.C:
			avg := time.Duration(0)
			if y.Stats.Polls > 0 {
				avg = y.Stats.PollTime / time.Duration(y.Stats.Polls)
			}
			fmt.Printf("status tip %d · blocks %d · feed updates %d · oracles repriced %d · poll avg %s, failed %d · reorg undo %d\n",
				tracker.Tip().Number, y.Stats.Blocks, y.Stats.FeedUpdates, y.Stats.Repriced, ms(avg), y.Stats.PollFailed, y.Stats.Reverted)
		}
	}

	// ---- summary + verdict
	fmt.Printf("\n== summary\n")
	fmt.Printf("%-30s %d oracles (%d markets with debt), %d event feeds, %d aave assets\n", "tracked",
		len(y.S.Oracles), len(y.Markets), len(y.S.ByAgg), len(y.S.Aave))
	fmt.Printf("%-30s blocks %d, AnswerUpdated applied %d, oracles repriced %d, polls failed %d, switched to polling %d, reorg undo %d (OBSERVED)\n",
		"live", y.Stats.Blocks, y.Stats.FeedUpdates, y.Stats.Repriced, y.Stats.PollFailed, y.Stats.Demoted, y.Stats.Reverted)
	fmt.Printf("%-30s %d checks: %d oracle prices, %d mismatches; %d aave prices, %d mismatches; %d aggregator changes (OBSERVED)\n",
		"drift checks", dChecks, dOracles, dBad, dAave, dAaveBad, dMoved)
	if len(lat) > 0 {
		p50, p95, mx := pct(lat)
		fmt.Printf("%-30s p50 %s  p95 %s  max %s over %d blocks (OBSERVED; 1 eth_getLogs + 1 multicall in parallel)\n",
			"head seen -> prices updated", ms(p50), ms(p95), ms(mx), len(lat))
	}
	if len(updLat) > 0 {
		p50, p95, mx := pct(updLat)
		fmt.Printf("%-30s p50 %s  p95 %s  max %s over %d blocks (OBSERVED)\n", "  ...blocks with a feed update", ms(p50), ms(p95), ms(mx), len(updLat))
	}
	fmt.Printf("%-30s %d blocks over 1 s; rpc 429s: hot %d, bulk %d; websocket reconnects %d (OBSERVED)\n", "hiccups",
		slow, hot.Stats.Throttled.Load(), rpc.Stats.Throttled.Load(), ws.Reconnects.Load())
	if !caughtUp {
		fmt.Printf("%-30s NOT caught up: %d blocks applied\n", "catch-up", catchUpBlocks)
	}

	p95 := time.Duration(0)
	if len(lat) > 0 {
		_, p95, _ = pct(lat)
	}
	type check struct {
		name string
		ok   bool
		got  string
	}
	checks := []check{
		{"oracle prices exact (drift = 0)", dOracles > 0 && dBad == 0, fmt.Sprintf("%d / %d", dBad, dOracles)},
	}
	if *useAave {
		checks = append(checks, check{"aave prices exact", dAave > 0 && dAaveBad == 0, fmt.Sprintf("%d / %d", dAaveBad, dAave)})
	}
	checks = append(checks,
		check{"polls ok (failed < 1%)", y.Stats.Blocks > 0 && y.Stats.PollFailed*100 < y.Stats.Blocks,
			fmt.Sprintf("%d / %d blocks failed", y.Stats.PollFailed, y.Stats.Blocks)},
		check{"caught up with the head", caughtUp, fmt.Sprint(caughtUp)},
		check{"latency p95 < 1 s", len(lat) > 0 && p95 < time.Second, ms(p95)})
	pass := true
	fmt.Printf("\n== verdict\n")
	for _, c := range checks {
		mark := "PASS"
		if !c.ok {
			mark, pass = "FAIL", false
		}
		fmt.Printf("%-5s %-32s %s\n", mark, c.name, c.got)
	}
	if y.Stats.FeedUpdates == 0 {
		fmt.Printf("%-5s %-32s %s\n", "WARN", "AnswerUpdated seen live", "0: the event path was not exercised; run longer (feeds update every ~20 min - 3 h)")
	} else {
		fmt.Printf("%-5s %-32s %d\n", "INFO", "AnswerUpdated applied live", y.Stats.FeedUpdates)
	}
	if !pass {
		return 1
	}
	return 0
}

func parseAddrArray(b []byte) ([]oracle.Addr, error) {
	words, err := oracle.ParseUintArray(b, -1)
	if err != nil {
		return nil, err
	}
	out := make([]oracle.Addr, len(words))
	for i, w := range words {
		x := w.Bytes32()
		if a, err := oracle.AddrWord(x[:]); err == nil {
			out[i] = a
		} else {
			return nil, err
		}
	}
	return out, nil
}

type tokenMeta struct {
	symbol   string
	decimals uint8
	ok       bool
}

func readTokens(ctx context.Context, y *oraclesync.Syncer, s *morpho.State, refs []oraclesync.MarketRef, blockHash string) (map[oracle.Addr]tokenMeta, error) {
	set := map[oracle.Addr]bool{}
	var list []oracle.Addr
	for _, r := range refs {
		p := s.Markets[r.ID].Params
		for _, t := range []oracle.Addr{oracle.Addr(p.CollateralToken), oracle.Addr(p.LoanToken)} {
			if !set[t] {
				set[t] = true
				list = append(list, t)
			}
		}
	}
	var calls []multicall.Call
	for _, t := range list {
		calls = append(calls, multicall.Call{Target: t.String(), Data: oracle.SelSymbol},
			multicall.Call{Target: t.String(), Data: oracle.SelDecimals})
	}
	res, err := y.Read(ctx, calls, blockHash)
	if err != nil {
		return nil, err
	}
	out := map[oracle.Addr]tokenMeta{}
	for i, t := range list {
		m := tokenMeta{symbol: t.String()[:8]}
		if res[2*i].OK {
			if sym := oracle.ParseString(res[2*i].Data); sym != "" {
				m.symbol = sym
			}
		}
		if d, err := oracle.Word(res[2*i+1].Data, 0); res[2*i+1].OK && err == nil && d.IsUint64() && d.Uint64() <= 36 {
			m.decimals, m.ok = uint8(d.Uint64()), true
		}
		out[t] = m
	}
	return out, nil
}

// humanPrice is price() in "loan tokens per 1 collateral token" (display
// only): price / 1e36 * 10^collDec / 10^loanDec.
func humanPrice(p *uint256.Int, coll, loan tokenMeta) string {
	if !coll.ok || !loan.ok {
		return p.Dec() + " (raw)"
	}
	f := new(big.Float).SetInt(p.ToBig())
	exp := int(coll.decimals) - int(loan.decimals) - 36
	scale := new(big.Float).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(abs(exp))), nil))
	if exp < 0 {
		f.Quo(f, scale)
	} else {
		f.Mul(f, scale)
	}
	v, _ := f.Float64()
	return fmtNum(v)
}

func fmtNum(v float64) string {
	switch {
	case v == 0:
		return "0"
	case v >= 1000:
		return fmt.Sprintf("%.0f", v)
	case v >= 1:
		return fmt.Sprintf("%.4f", v)
	default:
		return fmt.Sprintf("%.6g", v)
	}
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// debtUSD values a market's debt with the Aave oracle price of its loan
// token (ESTIMATED, display/ranking only; -1 = loan token not on Aave).
func debtUSD(m *morpho.Market, y *oraclesync.Syncer, loan tokenMeta) float64 {
	p := y.S.Aave[oracle.Addr(m.Params.LoanToken)]
	if p == nil || !loan.ok || y.AaveUnit.IsZero() {
		return -1
	}
	d, _ := new(big.Float).SetInt(m.TotalBorrowAssets.ToBig()).Float64()
	pf, _ := new(big.Float).SetInt(p.ToBig()).Float64()
	u, _ := new(big.Float).SetInt(y.AaveUnit.ToBig()).Float64()
	return d / pow10(int(loan.decimals)) * pf / u
}

func pow10(n int) float64 {
	v := 1.0
	for range n {
		v *= 10
	}
	return v
}

func printMarketTable(s *morpho.State, y *oraclesync.Syncer, refs []oraclesync.MarketRef, meta map[oracle.Addr]tokenMeta, top int) {
	type row struct {
		ref oraclesync.MarketRef
		usd float64
	}
	rows := make([]row, 0, len(refs))
	total, unknown := 0.0, 0
	for _, r := range refs {
		m := s.Markets[r.ID]
		u := debtUSD(m, y, meta[oracle.Addr(m.Params.LoanToken)])
		rows = append(rows, row{r, u})
		if u >= 0 {
			total += u
		} else {
			unknown++
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].usd > rows[j].usd })
	fmt.Printf("debt      $%.1fM in markets with a loan token on Aave (ESTIMATED: Aave oracle price); %d markets not valued\n",
		total/1e6, unknown)
	fmt.Printf("\n%-22s %6s %10s %16s  %-12s %s\n", "market (coll/loan)", "LLTV", "debt $", "price", "kind", "feeds")
	for i, r := range rows {
		if i == top {
			break
		}
		m := s.Markets[r.ref.ID]
		coll, loan := meta[oracle.Addr(m.Params.CollateralToken)], meta[oracle.Addr(m.Params.LoanToken)]
		o := y.Markets[r.ref.ID]
		price, kind, feeds := "no oracle", "-", ""
		if o != nil {
			kind = o.Kind.String()
			if o.Kind == oracle.KindChainlinkV2 && o.HasVault() {
				kind += "+vault"
			}
			if o.OK {
				price = humanPrice(&o.Price, coll, loan)
			} else {
				price = "REVERTS"
			}
			var fs []string
			for _, f := range o.Feeds {
				if f != nil {
					fs = append(fs, fmt.Sprintf("%s (%s)", orAddr(f.Desc, f.Proxy), f.Mode))
				}
			}
			feeds = strings.Join(fs, ", ")
		}
		lltv, _ := new(big.Float).SetInt(m.Params.LLTV.ToBig()).Float64()
		fmt.Printf("%-22s %5.1f%% %10s %16s  %-12s %s\n", trunc(coll.symbol+"/"+loan.symbol, 22), lltv/1e16,
			fmtUSD(r.usd), price, kind, feeds)
	}
	fmt.Println()
}

func orAddr(desc string, a oracle.Addr) string {
	if desc != "" {
		return desc
	}
	return a.String()[:10]
}

func trunc(s string, n int) string {
	if len(s) > n {
		return s[:n-1] + "…"
	}
	return s
}

func fmtUSD(v float64) string {
	switch {
	case v < 0:
		return "?"
	case v >= 1e6:
		return fmt.Sprintf("%.1fM", v/1e6)
	case v >= 1e3:
		return fmt.Sprintf("%.0fk", v/1e3)
	default:
		return fmt.Sprintf("%.0f", v)
	}
}

// printUpdates shows each AnswerUpdated: feed, old -> new, and how many
// markets got a new price from it.
func printUpdates(b chain.Header, res oraclesync.BlockResult, meta map[oracle.Addr]tokenMeta, y *oraclesync.Syncer) {
	for _, u := range res.Updates {
		markets := 0
		for _, o := range u.Feed.Oracles {
			markets += o.Markets
		}
		fmt.Printf("PRICE  block %d  %-14s %s -> %s (%s)  %d markets use it  [%s after block ts, ESTIMATED]\n",
			b.Number, orAddr(u.Feed.Desc, u.Feed.Proxy), answer(&u.Old, u.Feed.Decimals), answer(&u.New, u.Feed.Decimals),
			change(&u.Old, &u.New), markets, ms(time.Since(time.Unix(int64(b.Timestamp), 0))))
	}
}

func answer(a *uint256.Int, dec uint8) string {
	if a[3]>>63 == 1 {
		return "negative"
	}
	f, _ := new(big.Float).SetInt(a.ToBig()).Float64()
	return fmtNum(f / pow10(int(dec)))
}

func change(old, now *uint256.Int) string {
	if old.IsZero() || old[3]>>63 == 1 || now[3]>>63 == 1 {
		return "?"
	}
	a, _ := new(big.Float).SetInt(old.ToBig()).Float64()
	b, _ := new(big.Float).SetInt(now.ToBig()).Float64()
	return fmt.Sprintf("%+.3f%%", 100*(b-a)/a)
}
