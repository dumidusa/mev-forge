// Package preliq scans Morpho pre-liquidations on any EVM chain.
//
// Pipeline (all read-only, RPC only):
//
//  1. PreLiquidationFactory.CreatePreLiquidation logs -> every pre-liq contract
//     (market id + preLltv / preLCF / preLIF / oracle)
//  2. Morpho.SetAuthorization logs where `authorized` is a pre-liq contract
//     -> which borrowers opted in (and later opted out)
//  3. PreLiquidate logs from those contracts -> real history: count, volume,
//     bonus, who did them (competition), gas paid
//  4. Morpho.Liquidate logs on opted-in borrowers -> pre-liq windows that were
//     MISSED (the position fell through to a normal liquidation)
//  5. Snapshot at one block: every opted-in position -> zone + exact max
//     pre-liquidation quote (same integer math as the contract)
package preliq

import (
	"context"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"sync"

	"github.com/dumidu/mev-sim/internal/eth"
)

type Config struct {
	Morpho, Factory string
	From            uint64 // first block to scan (factory deployment block)
	To              uint64 // 0 = latest
	SnapshotBlock   uint64 // 0 = To
	LogSpan         uint64 // starting eth_getLogs range
	MaxLogSpan      uint64 // never grow the range past this
	Workers         int    // parallel eth_calls for the snapshot
	PriceEvents     bool   // read the oracle at each past event block (archive node)
	Logf            func(format string, a ...any)
}

type Contract struct {
	Address      string
	MarketID     string
	Params       Params
	CreatedBlock uint64
}

type Market struct {
	ID                         string
	Loan, Collateral, Oracle   string
	LLTV                       *big.Int
	LoanSym, CollSym           string
	LoanDecimals, CollDecimals int
}

func (m *Market) Label() string { return m.CollSym + "/" + m.LoanSym }

type Event struct {
	Block, LogIndex uint64
	Tx              string
	Contract        string
	MarketID        string
	Liquidator      string // msg.sender of preLiquidate (usually a bot contract)
	Borrower        string
	RepaidAssets    *big.Int
	RepaidShares    *big.Int
	SeizedAssets    *big.Int
	Price           *big.Int // pre-liq oracle at Block (nil if not read)
	Bonus           *big.Int // loan-token units, gross (nil if no price)
	GasWei          *big.Int // tx fee in native wei incl. L1 fee (nil if not read)
	TxFrom          string
}

type Liquidation struct {
	Block      uint64
	Tx         string
	MarketID   string
	Liquidator string
	Borrower   string
	Repaid     *big.Int
	Seized     *big.Int
	BadDebt    *big.Int
}

type Snapshot struct {
	Contract, Borrower, MarketID string
	Collateral, BorrowShares     *big.Int
	Price                        *big.Int
	Quote                        Quote
}

type Result struct {
	From, To, SnapshotBlock uint64
	Anchors                 []Anchor // block -> unix time samples; nil if timestamps were unavailable
	Contracts               []Contract
	Markets                 map[string]*Market
	OptIns                  map[string][]string // contract -> borrowers authorized at To
	EverOptedIn             int                 // distinct (contract, borrower) pairs ever authorized
	Events                  []Event
	MissedLiquidations      []Liquidation // normal liquidations of opted-in borrowers
	Snapshots               []Snapshot
}

type Scanner struct {
	c   eth.Chain
	cfg Config

	mu     sync.Mutex
	prices map[string]*big.Int // oracle@block -> price
}

