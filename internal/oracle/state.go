package oracle

import (
	"fmt"
	"math"
	"math/big"
	"strings"

	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/holiman/uint256"
)

// FeedMode says how we learn a feed's new answer.
type FeedMode uint8

const (
	FeedEvent  FeedMode = iota // AnswerUpdated log of its aggregator (no RPC)
	FeedPolled                 // latestRoundData() re-read every block (no aggregator() getter, or demoted)
)

func (m FeedMode) String() string { return [...]string{"event", "polled"}[m] }

// Feed is one Chainlink-style price feed (the proxy address the oracle reads).
type Feed struct {
	Proxy      Addr
	Aggregator Addr // FeedEvent: the contract that emits AnswerUpdated
	Mode       FeedMode
	Desc       string // "XRP / USD"
	Decimals   uint8
	Answer     uint256.Int // int256 as two's complement (negative = price() reverts)
	UpdatedAt  uint64
	Failed     bool   // latestRoundData() reverted at the last read
	Updates    int    // new answers applied live
	Round      uint32 // aggregator round of Answer (AnswerUpdated roundId; 0 = unknown, W5.1b)
	Vol        Vol    // X4: volatility of this feed's answers (live updates only)
	Oracles    []*Oracle
}

// Vol estimates a feed's volatility from its own updates (X4 first-passage lane priority): an EWMA of
// (log change)^2 / seconds between answers. For a random walk the sum of squared changes over ANY sampling,
// also Chainlink's deviation-triggered one, has expectation sigma^2 x time (quadratic variation), so the
// irregular updates do not bias it. ESTIMATED: fat tails and jumps make it a rough guide, not a fact.
type Vol struct {
	VarPerSec float64 // sigma^2 per second
	N         int     // updates seen
}

const volHalfLife = 20.0 // updates (ASSUMED): recent enough for a crash, smooth enough for one jump

// Add books one answer change old -> new after dt seconds (non-positive values / dt are ignored).
func (v *Vol) Add(old, new float64, dt uint64) {
	if old <= 0 || new <= 0 || dt == 0 || math.IsNaN(old) || math.IsNaN(new) {
		return
	}
	r := math.Log(new / old)
	x := r * r / float64(dt)
	if v.N == 0 {
		v.VarPerSec = x
	} else {
		lambda := math.Pow(0.5, 1/volHalfLife)
		v.VarPerSec = lambda*v.VarPerSec + (1-lambda)*x
	}
	v.N++
}

// Sigma per sqrt(second); ok only after 5 updates (fewer = no estimate, the caller falls back).
func (v Vol) Sigma() (float64, bool) {
	if v.N < 5 || v.VarPerSec <= 0 {
		return 0, false
	}
	return math.Sqrt(v.VarPerSec), true
}

func u256Float(x *uint256.Int) float64 {
	f, _ := new(big.Float).SetInt(x.ToBig()).Float64()
	return f
}

func (f *Feed) negative() bool { return f.Answer[3]>>63 == 1 }

// Kind says how an oracle's price is known.
type Kind uint8

const (
	KindChainlinkV2 Kind = iota // computed from feeds + vaults (proven == price())
	KindPolled                  // price() re-read every block (custom oracle)
)

func (k Kind) String() string { return [...]string{"chainlinkV2", "polled"}[k] }

// Oracle is one Morpho IOracle.
type Oracle struct {
	Addr Addr
	Kind Kind

	// KindChainlinkV2 (all immutable except the vault answers)
	Scale                   uint256.Int
	BaseVault, QuoteVault   Addr
	BaseSample, QuoteSample uint256.Int
	BaseAssets, QuoteAssets uint256.Int // convertToAssets(sample); 1 when the vault is 0
	VaultFailed             bool
	Feeds                   [4]*Feed // BASE_FEED_1, BASE_FEED_2, QUOTE_FEED_1, QUOTE_FEED_2; nil = address(0)

	// KindPolled
	Polled   uint256.Int
	PolledOK bool

	Price   uint256.Int // what price() returns now (1e36 scale)
	OK      bool        // false = price() reverts now
	Markets int         // tracked markets that use this oracle
}

