// Package morphosync keeps a live, exact copy of every Morpho Blue borrower:
// snapshot at one block (eth_call via Multicall3), then apply each new
// block's logs, undo reorged blocks, repair anything inconsistent from the
// chain, and prove exactness with a drift check.
package morphosync

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/multicall"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
)

type Syncer struct {
	S         *morpho.State
	RPC       multicall.Caller
	Logs      func(ctx context.Context, blockHash string) ([]eth.Log, error) // Morpho logs of one block
	Morpho    string
	Multicall string
	Batch     int // calls per multicall
	Parallel  int // multicalls in flight during the snapshot

	Stats   Stats
	Touched []morpho.PosKey // positions changed by recent blocks (newest last, capped), for drift checks

	BlockTouched []morpho.PosKey // positions the last ApplyBlock changed (the detector re-sorts only these)
	BlockCreated []morpho.ID     // markets created by the last ApplyBlock (W2.5 new-market watcher)

	at chain.Header // the block the state is at after the last fully applied block (zero = not known)
}

const maxTouched = 1000

type Stats struct {
	Blocks, Logs, Reverted, Repairs int
	DriftChecked, DriftBad          int
}

// blockTag is the EIP-1898 form: read state exactly at this block.
func blockTag(hash string) map[string]any { return map[string]any{"blockHash": hash} }

// Snapshot loads markets (from CreateMarket logs) and the exact state of
// every market and candidate position at one block.
func (y *Syncer) Snapshot(ctx context.Context, createLogs []eth.Log, pairs []morpho.PosKey, blockHash string, progress func(done, total int)) error {
	for _, l := range createLogs {
		if err := y.S.Apply(l, 0); err != nil {
			return err
		}
	}
	ids := make([]morpho.ID, 0, len(y.S.Markets))
	for id := range y.S.Markets {
		ids = append(ids, id)
	}
	calls := make([]multicall.Call, 0, len(ids)+len(pairs))
	for _, id := range ids {
		calls = append(calls, multicall.Call{Target: y.Morpho, Data: morpho.MarketCall(id)})
	}
	for _, k := range pairs {
		calls = append(calls, multicall.Call{Target: y.Morpho, Data: morpho.PositionCall(k)})
	}
	res, err := y.batch(ctx, calls, blockHash, progress)
	if err != nil {
		return err
	}
	for i, id := range ids {
		if !res[i].OK {
			return fmt.Errorf("market(%s) failed", id)
		}
		if err := morpho.ParseMarketTotals(res[i].Data, y.S.Markets[id]); err != nil {
			return err
		}
	}
	for j, k := range pairs {
		r := res[len(ids)+j]
		if !r.OK {
			return fmt.Errorf("position(%s, %s) failed", k.Market, k.User)
		}
		if _, ok := y.S.Markets[k.Market]; !ok {
			continue // collateral sent to a market we do not know: impossible on Morpho, ignore
		}
		p, err := morpho.ParsePosition(r.Data)
		if err != nil {
			return err
		}
		y.S.SetPosition(k, p)
	}
	return nil
}

// batch runs calls in chunks, a few chunks in parallel, keeping order.
func (y *Syncer) batch(ctx context.Context, calls []multicall.Call, blockHash string, progress func(done, total int)) ([]multicall.Result, error) {
	size, par := max(y.Batch, 1), max(y.Parallel, 1)
	out := make([]multicall.Result, len(calls))
	var mu sync.Mutex
	var firstErr error
	done := 0
	sem := make(chan struct{}, par)
	var wg sync.WaitGroup
	for from := 0; from < len(calls); from += size {
		to := min(from+size, len(calls))
		sem <- struct{}{}
		wg.Add(1)
		go func(from, to int) {
			defer func() { <-sem; wg.Done() }()
			r, err := multicall.Do(ctx, y.RPC, y.Multicall, calls[from:to], blockTag(blockHash))
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if firstErr == nil {
					firstErr = fmt.Errorf("multicall %d..%d: %w", from, to, err)
				}
				return
			}
			copy(out[from:to], r)
			done += to - from
			if progress != nil {
				progress(done, len(calls))
			}
		}(from, to)
	}
	wg.Wait()
	return out, firstErr
}

