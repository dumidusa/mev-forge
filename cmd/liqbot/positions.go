package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/dumidu/mev-sim/internal/aavesync"
	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/chainconf"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/hypersync"
	"github.com/dumidu/mev-sim/internal/morphosync"
	"github.com/dumidu/mev-sim/internal/protocols/aave"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
)

// positions builds the list of every Morpho Blue and Aave V3 borrower on
// the chain and keeps it exact block by block. Read-only: it never sends a
// transaction.
//
//  1. discover   HyperSync, cached in data/ (reruns scan only new blocks):
//     Morpho: every CreateMarket + SupplyCollateral owner
//     Aave:   every Borrow onBehalfOf (the only way to get debt)
//  2. snapshot   Multicall3 at block T: Morpho market() + position();
//     Aave reserves, user configuration + eMode, scaled balances,
//     and the debt sums check (our sum == debt token scaledTotalSupply)
//  3. follow     websocket heads -> ONE eth_getLogs per block for both ->
//     Morpho: apply events; Aave: indexes from events + re-read
//     touched accounts at that block (undo on reorg)
//  4. prove      every --drift: re-read a sample from chain, must match exactly
func cmdPositions(args []string) int {
	fs := flag.NewFlagSet("positions", flag.ExitOnError)
	path := fs.String("config", "config/base.json", "chain config")
	protos := fs.String("protocols", "morpho,aave", "which protocols to follow (comma list)")
	dur := fs.Duration("duration", 10*time.Minute, "how long to follow live (0 = until Ctrl-C)")
	driftEvery := fs.Duration("drift", time.Minute, "how often to compare a sample with the chain")
	sample := fs.Int("sample", 200, "Morpho positions per drift check (recently changed first, then any)")
	aaveSampleN := fs.Int("aave-sample", 100, "Aave accounts per drift check (each is ~2 + 2 x reserves calls)")
	batch := fs.Int("batch", 400, "view calls per multicall")
	cachePath := fs.String("cache", "", "Morpho discovery cache (default data/morpho_<chain>_discovery.json)")
	aaveCache := fs.String("aave-cache", "", "Aave discovery cache (default data/aave_<chain>_discovery.json)")
	stageLog := fs.Bool("stage-log", false, "print one STAGES line (seen, decided + time per stage) for every block")
	fs.Parse(args)

	cfg, err := chainconf.Load(*path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	useMorpho, useAave := false, false
	for _, p := range strings.Split(*protos, ",") {
		switch strings.TrimSpace(p) {
		case "morpho":
			useMorpho = true
		case "aave":
			useAave = cfg.HasAave()
			if !useAave {
				fmt.Printf("chain     %s: no Aave V3 addresses in the config -> Morpho only\n", cfg.Chain)
			}
		default:
			fmt.Fprintf(os.Stderr, "error: unknown protocol %q (morpho, aave)\n", p)
			return 1
		}
	}
	if *cachePath == "" {
		*cachePath = filepath.Join("data", "morpho_"+cfg.Chain+"_discovery.json")
	}
	if *aaveCache == "" {
		*aaveCache = filepath.Join("data", "aave_"+cfg.Chain+"_discovery.json")
	}
	need := []string{"multicall3"}
	if useMorpho {
		need = append(need, "morpho_blue")
	}
	if useAave {
		need = append(need, "aave_v3_pool", "aave_v3_pool_addresses_provider")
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
	// Two clients to the same node. On a 429 a client pauses ALL its
	// requests (up to 30 s by default) - fine for bulk work, deadly for the
	// hot path. So new blocks use their own client with short waits.
	rpc := eth.NewClient(httpURL) // bulk: discovery, snapshot, drift, poll backup
	rpc.MaxRetries = 3
	hot := eth.NewClient(httpURL) // hot path: headers, logs, Aave re-reads of new blocks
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
	morphoAddr, poolAddr := cfg.Addr("morpho_blue"), cfg.Addr("aave_v3_pool")

	// ---- 1. pick snapshot block T and discover up to T. A long discovery
	// (first run) leaves T far behind the head, and the live loop would then
	// spend its time catching up; so repeat with a fresh T until a pass is
	// quick (later passes only read the new blocks, thanks to the caches).
	hs := hypersync.New(cfg.HyperSync.URL, token)
	var snap chain.Header
	var disc *morphosync.Discovery
	var pairs []morpho.PosKey
	var aaveUsers []aave.Addr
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
		if useMorpho {
			if disc, pairs, err = discover(ctx, cfg.ChainID, rpc, hs, morphoAddr, *cachePath, snapN, logf); err != nil {
				return fail("discover morpho", err)
			}
			fmt.Printf("discover  morpho %d markets, %d (market, owner) pairs up to block %d  [%s, OBSERVED]\n",
				len(disc.CreateLogs), len(pairs), snapN, time.Since(t0).Round(time.Second))
		}
		if useAave {
			t1 := time.Now()
			if aaveUsers, err = discoverAave(ctx, cfg.ChainID, rpc, hs, poolAddr, *aaveCache, snapN, logf); err != nil {
				return fail("discover aave", err)
			}
			fmt.Printf("discover  aave %d accounts that ever borrowed, up to block %d  [%s, OBSERVED]\n",
				len(aaveUsers), snapN, time.Since(t1).Round(time.Second))
		}
		if time.Since(t0) < time.Minute || pass == 3 {
			break
		}
	}
	fmt.Printf("snapshot block %d (%s)\n", snap.Number, snap.Hash[:10])

	// one eth_getLogs per block for every protocol; each syncer takes its own
	logs := &blockLogs{hot: hot, logf: logf}
	var y *morphosync.Syncer
	var a *aavesync.Syncer

	// ---- 2. snapshot exact state at T
	if useMorpho {
		y = &morphosync.Syncer{S: morpho.NewState(), RPC: rpc, Morpho: morphoAddr, Multicall: cfg.Addr("multicall3"),
			Batch: *batch, Parallel: 4,
			Logs: func(c context.Context, hash string) ([]eth.Log, error) { return logs.of(c, hash, morphoAddr) }}
		logs.addrs = append(logs.addrs, func() []string { return []string{morphoAddr} })
		t0 := time.Now()
		lastPct := -1
		err = y.Snapshot(ctx, disc.CreateLogs, pairs, snap.Hash, func(done, total int) {
			if pct := 100 * done / total; pct/10 != lastPct/10 {
				lastPct = pct
				fmt.Fprintf(os.Stderr, "      snapshot morpho %d%% (%d / %d calls)\n", pct, done, total)
			}
		})
		if err != nil {
			return fail("snapshot morpho", err)
		}
		borrowers, collOnly := countPositions(y.S)
		fmt.Printf("snapshot  morpho %d markets, %d borrowers with debt, %d collateral-only  [%s, EXACT at block %d]\n",
			len(y.S.Markets), borrowers, collOnly, time.Since(t0).Round(time.Second), snap.Number)
	}
	if useAave {
		a = &aavesync.Syncer{S: aave.NewState(), RPC: rpc, Hot: hot, Pool: poolAddr,
			Provider: cfg.Addr("aave_v3_pool_addresses_provider"), Multicall: cfg.Addr("multicall3"),
			Batch: *batch, Parallel: 4, Logf: logf}
		a.Logs = func(c context.Context, hash string) ([]eth.Log, error) { return logs.of(c, hash, a.Addresses()...) }
		logs.addrs = append(logs.addrs, a.Addresses)
		t0 := time.Now()
		last := ""
		sums, err := a.Snapshot(ctx, aaveUsers, snap.Hash, func(phase string, done, total int) {
			if p := fmt.Sprintf("%s %d", phase, 10*done/total); p != last {
				last = p
				fmt.Fprintf(os.Stderr, "      snapshot aave %s %d%% (%d / %d calls)\n", phase, 100*done/total, done, total)
			}
		})
		if err != nil {
			return fail("snapshot aave", err)
		}
		b, c := countAave(a.S)
		fmt.Printf("snapshot  aave %d reserves, %d borrowers with debt, %d collateral-only  [%s, EXACT at block %d]\n",
			len(a.S.Reserves), b, c, time.Since(t0).Round(time.Second), snap.Number)
		printSums("snapshot", snap.Number, len(a.S.Reserves), sums)
		if a.Stats.UnknownBits > 0 {
			fmt.Printf("note      aave %d accounts name a reserve id not in getReservesList (kept in their configuration; balances not read)\n", a.Stats.UnknownBits)
		}
	}
	fmt.Printf("%-28s %d (OBSERVED)\n", "RPC requests so far", rpc.Stats.Requests.Load())

	// ---- 3. follow live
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
	tracker.FetchByNumber = func(c context.Context, n uint64) (chain.Header, error) { // a gap (slow start-up): by number, 4 at a time
		c, cancel := context.WithTimeout(c, 5*time.Second)
		defer cancel()
		return chain.HeaderBy(c, hot, "eth_getBlockByNumber", eth.Qty(n))
	}
	tracker.Add(ctx, snap)
	headCh := make(chan chain.Header, 256)
	ws := &chain.WSHeads{URL: wsURL, Out: headCh, Stale: 30 * time.Second, Logf: logf}
	go ws.Run(ctx)
	// backup only (websocket won 60/60 blocks in `liqbot heads`); 1 s keeps
	// it from eating the node's rate limit
	go chain.Poll(ctx, rpc, time.Second, headCh, logf)

	var lat []time.Duration // head seen -> its logs applied (only heads seen after the catch-up)
	var stages stageStats   // the same heads, split per stage (W1.4)
	var caughtUp bool
	var caughtUpAt time.Time
	var catchUpBlocks int
	followStart := time.Now()
	type driftResult struct {
		block      uint64
		took       time.Duration
		mN         int
		mBad       []morphosync.Mismatch
		mErr       error
		aN, aSums  int
		aRes       aavesync.DriftResult
		aErr       error
		ranM, ranA bool
	}
	driftCh := make(chan driftResult, 1)
	driftBusy := false
	slow := 0
	var mDrift, mDriftBad, aDrift, aDriftBad, aSums, aSumsBad int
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
				if y != nil {
					y.Revert(ch.Reverted)
				}
				if a != nil {
					a.Revert(ch.Reverted)
				}
			}
			var tMorpho, tAave time.Duration // incl. the one eth_getLogs, paid by whoever asks first
			for _, b := range ch.Applied {
				t0 := time.Now()
				if y != nil {
					if err := y.ApplyBlock(ctx, b); err != nil {
						if ctx.Err() != nil {
							break loop
						}
						return fail("apply morpho", err)
					}
				}
				t1 := time.Now()
				if a != nil {
					if err := a.ApplyBlock(ctx, b); err != nil {
						if ctx.Err() != nil {
							break loop
						}
						return fail("apply aave", err)
					}
				}
				tMorpho, tAave = tMorpho+t1.Sub(t0), tAave+time.Since(t1)
			}
			if !caughtUp {
				// the first heads bring the blocks mined during the snapshot
				catchUpBlocks += len(ch.Applied)
				if caughtUp = len(ch.Applied) <= 2 && catchUpBlocks > 0; caughtUp {
					caughtUpAt = time.Now()
					fmt.Printf("caught up %d blocks behind the head in %s; latency measured from now\n",
						catchUpBlocks, time.Since(followStart).Round(time.Second))
				}
			} else if len(ch.Applied) > 0 && h.SeenAt.After(caughtUpAt) {
				// heads seen during the catch-up waited in the queue: not latency
				st := stamps{block: h.Number, ts: h.Timestamp, seen: h.SeenAt, dequeued: tDeq, headersDone: tAdd,
					morphoDone: tAdd.Add(tMorpho), decided: tAdd.Add(tMorpho + tAave)}
				l := st.decided.Sub(h.SeenAt)
				lat = append(lat, l)
				stages.add(st)
				switch {
				case l > time.Second: // show where the time went
					slow++
					fmt.Printf("SLOW   %s (%d blocks applied)\n", st.line(), len(ch.Applied))
				case *stageLog:
					fmt.Println(st.line())
				}
			}
			if len(ch.Applied) > 0 {
				if tip := tracker.Tip().Number; tip > keep {
					if y != nil {
						y.S.Forget(tip - keep)
					}
					if a != nil {
						a.S.Forget(tip - keep)
					}
				}
			}
		case <-driftT.C:
			if driftBusy {
				continue // previous check still running
			}
			// copy our values now (state at the tip), do the RPC + compare in
			// the background so new blocks are never held up by it
			driftBusy = true
			tip := tracker.Tip()
			var mJob *morphosync.DriftJob
			var aJob *aavesync.DriftJob
			if y != nil {
				mJob = y.PrepareDrift(driftSample(y, *sample), tip.Hash)
			}
			if a != nil {
				aJob = a.PrepareDrift(aaveSample(a, *aaveSampleN), tip.Hash)
			}
			go func() {
				c, cancel := context.WithTimeout(ctx, 30*time.Second)
				defer cancel()
				t0 := time.Now()
				r := driftResult{block: tip.Number}
				if mJob != nil {
					r.ranM, r.mN = true, mJob.Keys()
					r.mBad, r.mErr = mJob.Run(c)
				}
				if aJob != nil {
					r.ranA, r.aN, r.aSums = true, aJob.Users(), aJob.SumsChecked()
					r.aRes, r.aErr = aJob.Run(c)
				}
				r.took = time.Since(t0)
				driftCh <- r
			}()
		case r := <-driftCh:
			driftBusy = false
			if r.ranM {
				switch {
				case r.mErr != nil && ctx.Err() == nil:
					logf("drift check morpho: %v", r.mErr)
				case r.mErr == nil:
					mDrift += r.mN
					mDriftBad += len(r.mBad)
					if len(r.mBad) == 0 {
						fmt.Printf("DRIFT  morpho %d positions at block %d: all exact ✓  [%s]\n", r.mN, r.block, ms(r.took))
						break
					}
					fmt.Printf("DRIFT  morpho %d positions at block %d: %d MISMATCH ✗\n", r.mN, r.block, len(r.mBad))
					for i, m := range r.mBad {
						if i == 5 {
							break
						}
						fmt.Printf("       %s: ours %s, chain %s\n", m.What, m.Ours, m.Want)
					}
				}
			}
			if r.ranA {
				switch {
				case r.aErr != nil && ctx.Err() == nil:
					logf("drift check aave: %v", r.aErr)
				case r.aErr == nil:
					aDrift += r.aN
					aDriftBad += len(r.aRes.Bad)
					aSums += r.aSums
					aSumsBad += len(r.aRes.SumsBad)
					sums := fmt.Sprintf("debt sums %d/%d reserves exact", r.aSums-len(r.aRes.SumsBad), r.aSums)
					if r.aSums == 0 {
						sums = "debt sums skipped (re-read pending)"
					}
					if len(r.aRes.Bad) == 0 && len(r.aRes.SumsBad) == 0 {
						fmt.Printf("DRIFT  aave %d accounts + %d reserves at block %d: all exact ✓ · %s  [%s]\n",
							r.aN, len(a.S.Reserves), r.block, sums, ms(r.took))
						break
					}
					fmt.Printf("DRIFT  aave %d accounts at block %d: %d MISMATCH ✗ · %s\n", r.aN, r.block, len(r.aRes.Bad), sums)
					for i, m := range r.aRes.Bad {
						if i == 5 {
							break
						}
						fmt.Printf("       %s: ours %s, chain %s\n", m.What, m.Ours, m.Want)
					}
					for _, m := range r.aRes.SumsBad {
						fmt.Printf("       debt sum %s: ours %s, scaledTotalSupply %s\n", m.Asset, m.Ours, m.Want)
					}
				}
			}
		case <-statusT.C:
			line := fmt.Sprintf("status tip %d", tracker.Tip().Number)
			if y != nil {
				b, c := countPositions(y.S)
				line += fmt.Sprintf(" · morpho blocks %d logs %d borrowers %d (+%d coll-only) repairs %d", y.Stats.Blocks, y.Stats.Logs, b, c, y.Stats.Repairs)
			}
			if a != nil {
				b, c := countAave(a.S)
				line += fmt.Sprintf(" · aave logs %d borrowers %d (+%d coll-only) re-read %d reloads %d", a.Stats.Logs, b, c, a.Stats.Reread, a.Stats.Reloads)
			}
			fmt.Println(line + fmt.Sprintf(" · reorg undo %d", reorgs(y, a)))
		}
	}

	fmt.Printf("\n== summary\n")
	if y != nil {
		b, c := countPositions(y.S)
		fmt.Printf("%-28s %d markets, %d borrowers with debt, %d collateral-only\n", "morpho state", len(y.S.Markets), b, c)
		fmt.Printf("%-28s blocks %d, logs %d, repairs %d, reorg undo %d (OBSERVED)\n", "morpho live", y.Stats.Blocks, y.Stats.Logs, y.Stats.Repairs, y.Stats.Reverted)
		fmt.Printf("%-28s %d positions checked, %d mismatches (OBSERVED)\n", "morpho drift checks", mDrift, mDriftBad)
	}
	if a != nil {
		b, c := countAave(a.S)
		fmt.Printf("%-28s %d reserves, %d borrowers with debt, %d collateral-only\n", "aave state", len(a.S.Reserves), b, c)
		avg := time.Duration(0)
		if a.Stats.RereadRequests > 0 {
			avg = time.Duration(a.Stats.RereadTime / a.Stats.RereadRequests)
		}
		fmt.Printf("%-28s blocks %d, logs %d, accounts re-read %d (avg %s per re-read), failed re-reads %d, reserve reloads %d, unknown-id accounts %d (OBSERVED)\n",
			"aave live", a.Stats.Blocks, a.Stats.Logs, a.Stats.Reread, ms(avg), a.Stats.RereadFailed, a.Stats.Reloads, a.Stats.UnknownBits)
		fmt.Printf("%-28s %d accounts checked, %d mismatches; debt sums %d checked, %d mismatches (OBSERVED)\n",
			"aave drift checks", aDrift, aDriftBad, aSums+a.Stats.SumsChecked, aSumsBad+a.Stats.SumsBad)
	}
	if !caughtUp {
		fmt.Printf("%-28s NOT caught up: %d blocks applied, still behind the head\n", "catch-up", catchUpBlocks)
	}
	if len(lat) > 0 {
		p50, p95, max := pct(lat)
		fmt.Printf("%-28s p50 %s  p95 %s  max %s over %d blocks (OBSERVED; includes 1 eth_getLogs + Aave re-reads)\n",
			"head seen -> state updated", ms(p50), ms(p95), ms(max), len(lat))
	}
	stages.print(os.Stdout)
	fmt.Printf("%-28s %d blocks over 1 s; rpc 429s: hot %d, bulk %d; websocket reconnects %d (OBSERVED)\n", "hiccups",
		slow, hot.Stats.Throttled.Load(), rpc.Stats.Throttled.Load(), ws.Reconnects.Load())

	// one verdict, so one run answers "is this step done?"
	p95 := time.Duration(0)
	if len(lat) > 0 {
		_, p95, _ = pct(lat)
	}
	type check struct {
		name string
		ok   bool
		got  string
	}
	var checks []check
	if y != nil {
		checks = append(checks, check{"morpho exact (drift = 0)", mDrift > 0 && mDriftBad == 0, fmt.Sprintf("%d / %d", mDriftBad, mDrift)})
	}
	if a != nil {
		checks = append(checks,
			check{"aave exact (drift = 0)", aDrift > 0 && aDriftBad == 0, fmt.Sprintf("%d / %d", aDriftBad, aDrift)},
			check{"aave complete (debt sums)", aSums > 0 && aSumsBad == 0 && a.Stats.SumsBad == 0,
				fmt.Sprintf("%d / %d mismatches", aSumsBad+a.Stats.SumsBad, aSums+a.Stats.SumsChecked)})
	}
	checks = append(checks,
		check{"caught up with the head", caughtUp, fmt.Sprint(caughtUp)},
		check{"latency p95 < 1 s", len(lat) > 0 && p95 < time.Second, ms(p95)})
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

