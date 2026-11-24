package main

// W6 prep: the LIVE path of detect. Every part exists and is tested on its own (signer W5.4, sender W5.1,
// validity sender W5.1b, receipt watcher W5.5b, Runner limits W5.3); this file connects them, behind gates.
//
//	gates (ALL must pass, else detect refuses to start; nothing is sent):
//	  1 -live and -confirm-live <chain>          two explicit switches, typed by a person
//	  2 the modules file says "live": true        (config/base_modules_w6.json)
//	  3 caps inside the W6 tiny-money ceilings    size $5k · gas/day $40 · loss/day $50
//	  4 the Liquidator is deployed (has code)     contracts.liquidator in the chain config
//	  5 the bot key loads, outside the repo        and the contract knows it (BOT() or isBot)
//	  6 the bot wallet has gas                     >= -min-gas-eth
//	validity (waiting) plans stay dry-run unless -validity-live (after the W5.1b(c) end-to-end test passes)
//
//	normal tx  -> sender.Sender (2 endpoints) ─┐
//	waiting tx -> validity.Sender (lanes)      ├─> receipt watcher -> Runner.Record -> kill switch / day limits
//	every 2 s: settle lanes, poll receipts    ─┘

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/chainconf"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/pnl"
	"github.com/dumidu/mev-sim/internal/sender"
	"github.com/dumidu/mev-sim/internal/signer"
	"github.com/dumidu/mev-sim/internal/strategy"
	"github.com/dumidu/mev-sim/internal/validity"
)

// selectors (keccak checked in live_test.go): BOT() 486277f6, isBot(address) 3bbac579
var (
	selBOT   = []byte{0x48, 0x62, 0x77, 0xf6}
	selIsBot = []byte{0x3b, 0xba, 0xc5, 0x79}
	selOWNER = []byte{0x11, 0x78, 0x03, 0xe3} // OWNER() 117803e3
)

// W6 tiny-money ceilings: a live config above these is refused (raise them in code, on purpose, after W6.4).
const (
	liveMaxSizeUSD    = 5_000
	liveMaxGasDayUSD  = 40 // was 20: Dumidu 2026-11-09 set the W6 profile to $40/day (commit 33513e9), the gate refused it (AUDIT A4-7)
	liveMaxLossDayUSD = 50
)

type liveGate struct {
	confirm   string // must equal the chain name
	chain     string
	cfg       strategy.ModuleConfig
	contract  [20]byte
	bot       *signer.Signer
	lanes     []*signer.Signer
	minGasETH float64

	// A4-4: what ONE waiting tx needs up front in its lane wallet (0 laneGas = not checked: no lanes / tests)
	laneGas   uint64 // gas limit of a one-borrower M1 tx
	tipCapWei uint64 // the bid cap (priority fee per gas)
	baseFee   uint64 // base fee now
}

// laneNeedWei: the balance the sequencer wants before it takes a tx = gas limit x maxFeePerGas (AUDIT A4-4).
func laneNeedWei(gasLimit, baseFee, tipCapWei uint64) *big.Int {
	return new(big.Int).Mul(new(big.Int).SetUint64(gasLimit), validity.MaxFeeWei(baseFee, 0, tipCapWei))
}

// laneBatchMax: the most borrowers a waiting batch may have for this balance (gas limit = 1.5 x (first +
// perExtra x (n-1)), like M1.GasLimit). 0 = not even one.
func laneBatchMax(balance *big.Int, gasFirst, gasPerExtra, baseFee, tipCapWei uint64) int {
	n := 0
	for n < 32 { // liqtx.MaxBatch
		g := gasFirst + gasPerExtra*uint64(n)
		if balance.Cmp(laneNeedWei(g+g/2, baseFee, tipCapWei)) < 0 {
			break
		}
		n++
	}
	return n
}

// blockMs: the chain's block time from two headers (0 = unknown). Base: 200 ms (AUDIT A4-5).
func blockMs(newer, older chain.Header) uint64 {
	if newer.Number <= older.Number || newer.Timestamp <= older.Timestamp {
		return 0
	}
	return (newer.Timestamp - older.Timestamp) * 1000 / (newer.Number - older.Number)
}

