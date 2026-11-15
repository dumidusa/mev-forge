package liquidation

// W5.1b(b) / W6.2: liquidations PREPARED before the price update. For a position close to liquidation
// the scanner finds the exact feed answer X that makes it liquidatable (validity.FindTrigger), and builds
// a "virtual hit": the position as Morpho would see it at the oracle price for X. M1 simulates and builds
// it like a real hit; Build adds the validity predicates, so the tx waits inside the Base sequencer and
// is promoted right after the update that crosses X (docs/BASE_ORDERING.md §4).
//
// Chainlink EVENT feeds: the tx waits for the next transmission. SVR feeds (W6.6, -m1-svr-leftovers, OFF by
// default): the auction winner writes the price inside its own liquidation tx (R2b), so a plan there waits for
// that write (Watch.SVRRound) and only wins the positions the winner left (results/57-svr-public part a).

import (
	"errors"
	"fmt"
	"math"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/liq"
	"github.com/dumidu/mev-sim/internal/oracle"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/dumidu/mev-sim/internal/strategy"
	"github.com/dumidu/mev-sim/internal/validity"
)

// Watch is where the waiting tx looks (one per virtual hit).
type Watch struct {
	Aggregator string // the contract that stores the answer (not the proxy)
	TxSlotBase uint64 // s_transmissions mapping slot (proven at start)
	NextRound  uint32 // the round whose answer the tx waits for
	Morpho     string
	Trigger    validity.Trigger
	Gap        float64 // share the price must still move to reach the trigger (float pre-pass, ESTIMATED)
	Sigma      float64 // X4: the feed's volatility per sqrt(second) (0 = unknown -> closeness priority)
	ChainGap   float64 // X6: the ON-CHAIN gap (Gap may be CEX-corrected, O2); batches group on this one
	// SVRRound (W6.6, 0 = off): an SVR leftover plan. The primary round SVRRound is already in storage with its
	// answer (= Trigger.Answer); the tx waits for the auction winner's write latestSecondaryRoundId = SVRRound
	// (aggregator slot 13 bits 80..111) instead of the next transmission. Aggregator = the proven DualAggregator.
	SVRRound uint32
	// SVRRoundTs (W6.6b flag 3): the block time of that primary round's transmit (0 = unknown). The plan's lane
	// window ends at SVRRoundTs + Config.SVRShareSec.
	SVRRoundTs uint64
}

// FirstPassageProb (X4): chance a driftless random-walk log-price with volatility sigma (per sqrt second)
// falls by the share `gap` within t seconds = 2 Phi(-d / (sigma sqrt t)) with d = -ln(1 - gap) (reflection
// principle). ESTABLISHED formula; for oracle prices an ESTIMATE (fat tails, deviation steps). Pure: tested.
func FirstPassageProb(gap, sigma, t float64) float64 {
	switch {
	case gap <= 0:
		return 1
	case gap >= 1 || sigma <= 0 || t <= 0:
		return 0
	}
	z := -math.Log(1-gap) / (sigma * math.Sqrt(t))
	return math.Erfc(z / math.Sqrt2) // = 2 Phi(-z)
}

// FirstPassagePriority = NET x P(hit within t), scaled to an integer (1e6 per cent). Pure: tested.
func FirstPassagePriority(netCents int64, gap, sigma, t float64) int64 {
	if netCents <= 0 {
		return 0
	}
	return int64(math.Round(float64(netCents) * FirstPassageProb(gap, sigma, t) * 1e6))
}

// LanePriority ranks waiting plans for the few validity lanes: NET x closeness, where a plan one typical
// alt-feed deviation step away (0.5 %) counts half and one at the 2 % edge a fifth (ASSUMED weights, until
// O2 measures how often a gap closes). Integer cents in, integer out. Pure: tested.
func LanePriority(netCents int64, gap float64) int64 {
	if netCents <= 0 {
		return 0
	}
	bps := int64(math.Round(math.Max(gap, 0) * 1e4))
	return netCents * 10_000 / (10_000 + 200*bps)
}

// Anticipated is the event payload: virtual hits (price = at the trigger) + where each one waits.
type Anticipated struct {
	Block   chain.Header
	Hits    []liq.MorphoHit
	Watches []Watch // same order as Hits
	Env     Env
}