func reorgs(y *morphosync.Syncer, a *aavesync.Syncer) int {
	if y != nil {
		return y.Stats.Reverted
	}
	if a != nil {
		return a.Stats.Reverted
	}
	return 0
}

func printSums(when string, block uint64, reserves int, bad []aavesync.SumMismatch) {
	if len(bad) == 0 {
		fmt.Printf("debt sums aave %d/%d reserves: our users' scaled debt == scaledTotalSupply ✓  [EXACT at block %d]\n", reserves, reserves, block)
		return
	}
	fmt.Printf("debt sums aave %d of %d reserves DO NOT add up ✗ (%s, block %d): a borrower is missing\n", len(bad), reserves, when, block)
	for _, m := range bad {
		fmt.Printf("       %s: ours %s, scaledTotalSupply %s\n", m.Asset, m.Ours, m.Want)
	}
}

// blockLogs fetches the logs of one block ONCE (for every protocol's
// addresses), retrying a few times: a timeout must not kill the bot.
// Only the main loop uses it.
type blockLogs struct {
	hot   *eth.Client
	logf  func(string, ...any)
	addrs []func() []string // per protocol, read at fetch time (Aave adds tokens of new reserves)
	// WholeBlock (2026-11-07): ask for ALL logs of the block and filter here. dRPC's free nodes answered the
	// whole block in 91 ms (60 KB, OBSERVED) but timed out on the same call with our ~1,100-address filter:
	// 2,299 eth_getLogs in 15 min and not one block applied. The filter result is the same either way.
	WholeBlock bool
	// RangeWhole (2026-11-08): range following asks for EVERY log of the range (no address list) and filters here.
	// Chainstack free: <= 1,000 addresses per call (we have ~1,100) but whole blocks x 20 = 0.02 s (OBSERVED).
	RangeWhole bool

	hash string
	logs []eth.Log
	set  map[string]bool // the addresses the logs of hash were fetched for (X5: a pool added later is not in it)

	ahead     map[string][]eth.Log // prefetched blocks (by hash), used once
	aheadSet  map[string]bool
	fetchTime time.Duration // time spent waiting for log RPCs (OBSERVED)
	fetches   int
}

