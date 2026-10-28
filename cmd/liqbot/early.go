package main

// W5.1c: Flashblocks inside detect. 61-90 % of the big Base liquidations are won IN the block of the price
// update (study 02, OBSERVED), so waiting for the sealed block (+ logs + oracle poll, p95 ~2 s at home) is
// too late. The pendingLogs stream shows each AnswerUpdated of the newest ~200 ms Flashblock: for one of
// our feeds the oracle prices are PREVIEWED (state untouched: the sealed block applies the real update),
// the exact Morpho scan runs with them (~3 ms), and every position that becomes liquidatable is flagged
// EARLY and handed to the modules (dry-run) right away. When the sealed block later flags the same
// position, the lead (how much earlier we knew) is measured.

import (
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/liq"
	"github.com/dumidu/mev-sim/internal/modules/liquidation"
	"github.com/dumidu/mev-sim/internal/oracle"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/dumidu/mev-sim/internal/strategy"
	"github.com/holiman/uint256"
)

type earlyState struct {
	pl       *chain.WSPendingLogs
	ch       chan chain.PendingLog
	seen     map[morpho.PosKey]time.Time // flagged early, not yet confirmed by a sealed block
	buf      []liq.MorphoHit
	logs     int // AnswerUpdated logs seen in Flashblocks (all feeds of the chain)
	ours     int // ... of our feeds that change a tracked oracle's price
	early    int // positions flagged EARLY
	confirm  int // ... later flagged NEW by the sealed block (lead measured)
	leads    []float64
	errors   int
	lastSeen time.Time
}

func newEarly(wsURL string, logf func(string, ...any)) *earlyState {
	e := &earlyState{ch: make(chan chain.PendingLog, 1024), seen: map[morpho.PosKey]time.Time{}}
	// a quiet minute is normal (only price updates): a long Stale, not a dead link
	e.pl = &chain.WSPendingLogs{URL: wsURL, Topics: [][]string{{oracle.TopicAnswerUpdated}}, Out: e.ch,
		Stale: 5 * time.Minute, Logf: logf}
	return e
}

// onPending runs in the detector's goroutine (it owns the oracle + position state: no locks).
func (d *detector) onPending(p chain.PendingLog, tip chain.Header) {
	e := d.fb
	e.logs++
	e.lastSeen = p.SeenAt
	agg, answer, _, ok, err := oracle.ParseAnswerUpdated(p.Log)
	if err != nil {
		e.errors++
		return
	}
	if !ok {
		return
	}
	prev := d.osy.S.PreviewAnswer(agg, answer)
	if len(prev) == 0 {
		return // not our feed, or no price change
	}
	e.ours++
	for k, t := range e.seen { // a position flagged a minute ago and never confirmed: drop it
		if time.Since(t) > time.Minute {
			delete(e.seen, k)
		}
	}
	price := func(id morpho.ID) (*uint256.Int, bool) {
		o := d.osy.Markets[id]
		if o == nil {
			return nil, false
		}
		if pv, ok := prev[o]; ok {
			if !pv.OK {
				return nil, false
			}
			v := pv.New
			return &v, true
		}
		if !o.OK {
			return nil, false
		}
		return &o.Price, true
	}
	// next block's time: interest accrues to when the liquidation could land (Base: 2 s blocks)
	e.buf, _ = liq.ScanMorpho(d.ms.S, d.idx, tip.Timestamp+2, price, d.rates, e.buf[:0])
	feed := agg.String()[:10]
	if fs := d.osy.S.ByAgg[agg]; len(fs) > 0 {
		feed = orAddr(fs[0].Desc, fs[0].Proxy)
	}
	var fresh []liq.MorphoHit
	for i := range e.buf {
		h := &e.buf[i]
		if _, live := d.mTr.Live[h.Key]; live || d.stuck[h.Key] {
			continue // already liquidatable before this update: not a same-block chance
		}
		if _, done := e.seen[h.Key]; done {
			continue
		}
		m := &h.Market
		if v := d.verdict(h.Key.Market, m); !v.OK {
			continue
		}
		loan := d.meta[oracle.Addr(m.Params.LoanToken)]
		gross := amount(&h.Liq.Bonus, loan.decimals) * d.usdOf(m.Params.LoanToken)
		if !math.IsNaN(gross) && gross < d.minGross {
			continue
		}
		e.seen[h.Key] = p.SeenAt
		e.early++
		fresh = append(fresh, *h)
		d.out.Printf("EARLY  morpho %-18s %s liquidatable once the pending %s update lands (Flashblock, block %d not sealed) · GROSS %s · seen %s after the piece\n",
			d.pair(m), short(h.Key.User), feed, tip.Number+1, usd(gross, !math.IsNaN(gross)), ms(time.Since(p.SeenAt)))
		d.out.Row("hits", "morpho", "EARLY", fmt.Sprint(tip.Number+1), fmt.Sprint(tip.Timestamp+2), "",
			h.Key.Market.String()[:10]+":"+h.Key.User.String(), d.pair(m), "", h.Health.Borrowed.Dec(), h.Liq.SeizedAssets.Dec(),
			h.Liq.RepaidAssets.Dec(), h.Liq.Bonus.Dec(), fmt.Sprintf("%.4f", gross))
	}
	if d.mod != nil && len(fresh) > 0 { // quotes at the tip (the pending block's state is not readable)
		d.mod.submit(strategy.Event{Chain: d.cfg.Chain, Kind: strategy.Flashblock, Block: tip.Number + 1, Seen: p.SeenAt,
			Payload: &liquidation.Batch{Block: tip, Hits: fresh, Env: d.snapshot(fresh)}})
	}
}

// confirmEarly: the sealed block flagged k NEW; if we had it early, record by how much.
func (d *detector) confirmEarly(k morpho.PosKey, blockSeen time.Time) {
	if d.fb == nil {
		return
	}
	if t, ok := d.fb.seen[k]; ok {
		d.fb.leads = append(d.fb.leads, float64(blockSeen.Sub(t).Milliseconds()))
		d.fb.confirm++
		delete(d.fb.seen, k)
	}
}

func (e *earlyState) summary() string {
	if e == nil {
		return "OFF (-flashblocks=false)"
	}
	s := fmt.Sprintf("%d AnswerUpdated seen in Flashblocks (%d of our feeds, price changed) · %d positions flagged EARLY, %d confirmed by the sealed block",
		e.logs, e.ours, e.early, e.confirm)
	if len(e.leads) > 0 {
		l := append([]float64(nil), e.leads...)
		sort.Float64s(l)
		s += fmt.Sprintf(" · lead p50 %.0f ms, max %.0f ms", l[len(l)/2], l[len(l)-1])
	}
	s += fmt.Sprintf(" · stream %.1f MB, %d reconnects, %d dropped, %d bad logs",
		float64(e.pl.Bytes.Load())/1e6, e.pl.Reconnects.Load(), e.pl.Dropped.Load(), e.errors)
	if v, ok := e.pl.Err.Load().(string); ok && v != "" {
		s += " · last error: " + v
	}
	return s
}