func weiETH(v *big.Int) float64 {
	f, _ := new(big.Float).Quo(new(big.Float).SetInt(v), big.NewFloat(1e18)).Float64()
	return f
}

func hexAddr(a [20]byte) string { return "0x" + hex.EncodeToString(a[:]) }

func ethCall(ctx context.Context, rpc sender.RPC, to [20]byte, data []byte) ([]byte, error) {
	var out string
	if err := rpc.Call(ctx, "eth_call", []any{map[string]string{"to": hexAddr(to), "data": "0x" + hex.EncodeToString(data)}, "latest"}, &out); err != nil {
		return nil, err
	}
	return hex.DecodeString(strings.TrimPrefix(out, "0x"))
}

// checkLive returns every failed gate (empty = all passed). It reads the chain: code, BOT/isBot, balances.
func checkLive(ctx context.Context, rpc sender.RPC, g liveGate) []string {
	var bad []string
	if g.confirm != g.chain {
		bad = append(bad, fmt.Sprintf("-confirm-live must be %q (typed on purpose)", g.chain))
	}
	if !g.cfg.Live {
		bad = append(bad, `the modules file does not say "live": true for m1 (use config/`+g.chain+`_modules_w6.json)`)
	}
	if g.cfg.MaxSizeUSD > liveMaxSizeUSD || g.cfg.MaxGasDayUSD > liveMaxGasDayUSD || g.cfg.MaxLossDayUSD > liveMaxLossDayUSD {
		bad = append(bad, fmt.Sprintf("caps above the W6 tiny-money ceilings (size $%d, gas/day $%d, loss/day $%d)", liveMaxSizeUSD, liveMaxGasDayUSD, liveMaxLossDayUSD))
	}
	if g.contract == ([20]byte{}) {
		return append(bad, "no contracts.liquidator in the chain config (deploy Liquidator.sol first)")
	}
	var code string
	if err := rpc.Call(ctx, "eth_getCode", []any{hexAddr(g.contract), "latest"}, &code); err != nil || len(strings.TrimPrefix(code, "0x")) == 0 {
		bad = append(bad, fmt.Sprintf("liquidator %s has no code (%v)", hexAddr(g.contract), err))
		return bad
	}
	if g.bot == nil {
		return append(bad, "no bot key (-bot-key FILE, outside the repo)")
	}
	allowed := func(s *signer.Signer, main bool) bool {
		a := s.Address()
		if main {
			out, err := ethCall(ctx, rpc, g.contract, selBOT)
			return err == nil && len(out) == 32 && [20]byte(out[12:]) == a
		}
		w := make([]byte, 32)
		copy(w[12:], a[:])
		out, err := ethCall(ctx, rpc, g.contract, append(append([]byte{}, selIsBot...), w...))
		return err == nil && len(out) == 32 && out[31] == 1
	}
	if !allowed(g.bot, true) {
		bad = append(bad, fmt.Sprintf("the contract's BOT() is not %s", g.bot))
	}
	for _, l := range g.lanes {
		if !allowed(l, false) && !allowed(l, true) {
			bad = append(bad, fmt.Sprintf("lane %s is not allowed by the contract (owner: setBot)", l))
		}
	}
	for i, s := range append([]*signer.Signer{g.bot}, g.lanes...) {
		var h string
		a := s.Address()
		if err := rpc.Call(ctx, "eth_getBalance", []any{hexAddr(a), "latest"}, &h); err != nil {
			bad = append(bad, fmt.Sprintf("balance of %s: %v", s, err))
			continue
		}
		v, _ := new(big.Int).SetString(strings.TrimPrefix(h, "0x"), 16)
		if v == nil {
			v = new(big.Int)
		}
		eth, _ := new(big.Float).Quo(new(big.Float).SetInt(v), big.NewFloat(1e18)).Float64()
		if eth < g.minGasETH {
			// 8 decimals + the gap: the day-1 rehearsal showed "0.00500 ETH < 0.00500" for a wallet 0.00000005 short
			bad = append(bad, fmt.Sprintf("%s has %.8f ETH < %.8f gas minimum (%.8f ETH short: top it up)", s, eth, g.minGasETH, g.minGasETH-eth))
		} else if need := laneNeedWei(g.laneGas, g.baseFee, g.tipCapWei); i > 0 && g.laneGas > 0 && v.Cmp(need) < 0 {
			bad = append(bad, fmt.Sprintf("lane %s has %.5f ETH but ONE waiting tx needs %.5f ETH up front (gas limit %d x max fee %.2f gwei): the sequencer would refuse every park",
				s, eth, weiETH(need), g.laneGas, float64(validity.MaxFeeWei(g.baseFee, 0, g.tipCapWei).Uint64())/1e9))
		}
	}
	return bad
}

