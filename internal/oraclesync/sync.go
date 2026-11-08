// Package oraclesync keeps oracle.State live and exact: load every tracked
// oracle at one block, then per block apply AnswerUpdated logs + one
// multicall for the few things that have no event (vault rates, custom
// oracles, Aave prices), undo reorged blocks, and prove the result with a
// drift check against price() itself.
package oraclesync

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/multicall"
	"github.com/dumidu/mev-sim/internal/oracle"
	"github.com/holiman/uint256"
)

// MarketRef is a Morpho market and the oracle it reads.
type MarketRef struct {
	ID     [32]byte
	Oracle oracle.Addr
}

type Syncer struct {
	S         *oracle.State
	RPC       multicall.Caller // bulk: load, drift
	Hot       multicall.Caller // per-block polls
	Multicall string
	Logs      func(ctx context.Context, blockHash string) ([]eth.Log, error) // logs of the followed aggregators
	Batch     int
	Parallel  int
	Logf      func(string, ...any)

	AaveOracle string        // "" = no Aave prices
	AaveAssets []oracle.Addr // Aave reserves, in getReservesList order
	AaveUnit   uint256.Int   // BASE_CURRENCY_UNIT (1e8 = USD, 8 decimals)

	Markets map[[32]byte]*oracle.Oracle

	Stats     Stats
	plan      *poll // calls re-read every block; nil = rebuild
	pollStale bool  // the last block's poll failed: polled values are one block old

	// SkipPoll: apply only the logs of the next block, no price() poll. For a
	// caller that is behind and applies several blocks at once: polled values
	// are read at the newest block only (they are a current value, not a history).
	SkipPoll bool

	// HotOracle (optional) says which oracles must be re-read every block; the rest are re-read every
	// ColdEvery blocks. nil = everything every block.
	HotOracle func(oracle.Addr) bool
	ColdEvery int
	coldSkip  map[oracle.Addr]bool // oracles not re-read at the latest block
	lastPoll  uint64               // block of the previous poll (range following polls once per ~5 blocks)
}

// Read runs view calls at one block with the bulk client (chunked, in order).
func (y *Syncer) Read(ctx context.Context, calls []multicall.Call, blockHash string) ([]multicall.Result, error) {
	return y.batch(ctx, y.RPC, calls, blockHash)
}

// ReadSlow is Read one multicall at a time: for background self-checks, so a burst of them never
// competes with the per-block poll and logs for the same RPC key (detect 2026-10-21).
func (y *Syncer) ReadSlow(ctx context.Context, calls []multicall.Call, blockHash string) ([]multicall.Result, error) {
	return y.batchPar(ctx, y.RPC, calls, blockHash, 1)
}

type Stats struct {
	Blocks, Logs, FeedUpdates, Repriced, Reverted int
	Polls, PollFailed, PollSkipped                int
	PollTime                                      time.Duration
	Demoted                                       int // oracles / feeds switched to polling after a drift finding
	SVRUpdates                                    int // feed answers re-read after a Chainlink SVR (secondary) update
	SVRPolled                                     int // SVR feeds switched to per-block polling
	PollColdSkipped                               int // poll groups left for a later block (cold: no market near liquidation)
}

func blockTag(hash string) map[string]any { return map[string]any{"blockHash": hash} }

// LoadReport says what Load found.
type LoadReport struct {
	Oracles, ChainlinkV2, WithVault, Polled, Reverting int
	EventFeeds, PolledFeeds                            int
	NotFormula                                         int      // all getters answer, but computed != price(): polled instead
	Notes                                              []string // one line per oracle that is not the plain formula
}

