// Package liquidation is strategy module M1: Morpho Blue liquidations as a strategy.Strategy (W5.0c).
//
//	Detect   the block's NEW unhealthy positions (exact check already done by liq.ScanMorpho) ->
//	         skip unverified markets (oracle vs DefiLlama) and dust; estimate = GROSS bonus (upper bound)
//	Simulate R1 sizes 100/75/50/25/10 % (morpho.LiqPart, exact) -> DEX sale of each (quotes at the block)
//	         -> NET = sale - repaid - gas (L2 + L1 fee) -> best size; minProfit guard in loan units
//	Build    liquidateMorpho calldata for contracts/src/Liquidator.sol (liqtx), with a deadline
//
// Everything it needs from the outside is an interface (prices, quotes, gas, pool route), so the module
// is tested offline with hand-computed numbers and the live bot plugs in the real RPC versions.
package liquidation

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/dexquote"
	"github.com/dumidu/mev-sim/internal/liq"
	"github.com/dumidu/mev-sim/internal/liqtx"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/dumidu/mev-sim/internal/strategy"
	"github.com/holiman/uint256"
)

const Name = "M1"

// Sizes are R1's: 100 % + 75/50/25/10 % of the max liquidation (tools/liq_net_stage2.py).
var Sizes = []uint64{10000, 7500, 5000, 2500, 1000}

// Batch is the event payload the bot sends after each scan: the block, its NEW Morpho hits (copied: the
// scanner reuses its slice) and, optionally, a snapshot Env taken by the scanner for this block (the
// module runs in another goroutine, so it must not read the scanner's live maps).
type Batch struct {
	Block chain.Header
	Hits  []liq.MorphoHit
	Env   Env // nil = the module's own Env
}

// Env is what the module asks the bot about tokens and markets (ESTIMATED USD prices).
type Env interface {
	Token(a morpho.Addr) (usd float64, decimals uint8, ok bool)
	Verified(id morpho.ID, m *morpho.Market) bool // oracle price matches DefiLlama (CLAUDE.md §6)
	NativeUSD() float64                           // gas token price
}

// Sale is the best DEX sale of one amount (Out nil = no route answered).
type Sale struct {
	Out   *uint256.Int
	Route dexquote.Route
}

// Quoter sells `amounts` of coll for loan at the block (one batched pass, like dexquote.BestOut).
type Quoter interface {
	Sell(ctx context.Context, coll, loan morpho.Addr, amounts []*uint256.Int, blockHash string) ([]Sale, error)
}

// Gas is the cost of one liquidation tx at the block, in wei of the gas token (L2 execution + L1 data fee).
type Gas interface {
	CostWei(ctx context.Context, blk chain.Header) (*uint256.Int, error)
}

// Router turns a quoted route into the Liquidator's hop bytes (pool | flags | tokenOut). nil = not wired yet.
type Router interface {
	Encode(ctx context.Context, r dexquote.Route) ([]byte, error)
}

// Config of the module (not the safety limits: those are strategy.Limits, owned by the Runner).
type Config struct {
	Liquidator  morpho.Addr // our contract; zero = not deployed (the Runner refuses a live send to it)
	MinGrossUSD float64     // Detect: skip dust below this GROSS bonus
	SlipBps     uint64      // minProfit = expected profit - this share of the sale (price may move before inclusion)
	DeadlineSec uint64      // tx deadline = block timestamp + this
}

type M1 struct {
	cfg    Config
	env    Env
	quote  Quoter
	gas    Gas
	router Router
	buf    []byte // calldata buffer, reused (no allocation once grown)
}

func New(cfg Config, env Env, q Quoter, g Gas, r Router) *M1 {
	if cfg.DeadlineSec == 0 {
		cfg.DeadlineSec = 10
	}
	return &M1{cfg: cfg, env: env, quote: q, gas: g, router: r}
}

func (m *M1) Name() string { return Name }

// cand is one opportunity's payload: the hit, its block and the prices of that block.
type cand struct {
	hit   liq.MorphoHit
	block chain.Header
	env   Env
}

// plan is the chosen size and sale (Plan.Payload).
type plan struct {
	c         *cand
	liq       morpho.Liq
	sale      Sale
	minProfit uint256.Int // loan units: the contract reverts below this
	sizeBps   uint64
}

func amount(x *uint256.Int, dec uint8) float64 { return liq.Float(x) / math.Pow10(int(dec)) }

func cents(usd float64) int64 { return int64(math.Round(usd * 100)) }

// Detect: verified markets, GROSS bonus >= MinGrossUSD.
func (m *M1) Detect(_ context.Context, ev strategy.Event) []strategy.Opportunity {
	b, ok := ev.Payload.(*Batch)
	if !ok || b == nil {
		return nil
	}
	env := b.Env
	if env == nil {
		env = m.env
	}
	var out []strategy.Opportunity
	for i := range b.Hits {
		h := &b.Hits[i]
		if h.Liq.SeizedAssets.IsZero() || !env.Verified(h.Key.Market, &h.Market) {
			continue
		}
		usd, dec, ok := env.Token(h.Market.Params.LoanToken)
		if !ok {
			continue
		}
		gross := amount(&h.Liq.Bonus, dec) * usd
		if gross < m.cfg.MinGrossUSD {
			continue
		}
		out = append(out, strategy.Opportunity{Module: Name, Chain: ev.Chain, Block: b.Block.Number,
			Key: h.Key.Market.String() + ":" + h.Key.User.String(), EstNetCents: cents(gross),
			Payload: &cand{hit: *h, block: b.Block, env: env}})
	}
	return out
}

