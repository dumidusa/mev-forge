package main

// W6.6 step 2 (-m1-svr-leftovers, OFF by default): waiting plans on Chainlink SVR feeds (results/57-svr-public
// part a, results/60-svr-slot).
//
//	block P   primary transmit of round r (AnswerUpdated, answer A) ── hidden: Morpho reads the SECONDARY proxy
//	   │      we see it after block P is applied
//	   ▼
//	plan      positions healthy at the visible price, liquidatable at A  ──► M1 (virtual hit at A, Watch.SVRRound = r)
//	   │      parked: slot13[80..111] == r<<80 · position word unchanged · block bound
//	   ▼
//	block F   auction winner's tx: latestSecondaryRoundId = r + its own liquidations
//	          ──► our parked tx is promoted right after it: wins the positions the winner LEFT (fee per gas decides)
//
// Only aggregators whose slot was proven by tools/svr_slot_check.py (config/<chain>_svr_slot_proven.json): an
// unproven one is never watched. Fallback (price public by cutoffTime, no slot write) never fires: part (b), not built.

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"sort"
	"strings"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/liq"
	"github.com/dumidu/mev-sim/internal/modules/liquidation"
	"github.com/dumidu/mev-sim/internal/oracle"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/dumidu/mev-sim/internal/strategy"
	"github.com/dumidu/mev-sim/internal/validity"
	"github.com/holiman/uint256"
)

// svrPrimary is a primary round of an SVR aggregator not planned yet.
type svrPrimary struct {
	agg    oracle.Addr
	round  uint32
	answer uint256.Int
	block  uint64
}

// svrFire: the block (and its time) where a round's secondary write landed = where a leftover plan fires.
type svrFire struct{ Block, Ts uint64 }

func svrFireKey(agg string, round uint32) string {
	return strings.ToLower(agg) + ":" + fmt.Sprint(round)
}

type svrLeftState struct {
	allow   map[oracle.Addr]bool
	pending map[oracle.Addr]svrPrimary // newest unplanned primary round per aggregator
	fires   map[string]svrFire         // every secondary write seen (bounded)
	sent    map[morpho.PosKey]uint32   // last round handed per position (a round is handed once)
	unique  map[morpho.PosKey]bool
	max     int // plans per primary round, per market (after skipTop)
	skipTop int // W6.6 step 3: per market, the top positions by GROSS the auction tx takes (skipped)
	minDebt float64
	handed  int
	rounds  int // primary rounds planned
	skipped map[string]int
}

func newSVRLeftState(allow map[oracle.Addr]bool, max int) *svrLeftState {
	return &svrLeftState{allow: allow, pending: map[oracle.Addr]svrPrimary{}, fires: map[string]svrFire{},
		sent: map[morpho.PosKey]uint32{}, unique: map[morpho.PosKey]bool{}, max: max, skipTop: svrAuctionTakes, minDebt: 20, skipped: map[string]int{}}
}

// svrAuctionTakes: per market and round the auction tx liquidated the top 1-30 positions by size, never more
// (results/61: 8 auction txs, batches 20 28 30 30 6 4 1 1, always the biggest, OBSERVED). Default = the max
// (ASSUMED): a round with a smaller auction batch loses some leftovers to us, never the other way.
const svrAuctionTakes = 30

// svrRank: one market's candidates of one round -> the leftovers we plan: drop the top skipTop by GROSS (the
// auction tx takes them), keep the rest biggest first (the batch's first borrower must pay its gas + tip alone,
// M1 firstOnly), at most max. Pure: tested.
func svrRank(cs []svrCand, skipTop, max int) (keep []svrCand, took int) {
	sort.SliceStable(cs, func(i, j int) bool { return cs[i].gross > cs[j].gross })
	took = min(skipTop, len(cs))
	keep = cs[took:]
	if max >= 0 && len(keep) > max {
		keep = keep[:max]
	}
	return keep, took
}

// svrProven is config/<chain>_svr_slot_proven.json.
type svrProven struct {
	Source      string   `json:"source"`
	Slot        uint64   `json:"slot"`
	Bits        string   `json:"bits"`
	Aggregators []string `json:"aggregators"`
}

// loadSVRProven reads the allowlist. A missing / empty file is an error: the flag never means "every SVR feed".
// The slot and bits must be the ones the predicate uses (validity.SVRHotVarsSlot, bits 80..111).
func loadSVRProven(path string) (map[oracle.Addr]bool, string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	var p svrProven
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, "", fmt.Errorf("%s: %w", path, err)
	}
	want := fmt.Sprintf("%d..%d", validity.SVRSecondaryShift, validity.SVRSecondaryShift+31)
	if p.Slot != validity.SVRHotVarsSlot || p.Bits != want {
		return nil, "", fmt.Errorf("%s: slot %d bits %q, the predicate watches slot %d bits %s", path, p.Slot, p.Bits, validity.SVRHotVarsSlot, want)
	}
	out := map[oracle.Addr]bool{}
	for _, s := range p.Aggregators {
		a, err := oracle.ParseAddr(s)
		if err != nil {
			return nil, "", fmt.Errorf("%s: %q: %w", path, s, err)
		}
		out[a] = true
	}
	if len(out) == 0 {
		return nil, "", errors.New(path + ": no aggregator")
	}
	return out, p.Source, nil
}