// ApplyBlock applies one canonical block. A market whose logs do not fit our
// copy (ErrInconsistent / ErrUnknownMarket) is re-read from the chain at
// this block, together with every position the block touched in it.
func (y *Syncer) ApplyBlock(ctx context.Context, h chain.Header) error {
	logs, err := y.Logs(ctx, h.Hash)
	if err != nil {
		return fmt.Errorf("logs of block %d: %w", h.Number, err)
	}
	y.at = chain.Header{} // in between two blocks until the end of this function
	y.S.BeginBlock(h.Number)
	y.BlockTouched, y.BlockCreated = y.BlockTouched[:0], y.BlockCreated[:0]
	touched := map[morpho.ID]map[morpho.PosKey]bool{}
	broken := map[morpho.ID]bool{}
	for _, l := range logs {
		id, k, hasPos, ok := morpho.LogKey(l)
		if !ok {
			continue
		}
		if touched[id] == nil {
			touched[id] = map[morpho.PosKey]bool{}
		}
		if len(l.Topics) > 0 && strings.EqualFold(l.Topics[0], morpho.TopicCreateMarket) {
			if _, known := y.S.Markets[id]; !known {
				y.BlockCreated = append(y.BlockCreated, id)
			}
		}
		if hasPos {
			if !touched[id][k] {
				y.BlockTouched = append(y.BlockTouched, k)
			}
			touched[id][k] = true
			y.Touched = append(y.Touched, k)
			if len(y.Touched) > maxTouched {
				y.Touched = y.Touched[len(y.Touched)-maxTouched:]
			}
		}
		y.Stats.Logs++
		if broken[id] {
			continue // will be re-read from the chain below
		}
		if err := y.S.Apply(l, h.Timestamp); err != nil {
			if !errors.Is(err, morpho.ErrInconsistent) && !errors.Is(err, morpho.ErrUnknownMarket) {
				return fmt.Errorf("block %d log %d: %w", h.Number, l.LogIndex, err)
			}
			broken[id] = true
		}
	}
	for id := range broken {
		if err := y.repair(ctx, id, touched[id], h.Hash); err != nil {
			return fmt.Errorf("repair %s at block %d: %w", id, h.Number, err)
		}
		y.Stats.Repairs++
	}
	y.Stats.Blocks++
	y.at = h
	return nil
}

// ExactAt is the block the state is exact at, for a Checkpoint while following. ok is false in between two
// blocks (a failed apply, a reorg undo) and before the first applied block (the snapshot block: Restore saved
// that one already).
func (y *Syncer) ExactAt() (chain.Header, bool) { return y.at, y.at.Hash != "" }

func (y *Syncer) repair(ctx context.Context, id morpho.ID, keys map[morpho.PosKey]bool, blockHash string) error {
	calls := []multicall.Call{
		{Target: y.Morpho, Data: morpho.ParamsCall(id)},
		{Target: y.Morpho, Data: morpho.MarketCall(id)},
	}
	list := make([]morpho.PosKey, 0, len(keys))
	for k := range keys {
		list = append(list, k)
		calls = append(calls, multicall.Call{Target: y.Morpho, Data: morpho.PositionCall(k)})
	}
	res, err := multicall.Do(ctx, y.RPC, y.Multicall, calls, blockTag(blockHash))
	if err != nil {
		return err
	}
	for _, r := range res {
		if !r.OK {
			return fmt.Errorf("a view call failed")
		}
	}
	var m morpho.Market
	if m.Params, err = morpho.ParseParams(res[0].Data); err != nil {
		return err
	}
	if m.Params.ID() != id {
		return fmt.Errorf("chain params do not hash to %s", id)
	}
	if err := morpho.ParseMarketTotals(res[1].Data, &m); err != nil {
		return err
	}
	if _, known := y.S.Markets[id]; known {
		if err := y.S.SetMarketTotals(id, m); err != nil {
			return err
		}
	} else {
		y.S.AddMarket(id, m)
	}
	for i, k := range list {
		p, err := morpho.ParsePosition(res[2+i].Data)
		if err != nil {
			return err
		}
		y.S.SetPosition(k, p)
	}
	return nil
}

// Revert undoes reorged blocks (newest first, as chain.Change gives them).
func (y *Syncer) Revert(hs []chain.Header) {
	if len(hs) > 0 {
		y.at = chain.Header{} // back at the fork point: known again after the next applied block
	}
	for _, h := range hs {
		y.S.Revert(h.Number)
		y.Stats.Reverted++
	}
}

// Mismatch is one difference between our copy and the chain.
type Mismatch struct {
	What       string
	Ours, Want string
}

