package main

// W5.1b(b): the scanner side of waiting (validity) liquidations. Every block it looks for positions a
// small price move away from liquidation on Chainlink EVENT feeds (SVR feeds are polled, so never here:
// their winner writes the price inside its own tx), finds the exact trigger answer X and hands M1 a
// "virtual hit" at X. M1 builds the tx with the validity predicates; the Runner decides (dry-run today).

import (
	"context"
	"fmt"
	"github.com/dumidu/mev-sim/internal/cexfeed"
	"math"
	"sort"
	"strconv"
	"sync"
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
	near       float64 // a position within this share of liquidation gets a waiting plan (ASSUMED 2 %)
	minDebtUSD float64 // dust: debt below this never pays a bonus worth a tx (ASSUMED $20 ~ $1 GROSS at a 5 % bonus)
	unique     map[morpho.PosKey]bool
	max        int    // waiting plans per block (closest first)
	every      uint64 // re-price a still-waiting plan after this many blocks when nothing changed (a new oracle round re-prices at once). Run 2026-10-29: every 10 blocks = 11,191 simulations for 62 positions in 2 h -> RPC 429s up; now 150 (~5 min, ASSUMED). The live sender re-parks the built tx on expiry without new quotes
	bases      map[oracle.Addr]uint64
	failed     map[oracle.Addr]string
	slotCh     chan slotFound
	sent       map[morpho.PosKey]waitSent
	handed     int // plans handed to M1
	skipped    map[string]int

	// given back by the module runner (its goroutine): positions whose waiting plan does not exist because the
	// RPC failed (quote / gas / nonce timeout), or whose event was dropped or too old. The scanner drains it.
	backMu sync.Mutex
	back   []morpho.PosKey
	backN  int // all of them so far (summary, tests)
}

type waitSent struct {
	round   uint32
	block   uint64
	word    [4]uint64 // the position word (borrowShares | collateral) the plan's "=" predicate pins
	retryAt uint64    // > 0: M1 could not price it: hand it again from this block on
}

// retry (any goroutine): these positions have no plan although they were handed (census 2026-11-14: 1,480 waiting
// plans died on an RPC timeout and were not handed again for 1500 blocks). The next scan books a short pause.
func (w *waitState) retry(keys []morpho.PosKey) {
	w.backMu.Lock()
	w.back = append(w.back, keys...)
	w.backN += len(keys)
	w.backMu.Unlock()
}

func (w *waitState) retries() int { w.backMu.Lock(); defer w.backMu.Unlock(); return w.backN }

// retryPause: blocks before a failed plan is handed again = every / 30 (1500 -> 50 blocks = 10 s on Base).
// Not 0: re-pricing at every scan drove the RPC into 429s (2026-10-29), and a failure usually means the RPC is busy.
func (w *waitState) retryPause() uint64 { return max(w.every/30, 1) }

// takeBack (scanner goroutine): book the pause for every position given back since the last scan.
func (w *waitState) takeBack(tip uint64) {
	w.backMu.Lock()
	back := w.back
	w.back = nil
	w.backMu.Unlock()
	for _, k := range back {
		if s, ok := w.sent[k]; ok && s.retryAt == 0 {
			s.retryAt = tip + w.retryPause()
			w.sent[k] = s
		}
	}
}

// handedAlready: is the plan handed for this position still the right one? Not when a new oracle round came,
// the re-price time passed, M1 could not price it and the pause is over, or the POSITION changed (the parked
// tx's "=" predicate is dead: it can never fire).
func (w *waitState) handedAlready(k morpho.PosKey, p *morpho.Position, nextRound uint32, tip uint64) bool {
	s, ok := w.sent[k]
	if !ok || s.round != nextRound || tip > s.block+w.every {
		return false
	}
	if s.retryAt > 0 && tip >= s.retryAt {
		return false
	}
	return s.word == [4]uint64(validity.MorphoPositionWord(p))
}