// Load reads every oracle of markets (and Aave prices) at blockHash and
// proves each computed price equals price() there.
func (y *Syncer) Load(ctx context.Context, markets []MarketRef, blockHash string) (LoadReport, error) {
	var rep LoadReport
	y.Markets = map[[32]byte]*oracle.Oracle{}
	var addrs []oracle.Addr
	seen := map[oracle.Addr]bool{}
	for _, m := range markets {
		if !m.Oracle.IsZero() && !seen[m.Oracle] {
			seen[m.Oracle] = true
			addrs = append(addrs, m.Oracle)
		}
	}
	// 1. oracle getters: price() + the 9 MorphoChainlinkOracleV2 immutables
	getters := [][]byte{oracle.SelPrice, oracle.SelScaleFactor, oracle.SelBaseVault, oracle.SelBaseVaultSample,
		oracle.SelQuoteVault, oracle.SelQuoteVaultSample, oracle.SelBaseFeed1, oracle.SelBaseFeed2,
		oracle.SelQuoteFeed1, oracle.SelQuoteFeed2}
	var calls []multicall.Call
	for _, a := range addrs {
		for _, g := range getters {
			calls = append(calls, multicall.Call{Target: a.String(), Data: g})
		}
	}
	res, err := y.batch(ctx, y.RPC, calls, blockHash)
	if err != nil {
		return rep, fmt.Errorf("oracle getters: %w", err)
	}
	type raw struct {
		o         *oracle.Oracle
		chain     uint256.Int
		chainOK   bool
		formula   bool
		feedAddrs [4]oracle.Addr
	}
	raws := make([]*raw, len(addrs))
	feedSet := map[oracle.Addr]bool{}
	var feedList []oracle.Addr
	for i, a := range addrs {
		r := res[i*len(getters) : (i+1)*len(getters)]
		x := &raw{o: &oracle.Oracle{Addr: a}}
		raws[i] = x
		if r[0].OK {
			if p, err := oracle.Word(r[0].Data, 0); err == nil {
				x.chain, x.chainOK = *p, true
			}
		}
		x.formula = true
		var words [9]*uint256.Int
		var vaults [2]oracle.Addr
		for j := 1; j < len(getters); j++ {
			if !r[j].OK {
				x.formula = false
				break
			}
			switch j {
			case 2, 4:
				v, err := oracle.AddrWord(r[j].Data)
				if err != nil {
					x.formula = false
				}
				vaults[(j-2)/2] = v
			case 6, 7, 8, 9:
				f, err := oracle.AddrWord(r[j].Data)
				if err != nil {
					x.formula = false
				}
				x.feedAddrs[j-6] = f
			default:
				w, err := oracle.Word(r[j].Data, 0)
				if err != nil {
					x.formula = false
				}
				words[j-1] = w
			}
		}
		if !x.formula {
			continue
		}
		x.o.Scale, x.o.BaseSample, x.o.QuoteSample = *words[0], *words[2], *words[4]
		x.o.BaseVault, x.o.QuoteVault = vaults[0], vaults[1]
		for _, f := range x.feedAddrs {
			if !f.IsZero() && !feedSet[f] {
				feedSet[f] = true
				feedList = append(feedList, f)
			}
		}
	}

	// 2. feeds (aggregator, answer, name) and vault rates
	calls = calls[:0]
	for _, f := range feedList {
		for _, sel := range [][]byte{oracle.SelAggregator, oracle.SelLatestRoundData, oracle.SelDescription, oracle.SelDecimals} {
			calls = append(calls, multicall.Call{Target: f.String(), Data: sel})
		}
	}
	nFeedCalls := len(calls)
	for _, x := range raws {
		if x.formula {
			calls = append(calls, vaultCalls(x.o)...)
		}
	}
	if len(calls) > 0 {
		if res, err = y.batch(ctx, y.RPC, calls, blockHash); err != nil {
			return rep, fmt.Errorf("feeds + vaults: %w", err)
		}
	}
	feeds := map[oracle.Addr]*oracle.Feed{}
	for i, a := range feedList {
		r := res[4*i : 4*i+4]
		f := &oracle.Feed{Proxy: a, Mode: oracle.FeedPolled}
		if r[0].OK {
			if agg, err := oracle.AddrWord(r[0].Data); err == nil && !agg.IsZero() {
				f.Aggregator, f.Mode = agg, oracle.FeedEvent
			}
		}
		f.Answer, f.UpdatedAt, f.Failed = parseRound(r[1])
		if r[2].OK {
			f.Desc = oracle.ParseString(r[2].Data)
		}
		if r[3].OK {
			if d, err := oracle.Word(r[3].Data, 0); err == nil && d.IsUint64() && d.Uint64() < 256 {
				f.Decimals = uint8(d.Uint64())
			}
		}
		feeds[a] = f
	}
	at := nFeedCalls
	usedFeeds := map[*oracle.Feed]bool{}
	for _, x := range raws {
		o := x.o
		if x.formula {
			n := len(vaultCalls(o))
			setVaults(o, res[at:at+n])
			at += n
			for k, fa := range x.feedAddrs {
				if !fa.IsZero() {
					o.Feeds[k] = feeds[fa]
				}
			}
			p, ok := o.Compute()
			if ok != x.chainOK || (ok && p != x.chain) {
				// a different contract that happens to have the same getters
				rep.NotFormula++
				rep.Notes = append(rep.Notes, fmt.Sprintf("%s: getters look like ChainlinkOracleV2 but computed %s != price() %s -> polled",
					o.Addr, show(p, ok), show(x.chain, x.chainOK)))
				x.formula = false
				o.Feeds = [4]*oracle.Feed{}
			}
		}
		if !x.formula {
			o.Kind = oracle.KindPolled
			o.Polled, o.PolledOK = x.chain, x.chainOK
		} else {
			for _, f := range o.Feeds {
				if f != nil && !usedFeeds[f] {
					usedFeeds[f] = true
					y.S.AddFeed(f)
				}
			}
		}
		y.S.AddOracle(o)
		switch {
		case o.Kind == oracle.KindPolled:
			rep.Polled++
		case o.HasVault():
			rep.ChainlinkV2++
			rep.WithVault++
		default:
			rep.ChainlinkV2++
		}
		if !o.OK {
			rep.Reverting++
		}
	}
	rep.Oracles = len(addrs)
	for f := range usedFeeds {
		if f.Mode == oracle.FeedEvent {
			rep.EventFeeds++
		} else {
			rep.PolledFeeds++
		}
	}
	for _, m := range markets {
		if o := y.S.Oracles[m.Oracle]; o != nil {
			y.Markets[m.ID] = o
			o.Markets++
		}
	}

	// 3. Aave prices + unit
	if y.AaveOracle != "" && len(y.AaveAssets) > 0 {
		r, err := multicall.Do(ctx, y.RPC, y.Multicall, []multicall.Call{
			{Target: y.AaveOracle, Data: oracle.SelBaseCurrencyUnit},
			{Target: y.AaveOracle, Data: oracle.GetAssetsPricesCall(y.AaveAssets)},
		}, blockTag(blockHash))
		if err != nil {
			return rep, fmt.Errorf("aave prices: %w", err)
		}
		if !r[0].OK || !r[1].OK {
			return rep, fmt.Errorf("aave oracle call reverted")
		}
		u, err := oracle.Word(r[0].Data, 0)
		if err != nil {
			return rep, err
		}
		y.AaveUnit = *u
		ps, err := oracle.ParseUintArray(r[1].Data, len(y.AaveAssets))
		if err != nil {
			return rep, err
		}
		for i, a := range y.AaveAssets {
			y.S.SetAave(a, ps[i])
		}
	}
	y.plan = nil
	return rep, nil
}