// router is the Runner's one Sender: normal txs to the 2-endpoint sender, waiting txs to the validity lanes
// (only when validity is switched live; else a waiting tx is dropped with a clear reason, nothing sent).
type router struct {
	normal   strategy.Sender
	validity strategy.Sender // nil = waiting plans not live
	now      strategy.Sender // "now" validity plans (-m1-now-validity), their own lanes; nil = not live
}

var (
	errValidityOff = errors.New("waiting (validity) plans are not live: -validity-live after the W5.1b(c) end-to-end test")
	errNowOff      = errors.New(`"now" validity plans are not live: -m1-now-validity -validity-live -now-lane-keys`)
	errNoHead      = errors.New("no head read")
)

func (r router) Send(ctx context.Context, module string, tx strategy.Tx) error {
	if c, ok := tx.Cond.(*validity.Cond); ok && c != nil && c.Now { // never on the waiting lanes (results/76 §4)
		if r.now == nil {
			return errNowOff
		}
		return r.now.Send(ctx, module, tx)
	}
	if tx.Cond != nil {
		if r.validity == nil {
			return errValidityOff
		}
		return r.validity.Send(ctx, module, tx)
	}
	return r.normal.Send(ctx, module, tx)
}

// livePrices: token prices for the receipt watcher, written by the scanner goroutine (snapshot), read by the
// live loop. Thread-safe; a token never seen has no price (its profit is not counted, NET errs low).
type livePrices struct {
	mu     sync.Mutex
	tok    map[[20]byte]snapTok
	native float64
}

func (p *livePrices) put(e *envSnap) {
	if p == nil || e == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.tok == nil {
		p.tok = map[[20]byte]snapTok{}
	}
	for a, t := range e.tok {
		p.tok[[20]byte(a)] = t
	}
	if e.native > 0 {
		p.native = e.native
	}
}

func (p *livePrices) token(a [20]byte) (float64, uint8, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	t, ok := p.tok[a]
	return t.usd, t.dec, ok && t.usd > 0
}

func (p *livePrices) nativeUSD() float64 { p.mu.Lock(); defer p.mu.Unlock(); return p.native }

// pendingsOf: the tx(s) of one lane for the journal / the receipt watcher. One, except after a preemption the
// sequencer never answered (p.Old set): then the pool holds the new tx OR the one it replaced (same nonce), so both
// hashes are kept; the receipt says which one landed, the other is booked "not-included" ($0).
func pendingsOf(p validity.Parked) []sender.Pending {
	out := []sender.Pending{{Hash: p.Hash, Nonce: p.Nonce, Module: p.Plan.Opp.Module, SentAt: p.SentAt, Plan: p.Plan}}
	if p.Old != nil {
		out = append(out, pendingsOf(*p.Old)...)
	}
	return out
}

// Live tick: every liveEvery, at most liveBudget per tick (ASSUMED 10 s: at -rps 3 that is ~30 calls = settle +
// refill a lane + receipts, with room).
const (
	liveEvery  = 2 * time.Second
	liveBudget = 10 * time.Second
)

// tickLoop runs f every `every`, each run with its own time limit. Census 2026-11-14: one live tick sat in a
// throttled eth_getStorageAt for "20 waits" (~8 min on the bulk client): no lane was settled or refilled and no
// receipt read meanwhile. A tick that runs out of time is cut; what it did not finish comes with the next one
// (Settle keeps a lane whose nonce it could not read, Refill keeps a plan it could not check).
func tickLoop(ctx context.Context, every, budget time.Duration, f func(context.Context)) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		c, cancel := context.WithTimeout(ctx, budget)
		f(c)
		cancel()
	}
}