var (
	ErrNoRoute  = errors.New("no DEX route sells the collateral")
	ErrNoMargin = errors.New("no size is profitable after gas and the slippage buffer")
)

// Simulate prices every size exactly, sells it at the block's quotes, and keeps the best NET.
func (m *M1) Simulate(ctx context.Context, o strategy.Opportunity) (strategy.Plan, error) {
	c, ok := o.Payload.(*cand)
	if !ok {
		return strategy.Plan{}, fmt.Errorf("payload is %T, not an M1 candidate", o.Payload)
	}
	h, mk := &c.hit, &c.hit.Market
	loanUSD, loanDec, ok := c.env.Token(mk.Params.LoanToken)
	if !ok || loanUSD <= 0 {
		return strategy.Plan{}, errors.New("loan token has no USD price")
	}
	var liqs []morpho.Liq
	var bps []uint64
	for _, b := range Sizes {
		l, err := morpho.LiqPart(&h.Pos, mk, &h.Price, &h.Liq, b)
		if err != nil || l.SeizedAssets.IsZero() {
			continue
		}
		liqs, bps = append(liqs, l), append(bps, b)
	}
	if len(liqs) == 0 {
		return strategy.Plan{}, errors.New("no size can be liquidated")
	}
	amounts := make([]*uint256.Int, len(liqs))
	for i := range liqs {
		amounts[i] = &liqs[i].SeizedAssets
	}
	sales, err := m.quote.Sell(ctx, mk.Params.CollateralToken, mk.Params.LoanToken, amounts, c.block.Hash)
	if err != nil {
		return strategy.Plan{}, fmt.Errorf("quote: %w", err)
	}
	gasWei, err := m.gas.CostWei(ctx, c.block)
	if err != nil {
		return strategy.Plan{}, fmt.Errorf("gas: %w", err)
	}
	gasUSD := liq.Float(gasWei) / 1e18 * c.env.NativeUSD()
	if math.IsNaN(gasUSD) || gasUSD < 0 {
		return strategy.Plan{}, errors.New("gas token has no USD price")
	}
	// gas in loan units (rounded up): a landed tx must at least pay for itself
	gasLoan := uint256.NewInt(uint64(math.Ceil(gasUSD / loanUSD * math.Pow10(int(loanDec)))))
	best, bestNet := -1, int64(math.MinInt64)
	var bestMin uint256.Int
	quoted := false
	for i := range liqs {
		if i >= len(sales) || sales[i].Out == nil {
			continue
		}
		quoted = true
		out, repaid := sales[i].Out, &liqs[i].RepaidAssets
		if !out.Gt(repaid) {
			continue
		}
		profit := new(uint256.Int).Sub(out, repaid) // loan units, EXACT at the quote
		slip := new(uint256.Int).Div(new(uint256.Int).Mul(out, uint256.NewInt(m.cfg.SlipBps)), uint256.NewInt(10_000))
		if !profit.Gt(slip) {
			continue
		}
		minP := new(uint256.Int).Sub(profit, slip)
		if minP.Lt(gasLoan) {
			continue // after the buffer it would not even pay its gas
		}
		net := cents(amount(profit, loanDec)*loanUSD - gasUSD)
		if net > bestNet {
			best, bestNet, bestMin = i, net, *minP
		}
	}
	if !quoted {
		return strategy.Plan{}, ErrNoRoute
	}
	if best < 0 {
		return strategy.Plan{}, ErrNoMargin
	}
	return strategy.Plan{Opp: o, NetCents: bestNet, GasCostCents: cents(gasUSD),
		SizeCents: cents(amount(&liqs[best].RepaidAssets, loanDec) * loanUSD),
		Payload:   &plan{c: c, liq: liqs[best], sale: sales[best], minProfit: bestMin, sizeBps: bps[best]}}, nil
}

// Build encodes liquidateMorpho for the chosen size. Morpho takes exactly one of seizedAssets /
// repaidShares: the full "repay all" case passes repaidShares (no rounding past the debt), every other
// size passes seizedAssets.
func (m *M1) Build(ctx context.Context, p strategy.Plan) (strategy.Tx, error) {
	pl, ok := p.Payload.(*plan)
	if !ok {
		return strategy.Tx{}, fmt.Errorf("payload is %T, not an M1 plan", p.Payload)
	}
	if m.router == nil {
		return strategy.Tx{}, errors.New("route: pool encoding not wired yet (W5.1d)")
	}
	route, err := m.router.Encode(ctx, pl.sale.Route)
	if err != nil {
		return strategy.Tx{}, fmt.Errorf("route: %w", err)
	}
	seized, shares := &pl.liq.SeizedAssets, &uint256.Int{}
	if pl.sizeBps == 10000 && !pl.liq.BySeize {
		seized, shares = &uint256.Int{}, &pl.liq.RepaidShares
	}
	deadline := pl.c.block.Timestamp + m.cfg.DeadlineSec
	m.buf = liqtx.AppendLiquidateMorpho(m.buf[:0], &pl.c.hit.Market.Params, pl.c.hit.Key.User,
		seized, shares, &pl.minProfit, deadline, route)
	data := append([]byte(nil), m.buf...) // the Tx outlives the next Build
	return strategy.Tx{To: m.cfg.Liquidator, Data: data, Deadline: deadline, Plan: p}, nil
}