func show(p uint256.Int, ok bool) string {
	if !ok {
		return "revert"
	}
	return p.Dec()
}

func vaultCalls(o *oracle.Oracle) []multicall.Call {
	var out []multicall.Call
	if !o.BaseVault.IsZero() {
		out = append(out, multicall.Call{Target: o.BaseVault.String(), Data: oracle.ConvertToAssetsCall(&o.BaseSample)})
	}
	if !o.QuoteVault.IsZero() {
		out = append(out, multicall.Call{Target: o.QuoteVault.String(), Data: oracle.ConvertToAssetsCall(&o.QuoteSample)})
	}
	return out
}

// vaultValues decodes the vaultCalls answers (VaultLib: vault 0 -> 1).
func vaultValues(o *oracle.Oracle, r []multicall.Result) (base, quote uint256.Int, failed bool) {
	base.SetOne()
	quote.SetOne()
	i := 0
	for _, side := range []struct {
		vault oracle.Addr
		out   *uint256.Int
	}{{o.BaseVault, &base}, {o.QuoteVault, &quote}} {
		if side.vault.IsZero() {
			continue
		}
		w, err := oracle.Word(r[i].Data, 0)
		if !r[i].OK || err != nil {
			failed = true
		} else {
			*side.out = *w
		}
		i++
	}
	return
}