// liveLoop: every 2 s move sent txs to the watcher, settle validity lanes, poll receipts (Runner.Record).
func liveLoop(ctx context.Context, head func(context.Context) (chain.Header, error), normal *sender.Sender, vss []*validity.Sender,
	w *sender.Watcher, ledger string, logf func(string, ...any), print func(string)) {
	tickLoop(ctx, liveEvery, liveBudget, func(ctx context.Context) { liveTick(ctx, head, normal, vss, w, ledger, logf, print) })
}

// senders: the non-nil validity senders (waiting lanes, then "now" lanes).
func senders(vs ...*validity.Sender) []*validity.Sender {
	var out []*validity.Sender
	for _, v := range vs {
		if v != nil {
			out = append(out, v)
		}
	}
	return out
}

// liveTick is ONE tick of the live loop (also run by `liqbot drill`, step by step, on a local fork).
func liveTick(ctx context.Context, head func(context.Context) (chain.Header, error), normal *sender.Sender, vss []*validity.Sender,
	w *sender.Watcher, ledger string, logf func(string, ...any), print func(string)) {
	w.Add(normal.TakePending()...)
	if len(vss) > 0 {
		var parked []sender.Pending // A9-1: journal the waiting txs, one of them may fire after a restart
		for _, vs := range vss {
			for _, p := range vs.Waiting() {
				parked = append(parked, pendingsOf(p)...)
			}
		}
		w.SetParked(parked)
	}
	var h chain.Header
	var herr error = errNoHead
	if len(vss) > 0 {
		h, herr = head(ctx)
	}
	for _, vs := range vss {
		if herr == nil {
			rs, err := vs.Settle(ctx, h.Number)
			if err != nil {
				logf("validity settle: %v", err)
			}
			var expired []validity.Result
			for _, r := range rs {
				if r.Included {
					w.Add(pendingsOf(r.Parked)...)
					continue
				}
				expired = append(expired, r)
			}
			// free lanes -> the most valuable plans: expired ones (same calldata, no new quotes) compete with
			// the plans queued while every lane was busy
			for _, n := range vs.Refill(ctx, h, expired) {
				logf("validity: %s", n)
			}
		}
	}
	res, err := w.Poll(ctx)
	if err != nil {
		logf("receipts: %v", err)
	}
	for _, r := range res {
		print(fmt.Sprintf("RESULT %s 0x%x… %s · NET %s · gas %s (tip %s) %s", r.Plan.Opp.Module, r.Hash[:6], r.Status,
			centsUSD(r.Outcome.NetCents), centsUSD(r.Outcome.GasCostCents), centsUSD(r.TipCents), r.ProfitTx))
	}
	if err := pnl.Append(ledger, ledgerRows(res, time.Now())); err != nil { // W6.3: `liqbot pnl` reads it
		logf("pnl ledger %s: %v", ledger, err)
	}
}

// ledgerRows turns finished txs into W6.3 ledger rows (one per tx).
func ledgerRows(res []sender.Result, now time.Time) []pnl.Row {
	rows := make([]pnl.Row, 0, len(res))
	for _, r := range res {
		mod := r.Module
		if mod == "" {
			mod = r.Plan.Opp.Module
		}
		rows = append(rows, pnl.Row{Time: now.UTC(), Module: mod, Markets: pnl.MarketsOf(r.Outcome.Groups), Key: r.Plan.Opp.Key,
			Status: r.Status, Hash: fmt.Sprintf("0x%x", r.Hash), NetCents: r.Outcome.NetCents, GasCents: r.Outcome.GasCostCents,
			TipCents: r.TipCents, L1Cents: r.L1Cents, ProfitCents: r.ProfitCents})
	}
	return rows
}