// addrs: the allowlist as log-filter addresses (sorted: the same eth_getLogs keys on every run).
func (s *svrLeftState) addrs() []string {
	out := make([]string, 0, len(s.allow))
	for a := range s.allow {
		out = append(out, strings.ToLower(a.String()))
	}
	sort.Strings(out)
	return out
}

// roundOf: an indexed uint32 / uint256 round id (topic 1 or 2), or the first data word.
func roundOf(l eth.Log, topic int) (uint32, bool) {
	var r uint256.Int
	switch {
	case len(l.Topics) > topic:
		if r.SetFromHex(trimZeros32(l.Topics[topic])) != nil {
			return 0, false
		}
	case len(l.Data) >= 32:
		r.SetBytes32(l.Data[:32])
	default:
		return 0, false
	}
	if !r.IsUint64() || r.Uint64() == 0 || r.Uint64() > math.MaxUint32 {
		return 0, false
	}
	return uint32(r.Uint64()), true
}

func trimZeros32(t string) string {
	h := strings.TrimLeft(strings.TrimPrefix(strings.ToLower(t), "0x"), "0")
	if h == "" {
		h = "0"
	}
	return "0x" + h
}

// collect books one applied block's primary rounds and secondary writes of the allowlisted aggregators.
func (s *svrLeftState) collect(all []eth.Log, b chain.Header) {
	for _, l := range all {
		if len(l.Topics) == 0 {
			continue
		}
		agg, err := oracle.ParseAddr(l.Address)
		if err != nil || !s.allow[agg] {
			continue
		}
		switch t0 := strings.ToLower(l.Topics[0]); t0 {
		case strings.ToLower(oracle.TopicAnswerUpdated):
			_, answer, _, ok, err := oracle.ParseAnswerUpdated(l)
			r, rok := roundOf(l, 2)
			if err != nil || !ok || !rok || answer[3]>>63 == 1 {
				continue
			}
			if p, had := s.pending[agg]; !had || r > p.round {
				s.pending[agg] = svrPrimary{agg: agg, round: r, answer: answer, block: b.Number}
			}
		case strings.ToLower(oracle.TopicSecondaryRoundIdUpdated):
			r, ok := roundOf(l, 1)
			if !ok {
				continue
			}
			if len(s.fires) > 100_000 { // bounded: weeks of rounds
				clear(s.fires)
			}
			k := svrFireKey(agg.String(), r)
			if _, seen := s.fires[k]; !seen {
				s.fires[k] = svrFire{Block: b.Number, Ts: b.Timestamp}
			}
			if p, had := s.pending[agg]; had && p.round <= r {
				delete(s.pending, agg) // the auction tx came before we could plan: too late for this round
				s.skipped["auction already in (late)"]++
			}
		}
	}
}

// anticipateSVR hands M1 the leftover plans of every pending primary round (scanner goroutine: live maps).
func (d *detector) anticipateSVR(tip chain.Header) {
	s := d.svr
	if len(s.pending) == 0 {
		return
	}
	ps := make([]svrPrimary, 0, len(s.pending))
	for _, p := range s.pending {
		ps = append(ps, p)
	}
	clear(s.pending)
	sort.Slice(ps, func(i, j int) bool { return ps[i].agg.String() < ps[j].agg.String() })
	var cs []svrCand
	accrued := map[morpho.ID]morpho.Market{}
	for _, p := range ps {
		s.rounds++
		var mine []svrCand
		for _, f := range d.svrFeedsOf(p.agg) {
			for _, o := range f.Oracles {
				if o.Kind != oracle.KindChainlinkV2 || !o.OK {
					continue
				}
				for i, g := range o.Feeds {
					if g != f {
						continue
					}
					tr := validity.Trigger{Feed: i, Answer: p.answer, Below: i < 2}
					pr, ok := validity.PriceAt(o, i, &p.answer)
					if !ok || pr.IsZero() {
						s.skipped["price() reverts at round r"]++
						continue
					}
					for _, id := range d.marketsOf(o) {
						all := d.svrCands(id, o, tr, &pr, p, tip, accrued)
						keep, took := svrRank(all, s.skipTop, s.max)
						if took > 0 {
							s.skipped["auction takes (top by GROSS)"] += took
						}
						if n := len(all) - took - len(keep); n > 0 {
							s.skipped["over the per-round cap"] += n
						}
						mine = append(mine, keep...)
					}
				}
			}
		}
		cs = append(cs, mine...) // per market already ranked + capped (svrRank); M1 makes one batch per market
	}
	if len(cs) == 0 {
		return
	}
	ev := &liquidation.Anticipated{Block: tip}
	for _, c := range cs {
		ev.Hits = append(ev.Hits, c.hit)
		ev.Watches = append(ev.Watches, c.watch)
		s.sent[c.hit.Key] = c.watch.SVRRound
		s.unique[c.hit.Key] = true
	}
	ev.Env = d.snapshot(ev.Hits)
	s.handed += len(cs)
	d.mod.submit(strategy.Event{Chain: d.cfg.Chain, Kind: strategy.OracleUpdate, Block: tip.Number, Seen: tip.SeenAt, Payload: ev})
}

