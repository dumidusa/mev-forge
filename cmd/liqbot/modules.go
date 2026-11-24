package main

// W5.0c: strategy modules inside `detect`, DRY-RUN only (decide + build, never send).
// The scanner hands each block's NEW verified Morpho hits to a goroutine that runs them through the
// strategy.Runner (safety limits) and the M1 module; the hot path only copies the hits and a price snapshot.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/dexquote"
	"github.com/dumidu/mev-sim/internal/liq"
	"github.com/dumidu/mev-sim/internal/modules/liquidation"
	"github.com/dumidu/mev-sim/internal/multicall"
	"github.com/dumidu/mev-sim/internal/oracle"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/dumidu/mev-sim/internal/strategy"
	"github.com/holiman/uint256"
)

// envSnap is one block's token prices for the module (taken in the scanner's goroutine: no shared maps).
type envSnap struct {
	tok    map[morpho.Addr]snapTok
	native float64
}

type snapTok struct {
	usd float64
	dec uint8
}

func (e *envSnap) Token(a morpho.Addr) (float64, uint8, bool) {
	t, ok := e.tok[a]
	return t.usd, t.dec, ok && !math.IsNaN(t.usd) && t.usd > 0
}

// Verified: the scanner only puts hits of verified markets in a batch (d.verdict, B1).
func (e *envSnap) Verified(morpho.ID, *morpho.Market) bool { return true }
func (e *envSnap) NativeUSD() float64                      { return e.native }

// snapshot builds the Env for these hits from the detector's maps (call it in the scanner goroutine).
func (d *detector) snapshot(hits []liq.MorphoHit) *envSnap {
	e := &envSnap{tok: map[morpho.Addr]snapTok{}, native: d.usdOf(mustAddr(d.cfg.Addr("weth")))}
	defer d.livePx.put(e) // live: the receipt watcher prices profits with the same numbers (nil = dry-run)
	add := func(a morpho.Addr) {
		if _, ok := e.tok[a]; ok {
			return
		}
		if m, ok := d.meta[oracle.Addr(a)]; ok && m.ok {
			e.tok[a] = snapTok{usd: d.usdOf(a), dec: m.decimals}
		}
	}
	for i := range hits {
		add(hits[i].Market.Params.LoanToken)
		add(hits[i].Market.Params.CollateralToken)
	}
	return e
}

// m1Quoter: the R1 DEX venues (dexquote), its own Quoter so its route cache is not shared with the NET worker.
type m1Quoter struct{ q *dexquote.Quoter }

func (x m1Quoter) Sell(ctx context.Context, coll, loan morpho.Addr, amounts []*uint256.Int, blockHash string) ([]liquidation.Sale, error) {
	if len(amounts) == 0 {
		return nil, nil
	}
	routes, err := x.q.Routes(ctx, dexquote.Addr(coll), dexquote.Addr(loan), amounts[0], blockHash)
	if err != nil {
		return nil, err
	}
	out := make([]liquidation.Sale, len(amounts))
	if len(routes) == 0 {
		return out, nil
	}
	best, err := x.q.BestOut(ctx, routes, amounts, blockHash)
	if err != nil {
		return nil, err
	}
	for i := range best {
		out[i] = liquidation.Sale{Out: best[i].Out, Route: best[i].Route, SwapGas: best[i].Gas}
	}
	return out, nil
}

var _ liquidation.RouteQuoter = m1Quoter{} // X6: compile-time check

// SellOn (X6) quotes amounts on ONE route (a waiting batch's guaranteed first-only profit).
func (x m1Quoter) SellOn(ctx context.Context, route dexquote.Route, amounts []*uint256.Int, blockHash string) ([]*uint256.Int, error) {
	best, err := x.q.BestOut(ctx, []dexquote.Route{route}, amounts, blockHash)
	if err != nil {
		return nil, err
	}
	out := make([]*uint256.Int, len(amounts))
	for i := range best {
		if i < len(out) {
			out[i] = best[i].Out
		}
	}
	return out, nil
}

// m1Gas: gasUsed (winners' median when observed, else the flag: ASSUMED) + perLiq for every extra
// borrower of a batch (ASSUMED until a fork measures it, W5.1e) x base fee + the L1 data fee from the
// OP Stack GasPriceOracle - the same model as the NET worker (detect_out.go).
type m1Gas struct {
	rpc       multicall.Caller
	mc        string
	gasOracle string
	gasUsed   uint64
	perLiq    uint64
	txBytes   uint64
	perLiqTx  uint64        // extra calldata bytes per batch borrower (3 ABI words)
	observed  func() uint64 // winners' median gas (0 = none yet)
	l1        *l1FeeCache   // nil = ask every time (old behaviour)
}