func setVaults(o *oracle.Oracle, r []multicall.Result) {
	o.BaseAssets, o.QuoteAssets, o.VaultFailed = vaultValues(o, r)
}

// PollFeedsOf switches every feed of an aggregator to polled latestRoundData (1 call per block).
// For Chainlink SVR DualAggregators: their answer can change WITHOUT an event (secondary -> primary
// after a delay, Chainlink SVR docs; detect 2026-10-21: 10 oracles drifted at once, no event).
// Returns how many feeds were switched.
func (y *Syncer) PollFeedsOf(agg oracle.Addr) int {
	feeds := append([]*oracle.Feed(nil), y.S.ByAgg[agg]...)
	for _, f := range feeds {
		y.S.SetPolled(f)
	}
	if len(feeds) > 0 {
		y.plan = nil // rebuild the per-block poll with these feeds
		y.Stats.SVRPolled += len(feeds)
	}
	return len(feeds)
}

// pollFor returns the part of the poll to run at this block (C4, detect 2026-10-21: the full poll took
// 1.6 s per block): groups that price a HOT oracle (HotOracle: a market near liquidation) or no oracle
// (Aave) every block; the others every ColdEvery blocks, staggered per ORACLE (its address picks the
// block) so each block carries ~1/ColdEvery of them - all at once took 3-4 s every 15th block (detect
// 2026-10-21). A group is read when any of its oracles is due, so at its block an oracle has ALL its
// groups fresh. coldSkip remembers what was not re-read, so the drift check does not compare it.
func (y *Syncer) pollFor(p *poll, block uint64) *poll {
	y.coldSkip = map[oracle.Addr]bool{}
	prev := y.lastPoll
	if block > prev {
		y.lastPoll = block
	}
	if y.HotOracle == nil || y.ColdEvery <= 1 {
		return p
	}
	q := &poll{}
	at := 0
	for i, n := range p.sizes {
		hot := p.owners[i] == nil
		for _, o := range p.owners[i] {
			if y.HotOracle(o.Addr) || y.coldDue(o.Addr, prev, block) {
				hot = true
				break
			}
		}
		if hot {
			q.calls = append(q.calls, p.calls[at:at+n]...)
			q.apply, q.sizes, q.owners = append(q.apply, p.apply[i]), append(q.sizes, n), append(q.owners, p.owners[i])
		} else {
			y.Stats.PollColdSkipped++
			for _, o := range p.owners[i] {
				y.coldSkip[o.Addr] = true
			}
		}
		at += n
	}
	return q
}

// coldDue: is the oracle's turn (every ColdEvery blocks, staggered by its address) in (prev, block]?
// 2026-11-08: polls now come once per ~5 blocks (range following on 200 ms Base blocks), so "exactly this
// block" would skip most turns; a span counts every turn once. prev = 0 / no span = the old exact check.
func (y *Syncer) coldDue(a oracle.Addr, prev, block uint64) bool {
	k, n := uint64(a[0])+uint64(a[19]), uint64(y.ColdEvery)
	if prev == 0 || block <= prev {
		return (block+k)%n == 0
	}
	return (block+k)/n > (prev+k)/n
}

