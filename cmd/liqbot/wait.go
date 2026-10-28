package main

// W5.1b(b): the scanner side of waiting (validity) liquidations. Every block it looks for positions a
// small price move away from liquidation on Chainlink EVENT feeds (SVR feeds are polled, so never here:
// their winner writes the price inside its own tx), finds the exact trigger answer X and hands M1 a
// "virtual hit" at X. M1 builds the tx with the validity predicates; the Runner decides (dry-run today).

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/liq"
	"github.com/dumidu/mev-sim/internal/modules/liquidation"
	"github.com/dumidu/mev-sim/internal/oracle"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/dumidu/mev-sim/internal/strategy"
	"github.com/dumidu/mev-sim/internal/validity"
)

type slotFound struct {
	agg   oracle.Addr
	base  uint64
	round uint32
	err   error
}

type waitState struct {
	near    float64 // a position within this share of liquidation gets a waiting plan (ASSUMED 2 %)
	max     int     // waiting plans per block (closest first)
	every   uint64  // re-hand a still-waiting plan after this many blocks (= the sender's expiry)
	bases   map[oracle.Addr]uint64
	failed  map[oracle.Addr]string
	slotCh  chan slotFound
	sent    map[morpho.PosKey]waitSent
	handed  int // plans handed to M1
	skipped map[string]int
}

type waitSent struct {
	round uint32
	block uint64
}

func newWaitState(near float64, max int, every uint64) *waitState {
	return &waitState{near: near, max: max, every: every, bases: map[oracle.Addr]uint64{}, failed: map[oracle.Addr]string{},
		slotCh: make(chan slotFound, 256), sent: map[morpho.PosKey]waitSent{}, skipped: map[string]int{}}
}

// findSlots proves each event aggregator's s_transmissions slot once (validity-check's method), in the
// background: the scanner never waits for it.
func (w *waitState) findSlots(ctx context.Context, rpc *eth.Client, aggs []oracle.Addr) {
	head, err := rpc.BlockNumber(ctx)
	for _, a := range aggs {
		if err != nil {
			w.slotCh <- slotFound{agg: a, err: err}
			continue
		}
		c, cancel := context.WithTimeout(ctx, 30*time.Second)
		base, round, _, _, e := findTransmissionSlot(c, rpc, a, head)
		cancel()
		select {
		case w.slotCh <- slotFound{agg: a, base: base, round: round, err: e}:
		case <-ctx.Done():
			return
		}
	}
}

// eventAggs: aggregators of event feeds that ChainlinkV2 oracles of our markets read (sorted).
func eventAggs(osy map[[32]byte]*oracle.Oracle) []oracle.Addr {
	seen := map[oracle.Addr]bool{}
	for _, o := range osy {
		if o == nil || o.Kind != oracle.KindChainlinkV2 {
			continue
		}
		if f := o.Feeds[0]; f != nil && f.Mode == oracle.FeedEvent {
			seen[f.Aggregator] = true
		}
	}
	out := make([]oracle.Addr, 0, len(seen))
	for a := range seen {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return out
}

// anticipate runs after the scan (scanner goroutine: it reads the live maps).
func (d *detector) anticipate(tip chain.Header) {
	w := d.wait
	for drained := false; !drained; {
		select {
		case s := <-w.slotCh:
			if s.err != nil {
				w.failed[s.agg] = s.err.Error()
				continue
			}
			w.bases[s.agg] = s.base
			for _, f := range d.osy.S.ByAgg[s.agg] {
				if f.Round == 0 {
					f.Round = s.round // later AnswerUpdated logs move it (oracle.ApplyLog)
				}
			}
		default:
			drained = true
		}
	}
	type cand struct {
		hit   liq.MorphoHit
		watch liquidation.Watch
		gap   float64 // share the feed must still move (smaller = closer)
	}
	var cs []cand
	for id, m := range d.ms.S.Markets {
		o := d.osy.Markets[id]
		if o == nil || !o.OK || o.Kind != oracle.KindChainlinkV2 || m.TotalBorrowShares.IsZero() {
			continue
		}
		f := o.Feeds[0]
		if f == nil || f.Mode != oracle.FeedEvent {
			continue // polled / SVR feed: no waiting tx
		}
		base, ok := w.bases[f.Aggregator]
		if !ok || f.Round == 0 {
			continue // slot not proven (yet)
		}
		fast, _, err := d.rates.AccrueFast(id, m, tip.Timestamp) // cheap pre-filter, exact math only below
		if err != nil {
			continue
		}
		d.hotBuf = d.idx.Above(id, liq.Threshold(&fast, &o.Price)*(1-w.near), d.hotBuf[:0])
		if len(d.hotBuf) == 0 || !d.verdict(id, m).OK {
			continue
		}
		a, _, err := d.rates.Accrue(id, m, tip.Timestamp)
		if err != nil {
			continue
		}
		cur := liq.Float(&f.Answer)
		for _, u := range d.hotBuf {
			k := morpho.PosKey{Market: id, User: u}
			p := d.ms.S.Positions[k]
			if p == nil || p.BorrowShares.IsZero() {
				continue
			}
			if s, ok := w.sent[k]; ok && s.round == f.Round+1 && tip.Number <= s.block+w.every {
				continue // already handed for this round; the sender keeps it waiting until its bound
			}
			tr, err := validity.FindTrigger(o, 0, p, &a)
			if err != nil || tr.AlreadyIn {
				continue // liquidatable now = a normal hit (the scan has it)
			}
			h, err := liquidation.VirtualHit(o, tr, k, p, &a)
			if err != nil {
				w.skipped["virtual hit"]++
				continue
			}
			cs = append(cs, cand{hit: h, gap: (cur - liq.Float(&tr.Answer)) / cur,
				watch: liquidation.Watch{Aggregator: f.Aggregator.String(), TxSlotBase: base, NextRound: f.Round + 1,
					Morpho: d.morphoAddr, Trigger: tr}})
		}
	}
	if len(cs) == 0 {
		return
	}
	sort.Slice(cs, func(i, j int) bool { return cs[i].gap < cs[j].gap })
	if len(cs) > w.max {
		w.skipped["over the per-block cap"] += len(cs) - w.max
		cs = cs[:w.max]
	}
	ev := &liquidation.Anticipated{Block: tip}
	for _, c := range cs {
		ev.Hits = append(ev.Hits, c.hit)
		ev.Watches = append(ev.Watches, c.watch)
		w.sent[c.hit.Key] = waitSent{round: c.watch.NextRound, block: tip.Number}
	}
	ev.Env = d.snapshot(ev.Hits)
	w.handed += len(cs)
	d.mod.submit(strategy.Event{Chain: d.cfg.Chain, Kind: strategy.OracleUpdate, Block: tip.Number, Seen: tip.SeenAt, Payload: ev})
}

func (w *waitState) summary() string {
	return fmt.Sprintf("waiting plans: %d handed to M1 · feeds proven %d, failed %d · skipped %v", w.handed, len(w.bases), len(w.failed), w.skipped)
}