// l1FeeCache: the GasPriceOracle's answer per (block, tx size). E5 2026-11-10: every plan asked again, up to 10
// identical calls for the waiting plans of one block inside one 20 s deadline at -rps 2 (54 plans lost on
// "L1 fee: context deadline exceeded"). One block = one L1 fee: ask once.
// When the RPC does not answer and a fee of the same size is known from the last l1StaleBlocks blocks, the call
// gets `wait` and then that fee is used (ESTIMATED: the L1 fee is ~1 % of our gas cost on Base and moves with the
// L1 base fee, once per 12 s). No recent fee -> the error, never a made-up number.
type l1FeeCache struct {
	wait time.Duration // how long a call may take when a recent fee exists (0 = 2 s)
	mu   sync.Mutex
	by   map[uint64]l1Fee // by tx size: the newest answer
}

type l1Fee struct {
	hash  string
	block uint64
	fee   uint256.Int
}

const l1StaleBlocks = 150 // 30 s of 200 ms Base blocks (ASSUMED bound: 2-3 L1 blocks)

func (c *l1FeeCache) get(size uint64) (l1Fee, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	f, ok := c.by[size]
	return f, ok
}

func (c *l1FeeCache) put(size uint64, f l1Fee) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.by == nil {
		c.by = map[uint64]l1Fee{}
	}
	if old, ok := c.by[size]; !ok || f.block >= old.block { // never replace a newer block's fee by an older one
		c.by[size] = f
	}
}

func (g m1Gas) Used(liqs int) uint64 {
	used := g.gasUsed
	if g.observed != nil {
		if o := g.observed(); o > 0 {
			used = o
		}
	}
	return used + g.perLiq*uint64(max(liqs-1, 0))
}

func (g m1Gas) CostWei(ctx context.Context, blk chain.Header, liqs int) (*uint256.Int, error) {
	return g.CostWeiFor(ctx, blk, liqs, g.Used(liqs))
}

// CostWeiFor (W6.7): `used` L2 gas x base fee + the L1 data fee (which depends on the tx bytes, not the gas).
func (g m1Gas) CostWeiFor(ctx context.Context, blk chain.Header, liqs int, used uint64) (*uint256.Int, error) {
	extra := uint64(max(liqs-1, 0))
	wei := new(uint256.Int).Mul(uint256.NewInt(used), uint256.NewInt(blk.BaseFee))
	if g.gasOracle == "" {
		return wei, nil
	}
	nBytes := g.txBytes + g.perLiqTx*extra
	var last l1Fee
	recent := false
	if g.l1 != nil {
		var ok bool
		if last, ok = g.l1.get(nBytes); ok {
			if last.hash == blk.Hash {
				return wei.Add(wei, &last.fee), nil
			}
			recent = blk.Number >= last.block && blk.Number-last.block <= l1StaleBlocks
		}
	}
	callCtx := ctx
	if recent { // a fallback exists: this call must not eat the plan's deadline
		wait := g.l1.wait
		if wait <= 0 {
			wait = 2 * time.Second
		}
		var cancel context.CancelFunc
		callCtx, cancel = context.WithTimeout(ctx, wait)
		defer cancel()
	}
	size := uint256.NewInt(nBytes).Bytes32()
	data := append(append([]byte{}, selL1FeeUpperBound...), size[:]...)
	res, err := multicall.Do(callCtx, g.rpc, g.mc, []multicall.Call{{Target: g.gasOracle, Data: data}}, map[string]any{"blockHash": blk.Hash})
	if err != nil {
		if recent && ctx.Err() == nil {
			return wei.Add(wei, &last.fee), nil
		}
		return nil, fmt.Errorf("L1 fee: %w", err)
	}
	if !res[0].OK || len(res[0].Data) < 32 {
		return nil, fmt.Errorf("L1 fee: GasPriceOracle call failed")
	}
	fee := new(uint256.Int).SetBytes32(res[0].Data[:32])
	if g.l1 != nil {
		g.l1.put(nBytes, l1Fee{hash: blk.Hash, block: blk.Number, fee: *fee})
	}
	return wei.Add(wei, fee), nil
}