type liveSetup struct {
	cfg          *chainconf.Config
	mc1          strategy.ModuleConfig
	confirm      string
	botKey       string
	pwEnv        string
	laneKeys     string
	nowLaneKeys  string // -now-lane-keys: the "now" plans' own lanes (only with nowLive)
	nowLive      bool   // -m1-now-validity + -validity-live + -now-lane-keys: send "now" plans on those lanes (else they are logged, not sent)
	validityLive bool
	seqURL       string
	rpc2         string
	hot, rpc     *eth.Client
	// urgent: the client for the live loop and the validity sender (nonces, predicate reads, receipts): the bulk
	// budget, front of its queue, short throttle waits (= M1's client). nil = rpc (tests).
	urgent      *eth.Client
	minGasETH   float64
	laneGas     uint64 // A4-4: gas limit of a one-borrower M1 tx, first + per-extra gas, the bid cap
	gasFirst    uint64
	gasPerExtra uint64
	tipCapWei   uint64
	logf        func(string, ...any)
	print       func(string)

	// `liqbot drill` only (a local fork + the stand-in sequencer; never set by detect):
	testBot   *signer.Signer   // in-memory TEST keys instead of key files
	testLanes []*signer.Signer //
	manual    bool             // the live loop is not started: liveParts.tick runs one tick when the drill says so
	clock     func() time.Time // the fork's clock for the validity sender and the receipt watcher (nil = wall clock)
	journal   string           // pending journal path ("" = data/pending_<chain>.json)
	ledger    string           // PnL ledger path ("" = data/pnl_<chain>.csv)
}

type liveParts struct {
	router  strategy.Sender
	prices  *livePrices
	botAddr string
	// A4-4: the wallet LOW_GAS watches and its threshold. With validity live it is lane 1 (it pays every
	// waiting tx) and what one park needs; else the bot wallet and -min-gas-eth.
	watchAddr string
	watchETH  float64
	wallets   []wallet                 // daily report: BOT, lanes, OWNER
	waiting   func() []validity.Parked // dashboard: what each validity lane holds (nil = no validity lanes)
	laneCount int
	// drill only (liveSetup.manual): one tick of the live loop, and the validity sender's counters
	tick func(context.Context)
	vs   *validity.Sender
}