func (o *Oracle) HasVault() bool { return !o.BaseVault.IsZero() || !o.QuoteVault.IsZero() }

// Compute is MorphoChainlinkOracleV2.price() in exact integers:
// SCALE_FACTOR.mulDiv(bv * B1 * B2, qv * Q1 * Q2) with OpenZeppelin mulDiv
// (floor, 512-bit middle). ok = false wherever Solidity would revert:
// a negative answer, a checked-multiply overflow, a zero denominator,
// or a result above 2^256.
func (o *Oracle) Compute() (price uint256.Int, ok bool) {
	if o.Kind == KindPolled {
		return o.Polled, o.PolledOK
	}
	if o.VaultFailed {
		return price, false
	}
	num, den := o.BaseAssets, o.QuoteAssets
	for i, f := range o.Feeds {
		if f == nil {
			continue // ChainlinkDataFeedLib.getPrice(address(0)) = 1
		}
		if f.Failed || f.negative() {
			return price, false
		}
		side := &num
		if i >= 2 {
			side = &den
		}
		if _, over := side.MulOverflow(side, &f.Answer); over {
			return price, false
		}
	}
	if den.IsZero() {
		return price, false
	}
	if _, over := price.MulDivOverflow(&o.Scale, &num, &den); over {
		return uint256.Int{}, false
	}
	return price, true
}

// State is every tracked feed and oracle. One goroutine owns it.
type State struct {
	Feeds   map[Addr]*Feed   // by proxy
	ByAgg   map[Addr][]*Feed // aggregator -> feeds that read it
	Oracles map[Addr]*Oracle

	// Aave V3 asset prices (AaveOracle.getAssetsPrices, base currency units)
	Aave map[Addr]*uint256.Int

	journal map[uint64][]func() // block -> undo steps
	cur     *[]func()
	dirty   map[*Oracle]bool
}

func NewState() *State {
	return &State{Feeds: map[Addr]*Feed{}, ByAgg: map[Addr][]*Feed{}, Oracles: map[Addr]*Oracle{},
		Aave: map[Addr]*uint256.Int{}, journal: map[uint64][]func(){}, dirty: map[*Oracle]bool{}}
}

// AddFeed registers a feed (load time, not journaled).
func (s *State) AddFeed(f *Feed) {
	s.Feeds[f.Proxy] = f
	if f.Mode == FeedEvent {
		s.ByAgg[f.Aggregator] = append(s.ByAgg[f.Aggregator], f)
	}
}

// AddOracle registers an oracle and computes its price (load time).
func (s *State) AddOracle(o *Oracle) {
	s.Oracles[o.Addr] = o
	for _, f := range o.Feeds {
		if f != nil {
			f.Oracles = append(f.Oracles, o)
		}
	}
	o.Price, o.OK = o.Compute()
}

// SetPolled switches a feed to polled mode (aggregator changed, or its
// events did not explain price()). Not journaled: a reorg does not undo it.
func (s *State) SetPolled(f *Feed) {
	if f.Mode == FeedPolled {
		return
	}
	list := s.ByAgg[f.Aggregator]
	for i, g := range list {
		if g == f {
			list = append(list[:i], list[i+1:]...)
			break
		}
	}
	if len(list) == 0 {
		delete(s.ByAgg, f.Aggregator)
	} else {
		s.ByAgg[f.Aggregator] = list
	}
	f.Mode = FeedPolled
}

// Aggregators is every address whose AnswerUpdated we follow.
func (s *State) Aggregators() []string {
	out := make([]string, 0, len(s.ByAgg))
	for a := range s.ByAgg {
		out = append(out, a.String())
	}
	return out
}

func (s *State) BeginBlock(n uint64) {
	steps := []func(){}
	s.cur = &steps
}