// modRunner feeds events to the Runner in its own goroutine (never blocks the scanner).
type modRunner struct {
	r       *strategy.Runner
	ch      chan strategy.Event
	out     *asyncOut
	dropped atomic.Int64
	stopped chan struct{}
	actions map[string]int // decisions by action (only touched by run)
	mon     *mon           // W5.5 decision counters (nil = off)

	live bool // decisions really send (DECIDE line wording)

	// census 2026-11-14 (1,480 waiting plans lost on RPC timeouts):
	eventTimeout time.Duration           // one event's whole time (0 = 20 s); each plan has Runner.PlanTimeout inside it
	staleAfter   time.Duration           // a waiting event older than this when its turn comes is not priced (0 = never)
	retry        func(k []morpho.PosKey) // gives positions without a plan back to the scanner (nil = off)
	stale        atomic.Int64            // events skipped as too old

	racesMu sync.Mutex
	races   map[morpho.PosKey]planSeen // W6.1 shadow race report: what M1 decided per position
}

// planSeen is M1's latest decision about one position (+ the first block it would have sent).
type planSeen struct {
	firstSend uint64 // first block with a would-send decision (0 = never)
	waiting   bool   // that plan was a waiting (validity) plan
	last      string // latest action ("dry-run", "sent", or the drop reason)
	lastBlock uint64
	net       int64
	tip       uint64
}

func (m *modRunner) remember(block uint64, d strategy.Decision) {
	keys, tip, waiting, ok := liquidation.PlanInfo(d.Plan)
	if !ok {
		return
	}
	send := d.Action == "dry-run" || d.Action == "sent"
	m.racesMu.Lock()
	defer m.racesMu.Unlock()
	if m.races == nil || len(m.races) > 200_000 { // bounded: a week of decisions fits easily
		m.races = map[morpho.PosKey]planSeen{}
	}
	for _, k := range keys {
		ps := m.races[k]
		if send && ps.firstSend == 0 {
			ps.firstSend, ps.waiting, ps.tip = block, waiting, tip
		}
		ps.last, ps.lastBlock, ps.net = d.Action, block, d.Plan.NetCents
		m.races[k] = ps
	}
}

func (m *modRunner) lookup(k morpho.PosKey) (planSeen, bool) {
	if m == nil {
		return planSeen{}, false
	}
	m.racesMu.Lock()
	defer m.racesMu.Unlock()
	ps, ok := m.races[k]
	return ps, ok
}

func (m *modRunner) submit(ev strategy.Event) {
	select {
	case m.ch <- ev:
	default:
		m.dropped.Add(1)
		m.giveBack(ev) // a dropped event must not leave its positions "handed" for 1500 blocks
	}
}

// giveBack: the waiting positions of an event that will not be priced go back to the scanner.
func (m *modRunner) giveBack(ev strategy.Event) {
	a, ok := ev.Payload.(*liquidation.Anticipated)
	if !ok || a == nil || m.retry == nil || len(a.Hits) == 0 {
		return
	}
	keys := make([]morpho.PosKey, len(a.Hits))
	for i := range a.Hits {
		keys[i] = a.Hits[i].Key
	}
	m.retry(keys)
}

// retryable: the decision says "no plan exists because the RPC did not answer" (quote, gas price, loan approval,
// nonce), not a real answer about the plan. Only these are handed again: a refusal (no margin, not approved, a
// sequencer answer) would come back the same, and a plan queued for a lane exists.
func retryable(action string) bool {
	for _, p := range []string{"simulate: quote:", "simulate: gas:", "simulate: loan approval not readable", "send: nonce:"} {
		if strings.HasPrefix(action, p) {
			return true
		}
	}
	return strings.Contains(action, "context deadline exceeded")
}

