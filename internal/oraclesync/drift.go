package oraclesync

import (
	"context"
	"fmt"

	"github.com/dumidu/mev-sim/internal/multicall"
	"github.com/dumidu/mev-sim/internal/oracle"
	"github.com/holiman/uint256"
)

// DriftJob compares our prices with the chain at one block. PrepareDrift
// copies our values on the main loop; Run does the RPC (any goroutine).
type DriftJob struct {
	y         *Syncer
	blockHash string
	oracles   []*oracle.Oracle
	prices    []uint256.Int
	oks       []bool
	polled    []bool // depends on the per-block poll
	cold      []bool // its poll was skipped at this block (cold): not compared
	kinds     []string
	feeds     []*oracle.Feed // event feeds: is aggregator() still the one we follow?
	aggs      []oracle.Addr
	aave      []uint256.Int // in assets order; nil = no Aave
	assets    []oracle.Addr // AUDIT A6-1: the job's OWN copy (the main loop appends to Syncer.AaveAssets meanwhile)
	aaveAddr  string
	stale     bool // tip's poll failed: skip what is polled
}

func (y *Syncer) PrepareDrift(blockHash string) *DriftJob {
	j := &DriftJob{y: y, blockHash: blockHash, stale: y.pollStale}
	for _, o := range y.S.Oracles {
		j.oracles = append(j.oracles, o)
		j.prices = append(j.prices, o.Price)
		j.oks = append(j.oks, o.OK)
		pl := o.Kind == oracle.KindPolled || o.HasVault() || hasPolledFeed(o)
		j.polled = append(j.polled, pl)
		j.cold = append(j.cold, pl && y.coldSkip[o.Addr])
		j.kinds = append(j.kinds, o.Kind.String())
	}
	for _, f := range y.S.Feeds {
		if f.Mode == oracle.FeedEvent && len(f.Oracles) > 0 {
			j.feeds = append(j.feeds, f)
			j.aggs = append(j.aggs, f.Aggregator)
		}
	}
	if y.AaveOracle != "" && len(y.AaveAssets) > 0 {
		j.assets, j.aaveAddr = append([]oracle.Addr(nil), y.AaveAssets...), y.AaveOracle
		for _, a := range j.assets {
			var p uint256.Int
			if q := y.S.Aave[a]; q != nil {
				p = *q
			}
			j.aave = append(j.aave, p)
		}
	}
	return j
}

func (j *DriftJob) Oracles() int { return len(j.oracles) }
func (j *DriftJob) Feeds() int   { return len(j.feeds) }
func (j *DriftJob) Aave() int {
	if j.stale {
		return 0 // skipped: the tip's poll failed
	}
	return len(j.aave)
}

// Mismatch is one difference between our copy and the chain.
type Mismatch struct {
	What       string
	Ours, Want string
}

// DriftResult: Bad = our price != price() (a bug or a wrong model: FAIL);
// Moved = a feed proxy now points at another aggregator (a rule change,
// not our bug). Fix* are applied by Repair on the main loop.
type DriftResult struct {
	Bad, Moved []Mismatch
	AaveBad    []Mismatch
	fixOracles []*oracle.Oracle
	fixFeeds   []*oracle.Feed
}

func (j *DriftJob) Run(ctx context.Context) (DriftResult, error) {
	var out DriftResult
	y := j.y
	calls := make([]multicall.Call, 0, len(j.oracles)+len(j.feeds)+1)
	for _, o := range j.oracles {
		calls = append(calls, multicall.Call{Target: o.Addr.String(), Data: oracle.SelPrice})
	}
	for _, f := range j.feeds {
		calls = append(calls, multicall.Call{Target: f.Proxy.String(), Data: oracle.SelAggregator})
	}
	if j.aave != nil {
		calls = append(calls, multicall.Call{Target: j.aaveAddr, Data: oracle.GetAssetsPricesCall(j.assets)})
	}
	res, err := y.batchPar(ctx, y.RPC, calls, j.blockHash, 1) // background: one multicall at a time
	if err != nil {
		return out, err
	}
	for i, o := range j.oracles {
		var p uint256.Int
		ok := res[i].OK
		if w, err := oracle.Word(res[i].Data, 0); ok && err == nil {
			p = *w
		} else {
			ok = false
		}
		if (j.stale && j.polled[i]) || j.cold[i] {
			continue
		}
		if ok != j.oks[i] || (ok && p != j.prices[i]) {
			out.Bad = append(out.Bad, Mismatch{"price() " + o.Addr.String() + " (" + j.kinds[i] + ")",
				show(j.prices[i], j.oks[i]), show(p, ok)})
			out.fixOracles = append(out.fixOracles, o)
		}
	}
	at := len(j.oracles)
	for i, f := range j.feeds {
		r := res[at+i]
		agg, err := oracle.AddrWord(r.Data)
		if !r.OK || err != nil || agg != j.aggs[i] {
			now := "revert"
			if r.OK && err == nil {
				now = agg.String()
			}
			out.Moved = append(out.Moved, Mismatch{fmt.Sprintf("feed %s (%s) aggregator", f.Proxy, f.Desc), j.aggs[i].String(), now})
			out.fixFeeds = append(out.fixFeeds, f)
		}
	}
	if j.aave != nil && !j.stale {
		r := res[len(res)-1]
		if !r.OK {
			return out, fmt.Errorf("aave getAssetsPrices reverted")
		}
		ps, err := oracle.ParseUintArray(r.Data, len(j.aave))
		if err != nil {
			return out, err
		}
		for i, a := range j.assets {
			if ps[i] != j.aave[i] {
				out.AaveBad = append(out.AaveBad, Mismatch{"aave price " + a.String(), j.aave[i].Dec(), ps[i].Dec()})
			}
		}
	}
	return out, nil
}

// Repair switches what the drift check proved wrong to polling, so the
// next block reads it exactly from the chain. Call on the main loop.
func (y *Syncer) Repair(r DriftResult) {
	for _, f := range r.fixFeeds {
		if f.Mode == oracle.FeedEvent {
			y.S.SetPolled(f)
			y.Stats.Demoted++
		}
	}
	for _, o := range r.fixOracles {
		if o.Kind != oracle.KindPolled {
			o.Kind = oracle.KindPolled
			o.Polled, o.PolledOK = o.Price, o.OK // until the next block's poll
			y.Stats.Demoted++
		}
	}
	if len(r.fixFeeds)+len(r.fixOracles) > 0 {
		y.plan = nil
	}
}

func hasPolledFeed(o *oracle.Oracle) bool {
	for _, f := range o.Feeds {
		if f != nil && f.Mode == oracle.FeedPolled {
			return true
		}
	}
	return false
}