// prefetch fetches the logs of several blocks IN PARALLEL (by hash, so a
// reorg can never mix blocks): a bot that fell behind pays ~1 RTT, not N.
func (b *blockLogs) prefetch(ctx context.Context, hashes []string) {
	if len(hashes) < 2 || b.hot == nil {
		return
	}
	var all []string
	for _, f := range b.addrs {
		all = append(all, f()...)
	}
	// whole-block logs do not depend on the address list: blocks prefetched by an earlier round that stalled
	// (a throttled free RPC) are kept, so a retry fetches only the missing ones (2026-11-07)
	if !b.WholeBlock || b.ahead == nil || len(b.ahead) > 50_000 {
		b.ahead = map[string][]eth.Log{}
	}
	b.aheadSet = addrSet(all)
	todo := make([]string, 0, len(hashes))
	for _, h := range hashes {
		if _, ok := b.ahead[h]; !ok {
			todo = append(todo, h)
		}
	}
	t0 := time.Now()
	type res struct {
		hash string
		logs []eth.Log
		err  error
	}
	ch := make(chan res, len(todo))
	sem := make(chan struct{}, 8)
	for _, h := range todo {
		go func(h string) {
			sem <- struct{}{}
			defer func() { <-sem }()
			c, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			l, err := b.hot.LogsByBlockHash(c, h, b.filter(all))
			ch <- res{h, l, err}
		}(h)
	}
	for range todo {
		r := <-ch
		if r.err == nil { // a failed one is fetched again (with retries) by of()
			b.ahead[r.hash] = r.logs
		}
	}
	b.fetchTime += time.Since(t0)
	b.fetches++
}