// svrFeeds: the event-followed feeds whose aggregator logged SecondaryRoundIdUpdated in this block.
func (y *Syncer) svrFeeds(logs []eth.Log) []*oracle.Feed {
	var out []*oracle.Feed
	seen := map[*oracle.Feed]bool{}
	for _, l := range logs {
		if len(l.Topics) == 0 || !strings.EqualFold(l.Topics[0], oracle.TopicSecondaryRoundIdUpdated) {
			continue
		}
		agg, err := oracle.ParseAddr(l.Address)
		if err != nil {
			continue
		}
		for _, f := range y.S.ByAgg[agg] {
			if !seen[f] {
				seen[f] = true
				out = append(out, f)
			}
		}
	}
	return out
}

// parseRound decodes latestRoundData(): answer = word 1, updatedAt = word 3.
func parseRound(r multicall.Result) (answer uint256.Int, updatedAt uint64, failed bool) {
	if !r.OK {
		return answer, 0, true
	}
	a, err1 := oracle.Word(r.Data, 1)
	t, err2 := oracle.Word(r.Data, 3)
	if err1 != nil || err2 != nil || !t.IsUint64() {
		return answer, 0, true
	}
	return *a, t.Uint64(), false
}

// ---- per block ---------------------------------------------------------------

// poll is everything re-read each block, with how to apply the answers.
type poll struct {
	calls  []multicall.Call
	apply  []func(s *oracle.State, r []multicall.Result) // one per group, in call order
	sizes  []int
	owners [][]*oracle.Oracle // per group: the oracles it prices (nil = always polled, e.g. Aave)
}

func (y *Syncer) buildPlan() *poll {
	p := &poll{}
	var owners []*oracle.Oracle // set before each add
	add := func(calls []multicall.Call, f func(*oracle.State, []multicall.Result)) {
		if len(calls) == 0 {
			return
		}
		p.calls = append(p.calls, calls...)
		p.apply = append(p.apply, f)
		p.sizes = append(p.sizes, len(calls))
		p.owners = append(p.owners, owners)
	}
	for _, f := range y.S.Feeds {
		if f.Mode == oracle.FeedPolled && len(f.Oracles) > 0 {
			f := f
			owners = f.Oracles
			add([]multicall.Call{{Target: f.Proxy.String(), Data: oracle.SelLatestRoundData}}, func(s *oracle.State, r []multicall.Result) {
				a, t, failed := parseRound(r[0])
				if s.SetFeed(f, a, t, failed) && !failed {
					f.Updates++
				}
			})
		}
	}
	for _, o := range y.S.Oracles {
		o := o
		owners = []*oracle.Oracle{o}
		switch {
		case o.Kind == oracle.KindPolled:
			add([]multicall.Call{{Target: o.Addr.String(), Data: oracle.SelPrice}}, func(s *oracle.State, r []multicall.Result) {
				var p uint256.Int
				ok := r[0].OK
				if w, err := oracle.Word(r[0].Data, 0); ok && err == nil {
					p = *w
				} else {
					ok = false
				}
				s.SetPolledPrice(o, p, ok)
			})
		case o.HasVault():
			add(vaultCalls(o), func(s *oracle.State, r []multicall.Result) {
				b, q, failed := vaultValues(o, r)
				s.SetVaults(o, b, q, failed)
			})
		}
	}
	if y.AaveOracle != "" && len(y.AaveAssets) > 0 {
		assets := y.AaveAssets
		owners = nil
		add([]multicall.Call{{Target: y.AaveOracle, Data: oracle.GetAssetsPricesCall(assets)}}, func(s *oracle.State, r []multicall.Result) {
			if !r[0].OK {
				return // keep the old prices; the next block re-reads
			}
			ps, err := oracle.ParseUintArray(r[0].Data, len(assets))
			if err != nil {
				return
			}
			for i, a := range assets {
				s.SetAave(a, ps[i])
			}
		})
	}
	return p
}

