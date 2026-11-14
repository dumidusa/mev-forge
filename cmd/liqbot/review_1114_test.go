package main

import (
	"context"
	"testing"

	"github.com/dumidu/mev-sim/internal/multicall"
	"github.com/dumidu/mev-sim/internal/oracle"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
)

// Review 2026-11-14 (dashboard "read-only"). /state shows each lane's pair: the HTTP goroutine read the scanner's
// token map (detector.meta) while the scanner adds tokens to it when a market is created or gets its first
// borrower (trackMarket). An unsynchronised map read + write is a data race; Go can stop the whole process on it
// ("fatal error: concurrent map read and map write") = the live bot down because a page was open.
// Run with -race: before the fix this test reports the race.
func TestDashboardSymbolsDoNotRaceWithANewMarket(t *testing.T) {
	weth := oracle.Addr{0x42}
	d := &detector{meta: map[oracle.Addr]tokenMeta{weth: {symbol: "WETH", decimals: 18, ok: true}}}
	read := func(_ context.Context, calls []multicall.Call, _ string) ([]multicall.Result, error) {
		return make([]multicall.Result, len(calls)), nil // no answer: the token keeps its address as the symbol
	}
	done := make(chan struct{})
	go func() { // the scanner: 500 new tokens, one market at a time
		defer close(done)
		for i := 0; i < 500; i++ {
			d.learnMeta(context.Background(), read, []oracle.Addr{{0x01, byte(i), byte(i >> 8)}}, "0xhash")
		}
	}()
	for { // the dashboard: /state asks for a lane's symbols
		select {
		case <-done:
			if len(d.meta) != 501 || d.dashSym(morpho.Addr(weth)) != "WETH" {
				t.Fatalf("meta has %d tokens, WETH = %q", len(d.meta), d.dashSym(morpho.Addr(weth)))
			}
			return
		default:
			if got := d.dashSym(morpho.Addr(weth)); got != "WETH" {
				t.Fatalf("symbol %q", got)
			}
		}
	}
}