// EndBlock stores the undo steps and recomputes every oracle whose inputs
// changed. It returns the oracles whose price (or revert state) changed.
func (s *State) EndBlock(n uint64) []*Oracle {
	if s.cur != nil {
		s.journal[n] = *s.cur
		s.cur = nil
	}
	return s.recompute()
}

func (s *State) recompute() []*Oracle {
	var changed []*Oracle
	for o := range s.dirty {
		p, ok := o.Compute()
		if p != o.Price || ok != o.OK {
			o.Price, o.OK = p, ok
			changed = append(changed, o)
		}
	}
	clear(s.dirty)
	return changed
}

func (s *State) save(f func()) {
	if s.cur != nil {
		*s.cur = append(*s.cur, f)
	}
}

// Revert undoes block n (call newest first) and recomputes prices.
func (s *State) Revert(n uint64) []*Oracle {
	steps := s.journal[n]
	for i := len(steps) - 1; i >= 0; i-- {
		steps[i]()
	}
	delete(s.journal, n)
	return s.recompute()
}

// Forget drops undo data for blocks older than n.
func (s *State) Forget(n uint64) {
	for b := range s.journal {
		if b < n {
			delete(s.journal, b)
		}
	}
}

func (s *State) markFeed(f *Feed) {
	for _, o := range f.Oracles {
		s.dirty[o] = true
	}
}

// SetFeed stores a feed's new answer (from a log or a poll), journaled.
// It reports whether anything changed.
func (s *State) SetFeed(f *Feed, answer uint256.Int, updatedAt uint64, failed bool) bool {
	if f.Answer == answer && f.UpdatedAt == updatedAt && f.Failed == failed {
		return false
	}
	old, oldAt, oldFailed := f.Answer, f.UpdatedAt, f.Failed
	s.save(func() { f.Answer, f.UpdatedAt, f.Failed = old, oldAt, oldFailed; s.markFeed(f) })
	f.Answer, f.UpdatedAt, f.Failed = answer, updatedAt, failed
	s.markFeed(f)
	return true
}

// SetVaults stores re-read vault rates of an oracle, journaled.
func (s *State) SetVaults(o *Oracle, base, quote uint256.Int, failed bool) {
	if o.BaseAssets == base && o.QuoteAssets == quote && o.VaultFailed == failed {
		return
	}
	b, q, fl := o.BaseAssets, o.QuoteAssets, o.VaultFailed
	s.save(func() { o.BaseAssets, o.QuoteAssets, o.VaultFailed = b, q, fl; s.dirty[o] = true })
	o.BaseAssets, o.QuoteAssets, o.VaultFailed = base, quote, failed
	s.dirty[o] = true
}

// SetPolledPrice stores a re-read price() of a KindPolled oracle, journaled.
func (s *State) SetPolledPrice(o *Oracle, p uint256.Int, ok bool) {
	if o.Polled == p && o.PolledOK == ok {
		return
	}
	old, oldOK := o.Polled, o.PolledOK
	s.save(func() { o.Polled, o.PolledOK = old, oldOK; s.dirty[o] = true })
	o.Polled, o.PolledOK = p, ok
	s.dirty[o] = true
}

// SetAave stores an Aave asset price, journaled. Reports a change.
func (s *State) SetAave(a Addr, p uint256.Int) bool {
	old, had := s.Aave[a]
	if had && *old == p {
		return false
	}
	s.save(func() {
		if had {
			s.Aave[a] = old
		} else {
			delete(s.Aave, a)
		}
	})
	np := p
	s.Aave[a] = &np
	return true
}

// FeedUpdate is one new answer taken from an AnswerUpdated log.
type FeedUpdate struct {
	Feed      *Feed
	Old, New  uint256.Int
	UpdatedAt uint64
}