// PollSize is how many calls each block re-reads.
func (y *Syncer) PollSize() int {
	if y.plan == nil {
		y.plan = y.buildPlan()
	}
	return len(y.plan.calls)
}

// BlockResult is what one block changed.
type BlockResult struct {
	Updates     []oracle.FeedUpdate // AnswerUpdated applied
	Changed     []*oracle.Oracle    // oracles whose price() changed
	AaveChanged int
	PollErr     error // the poll failed: polled values stay as they were (next block re-reads)
}

// ApplyBlock applies one canonical block. The poll multicall runs at the
// same time as the logs request, so it adds no wait when both are ~equal.
func (y *Syncer) ApplyBlock(ctx context.Context, h chain.Header) (BlockResult, error) {
	var out BlockResult
	if y.plan == nil {
		y.plan = y.buildPlan()
	}
	p := y.pollFor(y.plan, h.Number)
	var pollRes []multicall.Result
	var pollErr error
	done := make(chan struct{})
	t0 := time.Now()
	poll := len(p.calls) > 0 && !y.SkipPoll
	go func() {
		defer close(done)
		if !poll {
			return
		}
		c, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		pollRes, pollErr = y.batch(c, y.Hot, p.calls, h.Hash)
	}()
	logs, err := y.Logs(ctx, h.Hash)
	<-done
	if err != nil {
		return out, fmt.Errorf("logs of block %d: %w", h.Number, err)
	}
	if poll {
		y.Stats.Polls++
		y.Stats.PollTime += time.Since(t0)
	} else if len(p.calls) > 0 {
		y.Stats.PollSkipped++
	}

	y.S.BeginBlock(h.Number)
	for _, l := range logs {
		ups, err := y.S.ApplyLog(l)
		if err != nil {
			y.S.EndBlock(h.Number)
			return out, fmt.Errorf("block %d log %d: %w", h.Number, l.LogIndex, err)
		}
		if len(ups) > 0 {
			y.Stats.Logs++
		}
		out.Updates = append(out.Updates, ups...)
	}
	// Chainlink SVR: the auction winner's tx writes a new price WITHOUT AnswerUpdated (only
	// SecondaryRoundIdUpdated on the DualAggregator). Re-read those feeds at this block, else our
	// formula prices go stale (detect 2026-10-21: 28 oracles drifted at once on ETH/USD, -0.17%).
	if svr := y.svrFeeds(logs); len(svr) > 0 {
		calls := make([]multicall.Call, len(svr))
		for i, f := range svr {
			calls[i] = multicall.Call{Target: f.Proxy.String(), Data: oracle.SelLatestRoundData}
		}
		c, cancel := context.WithTimeout(ctx, 4*time.Second)
		res, err := y.batch(c, y.Hot, calls, h.Hash)
		cancel()
		if err != nil {
			y.S.EndBlock(h.Number)
			return out, fmt.Errorf("block %d SVR feed re-read: %w", h.Number, err)
		}
		for i, f := range svr {
			a, t, failed := parseRound(res[i])
			old := f.Answer
			if !failed && y.S.SetFeed(f, a, t, false) {
				f.Updates++
				y.Stats.SVRUpdates++
				out.Updates = append(out.Updates, oracle.FeedUpdate{Feed: f, Old: old, New: a, UpdatedAt: t})
			}
		}
	}
	if poll {
		y.pollStale = pollErr != nil
	}
	if pollErr != nil {
		y.Stats.PollFailed++
		out.PollErr = pollErr
	} else if pollRes != nil {
		at := 0
		aaveOld := copyAave(y.S.Aave)
		for i, f := range p.apply {
			f(y.S, pollRes[at:at+p.sizes[i]])
			at += p.sizes[i]
		}
		out.AaveChanged = countAaveChanges(aaveOld, y.S.Aave)
	}
	out.Changed = y.S.EndBlock(h.Number)
	y.Stats.Blocks++
	y.Stats.FeedUpdates += len(out.Updates)
	y.Stats.Repriced += len(out.Changed)
	return out, nil
}

