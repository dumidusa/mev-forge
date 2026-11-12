package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/morphosync"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
)

type fakeHS struct {
	ranges    [][2]uint64
	scannedTo uint64 // 0 = always the range's end
	behindAt  uint64 // a query whose end is >= this stops here (HyperSync trails the chain)
	err       error
}

func (f *fakeHS) GetLogsFields(_ context.Context, q eth.LogFilter, fields []string) ([]eth.Log, error) {
	f.ranges = append(f.ranges, [2]uint64{q.FromBlock, q.ToBlock})
	if f.err != nil {
		return nil, f.err
	}
	f.scannedTo = q.ToBlock
	if f.behindAt > 0 && q.ToBlock >= f.behindAt {
		f.scannedTo = f.behindAt - 1
	}
	return []eth.Log{{BlockNumber: q.FromBlock}, {BlockNumber: q.ToBlock}}, nil // one log at each end of the chunk
}

// The catch-up is cut in chunks (bounded memory), every log reaches the caller, and a HyperSync that is behind
// the chain is an error - never "no logs".
func TestPosCacheSourceChunksAndNeverTrustsAShortScan(t *testing.T) {
	hs := &fakeHS{}
	src := posCacheSource(nil, hs, func() uint64 { return hs.scannedTo }, 10, func(string, ...any) {})
	var got []uint64
	err := src.Logs(context.Background(), 101, 125, []string{"0xa"}, []string{"0xt"}, func(l eth.Log) { got = append(got, l.BlockNumber) })
	if err != nil {
		t.Fatal(err)
	}
	want := [][2]uint64{{101, 110}, {111, 120}, {121, 125}}
	if len(hs.ranges) != 3 || hs.ranges[0] != want[0] || hs.ranges[1] != want[1] || hs.ranges[2] != want[2] {
		t.Fatalf("ranges %v, want %v", hs.ranges, want)
	}
	if len(got) != 6 || got[0] != 101 || got[5] != 125 {
		t.Fatalf("logs %v", got)
	}

	hs = &fakeHS{behindAt: 118}
	src = posCacheSource(nil, hs, func() uint64 { return hs.scannedTo }, 10, func(string, ...any) {})
	err = src.Logs(context.Background(), 101, 125, nil, nil, func(eth.Log) {})
	if err == nil || !strings.Contains(err.Error(), "up to 117 only") {
		t.Fatalf("a scan that stopped at block 117 must fail, got %v", err)
	}

	hs = &fakeHS{err: errors.New("http 503")}
	src = posCacheSource(nil, hs, func() uint64 { return hs.scannedTo }, 10, func(string, ...any) {})
	if err = src.Logs(context.Background(), 101, 125, nil, nil, func(eth.Log) {}); err == nil {
		t.Fatal("want the HyperSync error")
	}
}

// At exit the cache is only written at a block whose hash the next start can check.
func TestSavePosCachesAtExitNeedsARealBlockHash(t *testing.T) {
	path := filepath.Join(t.TempDir(), "morpho.json")
	y := &morphosync.Syncer{S: morpho.NewState(), Logs: func(context.Context, string) ([]eth.Log, error) { return nil, nil }}
	var said []string
	logf := func(f string, a ...any) { said = append(said, f) }

	savePosCachesAtExit(8453, y, nil, path, nil, nil, "", logf) // nothing applied yet
	if _, err := os.Stat(path); err == nil {
		t.Fatal("no block applied: nothing to save")
	}
	// range following: a block with none of our logs has a placeholder hash
	if err := y.ApplyBlock(context.Background(), chain.Header{Number: 7, Hash: placeholderHash(7)}); err != nil {
		t.Fatal(err)
	}
	savePosCachesAtExit(8453, y, nil, path, nil, nil, "", logf)
	if _, err := os.Stat(path); err == nil {
		t.Fatal("a placeholder hash cannot be checked on the next start: must not be saved")
	}
	if err := y.ApplyBlock(context.Background(), chain.Header{Number: 8, Hash: "0xabc"}); err != nil {
		t.Fatal(err)
	}
	savePosCachesAtExit(8453, y, nil, path, nil, nil, "", logf)
	c, err := morphosync.LoadCache(path)
	if err != nil || c == nil || c.Block != 8 || c.Hash != "0xabc" || c.ChainID != 8453 {
		t.Fatalf("cache %+v %v", c, err)
	}
	if len(said) != 3 {
		t.Fatalf("every exit says what happened to the cache: %v", said)
	}
}

func TestRestoreText(t *testing.T) {
	got := restoreText(true, 100, 10, 8, 5, 200, 26, "pairs", "sums OK", "", 0, nil, "data/x.json")
	if got != "resumed from block 100 (+10 blocks, 8 logs): 5 of 26 pairs re-read, sums OK, 200 untouched sampled == chain · saved data/x.json" {
		t.Fatal(got)
	}
	if got = restoreText(false, 0, 0, 0, 0, 0, 26, "pairs", "", "no cache file yet", 0, nil, "data/x.json"); got != "full snapshot (no cache file yet) · saved data/x.json" {
		t.Fatal(got)
	}
	if got = restoreText(false, 0, 0, 0, 0, 0, 26, "pairs", "", "no cache file yet", 2, nil, "p"); !strings.Contains(got, "NOT saved: 2 sums") {
		t.Fatal(got)
	}
}