// setupLive loads the keys, checks every gate against the chain and starts the live loop. Any failed gate
// = an error listing all of them: detect does not start, nothing is sent.
func setupLive(ctx context.Context, s liveSetup, loopCtx context.Context) (liveParts, error) {
	repo, _ := os.Getwd()
	bot := s.testBot
	if bot == nil && s.botKey != "" {
		var err error
		if bot, err = signer.Load(s.botKey, s.pwEnv, repo, s.cfg.ChainID); err != nil {
			return liveParts{}, fmt.Errorf("bot key: %w", err)
		}
	}
	lanes := append([]*signer.Signer(nil), s.testLanes...)
	for _, f := range strings.Split(s.laneKeys, ",") {
		if f = strings.TrimSpace(f); f == "" {
			continue
		}
		l, err := signer.Load(f, s.pwEnv, repo, s.cfg.ChainID)
		if err != nil {
			return liveParts{}, fmt.Errorf("lane key %s: %w", f, err)
		}
		if bot != nil && l.Address() == bot.Address() {
			return liveParts{}, errors.New("a lane key is the main bot key: a parked validity tx would block every normal tx")
		}
		lanes = append(lanes, l)
	}
	if s.validityLive && len(lanes) == 0 {
		return liveParts{}, errors.New("-validity-live needs -lane-keys (the main bot wallet must stay free for normal txs)")
	}
	var nowLanes []*signer.Signer
	if s.nowLive {
		if !s.validityLive {
			return liveParts{}, errors.New("-m1-now-validity live needs -validity-live")
		}
		used := map[[20]byte]bool{}
		if bot != nil {
			used[bot.Address()] = true
		}
		for _, l := range lanes {
			used[l.Address()] = true
		}
		for _, f := range strings.Split(s.nowLaneKeys, ",") {
			if f = strings.TrimSpace(f); f == "" {
				continue
			}
			l, err := signer.Load(f, s.pwEnv, repo, s.cfg.ChainID)
			if err != nil {
				return liveParts{}, fmt.Errorf("now lane key %s: %w", f, err)
			}
			if used[l.Address()] {
				return liveParts{}, fmt.Errorf("now lane %s is also the bot or a waiting lane: one wallet = one lane class", l)
			}
			used[l.Address()] = true
			nowLanes = append(nowLanes, l)
		}
		if len(nowLanes) == 0 {
			return liveParts{}, errors.New(`-m1-now-validity live needs -now-lane-keys: "now" plans get their own lanes (the waiting lanes sit at the bid cap and cannot be preempted)`)
		}
	}
	var contract [20]byte
	if a := s.cfg.Addr("liquidator"); a != "" {
		contract = mustAddr(a)
	}
	c, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if id, err := s.rpc.ChainID(c); err != nil || id != s.cfg.ChainID {
		return liveParts{}, fmt.Errorf("rpc chain id %d (%v), config says %d", id, err, s.cfg.ChainID)
	}
	head, err := chain.HeaderBy(c, s.rpc, "eth_getBlockByNumber", "latest")
	if err != nil || head.Number < 600 {
		return liveParts{}, fmt.Errorf("read the head block: %v", err)
	}
	old, err := chain.HeaderBy(c, s.rpc, "eth_getBlockByNumber", fmt.Sprintf("0x%x", head.Number-500))
	if err != nil {
		return liveParts{}, fmt.Errorf("read block %d (block time): %v", head.Number-500, err)
	}
	ms := blockMs(head, old)
	if ms == 0 {
		return liveParts{}, fmt.Errorf("cannot measure the block time (blocks %d..%d)", old.Number, head.Number)
	}
	if bad := checkLive(c, s.rpc, liveGate{confirm: s.confirm, chain: s.cfg.Chain, cfg: s.mc1, contract: contract, bot: bot,
		lanes: append(append([]*signer.Signer(nil), lanes...), nowLanes...), minGasETH: s.minGasETH, laneGas: s.laneGas, tipCapWei: s.tipCapWei, baseFee: head.BaseFee}); len(bad) > 0 {
		return liveParts{}, fmt.Errorf("refusing to go live, %d gate(s) failed:\n  - %s", len(bad), strings.Join(bad, "\n  - "))
	}
	owner, err := ethCall(c, s.rpc, contract, selOWNER)
	if err != nil || len(owner) != 32 {
		return liveParts{}, fmt.Errorf("read OWNER(): %v", err)
	}
	// census 2026-11-14: the live loop and the validity sender read through the BULK client (30 s pauses, 20
	// throttle waits, behind every drift check): one storage read held the loop ~8 min
	liveRPC := s.rpc
	if s.urgent != nil {
		liveRPC = s.urgent
	}
	seq := eth.NewClient(s.seqURL)
	seq.MaxRetries = 0 // a refused tx is an answer; the other endpoints still get it
	eps := []sender.RPC{s.hot, seq}
	if s.rpc2 != "" {
		eps = append(eps, eth.NewClient(s.rpc2))
	}
	normal, err := sender.New(bot, eps)
	if err != nil {
		return liveParts{}, err
	}
	var vs *validity.Sender
	rt := router{normal: normal}
	if s.validityLive {
		if vs, err = validity.NewSender(seq, liveRPC, lanes); err != nil {
			return liveParts{}, err
		}
		vs.BlockMs = ms          // A4-5: bounds and deadlines in real seconds (Base: 200 ms blocks)
		vs.ClampToBalance = true // W6.7 step 3: never bid more than the lane affords (the sequencer would refuse it)
		// preemption (2026-11-14): every lane busy + a clearly better plan -> it replaces the weakest parked tx at once
		// (same nonce, tip >= 1.1 x the old one, never above the bid cap; no cap in the config = off)
		vs.TipCapWei, vs.Logf = s.tipCapWei, s.logf
		if s.clock != nil {
			vs.SetClock(s.clock)
		}
		rt.validity = vs
	}
	var nowVS *validity.Sender
	if len(nowLanes) > 0 {
		if nowVS, err = validity.NewSender(seq, liveRPC, nowLanes); err != nil {
			return liveParts{}, err
		}
		nowVS.BlockMs, nowVS.ClampToBalance, nowVS.TipCapWei, nowVS.Logf = ms, true, s.tipCapWei, s.logf
		if s.clock != nil {
			nowVS.SetClock(s.clock)
		}
		rt.now = nowVS
	}
	px := &livePrices{}
	w := &sender.Watcher{RPC: liveRPC, Liquidator: contract, Owner: [20]byte(owner[12:]), Token: px.token, NativeUSD: px.nativeUSD, Now: s.clock}
	parts := liveParts{router: rt, prices: px, botAddr: hexAddr(bot.Address()), watchAddr: hexAddr(bot.Address()), watchETH: s.minGasETH, vs: vs}
	var manualTick func(context.Context) // set by start (the Runner must exist first)
	parts.tick = func(c context.Context) {
		if manualTick != nil {
			manualTick(c)
		}
	}
	if vs != nil {
		parts.waiting, parts.laneCount = vs.Waiting, len(lanes)
		if nowVS != nil {
			parts.waiting = func() []validity.Parked { return append(vs.Waiting(), nowVS.Waiting()...) }
			parts.laneCount += len(nowLanes)
		}
	}
	parts.wallets = append(parts.wallets, wallet{"BOT", parts.botAddr})
	for i, l := range lanes {
		parts.wallets = append(parts.wallets, wallet{fmt.Sprintf("LANE%d", i+1), hexAddr(l.Address())})
	}
	for i, l := range nowLanes {
		parts.wallets = append(parts.wallets, wallet{fmt.Sprintf("NOW%d", i+1), hexAddr(l.Address())})
	}
	parts.wallets = append(parts.wallets, wallet{"OWNER", "0x" + hex.EncodeToString(owner[12:])})
	laneNote := ""
	if vs != nil && s.laneGas > 0 {
		need := laneNeedWei(s.laneGas, head.BaseFee, s.tipCapWei)
		parts.watchAddr, parts.watchETH = hexAddr(lanes[0].Address()), max(s.minGasETH, weiETH(need))
		var h string
		if err := s.rpc.Call(c, "eth_getBalance", []any{parts.watchAddr, "latest"}, &h); err == nil {
			if bal, ok := new(big.Int).SetString(strings.TrimPrefix(h, "0x"), 16); ok {
				laneNote = fmt.Sprintf(" · lane 1 holds %.5f ETH: one park needs %.5f, batches up to %d borrower(s), bigger ones are refused by the sequencer",
					weiETH(bal), weiETH(need), laneBatchMax(bal, s.gasFirst, s.gasPerExtra, head.BaseFee, s.tipCapWei))
			}
		}
	}
	start := func(record func(string, strategy.Outcome) error, allow func(string, strategy.Plan) string) {
		w.Record = record
		w.Path = s.journal
		if w.Path == "" {
			w.Path = filepath.Join("data", "pending_"+s.cfg.Chain+".json")
		}
		w.Dropped = func(sender.Pending) { normal.Nonces.Resync() } // A9-2: a dropped tx must not leave a nonce gap
		if k, err := w.Restore(); err != nil {
			s.logf("pending journal NOT restored (txs of the last run are not booked): %v", err)
		} else if k > 0 {
			s.print(fmt.Sprintf("live      %d tx(s) of the last run wait for a receipt: booked on the next ticks", k))
		}
		for _, v := range senders(vs, nowVS) {
			v.Allow = allow // A4-1: re-parks ask the Runner (kill switch, day limits, cooldown)
		}
		head := func(c context.Context) (chain.Header, error) {
			return chain.HeaderBy(c, liveRPC, "eth_getBlockByNumber", "latest")
		}
		ledger := s.ledger
		if ledger == "" {
			ledger = pnlPath(s.cfg.Chain)
		}
		if s.manual {
			manualTick = func(c context.Context) {
				c, cancel := context.WithTimeout(c, liveBudget)
				defer cancel()
				liveTick(c, head, normal, senders(vs, nowVS), w, ledger, s.logf, s.print)
			}
			return
		}
		go liveLoop(loopCtx, head, normal, senders(vs, nowVS), w, ledger, s.logf, s.print)
	}
	parts.router = startOnFirstUse{router: rt, start: start}
	fmt.Printf("live      ⚠ LIVE ON: bot %s · contract %s · owner 0x%x · %d validity lane(s)%s · endpoints Alchemy + sequencer%s · block time %d ms (OBSERVED, %d blocks)%s\n",
		bot, hexAddr(contract), owner[12:], len(lanes), map[bool]string{true: " (validity LIVE)", false: " (validity plans dry-run)"}[s.validityLive],
		map[bool]string{true: " + RPC2", false: ""}[s.rpc2 != ""], ms, head.Number-old.Number, laneNote)
	return parts, nil
}

// startOnFirstUse lets detect hand the Runner's Record to the watcher after the Runner exists.
type startOnFirstUse struct {
	router
	start func(record func(string, strategy.Outcome) error, allow func(string, strategy.Plan) string)
}