func copyAave(m map[oracle.Addr]*uint256.Int) map[oracle.Addr]uint256.Int {
	out := make(map[oracle.Addr]uint256.Int, len(m))
	for a, p := range m {
		out[a] = *p
	}
	return out
}

func countAaveChanges(old map[oracle.Addr]uint256.Int, now map[oracle.Addr]*uint256.Int) int {
	n := 0
	for a, p := range now {
		if o, ok := old[a]; ok && o != *p {
			n++
		}
	}
	return n
}

// Revert undoes reorged blocks (newest first) and returns repriced oracles.
func (y *Syncer) Revert(hs []chain.Header) []*oracle.Oracle {
	var changed []*oracle.Oracle
	for _, h := range hs {
		changed = append(changed, y.S.Revert(h.Number)...)
		y.Stats.Reverted++
	}
	return changed
}

// batch runs calls in chunks, a few chunks in parallel, keeping order.
func (y *Syncer) batch(ctx context.Context, rpc multicall.Caller, calls []multicall.Call, blockHash string) ([]multicall.Result, error) {
	return y.batchPar(ctx, rpc, calls, blockHash, y.Parallel)
}

func (y *Syncer) batchPar(ctx context.Context, rpc multicall.Caller, calls []multicall.Call, blockHash string, par int) ([]multicall.Result, error) {
	size, par := max(y.Batch, 1), max(par, 1)
	out := make([]multicall.Result, len(calls))
	var mu sync.Mutex
	var firstErr error
	sem := make(chan struct{}, par)
	var wg sync.WaitGroup
	for from := 0; from < len(calls); from += size {
		to := min(from+size, len(calls))
		sem <- struct{}{}
		wg.Add(1)
		go func(from, to int) {
			defer func() { <-sem; wg.Done() }()
			r, err := multicall.Do(ctx, rpc, y.Multicall, calls[from:to], blockTag(blockHash))
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if firstErr == nil {
					firstErr = fmt.Errorf("multicall %d..%d: %w", from, to, err)
				}
				return
			}
			copy(out[from:to], r)
		}(from, to)
	}
	wg.Wait()
	return out, firstErr
}

// Track adds a market whose oracle was not loaded at start (W2.5: a new
// market, or one that got its first borrower later). An oracle already
// tracked is shared; a new one is read with price() every block (exact by
// definition, one call per block).
func (y *Syncer) Track(ctx context.Context, m MarketRef, blockHash string) (*oracle.Oracle, error) {
	if y.Markets == nil {
		y.Markets = map[[32]byte]*oracle.Oracle{}
	}
	if o := y.Markets[m.ID]; o != nil {
		return o, nil
	}
	if o := y.S.Oracles[m.Oracle]; o != nil {
		y.Markets[m.ID] = o
		o.Markets++
		return o, nil
	}
	if m.Oracle.IsZero() {
		return nil, fmt.Errorf("market has no oracle")
	}
	res, err := y.batch(ctx, y.RPC, []multicall.Call{{Target: m.Oracle.String(), Data: oracle.SelPrice}}, blockHash)
	if err != nil {
		return nil, err
	}
	o := &oracle.Oracle{Addr: m.Oracle, Kind: oracle.KindPolled, Markets: 1}
	if res[0].OK {
		if p, err := oracle.Word(res[0].Data, 0); err == nil {
			o.Polled, o.PolledOK = *p, true
		}
	}
	y.S.AddOracle(o)
	y.Markets[m.ID] = o
	y.plan = nil
	return o, nil
}

// TrackAaveAsset adds a new Aave reserve to the per-block price read.
func (y *Syncer) TrackAaveAsset(a oracle.Addr) {
	for _, x := range y.AaveAssets {
		if x == a {
			return
		}
	}
	y.AaveAssets = append(y.AaveAssets, a)
	y.plan = nil
}
