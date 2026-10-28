package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/chainconf"
	"github.com/dumidu/mev-sim/internal/eth"
)

// heads follows new blocks from the websocket and from polling at the same
// time, keeps the canonical chain (reorgs, gaps) and measures which source
// sees each block first. Read-only: it never sends a transaction.
func cmdHeads(args []string) int {
	fs := flag.NewFlagSet("heads", flag.ExitOnError)
	path := fs.String("config", "config/base.json", "chain config")
	dur := fs.Duration("duration", 2*time.Minute, "how long to run (0 = until Ctrl-C)")
	pollEvery := fs.Duration("poll", 100*time.Millisecond, "poll interval of the backup path")
	quiet := fs.Bool("quiet", false, "print only the summary")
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
	wsURL, _ := cfg.WSURL()
	logf := func(format string, a ...any) { fmt.Fprintln(os.Stderr, cfg.Redact(fmt.Sprintf(format, a...))) }

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM) // SIGTERM = docker stop: still write the report
	defer stop()
	if *dur > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *dur)
		defer cancel()
	}

	rpc := eth.NewClient(httpURL)
	rpc.MaxRetries = 1
	tracker := chain.NewTracker(256, func(c context.Context, hash string) (chain.Header, error) {
		c, cancel := context.WithTimeout(c, 3*time.Second)
		defer cancel()
		return chain.HeaderBy(c, rpc, "eth_getBlockByHash", hash)
	})

	wsCh, pollCh := make(chan chain.Header, 64), make(chan chain.Header, 64)
	ws := &chain.WSHeads{URL: wsURL, Out: wsCh, Stale: 30 * time.Second, Logf: logf}
	go ws.Run(ctx)
	go chain.Poll(ctx, rpc, *pollEvery, pollCh, logf)

	// One goroutine (this one) owns the tracker and all stats: no locks.
	type seen struct {
		ts       uint64
		ws, poll time.Time
	}
	blocks := map[uint64]*seen{}
	mark := func(h chain.Header, fromWS bool) {
		s := blocks[h.Number]
		if s == nil {
			s = &seen{ts: h.Timestamp}
			blocks[h.Number] = s
		}
		if fromWS && s.ws.IsZero() {
			s.ws = h.SeenAt
		}
		if !fromWS && s.poll.IsZero() {
			s.poll = h.SeenAt
		}
	}
	var reorgs, filled, resyncs int
	handle := func(h chain.Header, src string) {
		mark(h, src == "ws")
		ch, err := tracker.Add(ctx, h)
		if err != nil {
			if ctx.Err() == nil {
				logf("tracker: %v (resync: starting a new chain view)", err)
				resyncs++
				tracker = chain.NewTracker(256, tracker.Fetch)
				tracker.Add(ctx, h)
			}
			return
		}
		if len(ch.Reverted) > 0 {
			reorgs++
			fmt.Printf("REORG  dropped %d blocks (%d..%d), new tip %d\n", len(ch.Reverted),
				ch.Reverted[len(ch.Reverted)-1].Number, ch.Reverted[0].Number, h.Number)
		}
		if len(ch.Applied) > 1 {
			filled += len(ch.Applied) - 1
		}
		if !*quiet {
			for _, a := range ch.Applied {
				via := src
				if a.Hash != h.Hash {
					via = "fetched (gap/reorg)"
				}
				fmt.Printf("block %d  %s  +%s after timestamp  via %s\n", a.Number, a.Hash[:10],
					ms(h.SeenAt.Sub(time.Unix(int64(a.Timestamp), 0))), via)
			}
		}
	}

	fmt.Printf("following %s heads: websocket + poll every %s (Ctrl-C to stop)\n", cfg.Chain, *pollEvery)
loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case h := <-wsCh:
			handle(h, "ws")
		case h := <-pollCh:
			handle(h, "poll")
		}
	}

	var wsAfter, pollAfter, lead []time.Duration
	wsFirst, pollFirst := 0, 0
	for _, s := range blocks {
		t := time.Unix(int64(s.ts), 0)
		if !s.ws.IsZero() {
			wsAfter = append(wsAfter, s.ws.Sub(t))
		}
		if !s.poll.IsZero() {
			pollAfter = append(pollAfter, s.poll.Sub(t))
		}
		if !s.ws.IsZero() && !s.poll.IsZero() {
			lead = append(lead, s.poll.Sub(s.ws))
			if s.ws.Before(s.poll) {
				wsFirst++
			} else {
				pollFirst++
			}
		}
	}
	fmt.Printf("\n== summary (%d blocks, tip %d)\n", len(blocks), tracker.Tip().Number)
	show := func(name string, v []time.Duration, label string) {
		if len(v) == 0 {
			fmt.Printf("%-30s none\n", name)
			return
		}
		p50, p95, max := pct(v)
		fmt.Printf("%-30s p50 %s  p95 %s  max %s  (%d blocks, %s)\n", name, ms(p50), ms(p95), ms(max), len(v), label)
	}
	show("websocket: after timestamp", wsAfter, "ESTIMATED, 1 s timestamps")
	show("poll: after timestamp", pollAfter, "ESTIMATED, 1 s timestamps")
	show("poll minus websocket", lead, "OBSERVED; > 0 = websocket faster")
	fmt.Printf("%-30s websocket %d, poll %d (OBSERVED)\n", "first to see a block", wsFirst, pollFirst)
	fmt.Printf("%-30s reorgs %d, gap blocks filled %d, resyncs %d, ws reconnects %d\n", "events", reorgs, filled, resyncs, ws.Reconnects.Load())
	return 0
}