func (m *modRunner) run(ctx context.Context) {
	defer close(m.stopped)
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-m.ch:
			t0 := time.Now()
			if m.staleAfter > 0 && !ev.Seen.IsZero() && t0.Sub(ev.Seen) > m.staleAfter {
				// the queue is behind (RPC outage: every plan burns its deadline): pricing a block this old only
				// keeps it behind. The scanner hands the positions again with the state of that moment.
				if _, waiting := ev.Payload.(*liquidation.Anticipated); waiting {
					if m.stale.Add(1)%50 == 1 {
						m.out.Printf("STALE  M1 event of block %d waited %s in the module queue: not priced, its positions are handed again (%d so far)\n",
							ev.Block, t0.Sub(ev.Seen).Round(time.Second), m.stale.Load())
					}
					m.giveBack(ev)
					continue
				}
			}
			evT := m.eventTimeout
			if evT <= 0 {
				evT = 20 * time.Second
			}
			c, cancel := context.WithTimeout(ctx, evT)
			ds := m.r.Handle(c, ev)
			cancel()
			for _, d := range ds {
				if m.retry != nil && retryable(d.Action) {
					if keys, _, waiting, ok := liquidation.PlanInfo(d.Plan); ok && waiting {
						m.retry(keys)
					}
				}
				act := d.Action
				if i := len(act); i > 60 {
					act = act[:60]
				}
				m.actions[shortAction(d.Action)]++
				m.mon.decision(d.Module, shortAction(d.Action))
				m.remember(ev.Block, d)
				mod := d.Module
				if strings.HasPrefix(d.Key, "v:") {
					mod += "w" // a WAITING (validity) plan: would be parked, not sent
				} else if strings.HasPrefix(d.Key, "n:") {
					mod += "n" // a "now" validity plan (-m1-now-validity)
				}
				m.out.Printf("DECIDE %-3s %s block %d: %s · NET %s · size %s · gas %s  [%s, %s]\n",
					mod, shortKey(d.Key), ev.Block, act, centsUSD(d.Plan.NetCents), centsUSD(d.Plan.SizeCents),
					centsUSD(d.Plan.GasCostCents), ms(time.Since(t0)), map[bool]string{false: "dry-run: nothing sent", true: "LIVE"}[m.live])
				m.out.Row("decisions", d.Module, fmt.Sprint(ev.Block), d.Key, d.Action, fmt.Sprint(d.Plan.NetCents),
					fmt.Sprint(d.Plan.SizeCents), fmt.Sprint(d.Plan.GasCostCents), fmt.Sprint(time.Since(t0).Milliseconds()))
			}
		}
	}
}

// shortAction groups the reasons for the summary ("size 1200¢ above cap" -> "size").
func shortAction(a string) string {
	for i, c := range a {
		if c == ' ' || c == ':' {
			return a[:i]
		}
	}
	return a
}

func shortKey(k string) string {
	if len(k) > 20 {
		return k[:10] + "…" + k[len(k)-6:]
	}
	return k
}

func centsUSD(c int64) string {
	if c == 0 {
		return "-"
	}
	return fmt.Sprintf("$%.2f", float64(c)/100)
}

// m1Config (W5.3): the M1 entry of the modules config file, with every flag the user set EXPLICITLY on
// top (a flag at its default does not override the file). No file / no "m1" entry = the flags alone.
// src says where the limits came from (printed at start).
func m1Config(path string, set map[string]bool, fl strategy.ModuleConfig, allowLive bool) (strategy.ModuleConfig, string, error) {
	c, src := fl, "flags"
	if path != "" {
		all, err := strategy.LoadModules(path)
		switch {
		case err == nil:
			if fc, ok := all["m1"]; ok {
				c, src = fc, path
				if !c.Enabled {
					return c, src, fmt.Errorf("%s: m1 is disabled (\"enabled\": false) but -modules m1 asks for it", path)
				}
			}
		case !errors.Is(err, os.ErrNotExist):
			return c, src, err // a broken config never falls back silently
		}
	}
	over := map[string]func(){
		"m1-min-net-usd":       func() { c.MinNetUSD = fl.MinNetUSD },
		"m1-max-size-usd":      func() { c.MaxSizeUSD = fl.MaxSizeUSD },
		"m1-max-gas-day-usd":   func() { c.MaxGasDayUSD = fl.MaxGasDayUSD },
		"m1-max-loss-day-usd":  func() { c.MaxLossDayUSD = fl.MaxLossDayUSD },
		"m1-max-reverts":       func() { c.MaxReverts = fl.MaxReverts },
		"m1-slip-bps":          func() { c.SlipBps = fl.SlipBps },
		"m1-gas-per-extra-liq": func() { c.GasPerExtraLiq = fl.GasPerExtraLiq },
	}
	for name, apply := range over {
		if set[name] && src != "flags" {
			apply()
			src += " + -" + name
		}
	}
	c.Enabled = true
	if c.Live && !allowLive {
		return c, src, errors.New("m1 live = true in the modules file, but detect was not started with -live (dry-run is the default)")
	}
	return c, src, c.Validate("m1")
}

var _ liquidation.GasFor = m1Gas{} // W6.7: plans priced at their own gas
