package main

import (
	"context"
	"fmt"
	"time"

	"github.com/dumidu/mev-sim/internal/aavesync"
	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/morphosync"
	"github.com/dumidu/mev-sim/internal/protocols/aave"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/dumidu/mev-sim/internal/snapcache"
)

// Position cache for `detect` (2026-11-11). Start on the Oracle E5 at -rps 2 took 27 min: morpho snapshot
// 5m45s + aave snapshot 19m32s for 62k borrowers (OBSERVED). The snapshots are now saved in data/ with their
// block; a restart loads them, asks HyperSync which accounts have a log since, re-reads only those, and
// proves the result (debt / share sums + a sample against the chain). Any doubt -> the full snapshot, as
// before. How it stays exact: internal/aavesync/cache.go, internal/morphosync/cache.go.
//
// Written at start (the snapshot block) and at exit (the last fully applied block, when it has a real hash).

// posCacheFields: what the catch-up needs from HyperSync (no data, no hashes: small pages)
var posCacheFields = []string{"block_number", "address", "topic0", "topic1", "topic2", "topic3"}

// posCacheChunk: blocks per HyperSync query. The client returns a query's logs in one slice, so the range is
// cut: a restart after days never holds more than one chunk (50,000 Base blocks = 2.8 h) in memory.
const posCacheChunk = 50_000

// hsRangeLogs: the logs of a block range from one HyperSync client, complete or an error.
type hsRangeLogs interface {
	GetLogsFields(ctx context.Context, f eth.LogFilter, fields []string) ([]eth.Log, error)
}

// posCacheSource: headers from the bulk RPC, catch-up logs from HyperSync. scannedTo reports how far the
// newest query really got (HyperSync can trail the chain; "no logs" must never mean "not indexed yet").
func posCacheSource(rpc *eth.Client, hs hsRangeLogs, scannedTo func() uint64, chunk uint64, logf func(string, ...any)) snapcache.Source {
	return snapcache.Source{
		Canonical: func(ctx context.Context, n uint64) (string, error) {
			h, err := chain.HeaderBy(ctx, rpc, "eth_getBlockByNumber", eth.Qty(n))
			return h.Hash, err
		},
		Logs: func(ctx context.Context, from, to uint64, addrs, topic0 []string, each func(eth.Log)) error {
			t0, last, n := time.Now(), time.Now(), 0
			for lo := from; lo <= to; lo += chunk {
				hi := min(lo+chunk-1, to)
				logs, err := hs.GetLogsFields(ctx, eth.LogFilter{FromBlock: lo, ToBlock: hi, Addresses: addrs, Topics: [][]string{topic0}}, posCacheFields)
				if err != nil {
					return err
				}
				if got := scannedTo(); got < hi {
					return fmt.Errorf("hypersync has blocks up to %d only, the catch-up needs %d", got, hi)
				}
				for _, l := range logs {
					each(l)
				}
				n += len(logs)
				if time.Since(last) >= 30*time.Second {
					last = time.Now()
					logf("      pos-cache catch-up %5.1f%%  block %d  logs %d  %s", 100*float64(hi+1-from)/float64(to+1-from), hi, n, time.Since(t0).Round(time.Second))
				}
			}
			return nil
		}}
}

// restoreText: one line for the start log (what was skipped and what proves it, or why not).
func restoreText(resumed bool, from, blocks uint64, logs, reread, sampled, total int, unit, proof, why string, sumsBad int, saveErr error, path string) string {
	var s string
	if resumed {
		s = fmt.Sprintf("resumed from block %d (+%d blocks, %d logs): %d of %d %s re-read, %s, %d untouched sampled == chain",
			from, blocks, logs, reread, total, unit, proof, sampled)
	} else {
		s = "full snapshot (" + why + ")"
	}
	switch {
	case sumsBad > 0:
		return s + fmt.Sprintf(" · NOT saved: %d sums do not add up (such a cache could not be proven later)", sumsBad)
	case saveErr != nil:
		return s + fmt.Sprintf(" · NOT saved: %v", saveErr)
	}
	return s + " · saved " + path
}

func morphoRestoreText(ri morphosync.RestoreInfo, pairs int, path string) string {
	return restoreText(ri.Resumed, ri.FromBlock, ri.Blocks, ri.Logs, ri.Reread, ri.Sampled, pairs, "pairs",
		"borrow shares == totalBorrowShares in every market", ri.Why, ri.SumsBad, ri.SaveErr, path)
}

func aaveRestoreText(ri aavesync.RestoreInfo, sums []aavesync.SumMismatch, users int, path string) string {
	return restoreText(ri.Resumed, ri.FromBlock, ri.Blocks, ri.Logs, ri.Reread, ri.Sampled, users, "accounts",
		"debt sums == scaledTotalSupply in every reserve", ri.Why, len(sums), ri.SaveErr, path)
}

// savePosCachesAtExit writes both caches at the block the state is exactly at, so the next start catches up
// only the blocks it was down for. Skipped (the file from the start stays) when the state is in between two
// blocks, an Aave account waits for a re-read, or the block has no real hash (range following gives a block
// with none of our logs a placeholder: its hash could not be checked on the next start).
func savePosCachesAtExit(chainID uint64, msy *morphosync.Syncer, pairs []morpho.PosKey, mPath string,
	as *aavesync.Syncer, users []aave.Addr, aPath string, logf func(string, ...any)) {
	usable := func(h chain.Header, ok bool) bool { return ok && h.Hash != placeholderHash(h.Number) }
	if h, ok := msy.ExactAt(); usable(h, ok) {
		if err := msy.Checkpoint(chainID, h, pairs).Save(mPath); err != nil {
			logf("pos-cache morpho not saved at exit: %v", err)
		} else {
			logf("pos-cache morpho saved at block %d (%d positions) -> %s", h.Number, len(msy.S.Positions), mPath)
		}
	} else {
		logf("pos-cache morpho: not at a block we can prove later (exact %v); the file from the start stays", ok)
	}
	if as == nil {
		return
	}
	if h, ok := as.ExactAt(); usable(h, ok) {
		if err := as.Checkpoint(chainID, h, users).Save(aPath); err != nil {
			logf("pos-cache aave not saved at exit: %v", err)
		} else {
			logf("pos-cache aave saved at block %d (%d accounts) -> %s", h.Number, len(as.S.Users), aPath)
		}
	} else {
		logf("pos-cache aave: not at a block we can prove later (exact %v, %d accounts waiting); the file from the start stays", ok, as.Dirty())
	}
}