func New(c eth.Chain, cfg Config) *Scanner {
	cfg.Morpho, cfg.Factory = strings.ToLower(cfg.Morpho), strings.ToLower(cfg.Factory)
	if cfg.LogSpan == 0 {
		cfg.LogSpan = 10_000
	}
	if cfg.MaxLogSpan == 0 {
		cfg.MaxLogSpan = 100_000
	}
	if cfg.Workers <= 0 {
		cfg.Workers = 8
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	return &Scanner{c: c, cfg: cfg, prices: map[string]*big.Int{}}
}

func (s *Scanner) Run(ctx context.Context) (*Result, error) {
	cfg := s.cfg
	if cfg.To == 0 {
		n, err := s.c.BlockNumber(ctx)
		if err != nil {
			return nil, fmt.Errorf("blockNumber: %w", err)
		}
		cfg.To = n
	}
	if cfg.SnapshotBlock == 0 {
		cfg.SnapshotBlock = cfg.To
	}
	r := &Result{From: cfg.From, To: cfg.To, SnapshotBlock: cfg.SnapshotBlock, Markets: map[string]*Market{}, OptIns: map[string][]string{}}

	// 1. contracts
	cfg.Logf("[1/5] pre-liquidation contracts from factory %s", cfg.Factory)
	logs, err := s.logs(ctx, "factory", eth.LogFilter{Addresses: []string{cfg.Factory}, Topics: [][]string{{TopicCreatePreLiquidation}}}, cfg.From, cfg.To)
	if err != nil {
		return nil, err
	}
	for _, l := range logs {
		c, err := decodeCreate(l)
		if err != nil {
			return nil, fmt.Errorf("CreatePreLiquidation %s: %w", l.TxHash, err)
		}
		r.Contracts = append(r.Contracts, c)
	}
	cfg.Logf("      %d contracts", len(r.Contracts))
	if len(r.Contracts) == 0 {
		return r, nil
	}
	byAddr := map[string]*Contract{}
	var addrs []string
	for i := range r.Contracts {
		c := &r.Contracts[i]
		byAddr[c.Address] = c
		addrs = append(addrs, c.Address)
		if _, ok := r.Markets[c.MarketID]; !ok {
			m, err := s.market(ctx, c.MarketID, cfg.SnapshotBlock)
			if err != nil {
				return nil, fmt.Errorf("market %s: %w", c.MarketID, err)
			}
			r.Markets[c.MarketID] = m
		}
	}
	firstBlock := r.Contracts[0].CreatedBlock

	// 2. opt-ins
	cfg.Logf("[2/5] borrower opt-ins (Morpho SetAuthorization)")
	auth := map[string]map[string]bool{} // contract -> borrower -> authorized
	firstOptIn := map[string]uint64{}    // market|borrower -> first block
	for _, chunk := range chunks(addrs, 50) {
		topics := make([]string, len(chunk))
		for i, a := range chunk {
			topics[i] = AddrTopic(a)
		}
		logs, err := s.logs(ctx, "authorizations", eth.LogFilter{Addresses: []string{cfg.Morpho},
			Topics: [][]string{{TopicSetAuthorization}, nil, nil, topics}}, firstBlock, cfg.To)
		if err != nil {
			return nil, err
		}
		for _, l := range logs {
			if len(l.Topics) < 4 || len(l.Data) < 32 {
				continue
			}
			borrower, contract := topicAddr(l.Topics[2]), topicAddr(l.Topics[3])
			c := byAddr[contract]
			if c == nil {
				continue
			}
			on := l.Data[31] == 1
			if auth[contract] == nil {
				auth[contract] = map[string]bool{}
			}
			auth[contract][borrower] = on
			k := c.MarketID + "|" + borrower
			if _, seen := firstOptIn[k]; on && !seen {
				firstOptIn[k] = l.BlockNumber
			}
		}
	}
	for contract, bs := range auth {
		r.EverOptedIn += len(bs)
		for b, on := range bs {
			if on {
				r.OptIns[contract] = append(r.OptIns[contract], b)
			}
		}
		sort.Strings(r.OptIns[contract])
	}
	cfg.Logf("      %d ever opted in, %d still opted in", r.EverOptedIn, countPairs(r.OptIns))

	// 3. pre-liquidation history
	cfg.Logf("[3/5] PreLiquidate events")
	for _, chunk := range chunks(addrs, 100) {
		logs, err := s.logs(ctx, "preLiquidate", eth.LogFilter{Addresses: chunk, Topics: [][]string{{TopicPreLiquidate}}}, firstBlock, cfg.To)
		if err != nil {
			return nil, err
		}
		for _, l := range logs {
			ev, err := decodePreLiq(l)
			if err != nil {
				return nil, fmt.Errorf("PreLiquidate %s: %w", l.TxHash, err)
			}
			r.Events = append(r.Events, ev)
		}
	}
	sort.Slice(r.Events, func(i, j int) bool {
		a, b := r.Events[i], r.Events[j]
		return a.Block < b.Block || a.Block == b.Block && a.LogIndex < b.LogIndex
	})
	for i := range r.Events {
		ev := &r.Events[i]
		c := byAddr[ev.Contract]
		if cfg.PriceEvents && c != nil {
			if p, err := s.price(ctx, c.Params.Oracle, ev.Block); err == nil {
				ev.Price = p
				ev.Bonus = EventBonus(ev.SeizedAssets, ev.RepaidAssets, p)
			} else {
				cfg.Logf("      price at %d failed (archive node needed?): %v", ev.Block, err)
			}
		}
		if rc, ok := s.c.(rawCaller); ok {
			ev.GasWei, ev.TxFrom = txFee(ctx, rc, ev.Tx)
		}
	}
	cfg.Logf("      %d pre-liquidations", len(r.Events))

	// 4. normal liquidations of opted-in borrowers (missed pre-liq windows)
	cfg.Logf("[4/5] Morpho liquidations of opted-in borrowers")
	var ids []string
	for id := range r.Markets {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, chunk := range chunks(ids, 50) {
		logs, err := s.logs(ctx, "liquidate", eth.LogFilter{Addresses: []string{cfg.Morpho},
			Topics: [][]string{{TopicLiquidate}, chunk}}, firstBlock, cfg.To)
		if err != nil {
			return nil, err
		}
		for _, l := range logs {
			if len(l.Topics) < 4 {
				continue
			}
			lq := Liquidation{Block: l.BlockNumber, Tx: l.TxHash, MarketID: l.Topics[1],
				Liquidator: topicAddr(l.Topics[2]), Borrower: topicAddr(l.Topics[3])}
			first, ok := firstOptIn[lq.MarketID+"|"+lq.Borrower]
			if !ok || lq.Block < first {
				continue
			}
			w, err := words(l.Data, 4)
			if err != nil {
				return nil, fmt.Errorf("Liquidate %s: %w", l.TxHash, err)
			}
			lq.Repaid, lq.Seized, lq.BadDebt = w[0], w[2], w[3]
			r.MissedLiquidations = append(r.MissedLiquidations, lq)
		}
	}
	cfg.Logf("      %d", len(r.MissedLiquidations))

	// dates: block timestamps every ~500k blocks, interpolated in between
	if len(r.Events)+len(r.MissedLiquidations) > 0 {
		anchors, err := s.anchors(ctx, firstBlock, cfg.To)
		if err != nil {
			cfg.Logf("      dates unavailable (%v); report falls back to block numbers", err)
		} else {
			r.Anchors = anchors
			cfg.Logf("      dates from %d block timestamps", len(anchors))
		}
	}

	// 5. snapshot
	cfg.Logf("[5/5] snapshot of %d opted-in positions at block %d", countPairs(r.OptIns), cfg.SnapshotBlock)
	snaps, err := s.snapshot(ctx, r, byAddr)
	if err != nil {
		return nil, err
	}
	r.Snapshots = snaps
	return r, nil
}

// ---- decoding ---------------------------------------------------------------

func decodeCreate(l eth.Log) (Contract, error) {
	if len(l.Topics) < 2 {
		return Contract{}, fmt.Errorf("missing topic")
	}
	w, err := words(l.Data, 7)
	if err != nil {
		return Contract{}, err
	}
	oracle, _ := addrAt(l.Data, 6)
	return Contract{
		Address:      topicAddr(l.Topics[1]),
		MarketID:     eth.Hex(l.Data[:32]),
		CreatedBlock: l.BlockNumber,
		Params:       Params{PreLltv: w[1], PreLCF1: w[2], PreLCF2: w[3], PreLIF1: w[4], PreLIF2: w[5], Oracle: oracle},
	}, nil
}

func decodePreLiq(l eth.Log) (Event, error) {
	if len(l.Topics) < 4 {
		return Event{}, fmt.Errorf("missing topics")
	}
	w, err := words(l.Data, 3)
	if err != nil {
		return Event{}, err
	}
	return Event{Block: l.BlockNumber, LogIndex: l.LogIndex, Tx: l.TxHash, Contract: l.Address,
		MarketID: l.Topics[1], Liquidator: topicAddr(l.Topics[2]), Borrower: topicAddr(l.Topics[3]),
		RepaidAssets: w[0], RepaidShares: w[1], SeizedAssets: w[2]}, nil
}

// ---- reads ------------------------------------------------------------------

func (s *Scanner) market(ctx context.Context, id string, block uint64) (*Market, error) {
	raw, err := s.c.CallAt(ctx, s.cfg.Morpho, call("idToMarketParams(bytes32)", idWord(id)), block)
	if err != nil {
		return nil, err
	}
	m := &Market{ID: id}
	if m.Loan, err = addrAt(raw, 0); err != nil {
		return nil, err
	}
	m.Collateral, _ = addrAt(raw, 1)
	m.Oracle, _ = addrAt(raw, 2)
	if m.LLTV, err = wordAt(raw, 4); err != nil {
		return nil, err
	}
	m.LoanSym, m.LoanDecimals = s.token(ctx, m.Loan, block)
	m.CollSym, m.CollDecimals = s.token(ctx, m.Collateral, block)
	return m, nil
}

func (s *Scanner) token(ctx context.Context, addr string, block uint64) (string, int) {
	if addr == "0x0000000000000000000000000000000000000000" {
		return "NONE", 18
	}
	sym := "?"
	if raw, err := s.c.CallAt(ctx, addr, call("symbol()"), block); err == nil {
		sym = decodeString(raw)
	}
	dec := 18
	if raw, err := s.c.CallAt(ctx, addr, call("decimals()"), block); err == nil {
		if d, err := wordAt(raw, 0); err == nil && d.IsInt64() && d.Int64() <= 77 {
			dec = int(d.Int64())
		}
	}
	return sym, dec
}

func (s *Scanner) price(ctx context.Context, oracle string, block uint64) (*big.Int, error) {
	k := fmt.Sprintf("%s@%d", oracle, block)
	s.mu.Lock()
	p, ok := s.prices[k]
	s.mu.Unlock()
	if ok {
		return p, nil
	}
	raw, err := s.c.CallAt(ctx, oracle, call("price()"), block)
	if err != nil {
		return nil, err
	}
	if p, err = wordAt(raw, 0); err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.prices[k] = p
	s.mu.Unlock()
	return p, nil
}

func (s *Scanner) snapshot(ctx context.Context, r *Result, byAddr map[string]*Contract) ([]Snapshot, error) {
	block := r.SnapshotBlock
	states := map[string]MarketState{}
	for id := range r.Markets {
		raw, err := s.c.CallAt(ctx, s.cfg.Morpho, call("market(bytes32)", idWord(id)), block)
		if err != nil {
			return nil, fmt.Errorf("market(%s): %w", id, err)
		}
		w, err := words(raw, 4)
		if err != nil {
			return nil, err
		}
		states[id] = MarketState{TotalBorrowAssets: w[2], TotalBorrowShares: w[3]}
	}

	type job struct{ contract, borrower string }
	var jobs []job
	for c, bs := range r.OptIns {
		for _, b := range bs {
			jobs = append(jobs, job{c, b})
		}
	}
	sort.Slice(jobs, func(i, j int) bool {
		return jobs[i].contract+jobs[i].borrower < jobs[j].contract+jobs[j].borrower
	})

	out := make([]*Snapshot, len(jobs))
	errs := make([]error, len(jobs))
	sem := make(chan struct{}, s.cfg.Workers)
	var wg sync.WaitGroup
	for i, j := range jobs {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, j job) {
			defer func() { <-sem; wg.Done() }()
			c := byAddr[j.contract]
			m := r.Markets[c.MarketID]
			// confirm the opt-in is still live at the snapshot block
			raw, err := s.c.CallAt(ctx, s.cfg.Morpho, call("isAuthorized(address,address)", addrWord(j.borrower), addrWord(j.contract)), block)
			if err != nil {
				errs[i] = fmt.Errorf("isAuthorized: %w", err)
				return
			}
			if len(raw) == 32 && raw[31] == 0 {
				return
			}
			raw, err = s.c.CallAt(ctx, s.cfg.Morpho, call("position(bytes32,address)", idWord(c.MarketID), addrWord(j.borrower)), block)
			if err != nil {
				errs[i] = fmt.Errorf("position: %w", err)
				return
			}
			w, err := words(raw, 3)
			if err != nil {
				errs[i] = err
				return
			}
			pos := Position{BorrowShares: w[1], Collateral: w[2]}
			price, err := s.price(ctx, c.Params.Oracle, block)
			if err != nil {
				errs[i] = fmt.Errorf("oracle %s: %w", c.Params.Oracle, err)
				return
			}
			out[i] = &Snapshot{Contract: j.contract, Borrower: j.borrower, MarketID: c.MarketID,
				Collateral: pos.Collateral, BorrowShares: pos.BorrowShares, Price: price,
				Quote: QuoteMax(c.Params, m.LLTV, states[c.MarketID], pos, price)}
		}(i, j)
	}
	wg.Wait()
	var res []Snapshot
	for i := range out {
		if errs[i] != nil {
			return nil, fmt.Errorf("%s / %s: %w", jobs[i].contract, jobs[i].borrower, errs[i])
		}
		if out[i] != nil {
			res = append(res, *out[i])
		}
	}
	return res, nil
}

// ---- logs: adaptive range (halve on provider limits, grow after success) -----

func (s *Scanner) logs(ctx context.Context, label string, f eth.LogFilter, from, to uint64) ([]eth.Log, error) {
	var out []eth.Log
	span, ceiling := s.cfg.LogSpan, s.cfg.MaxLogSpan
	calls := 0
	for cur := from; cur <= to; {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if span > ceiling {
			span = ceiling
		}
		hi := cur + span - 1
		if hi > to || hi < cur {
			hi = to
		}
		f.FromBlock, f.ToBlock = cur, hi
		logs, err := s.c.GetLogs(ctx, f)
		calls++
		if eth.IsLogLimit(err) {
			if hi == cur {
				return nil, fmt.Errorf("%s: block %d alone exceeds the provider log limit: %w", label, cur, err)
			}
			span = (hi - cur + 1) / 2
			if span < ceiling {
				ceiling = span
			}
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("%s logs %d..%d: %w", label, cur, hi, err)
		}
		out = append(out, logs...)
		cur = hi + 1
		if span < ceiling {
			span *= 2
		}
		if calls%50 == 0 {
			s.cfg.Logf("      %s: block %d / %d (%.0f%%)", label, hi, to, float64(hi-from)*100/float64(to-from+1))
		}
	}
	return out, nil
}

// ---- dates ---------------------------------------------------------------------

type Anchor struct{ Block, Time uint64 }

const anchorStep = 500_000

func (s *Scanner) anchors(ctx context.Context, from, to uint64) ([]Anchor, error) {
	var blocks []uint64
	for b := from; b < to; b += anchorStep {
		blocks = append(blocks, b)
	}
	blocks = append(blocks, to)
	out := make([]Anchor, 0, len(blocks))
	for _, b := range blocks {
		t, err := s.blockTime(ctx, b)
		if err != nil {
			return nil, fmt.Errorf("block %d: %w", b, err)
		}
		out = append(out, Anchor{b, t})
	}
	return out, nil
}

func (s *Scanner) blockTime(ctx context.Context, n uint64) (uint64, error) {
	if rc, ok := s.c.(rawCaller); ok { // header only: cheap
		var b struct {
			Timestamp string `json:"timestamp"`
		}
		if err := rc.Call(ctx, "eth_getBlockByNumber", []any{eth.Qty(n), false}, &b); err != nil {
			return 0, err
		}
		return eth.ParseQty(b.Timestamp)
	}
	b, err := s.c.BlockByNumber(ctx, n)
	if err != nil {
		return 0, err
	}
	return b.Timestamp, nil
}

// Time is the (interpolated) unix time of a block; ok=false without anchors.
func (r *Result) Time(block uint64) (uint64, bool) {
	a := r.Anchors
	if len(a) == 0 {
		return 0, false
	}
	i := sort.Search(len(a), func(i int) bool { return a[i].Block >= block })
	switch {
	case i < len(a) && a[i].Block == block:
		return a[i].Time, true
	case i == 0:
		i = 1
	case i == len(a):
		i = len(a) - 1
	}
	if len(a) == 1 {
		return a[0].Time, true
	}
	lo, hi := a[i-1], a[i]
	if hi.Block == lo.Block {
		return lo.Time, true
	}
	db := int64(block) - int64(lo.Block)
	dt := int64(hi.Time) - int64(lo.Time)
	return uint64(int64(lo.Time) + db*dt/int64(hi.Block-lo.Block)), true
}

// ---- optional: tx fee via eth_getTransactionReceipt --------------------------

type rawCaller interface {
	Call(ctx context.Context, method string, params []any, out any) error
}

func txFee(ctx context.Context, c rawCaller, tx string) (*big.Int, string) {
	var r struct {
		From              string `json:"from"`
		GasUsed           string `json:"gasUsed"`
		EffectiveGasPrice string `json:"effectiveGasPrice"`
		L1Fee             string `json:"l1Fee"` // OP-stack chains (Base, Optimism)
	}
	if err := c.Call(ctx, "eth_getTransactionReceipt", []any{tx}, &r); err != nil {
		return nil, ""
	}
	g, err1 := eth.ParseBig(r.GasUsed)
	p, err2 := eth.ParseBig(r.EffectiveGasPrice)
	if err1 != nil || err2 != nil || g == nil || p == nil {
		return nil, strings.ToLower(r.From)
	}
	fee := new(big.Int).Mul(g, p)
	if l1, err := eth.ParseBig(r.L1Fee); err == nil && l1 != nil {
		fee.Add(fee, l1)
	}
	return fee, strings.ToLower(r.From)
}

// ---- helpers ---------------------------------------------------------------

func chunks(xs []string, n int) [][]string {
	var out [][]string
	for len(xs) > n {
		out = append(out, xs[:n])
		xs = xs[n:]
	}
	if len(xs) > 0 {
		out = append(out, xs)
	}
	return out
}

func countPairs(m map[string][]string) int {
	n := 0
	for _, v := range m {
		n += len(v)
	}
	return n
}