func newWaitState(near float64, max int, every uint64) *waitState {
	return &waitState{near: near, max: max, every: every, minDebtUSD: 20, unique: map[morpho.PosKey]bool{}, bases: map[oracle.Addr]uint64{}, failed: map[oracle.Addr]string{},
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
	w.takeBack(tip.Number)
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
	// pass 1 (cheap, float): every near position -> drop stuck / dust / recently handed / already in,
	// rank by how far the price must still move. pass 2 (exact): trigger search for the top w.max only.
	type pre struct {
		k    morpho.PosKey
		p    *morpho.Position
		o    *oracle.Oracle
		f    *oracle.Feed
		base uint64
		gap  float64 // share the price must still fall (float estimate; smaller = closer)
		move float64 // O2: Binance move since the feed's last answer (0 = unknown / off)
		eff  float64 // effective gap = gap + move (the ranking key; = gap without -cex)
	}
	var pres []pre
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
		fast, _, err := d.rates.AccrueFast(id, m, tip.Timestamp)
		if err != nil {
			continue
		}
		d.hotBuf = d.idx.Above(id, liq.Threshold(&fast, &o.Price)*(1-w.near), d.hotBuf[:0])
		if len(d.hotBuf) == 0 || !d.verdict(id, m).OK {
			continue
		}
		loan := d.meta[oracle.Addr(m.Params.LoanToken)]
		loanUSD := d.usdOf(m.Params.LoanToken)
		perShare := (liq.Float(&fast.TotalBorrowAssets) + 1) / (liq.Float(&fast.TotalBorrowShares) + 1e6)
		price, lltv := liq.Float(&o.Price), liq.Float(&m.Params.LLTV)/1e18
		for _, u := range d.hotBuf {
			k := morpho.PosKey{Market: id, User: u}
			p := d.ms.S.Positions[k]
			switch {
			case p == nil || p.BorrowShares.IsZero():
				continue
			case d.stuck[k]:
				w.skipped["stuck (unhealthy at start)"]++
				continue
			}
			if w.handedAlready(k, p, f.Round+1, tip.Number) {
				continue // already handed for this round; the sender keeps it waiting until its bound
			}
			borrowed := liq.Float(&p.BorrowShares) * perShare
			maxBorrow := liq.Float(&p.Collateral) * price / 1e36 * lltv
			if maxBorrow <= borrowed {
				w.skipped["liquidatable now (normal hit)"]++
				continue
			}
			if loan.ok && loanUSD > 0 && borrowed/math.Pow10(int(loan.decimals))*loanUSD < w.minDebtUSD {
				w.skipped["dust"]++
				continue
			}
			gap := 1 - borrowed/maxBorrow
			move := 0.0
			if d.cex != nil {
				if m, ok := d.cex.Move(cexfeed.SymbolFor(f.Desc), int64(f.UpdatedAt)); ok {
					move = m
				}
			}
			pres = append(pres, pre{k: k, p: p, o: o, f: f, base: base, gap: gap, move: move, eff: effGap(gap, move)})
		}
	}
	if len(pres) == 0 {
		return
	}
	sort.Slice(pres, func(i, j int) bool { return pres[i].eff < pres[j].eff })
	if len(pres) > w.max {
		w.skipped["over the per-block cap"] += len(pres) - w.max
		pres = pres[:w.max]
	}
	type cand struct {
		hit   liq.MorphoHit
		watch liquidation.Watch
		move  float64
		gap   float64 // the on-chain gap (watch.Gap holds the effective one used for the lanes)
	}
	var cs []cand
	accrued := map[morpho.ID]morpho.Market{}
	for _, x := range pres {
		a, ok := accrued[x.k.Market]
		if !ok {
			var err error
			if a, _, err = d.rates.Accrue(x.k.Market, d.ms.S.Markets[x.k.Market], tip.Timestamp); err != nil {
				continue
			}
			accrued[x.k.Market] = a
		}
		tr, err := validity.FindTrigger(x.o, 0, x.p, &a)
		if err != nil || tr.AlreadyIn {
			w.skipped["exact: no trigger"]++
			continue
		}
		h, err := liquidation.VirtualHit(x.o, tr, x.k, x.p, &a)
		if err != nil {
			w.skipped["virtual hit"]++
			continue
		}
		sigma, _ := x.f.Vol.Sigma() // X4: 0 until the feed had 5 live updates
		cs = append(cs, cand{hit: h, watch: liquidation.Watch{Aggregator: x.f.Aggregator.String(), TxSlotBase: x.base,
			NextRound: x.f.Round + 1, Morpho: d.morphoAddr, Trigger: tr, Gap: x.eff, Sigma: sigma, ChainGap: x.gap}, move: x.move, gap: x.gap})
	}
	if len(cs) == 0 {
		return
	}
	ev := &liquidation.Anticipated{Block: tip}
	for _, c := range cs {
		// X4 offline check: every handed waiting plan with its gap + volatility (tools/lane_eval.py)
		d.out.Row("waits", fmt.Sprint(tip.Number), fmt.Sprintf("v:%s:%s:r%d", c.hit.Key.Market.String(), c.hit.Key.User.String(), c.watch.NextRound),
			strconv.FormatFloat(c.gap, 'g', 6, 64), strconv.FormatFloat(c.watch.Sigma, 'g', 6, 64),
			strconv.FormatFloat(c.move, 'g', 6, 64), strconv.FormatFloat(c.watch.Gap, 'g', 6, 64))
		ev.Hits = append(ev.Hits, c.hit)
		ev.Watches = append(ev.Watches, c.watch)
		w.sent[c.hit.Key] = waitSent{round: c.watch.NextRound, block: tip.Number, word: validity.MorphoPositionWord(&c.hit.Pos)}
		w.unique[c.hit.Key] = true
	}
	ev.Env = d.snapshot(ev.Hits)
	w.handed += len(cs)
	d.mod.submit(strategy.Event{Chain: d.cfg.Chain, Kind: strategy.OracleUpdate, Block: tip.Number, Seen: tip.SeenAt, Payload: ev})
}

// effGap (O2): the on-chain gap corrected by what Binance already did since the feed's last answer: a base
// feed liquidates when the price FALLS, so a Binance fall (move < 0) brings the next Chainlink answer closer.
// Never below 0 (= "the next answer probably crosses"). Pure: tested.
func effGap(gap, move float64) float64 {
	return max(gap+move, 0)
}

// cexSymbols: the Binance symbols of every event feed we follow (unique, sorted). Pure given the state.
func cexSymbols(s *oracle.State) []string {
	seen := map[string]bool{}
	var out []string
	for _, fs := range s.ByAgg {
		for _, f := range fs {
			if sym := cexfeed.SymbolFor(f.Desc); sym != "" && f.Mode == oracle.FeedEvent && !seen[sym] {
				seen[sym] = true
				out = append(out, sym)
			}
		}
	}
	sort.Strings(out)
	return out
}

func (w *waitState) summary() string {
	return fmt.Sprintf("waiting plans: %d handed to M1 (%d different positions; %d handed again after an RPC failure) · feeds proven %d, failed %d · skipped %v",
		w.handed, len(w.unique), w.retries(), len(w.bases), len(w.failed), w.skipped)
}