type svrCand struct {
	hit   liq.MorphoHit
	watch liquidation.Watch
	gross float64
}

// svrCands: the positions of market id healthy at the visible price and liquidatable at round r's price pr.
func (d *detector) svrCands(id morpho.ID, o *oracle.Oracle, tr validity.Trigger, pr *uint256.Int, p svrPrimary, tip chain.Header,
	accrued map[morpho.ID]morpho.Market) []svrCand {
	s := d.svr
	m := d.ms.S.Markets[id]
	if m == nil || m.TotalBorrowShares.IsZero() {
		return nil
	}
	if !d.verdict(id, m).OK {
		s.skipped["unverified market"]++
		return nil
	}
	fast, _, err := d.rates.AccrueFast(id, m, tip.Timestamp)
	if err != nil {
		return nil
	}
	// float pre-filter (r >= t), a hair wide: the exact check below decides
	d.hotBuf = d.idx.Above(id, liq.Threshold(&fast, pr)*(1-1e-6), d.hotBuf[:0])
	if len(d.hotBuf) == 0 {
		return nil
	}
	a, ok := accrued[id]
	if !ok {
		if a, _, err = d.rates.Accrue(id, m, tip.Timestamp); err != nil {
			return nil
		}
		accrued[id] = a
	}
	loan := d.meta[oracle.Addr(m.Params.LoanToken)]
	loanUSD := d.usdOf(m.Params.LoanToken)
	gap := 1 - liq.Float(pr)/liq.Float(&o.Price) // the hidden move (info: the SVR sale is capped at the oracle, not cut)
	var out []svrCand
	for _, u := range d.hotBuf {
		k := morpho.PosKey{Market: id, User: u}
		pos := d.ms.S.Positions[k]
		switch {
		case pos == nil || pos.BorrowShares.IsZero():
			continue
		case d.stuck[k]:
			s.skipped["stuck (unhealthy at start)"]++
			continue
		case s.sent[k] == p.round:
			continue // handed for this round already
		}
		now, err := morpho.CheckHealth(pos, &a, &o.Price)
		if err != nil {
			continue
		}
		if !now.Healthy {
			s.skipped["liquidatable now (normal hit)"]++
			continue
		}
		h, err := liquidation.VirtualHit(o, tr, k, pos, &a)
		if err != nil {
			s.skipped["healthy at round r"]++
			continue
		}
		if loan.ok && loanUSD > 0 && liq.Float(&h.Liq.RepaidAssets)/math.Pow10(int(loan.decimals))*loanUSD < s.minDebt {
			s.skipped["dust"]++
			continue
		}
		gross := 0.0
		if loan.ok && loanUSD > 0 {
			gross = liq.Float(&h.Liq.Bonus) / math.Pow10(int(loan.decimals)) * loanUSD
		}
		out = append(out, svrCand{hit: h, gross: gross, watch: liquidation.Watch{Aggregator: p.agg.String(), NextRound: p.round,
			SVRRound: p.round, Morpho: d.morphoAddr, Trigger: tr, ChainGap: max(gap, 0)}})
	}
	return out
}

// svrFeedsOf: our POLLED feeds (secondary-proxy view) that read this aggregator, by proxy address. An event
// feed shows the primary round at once (nothing is hidden there).
func (d *detector) svrFeedsOf(agg oracle.Addr) []*oracle.Feed {
	var out []*oracle.Feed
	for _, f := range d.osy.S.Feeds {
		if f.Aggregator == agg && f.Mode == oracle.FeedPolled {
			out = append(out, f)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Proxy.String() < out[j].Proxy.String() })
	return out
}

// marketsOf: the markets priced by oracle o (sorted: deterministic plans).
func (d *detector) marketsOf(o *oracle.Oracle) []morpho.ID {
	var out []morpho.ID
	for id, x := range d.osy.Markets {
		if x == o {
			out = append(out, morpho.ID(id))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return out
}

func (s *svrLeftState) summary() string {
	return fmt.Sprintf("SVR leftover plans (W6.6): %d primary rounds planned, %d plans handed to M1 (%d positions) · %d auction writes seen · %d proven aggregators · skipped %v",
		s.rounds, s.handed, len(s.unique), len(s.fires), len(s.allow), s.skipped)
}
