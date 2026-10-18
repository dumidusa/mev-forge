package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/chainconf"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/hypersync"
	"github.com/dumidu/mev-sim/internal/morphosync"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
)

// positions builds the list of every Morpho Blue borrower on the chain and
// keeps it exact block by block. Read-only: it never sends a transaction.
//
//  1. discover   HyperSync: every CreateMarket + every SupplyCollateral owner
//     (from the Morpho deploy block; cached in --cache, so reruns scan only new blocks)
//  2. snapshot   Multicall3: market() + position() of all of them at block T
//  3. follow     websocket heads -> logs of each block -> apply (undo on reorg)
//  4. prove      every --drift: re-read a sample from chain, must match exactly
func cmdPositions(args []string) int {
	fs := flag.NewFlagSet("positions", flag.ExitOnError)
	path := fs.String("config", "config/base.json", "chain config")
	dur := fs.Duration("duration", 10*time.Minute, "how long to follow live (0 = until Ctrl-C)")
	driftEvery := fs.Duration("drift", time.Minute, "how often to compare a sample with the chain")
	sample := fs.Int("sample", 200, "positions per drift check (recently changed first, then any)")
	batch := fs.Int("batch", 400, "view calls per multicall")
	cachePath := fs.String("cache", "", "discovery cache file (default data/morpho_<chain>_discovery.json)")
	fs.Parse(args)

	cfg, err := chainconf.Load(*path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	if *cachePath == "" {
		*cachePath = filepath.Join("data", "morpho_"+cfg.Chain+"_discovery.json")
	}
	for _, c := range []string{"morpho_blue", "multicall3"} {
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

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	// Two clients to the same node. On a 429 a client pauses ALL its
	// requests (up to 30 s by default) - fine for bulk work, deadly for the
	// hot path. So new blocks use their own client with short waits.
	rpc := eth.NewClient(httpURL) // bulk: discovery, snapshot, drift, poll backup
	rpc.MaxRetries = 3
	hot := eth.NewClient(httpURL) // hot path: headers + logs of new blocks
	hot.MaxRetries, hot.MaxThrottleRetries = 3, 20
	hot.BaseThrottleWait, hot.MaxThrottleWait = 100*time.Millisecond, time.Second
	var throttleLog atomic.Int64
	onThrottle := func(name string) func(string, time.Duration) {
		return func(method string, wait time.Duration) {
			if throttleLog.Add(1) <= 10 { // first few only; totals are in the summary
				logf("      rpc 429 (%s client) on %s: pausing %s", name, method, wait.Round(10*time.Millisecond))
			}
		}
	}
	rpc.OnThrottle, hot.OnThrottle = onThrottle("bulk"), onThrottle("hot")
	morphoAddr := cfg.Addr("morpho_blue")

	// ---- 1+2. pick snapshot block T and discover up to T. A long discovery
	// (first run) leaves T far behind the head, and the live loop would then
	// spend its time catching up; so repeat with a fresh T until a pass is
	// quick (later passes only read the new blocks, thanks to the cache).
	hs := hypersync.New(cfg.HyperSync.URL, token)
	var snap chain.Header
	var disc *morphosync.Discovery
	var pairs []morpho.PosKey
	for pass := 1; ; pass++ {
		head, err := chain.HeaderBy(ctx, rpc, "eth_getBlockByNumber", "latest")
		if err != nil {
			return fail("rpc head", err)
		}
		hsH, _, err := hsHeight(ctx, cfg.HyperSync.URL, token)
		if err != nil {
			return fail("hypersync height", err)
		}
		snapN := min(head.Number, hsH) - 2
		if snap, err = chain.HeaderBy(ctx, rpc, "eth_getBlockByNumber", eth.Qty(snapN)); err != nil {
			return fail("snapshot header", err)
		}
		t0 := time.Now()
		if disc, pairs, err = discover(ctx, cfg.ChainID, rpc, hs, morphoAddr, *cachePath, snapN, logf); err != nil {
			return fail("discover", err)
		}
		took := time.Since(t0)
		fmt.Printf("discover  %d markets, %d (market, owner) pairs up to block %d  [%s, OBSERVED]\n",
			len(disc.CreateLogs), len(pairs), snapN, took.Round(time.Second))
		if took < time.Minute || pass == 3 {
			break
		}
	}
	createLogs := disc.CreateLogs
	fmt.Printf("snapshot block %d (%s)\n", snap.Number, snap.Hash[:10])

	// ---- 3. snapshot exact state at T
	y := &morphosync.Syncer{S: morpho.NewState(), RPC: rpc, Morpho: morphoAddr, Multicall: cfg.Addr("multicall3"),
		Batch: *batch, Parallel: 4,
		Logs: func(c context.Context, hash string) ([]eth.Log, error) {
			// a timeout must not kill the bot: try again a few times
			var err error
			for try := 0; try < 4 && c.Err() == nil; try++ {
				c1, cancel := context.WithTimeout(c, 5*time.Second)
				var logs []eth.Log
				logs, err = hot.LogsByBlockHash(c1, hash, []string{morphoAddr})
				cancel()
				if err == nil {
					return logs, nil
				}
				logf("      logs of %s failed (try %d/4): %v", hash[:10], try+1, err)
			}
			return nil, err
		}}
	t0 := time.Now()
	lastPct := -1
	err = y.Snapshot(ctx, createLogs, pairs, snap.Hash, func(done, total int) {
		if pct := 100 * done / total; pct/10 != lastPct/10 {
			lastPct = pct
			fmt.Fprintf(os.Stderr, "      snapshot %d%% (%d / %d calls)\n", pct, done, total)
		}
	})
	if err != nil {
		return fail("snapshot", err)
	}
	borrowers, collOnly := countPositions(y.S)
	fmt.Printf("snapshot  %d markets, %d borrowers with debt, %d collateral-only  [%s, %d RPC requests, EXACT at block %d]\n",
		len(y.S.Markets), borrowers, collOnly, time.Since(t0).Round(time.Second), rpc.Stats.Requests.Load(), snap.Number)

	// ---- 4. follow live
	if *dur > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *dur)
		defer cancel()
	}
	const keep = 4096 // ~2.3 h of Base blocks: room for the catch-up after a slow snapshot
	tracker := chain.NewTracker(keep, func(c context.Context, hash string) (chain.Header, error) {
		c, cancel := context.WithTimeout(c, 3*time.Second)
		defer cancel()
		return chain.HeaderBy(c, hot, "eth_getBlockByHash", hash)
	})
	tracker.Add(ctx, snap)
	headCh := make(chan chain.Header, 256)
	ws := &chain.WSHeads{URL: wsURL, Out: headCh, Stale: 30 * time.Second, Logf: logf}
	go ws.Run(ctx)
	// backup only (websocket won 60/60 blocks in `liqbot heads`); 1 s keeps
	// it from eating the node's rate limit
	go chain.Poll(ctx, rpc, time.Second, headCh, logf)

	var lat []time.Duration // head seen -> its logs applied (only once caught up)
	var caughtUp bool
	var catchUpBlocks int
	followStart := time.Now()
	type driftResult struct {
		n     int
		block uint64
		bad   []morphosync.Mismatch
		err   error
		took  time.Duration
	}
	driftCh := make(chan driftResult, 1)
	driftBusy := false
	slow := 0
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
			tDeq := time.Now()
			ch, err := tracker.Add(ctx, h)
			tAdd := time.Now()
			if err != nil {
				if ctx.Err() != nil {
					break loop
				}
				if errors.Is(err, chain.ErrTooDeep) {
					return fail("tracker", fmt.Errorf("%w: restart to take a new snapshot", err))
				}
				logf("tracker: %v", err)
				continue
			}
			if len(ch.Reverted) > 0 {
				fmt.Printf("REORG  undo %d blocks\n", len(ch.Reverted))
				y.Revert(ch.Reverted)
			}
			for _, b := range ch.Applied {
				if err := y.ApplyBlock(ctx, b); err != nil {
					if ctx.Err() != nil {
						break loop
					}
					return fail("apply", err)
				}
			}
			if !caughtUp {
				// the first heads bring the blocks mined during the snapshot
				catchUpBlocks += len(ch.Applied)
				if caughtUp = len(ch.Applied) <= 2 && catchUpBlocks > 0; caughtUp {
					fmt.Printf("caught up %d blocks behind the head in %s; latency measured from now\n",
						catchUpBlocks, time.Since(followStart).Round(time.Second))
				}
			} else if len(ch.Applied) > 0 {
				l := time.Since(h.SeenAt)
				lat = append(lat, l)
				if l > time.Second { // show where the time went
					slow++
					fmt.Printf("SLOW   block %d: %s total = queue %s + headers %s + logs/apply %s (%d blocks)\n",
						h.Number, ms(l), ms(tDeq.Sub(h.SeenAt)), ms(tAdd.Sub(tDeq)), ms(time.Since(tAdd)), len(ch.Applied))
				}
			}
			if len(ch.Applied) > 0 {
				if tip := tracker.Tip().Number; tip > keep {
					y.S.Forget(tip - keep)
				}
			}
		case <-driftT.C:
			if driftBusy {
				continue // previous check still running
			}
			// copy our values now (state at the tip), do the RPC + compare in
			// the background so new blocks are never held up by it
			driftBusy = true
			job, tip := y.PrepareDrift(driftSample(y, *sample), tracker.Tip().Hash), tracker.Tip().Number
			go func() {
				c, cancel := context.WithTimeout(ctx, 20*time.Second)
				defer cancel()
				t0 := time.Now()
				bad, err := job.Run(c)
				driftCh <- driftResult{job.Keys(), tip, bad, err, time.Since(t0)}
			}()
		case r := <-driftCh:
			driftBusy = false
			switch {
			case r.err != nil && ctx.Err() == nil:
				logf("drift check: %v", r.err)
			case r.err == nil:
				y.Stats.DriftChecked += r.n
				y.Stats.DriftBad += len(r.bad)
				if len(r.bad) == 0 {
					fmt.Printf("DRIFT  %d positions at block %d: all exact ✓  [%s]\n", r.n, r.block, ms(r.took))
					break
				}
				fmt.Printf("DRIFT  %d positions at block %d: %d MISMATCH ✗\n", r.n, r.block, len(r.bad))
				for i, m := range r.bad {
					if i == 5 {
						break
					}
					fmt.Printf("       %s: ours %s, chain %s\n", m.What, m.Ours, m.Want)
				}
			}
		case <-statusT.C:
			b, c := countPositions(y.S)
			fmt.Printf("status tip %d · blocks %d · logs %d · borrowers %d (+%d coll-only) · repairs %d · reorg undo %d\n",
				tracker.Tip().Number, y.Stats.Blocks, y.Stats.Logs, b, c, y.Stats.Repairs, y.Stats.Reverted)
		}
	}

	b, c := countPositions(y.S)
	fmt.Printf("\n== summary\n")
	fmt.Printf("%-28s %d markets, %d borrowers with debt, %d collateral-only\n", "state", len(y.S.Markets), b, c)
	fmt.Printf("%-28s blocks %d, logs %d, repairs %d, reorg undo %d (OBSERVED)\n", "live", y.Stats.Blocks, y.Stats.Logs, y.Stats.Repairs, y.Stats.Reverted)
	fmt.Printf("%-28s %d positions checked, %d mismatches (OBSERVED)\n", "drift checks", y.Stats.DriftChecked, y.Stats.DriftBad)
	if !caughtUp {
		fmt.Printf("%-28s NOT caught up: %d blocks applied, still behind the head\n", "catch-up", catchUpBlocks)
	}
	if len(lat) > 0 {
		p50, p95, max := pct(lat)
		fmt.Printf("%-28s p50 %s  p95 %s  max %s (OBSERVED; includes 1 eth_getLogs)\n", "head seen -> state updated", ms(p50), ms(p95), ms(max))
	}
	fmt.Printf("%-28s %d blocks over 1 s; rpc 429s: hot %d, bulk %d; websocket reconnects %d (OBSERVED)\n", "hiccups",
		slow, hot.Stats.Throttled.Load(), rpc.Stats.Throttled.Load(), ws.Reconnects.Load())

	// one verdict, so one run answers "is step 2b done?"
	p95 := time.Duration(0)
	if len(lat) > 0 {
		_, p95, _ = pct(lat)
	}
	checks := []struct {
		name string
		ok   bool
		got  string
	}{
		{"exact (drift mismatches = 0)", y.Stats.DriftChecked > 0 && y.Stats.DriftBad == 0,
			fmt.Sprintf("%d / %d", y.Stats.DriftBad, y.Stats.DriftChecked)},
		{"caught up with the head", caughtUp, fmt.Sprint(caughtUp)},
		{"latency p95 < 1 s", len(lat) > 0 && p95 < time.Second, ms(p95)},
	}
	pass := true
	fmt.Printf("\n== verdict\n")
	for _, c := range checks {
		mark := "PASS"
		if !c.ok {
			mark, pass = "FAIL", false
		}
		fmt.Printf("%-5s %-30s %s\n", mark, c.name, c.got)
	}
	if !pass {
		return 1
	}
	return 0
}

