package main

// W6 prep: the LIVE path of detect. Every part exists and is tested on its own (signer W5.4, sender W5.1,
// validity sender W5.1b, receipt watcher W5.5b, Runner limits W5.3); this file connects them, behind gates.
//
//	gates (ALL must pass, else detect refuses to start; nothing is sent):
//	  1 -live and -confirm-live <chain>          two explicit switches, typed by a person
//	  2 the modules file says "live": true        (config/base_modules_w6.json)
//	  3 caps inside the W6 tiny-money ceilings    size $5k · gas/day $20 · loss/day $50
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
	liveMaxGasDayUSD  = 40 // AUDIT A3-2: was 20, below the W6 profile's own 40 (2026-11-09) -> refused to start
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
	txGas     uint64 // gas limit of one liquidation tx (M1.GasLimit(1)); 0 = unknown: no lane-funding check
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
	for _, s := range append([]*signer.Signer{g.bot}, g.lanes...) {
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
			bad = append(bad, fmt.Sprintf("%s has %.5f ETH < %.5f gas minimum", s, eth, g.minGasETH))
			continue
		}
		// AUDIT A3-3 (EXACT, EIP-1559): a tx is valid only if balance >= gas limit x maxFeePerGas. A lane below
		// one tx at the FLOOR tip can never park anything (the sequencer refuses every tx: insufficient funds)
		if need := float64(g.txGas) * g.cfg.BidFloorGwei / 1e9; s != g.bot && need > 0 && eth < need {
			bad = append(bad, fmt.Sprintf("lane %s has %.5f ETH: cannot pay for one tx (gas limit %d x %.1f gwei floor tip = %.5f ETH + base fee; at the %.1f gwei cap %.5f ETH)",
				s, eth, g.txGas, g.cfg.BidFloorGwei, need, g.cfg.BidCapGwei, float64(g.txGas)*g.cfg.BidCapGwei/1e9))
		}
	}
	return bad
}

// router is the Runner's one Sender: normal txs to the 2-endpoint sender, waiting txs to the validity lanes
// (only when validity is switched live; else a waiting tx is dropped with a clear reason, nothing sent).
type router struct {
	normal   strategy.Sender
	validity strategy.Sender // nil = waiting plans not live
}

var errValidityOff = errors.New("waiting (validity) plans are not live: -validity-live after the W5.1b(c) end-to-end test")

func (r router) Send(ctx context.Context, module string, tx strategy.Tx) error {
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

// liveLoop: every 2 s move sent txs to the watcher, settle validity lanes, poll receipts (Runner.Record).
func liveLoop(ctx context.Context, head func(context.Context) (chain.Header, error), normal *sender.Sender, vs *validity.Sender,
	w *sender.Watcher, ledger string, logf func(string, ...any), print func(string)) {
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		w.Add(normal.TakePending()...)
		if vs != nil {
			if h, err := head(ctx); err == nil {
				rs, err := vs.Settle(ctx, h.Number)
				if err != nil {
					logf("validity settle: %v", err)
				}
				var expired []validity.Result
				for _, r := range rs {
					if r.Included {
						w.Add(sender.Pending{Hash: r.Hash, Nonce: r.Nonce, Module: r.Plan.Opp.Module, SentAt: r.SentAt, Plan: r.Plan})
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
	validityLive bool
	seqURL       string
	rpc2         string
	hot, rpc     *eth.Client
	minGasETH    float64
	txGas        uint64 // M1's gas limit for one liquidation (lane-funding gate)
	logf         func(string, ...any)
	print        func(string)
}

type liveParts struct {
	router  strategy.Sender
	prices  *livePrices
	botAddr string
}

// setupLive loads the keys, checks every gate against the chain and starts the live loop. Any failed gate
// = an error listing all of them: detect does not start, nothing is sent.
func setupLive(ctx context.Context, s liveSetup, loopCtx context.Context) (liveParts, error) {
	repo, _ := os.Getwd()
	var bot *signer.Signer
	if s.botKey != "" {
		var err error
		if bot, err = signer.Load(s.botKey, s.pwEnv, repo, s.cfg.ChainID); err != nil {
			return liveParts{}, fmt.Errorf("bot key: %w", err)
		}
	}
	var lanes []*signer.Signer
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
	var contract [20]byte
	if a := s.cfg.Addr("liquidator"); a != "" {
		contract = mustAddr(a)
	}
	c, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if id, err := s.rpc.ChainID(c); err != nil || id != s.cfg.ChainID {
		return liveParts{}, fmt.Errorf("rpc chain id %d (%v), config says %d", id, err, s.cfg.ChainID)
	}
	if bad := checkLive(c, s.rpc, liveGate{confirm: s.confirm, chain: s.cfg.Chain, cfg: s.mc1, contract: contract, bot: bot,
		lanes: lanes, minGasETH: s.minGasETH, txGas: s.txGas}); len(bad) > 0 {
		return liveParts{}, fmt.Errorf("refusing to go live, %d gate(s) failed:\n  - %s", len(bad), strings.Join(bad, "\n  - "))
	}
	owner, err := ethCall(c, s.rpc, contract, selOWNER)
	if err != nil || len(owner) != 32 {
		return liveParts{}, fmt.Errorf("read OWNER(): %v", err)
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
		if vs, err = validity.NewSender(seq, s.rpc, lanes); err != nil {
			return liveParts{}, err
		}
		rt.validity = vs
	}
	px := &livePrices{}
	w := &sender.Watcher{RPC: s.rpc, Liquidator: contract, Owner: [20]byte(owner[12:]), Token: px.token, NativeUSD: px.nativeUSD}
	parts := liveParts{router: rt, prices: px, botAddr: hexAddr(bot.Address())}
	start := func(record func(string, strategy.Outcome) error, allow func(string, strategy.Plan) string) {
		w.Record = record
		if vs != nil {
			vs.Allow = allow // AUDIT A3-1: re-parks and queued plans pass the Runner's gates again
		}
		head := func(c context.Context) (chain.Header, error) {
			return chain.HeaderBy(c, s.rpc, "eth_getBlockByNumber", "latest")
		}
		go liveLoop(loopCtx, head, normal, vs, w, pnlPath(s.cfg.Chain), s.logf, s.print)
	}
	parts.router = startOnFirstUse{router: rt, start: start}
	fmt.Printf("live      ⚠ LIVE ON: bot %s · contract %s · owner 0x%x · %d validity lane(s)%s · endpoints Alchemy + sequencer%s\n",
		bot, hexAddr(contract), owner[12:], len(lanes), map[bool]string{true: " (validity LIVE)", false: " (validity plans dry-run)"}[s.validityLive],
		map[bool]string{true: " + RPC2", false: ""}[s.rpc2 != ""])
	return parts, nil
}

// startOnFirstUse lets detect hand the Runner's Record to the watcher after the Runner exists.
type startOnFirstUse struct {
	router
	start func(record func(string, strategy.Outcome) error, allow func(string, strategy.Plan) string)
}