// DriftCheck re-reads keys (and their markets) from the chain at blockHash
// and compares them with our state, field by field.
func (y *Syncer) DriftCheck(ctx context.Context, keys []morpho.PosKey, blockHash string) ([]Mismatch, error) {
	bad, err := y.PrepareDrift(keys, blockHash).Run(ctx)
	if err == nil {
		y.Stats.DriftChecked += len(keys)
		y.Stats.DriftBad += len(bad)
	}
	return bad, err
}

// DriftJob is a drift check split in two: PrepareDrift copies our values
// (fast, on the main loop); Run does the RPC and the compare and may run
// in another goroutine, so a slow eth_call never delays new blocks.
type DriftJob struct {
	y         *Syncer
	blockHash string
	keys      []morpho.PosKey
	ids       []morpho.ID
	markets   []*morpho.Market // our copies; nil = missing
	positions []morpho.Position
}

func (y *Syncer) PrepareDrift(keys []morpho.PosKey, blockHash string) *DriftJob {
	j := &DriftJob{y: y, blockHash: blockHash, keys: keys}
	idset := map[morpho.ID]bool{}
	for _, k := range keys {
		if !idset[k.Market] {
			idset[k.Market] = true
			j.ids = append(j.ids, k.Market)
			var m *morpho.Market
			if ours := y.S.Markets[k.Market]; ours != nil {
				c := *ours
				m = &c
			}
			j.markets = append(j.markets, m)
		}
	}
	for _, k := range keys {
		var p morpho.Position
		if ours := y.S.Positions[k]; ours != nil {
			p = *ours
		}
		j.positions = append(j.positions, p)
	}
	return j
}

// Keys is how many positions the job checks.
func (j *DriftJob) Keys() int { return len(j.keys) }

func (j *DriftJob) Run(ctx context.Context) ([]Mismatch, error) {
	y := j.y
	calls := make([]multicall.Call, 0, len(j.ids)+len(j.keys))
	for _, id := range j.ids {
		calls = append(calls, multicall.Call{Target: y.Morpho, Data: morpho.MarketCall(id)})
	}
	for _, k := range j.keys {
		calls = append(calls, multicall.Call{Target: y.Morpho, Data: morpho.PositionCall(k)})
	}
	res, err := y.batch(ctx, calls, j.blockHash, nil)
	if err != nil {
		return nil, err
	}
	var bad []Mismatch
	for i, id := range j.ids {
		var chainM morpho.Market
		if err := morpho.ParseMarketTotals(res[i].Data, &chainM); err != nil {
			return nil, err
		}
		ours := j.markets[i]
		if ours == nil {
			bad = append(bad, Mismatch{"market " + id.String(), "missing", "exists"})
			continue
		}
		fields := []struct {
			n    string
			a, b string
		}{
			{"totalBorrowAssets", ours.TotalBorrowAssets.Dec(), chainM.TotalBorrowAssets.Dec()},
			{"totalBorrowShares", ours.TotalBorrowShares.Dec(), chainM.TotalBorrowShares.Dec()},
			{"totalSupplyAssets", ours.TotalSupplyAssets.Dec(), chainM.TotalSupplyAssets.Dec()},
			{"totalSupplyShares", ours.TotalSupplyShares.Dec(), chainM.TotalSupplyShares.Dec()},
		}
		// With irm = 0 a public accrueInterest() moves lastUpdate without any
		// event; there is no interest in such markets, so it does not matter.
		if ours.Params.IRM != (morpho.Addr{}) {
			fields = append(fields, struct{ n, a, b string }{"lastUpdate", fmt.Sprint(ours.LastUpdate), fmt.Sprint(chainM.LastUpdate)})
		}
		for _, f := range fields {
			if f.a != f.b {
				bad = append(bad, Mismatch{"market " + id.String()[:10] + " " + f.n, f.a, f.b})
			}
		}
	}
	for i, k := range j.keys {
		chainP, err := morpho.ParsePosition(res[len(j.ids)+i].Data)
		if err != nil {
			return nil, err
		}
		ours := j.positions[i]
		a, b := ours.BorrowShares.Bytes32(), chainP.BorrowShares.Bytes32()
		c, d := ours.Collateral.Bytes32(), chainP.Collateral.Bytes32()
		if !bytes.Equal(a[:], b[:]) || !bytes.Equal(c[:], d[:]) {
			bad = append(bad, Mismatch{"position " + k.User.String() + " in " + k.Market.String()[:10],
				ours.BorrowShares.Dec() + "/" + ours.Collateral.Dec(), chainP.BorrowShares.Dec() + "/" + chainP.Collateral.Dec()})
		}
	}
	return bad, nil
}