// discover loads the cache, scans only the blocks it does not cover yet
// (plus a small rescan for reorgs) in ONE HyperSync query, saves it, and
// returns markets + pairs up to block snapN.
func discover(ctx context.Context, chainID uint64, rpc *eth.Client, hs *hypersync.Client, morphoAddr, cachePath string,
	snapN uint64, logf func(string, ...any)) (*morphosync.Discovery, []morpho.PosKey, error) {
	d, err := morphosync.LoadDiscovery(cachePath, chainID, morphoAddr)
	if err != nil {
		return nil, nil, err
	}
	if d.FromBlock == 0 {
		hasCode := func(c context.Context, n uint64) (bool, error) {
			var code string
			err := rpc.Call(c, "eth_getCode", []any{morphoAddr, eth.Qty(n)}, &code)
			return code != "" && code != "0x", err
		}
		if d.FromBlock, err = morphosync.DeployBlock(ctx, hasCode, 0, snapN); err != nil {
			return nil, nil, fmt.Errorf("find deploy block: %w", err)
		}
		logf("      morpho deployed at block %d (eth_getCode binary search); scanning from there", d.FromBlock)
	}
	from := d.NextFrom()
	if d.ToBlock > 0 {
		logf("      cache %s: %d markets, %d pairs up to block %d; scanning %d..%d",
			cachePath, len(d.CreateLogs), len(d.Pairs), d.ToBlock, from, snapN)
	}
	if from <= snapN {
		// Each page is added to the cache as it arrives and saved every
		// 30 s, so Ctrl-C (or a crash) keeps what was already scanned.
		var newM, newP, nLogs int
		lastPrint, lastSave := time.Now(), time.Now()
		t0 := time.Now()
		hs.Logf = logf
		hs.Progress = func(page []eth.Log, next, to uint64) {
			m, p := d.Add(page)
			newM, newP, nLogs = newM+m, newP+p, nLogs+len(page)
			d.ToBlock = next - 1
			if time.Since(lastSave) >= 30*time.Second {
				lastSave = time.Now()
				if err := d.Save(cachePath); err != nil {
					logf("      save cache: %v", err)
				}
			}
			if time.Since(lastPrint) >= 30*time.Second || next > to {
				lastPrint = time.Now()
				done := float64(min(next, to+1)-from) / float64(to+1-from)
				eta := "?"
				if done > 0.001 {
					eta = (time.Duration(float64(time.Since(t0)) * (1 - done) / done)).Round(time.Second).String()
				}
				logf("      discover %5.1f%%  block %d  logs %d  markets %d  pairs %d  requests %d (429: %d, gap %s)  ETA ~%s",
					100*done, min(next, to), nLogs, len(d.CreateLogs), len(d.Pairs), hs.Requests, hs.Throttled,
					hs.Gap().Round(100*time.Millisecond), eta)
			}
		}
		_, err := hs.GetLogsFields(ctx, eth.LogFilter{FromBlock: from, ToBlock: snapN,
			Addresses: []string{morphoAddr}, Topics: [][]string{morphosync.DiscoverTopics}}, morphosync.DiscoverFields)
		if err != nil {
			if d.ToBlock > 0 {
				if serr := d.Save(cachePath); serr == nil {
					logf("      saved progress up to block %d in %s; rerun continues from there", d.ToBlock, cachePath)
				}
			}
			return nil, nil, err
		}
		d.ToBlock = snapN
		if err := d.Save(cachePath); err != nil {
			return nil, nil, fmt.Errorf("save cache: %w", err)
		}
		logf("      scanned %d logs: +%d markets, +%d pairs (%d HyperSync requests, %d throttled); saved %s",
			nLogs, newM, newP, hs.Requests, hs.Throttled, cachePath)
	}
	pairs, err := d.Keys()
	return d, pairs, err
}

func countPositions(s *morpho.State) (borrowers, collOnly int) {
	for _, p := range s.Positions {
		if p.BorrowShares.IsZero() {
			collOnly++
		} else {
			borrowers++
		}
	}
	return
}

// driftSample: recently changed positions first (where a bug would show),
// then other borrowers (map order is random in Go).
func driftSample(y *morphosync.Syncer, n int) []morpho.PosKey {
	seen := map[morpho.PosKey]bool{}
	var out []morpho.PosKey
	for i := len(y.Touched) - 1; i >= 0 && len(out) < n/2; i-- {
		if k := y.Touched[i]; !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	for k, p := range y.S.Positions {
		if len(out) >= n {
			break
		}
		if !seen[k] && !p.BorrowShares.IsZero() {
			seen[k] = true
			out = append(out, k)
		}
	}
	return out
}