func (b *blockLogs) of(ctx context.Context, hash string, want ...string) ([]eth.Log, error) {
	if l, ok := b.ahead[hash]; ok && hash != b.hash {
		delete(b.ahead, hash)
		b.hash, b.logs, b.set = hash, l, b.aheadSet
	}
	if hash != b.hash {
		t0 := time.Now()
		defer func() { b.fetchTime += time.Since(t0); b.fetches++ }()
		var all []string
		for _, f := range b.addrs {
			all = append(all, f()...)
		}
		var err error
		var logs []eth.Log
		for try := 0; try < 4 && ctx.Err() == nil; try++ {
			c, cancel := context.WithTimeout(ctx, 5*time.Second)
			logs, err = b.hot.LogsByBlockHash(c, hash, b.filter(all))
			cancel()
			if err == nil {
				break
			}
			b.logf("      logs of %s failed (try %d/4): %v", hash[:min(10, len(hash))], try+1, err)
		}
		if err != nil {
			return nil, err
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		b.hash, b.logs, b.set = hash, logs, addrSet(all)
	}
	set := make(map[string]bool, len(want))
	for _, w := range want {
		set[strings.ToLower(w)] = true
	}
	var out []eth.Log
	for _, l := range b.logs {
		if set[l.Address] {
			out = append(out, l)
		}
	}
	return out, nil
}

// filter: the address list sent with eth_getLogs (nil = the whole block's logs, filtered here by of()).
func (b *blockLogs) filter(all []string) []string {
	if b.WholeBlock {
		return nil
	}
	return all
}

func addrSet(as []string) map[string]bool {
	m := make(map[string]bool, len(as))
	for _, a := range as {
		m[strings.ToLower(a)] = true
	}
	return m
}

// fetchedFor: the addresses whose logs of hash we hold (nil = that block is not the current one).
func (b *blockLogs) fetchedFor(hash string) map[string]bool {
	if hash != b.hash {
		return nil
	}
	return b.set
}

// all returns every followed log of the block (fetched once, like of).
func (b *blockLogs) all(ctx context.Context, hash string) ([]eth.Log, error) {
	if _, err := b.of(ctx, hash); err != nil {
		return nil, err
	}
	return b.logs, nil
}

// scanHyperSync runs ONE HyperSync query over [from, to]. Each page goes to
// add (which returns a short progress text) as it arrives; save runs every
// 30 s, so Ctrl-C (or a crash) keeps what was already scanned.
func scanHyperSync(ctx context.Context, hs *hypersync.Client, name string, f eth.LogFilter, fields []string,
	add func(page []eth.Log, next uint64) string, save func() error, logf func(string, ...any)) (int, error) {
	nLogs := 0
	lastPrint, lastSave := time.Now(), time.Now()
	t0 := time.Now()
	req0, thr0 := hs.Requests, hs.Throttled
	hs.Logf = logf
	hs.Progress = func(page []eth.Log, next, to uint64) {
		nLogs += len(page)
		text := add(page, next)
		if time.Since(lastSave) >= 30*time.Second {
			lastSave = time.Now()
			if err := save(); err != nil {
				logf("      save cache: %v", err)
			}
		}
		if time.Since(lastPrint) >= 30*time.Second || next > to {
			lastPrint = time.Now()
			done := float64(min(next, to+1)-f.FromBlock) / float64(to+1-f.FromBlock)
			eta := "?"
			if done > 0.001 {
				eta = (time.Duration(float64(time.Since(t0)) * (1 - done) / done)).Round(time.Second).String()
			}
			logf("      discover %s %5.1f%%  block %d  logs %d  %s  requests %d (429: %d, gap %s)  ETA ~%s",
				name, 100*done, min(next, to), nLogs, text, hs.Requests-req0, hs.Throttled-thr0,
				hs.Gap().Round(100*time.Millisecond), eta)
		}
	}
	defer func() { hs.Progress = nil }()
	_, err := hs.GetLogsFields(ctx, f, fields)
	return nLogs, err
}

// discover loads the Morpho cache, scans only the blocks it does not cover
// yet (plus a small rescan for reorgs) in ONE HyperSync query, saves it,
// and returns markets + pairs up to block snapN.
func discover(ctx context.Context, chainID uint64, rpc *eth.Client, hs *hypersync.Client, morphoAddr, cachePath string,
	snapN uint64, logf func(string, ...any)) (*morphosync.Discovery, []morpho.PosKey, error) {
	d, err := morphosync.LoadDiscovery(cachePath, chainID, morphoAddr)
	if err != nil {
		return nil, nil, err
	}
	if d.FromBlock == 0 {
		if d.FromBlock, err = deployBlock(ctx, rpc, morphoAddr, snapN); err != nil {
			return nil, nil, err
		}
		logf("      morpho deployed at block %d (eth_getCode binary search); scanning from there", d.FromBlock)
	}
	from := d.NextFrom()
	if d.ToBlock > 0 {
		logf("      cache %s: %d markets, %d pairs up to block %d; scanning %d..%d",
			cachePath, len(d.CreateLogs), len(d.Pairs), d.ToBlock, from, snapN)
	}
	if from <= snapN {
		var newM, newP int
		save := func() error { return d.Save(cachePath) }
		n, err := scanHyperSync(ctx, hs, "morpho", eth.LogFilter{FromBlock: from, ToBlock: snapN,
			Addresses: []string{morphoAddr}, Topics: [][]string{morphosync.DiscoverTopics}}, morphosync.DiscoverFields,
			func(page []eth.Log, next uint64) string {
				m, p := d.Add(page)
				newM, newP = newM+m, newP+p
				d.ToBlock = next - 1
				return fmt.Sprintf("markets %d  pairs %d", len(d.CreateLogs), len(d.Pairs))
			}, save, logf)
		if err != nil {
			if d.ToBlock > 0 {
				if serr := save(); serr == nil {
					logf("      saved progress up to block %d in %s; rerun continues from there", d.ToBlock, cachePath)
				}
			}
			return nil, nil, err
		}
		d.ToBlock = snapN
		if err := save(); err != nil {
			return nil, nil, fmt.Errorf("save cache: %w", err)
		}
		logf("      scanned %d logs: +%d markets, +%d pairs; saved %s", n, newM, newP, cachePath)
	}
	pairs, err := d.Keys()
	return d, pairs, err
}

// discoverAave is discover for the Aave Pool: every Borrow onBehalfOf.
func discoverAave(ctx context.Context, chainID uint64, rpc *eth.Client, hs *hypersync.Client, pool, cachePath string,
	snapN uint64, logf func(string, ...any)) ([]aave.Addr, error) {
	d, err := aavesync.LoadDiscovery(cachePath, chainID, pool)
	if err != nil {
		return nil, err
	}
	if d.FromBlock == 0 {
		if d.FromBlock, err = deployBlock(ctx, rpc, pool, snapN); err != nil {
			return nil, err
		}
		logf("      aave pool deployed at block %d (eth_getCode binary search); scanning from there", d.FromBlock)
	}
	from := d.NextFrom()
	if d.ToBlock > 0 {
		logf("      cache %s: %d accounts up to block %d; scanning %d..%d", cachePath, len(d.Users), d.ToBlock, from, snapN)
	}
	if from <= snapN {
		newU := 0
		save := func() error { return d.Save(cachePath) }
		n, err := scanHyperSync(ctx, hs, "aave", eth.LogFilter{FromBlock: from, ToBlock: snapN,
			Addresses: []string{pool}, Topics: [][]string{aavesync.DiscoverTopics}}, aavesync.DiscoverFields,
			func(page []eth.Log, next uint64) string {
				newU += d.Add(page)
				d.ToBlock = next - 1
				return fmt.Sprintf("accounts %d", len(d.Users))
			}, save, logf)
		if err != nil {
			if d.ToBlock > 0 {
				if serr := save(); serr == nil {
					logf("      saved progress up to block %d in %s; rerun continues from there", d.ToBlock, cachePath)
				}
			}
			return nil, err
		}
		d.ToBlock = snapN
		if err := save(); err != nil {
			return nil, fmt.Errorf("save cache: %w", err)
		}
		logf("      scanned %d logs: +%d accounts; saved %s", n, newU, cachePath)
	}
	return d.Addrs()
}

// deployBlock finds where a contract's code first appears (eth_getCode
// binary search), so HyperSync skips the empty blocks before it.
func deployBlock(ctx context.Context, rpc *eth.Client, addr string, head uint64) (uint64, error) {
	hasCode := func(c context.Context, n uint64) (bool, error) {
		var code string
		err := rpc.Call(c, "eth_getCode", []any{addr, eth.Qty(n)}, &code)
		return code != "" && code != "0x", err
	}
	n, err := morphosync.DeployBlock(ctx, hasCode, 0, head)
	if err != nil {
		return 0, fmt.Errorf("find deploy block of %s: %w", addr, err)
	}
	return n, nil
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

func countAave(s *aave.State) (borrowers, collOnly int) {
	for _, u := range s.Users {
		if u.Borrowing() {
			borrowers++
		} else {
			collOnly++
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

// aaveSample: same idea for Aave accounts.
func aaveSample(a *aavesync.Syncer, n int) []aave.Addr {
	seen := map[aave.Addr]bool{}
	var out []aave.Addr
	for i := len(a.Touched) - 1; i >= 0 && len(out) < n/2; i-- {
		if u := a.Touched[i]; !seen[u] {
			seen[u] = true
			out = append(out, u)
		}
	}
	for u, x := range a.S.Users {
		if len(out) >= n {
			break
		}
		if !seen[u] && x.Borrowing() {
			seen[u] = true
			out = append(out, u)
		}
	}
	return out
}