// ParseAnswerUpdated reads (aggregator, answer, updatedAt) from an AnswerUpdated log
// (ok = false: another event).
func ParseAnswerUpdated(l eth.Log) (agg Addr, answer uint256.Int, at uint64, ok bool, err error) {
	if len(l.Topics) < 3 || strings.ToLower(l.Topics[0]) != TopicAnswerUpdated {
		return agg, answer, 0, false, nil
	}
	if agg, err = ParseAddr(l.Address); err != nil {
		return agg, answer, 0, false, err
	}
	if err := answer.SetFromHex(trimZeros(l.Topics[1])); err != nil {
		return agg, answer, 0, false, fmt.Errorf("AnswerUpdated answer topic %q: %w", l.Topics[1], err)
	}
	w, err := Word(l.Data, 0)
	if err != nil || !w.IsUint64() {
		return agg, answer, 0, false, fmt.Errorf("AnswerUpdated updatedAt: bad data")
	}
	return agg, answer, w.Uint64(), true, nil
}

// ApplyLog applies one AnswerUpdated log of a followed aggregator. Logs of
// other contracts or events are ignored (ok = false).
func (s *State) ApplyLog(l eth.Log) (ups []FeedUpdate, err error) {
	agg, answer, at, ok, err := ParseAnswerUpdated(l)
	if err != nil || !ok {
		return nil, err
	}
	var round uint32
	var r uint256.Int
	if err := r.SetFromHex(trimZeros(l.Topics[2])); err == nil && r.IsUint64() && r.Uint64() <= math.MaxUint32 {
		round = uint32(r.Uint64())
	}
	for _, f := range s.ByAgg[agg] {
		old, oldAt := f.Answer, f.UpdatedAt
		if round != 0 {
			f.Round = round
		}
		if s.SetFeed(f, answer, at, false) {
			f.Updates++
			if oldAt > 0 && at > oldAt && !f.negative() { // X4 (not journaled: a reorg may count one change twice)
				f.Vol.Add(u256Float(&old), u256Float(&answer), at-oldAt)
			}
			ups = append(ups, FeedUpdate{Feed: f, Old: old, New: answer, UpdatedAt: at})
		}
	}
	return ups, nil
}

// Preview is one oracle's price if a pending answer lands (W5.1c Flashblocks).
type Preview struct {
	Old, New uint256.Int
	OK       bool // false = price() would revert with the new answer
}

// PreviewAnswer: the price of every oracle that reads `agg`'s event feeds IF its answer became `answer`
// (a pending AnswerUpdated seen in a Flashblock). The state is left exactly as it was: the sealed block
// applies the real update through ApplyLog (reorg-safe journal). Only oracles whose price changes are
// returned. Polled feeds are skipped (their answer comes from the per-block poll).
func (s *State) PreviewAnswer(agg Addr, answer uint256.Int) map[*Oracle]Preview {
	feeds := s.ByAgg[agg]
	if len(feeds) == 0 {
		return nil
	}
	type saved struct {
		f      *Feed
		answer uint256.Int
		failed bool
	}
	keep := make([]saved, len(feeds))
	for i, f := range feeds { // every feed of the aggregator first: an oracle may read two of them
		keep[i] = saved{f, f.Answer, f.Failed}
		f.Answer, f.Failed = answer, false
	}
	out := map[*Oracle]Preview{}
	for _, f := range feeds {
		for _, o := range f.Oracles {
			if _, done := out[o]; done || o.Kind != KindChainlinkV2 {
				continue
			}
			p, ok := o.Compute()
			out[o] = Preview{Old: o.Price, New: p, OK: ok}
		}
	}
	for _, k := range keep {
		k.f.Answer, k.f.Failed = k.answer, k.failed
	}
	for o, p := range out {
		if p.OK == o.OK && p.New == p.Old {
			delete(out, o)
		}
	}
	return out
}

// trimZeros makes a 32-byte topic acceptable to SetFromHex (no leading zeros).
func trimZeros(topic string) string {
	h := strings.TrimLeft(strings.TrimPrefix(strings.ToLower(topic), "0x"), "0")
	if h == "" {
		h = "0"
	}
	return "0x" + h
}