// VirtualHit is p in market m (accrued) at the oracle price for answer t.Answer of feed t.Feed.
func VirtualHit(o *oracle.Oracle, t validity.Trigger, key morpho.PosKey, p *morpho.Position, m *morpho.Market) (liq.MorphoHit, error) {
	if t.AlreadyIn {
		return liq.MorphoHit{}, errors.New("already liquidatable: a normal tx, not a waiting one")
	}
	price, ok := validity.PriceAt(o, t.Feed, &t.Answer)
	if !ok {
		return liq.MorphoHit{}, errors.New("price() reverts at the trigger answer")
	}
	h, err := morpho.CheckHealth(p, m, &price)
	if err != nil {
		return liq.MorphoHit{}, err
	}
	if h.Healthy {
		return liq.MorphoHit{}, fmt.Errorf("healthy at the trigger answer %s (stale trigger)", t.Answer.Dec())
	}
	l, err := morpho.MaxLiq(p, m, &price)
	if err != nil {
		return liq.MorphoHit{}, err
	}
	return liq.MorphoHit{Key: key, Health: h, Liq: l, Price: price, Market: *m, Pos: *p}, nil
}

// cond is the validity part of a waiting candidate.
func (w *Watch) preds(h *liq.MorphoHit) []validity.Predicate {
	if w.SVRRound != 0 {
		pl := validity.SVRLeftoverPlan{Aggregator: w.Aggregator, Round: w.SVRRound, Morpho: w.Morpho,
			Market: h.Key.Market, User: h.Key.User, Position: h.Pos}
		return pl.Watch()
	}
	pl := validity.LiquidationPlan{Aggregator: w.Aggregator, NextRound: w.NextRound, TxSlotBase: w.TxSlotBase,
		Trigger: w.Trigger, Morpho: w.Morpho, Market: h.Key.Market, User: h.Key.User, Position: h.Pos}
	return pl.Watch()
}

// WaitView (dashboard, read-only): for a waiting plan, its market, how far the feed still had to move to the trigger
// when it was priced (ChainGap, a share; ESTIMATED float pre-pass), the direction, and the chance the feed gets there
// within 20 s (X4 first passage, ESTIMATED; -1 = no volatility yet). ok=false: not a waiting M1 plan.
func WaitView(p strategy.Plan) (market morpho.MarketParams, gap float64, below bool, p20 float64, ok bool) {
	pl, isPlan := p.Payload.(*plan)
	if !isPlan || pl.c == nil || pl.c.watch == nil || len(pl.c.hits) == 0 {
		return morpho.MarketParams{}, 0, false, 0, false
	}
	w := pl.c.watch
	p20 = -1
	if w.Sigma > 0 {
		p20 = FirstPassageProb(w.ChainGap, w.Sigma, 20)
	}
	return pl.c.hits[0].Market.Params, w.ChainGap, w.Trigger.Below, p20, true
}

// SVRInfo (W6.6): the aggregator and round an SVR leftover plan waits for (ok=false: not one). The backtest
// needs it: such a plan fires only in the block where that round's secondary write lands.
func SVRInfo(p strategy.Plan) (aggregator string, round uint32, ok bool) {
	var c *cand
	if pl, isPlan := p.Payload.(*plan); isPlan {
		c = pl.c
	} else if x, isCand := p.Opp.Payload.(*cand); isCand {
		c = x
	}
	if c == nil || c.watch == nil || c.watch.SVRRound == 0 {
		return "", 0, false
	}
	return c.watch.Aggregator, c.watch.SVRRound, true
}

// Member is one borrower of a plan and its part of the profit BEFORE gas and bid (W6.6b: the backtest counts a
// batch by the borrowers it really gets, not the whole batch).
type Member struct {
	Key         morpho.PosKey
	ProfitCents int64
}

// Members of an M1 plan (nil: not one, or dropped before Simulate finished). ESTIMATED split: each borrower's
// share of the ONE sale by seized collateral minus its own repay.
func Members(p strategy.Plan) []Member {
	pl, ok := p.Payload.(*plan)
	if !ok || pl.c == nil || len(pl.member) != len(pl.c.hits) {
		return nil
	}
	out := make([]Member, len(pl.member))
	for i := range pl.member {
		out[i] = Member{Key: pl.c.hits[i].Key, ProfitCents: pl.member[i]}
	}
	return out
}

// PlanInfo is what the shadow race report (W6.1) needs from an M1 plan: which positions it covers, its
// tip and whether it is a waiting (validity) plan. ok=false: not an M1 plan.
func PlanInfo(p strategy.Plan) (keys []morpho.PosKey, tipWei uint64, waiting bool, ok bool) {
	pl, isPlan := p.Payload.(*plan)
	if isPlan {
		for i := range pl.c.hits {
			keys = append(keys, pl.c.hits[i].Key)
		}
		return keys, pl.tipWei, pl.c.watch != nil, true
	}
	if c, isCand := p.Opp.Payload.(*cand); isCand { // dropped before Simulate finished: the opportunity still names them
		for i := range c.hits {
			keys = append(keys, c.hits[i].Key)
		}
		return keys, 0, c.watch != nil, true
	}
	return nil, 0, false, false
}
