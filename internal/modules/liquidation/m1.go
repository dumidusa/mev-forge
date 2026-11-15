// Package liquidation is strategy module M1: Morpho Blue liquidations as a strategy.Strategy (W5.0c).
//
//	Detect   the block's NEW unhealthy positions (exact check already done by liq.ScanMorpho) ->
//	         skip unverified markets (oracle vs DefiLlama) and dust; positions of the SAME market in one
//	         block become ONE candidate (W5.1e batch, up to liqtx.MaxBatch); estimate = GROSS bonus
//	Simulate R1 sizes 100/75/50/25/10 % (morpho.LiqPart, exact, the same share for every borrower) ->
//	         ONE DEX sale of the total collateral (quotes at the block) -> NET = sale - repaid - gas
//	         (L2 + L1 fee, batch gas grows per borrower) -> best size; minProfit guard in loan units
//	Build    1 borrower: liquidateMorpho · 2+: liquidateMorphoBatch (Morpho flash loan of the repays)
//	         calldata for contracts/src/Liquidator.sol (liqtx), with a deadline
//
// Everything it needs from the outside is an interface (prices, quotes, gas, pool route), so the module
// is tested offline with hand-computed numbers and the live bot plugs in the real RPC versions.
package liquidation

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/big"
	"slices"
	"sort"
	"strings"

	"github.com/dumidu/mev-sim/internal/bid"
	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/dexquote"
	"github.com/dumidu/mev-sim/internal/liq"
	"github.com/dumidu/mev-sim/internal/liqtx"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/dumidu/mev-sim/internal/strategy"
	"github.com/dumidu/mev-sim/internal/validity"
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
	// SwapGas (W6.7): the quoter's gas estimate for this sale (Uniswap V3 / Slipstream QuoterV2); 0 = unknown
	SwapGas uint64
}

// Quoter sells `amounts` of coll for loan at the block (one batched pass, like dexquote.BestOut).
type Quoter interface {
	Sell(ctx context.Context, coll, loan morpho.Addr, amounts []*uint256.Int, blockHash string) ([]Sale, error)
}

// RouteQuoter (X6) quotes amounts on ONE given route. A batched waiting plan needs it: its guaranteed profit
// is what the first borrower alone earns on the batch's own route. A Quoter without it = no waiting batches.
type RouteQuoter interface {
	SellOn(ctx context.Context, route dexquote.Route, amounts []*uint256.Int, blockHash string) ([]*uint256.Int, error)
}

// Gas is the cost of one liquidation tx with `liqs` borrowers at the block, in wei of the gas token
// (L2 execution + L1 data fee).
type Gas interface {
	CostWei(ctx context.Context, blk chain.Header, liqs int) (*uint256.Int, error)
	Used(liqs int) uint64 // L2 gas used (the bid is paid per gas USED, W5.2)
}

// GasFor (W6.7) prices a plan's OWN gas (base + its swap): L2 used x base fee + the L1 data fee. A Gas without it
// keeps every plan on the flat Used() (CostWei).
type GasFor interface {
	CostWeiFor(ctx context.Context, blk chain.Header, liqs int, used uint64) (*uint256.Int, error)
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
	FlashBufBps uint64      // batch: flash-borrow the repays + this share (rounding between liquidations)
	// MaxSizeCents = the Runner's size cap (X10b). The Runner REFUSES a plan above it, so Simulate never picks a
	// size above it and adds the largest share that fits (a $10k position under a $2k cap: 20 %, not dropped).
	// 0 = no cap known (old behaviour: the best grid size, the Runner may refuse it).
	MaxSizeCents int64

	// tx gas limit = (GasFirst + GasPerExtra x (n-1)) x 1.5 headroom. A limit only caps the gas: we pay
	// the gas USED, and a too-low limit reverts the whole tx (the worst case: gas paid, nothing won)
	GasFirst    uint64 // one liquidation incl. flash loan + sale (0 = 600k, ASSUMED: R22 winners 278-474k/liq)
	GasPerExtra uint64 // each extra borrower in a batch (0 = 150k, ASSUMED; config gas_per_extra_liq)
	// GasBase (W6.7, 0 = off): our gas WITHOUT the swap (Morpho liquidate + oracle + transfers + our checks, the
	// fork calibration in results/59-race-gas). On: a plan's gas = GasBase + the quoter's swap estimate (+ GasPerExtra
	// per extra borrower) and its gas limit = that x 1.5, so a small sale is priced and bid at its real ~320k
	// instead of the flat GasFirst. A sale without an estimate (Aerodrome V2, local quote) keeps the flat model.
	GasBase uint64

	// a waiting (validity) tx can sit in the sequencer up to its block bound (<= 60 s) and is re-parked with
	// the same calldata until the plan is re-priced: its contract deadline must outlive that (0 = 360 s).
	// Safe: the predicates pin the price round and the position word; minProfit still guards the sale
	WaitDeadlineSec uint64
	// SVRDeadlineSec (W6.6): the contract deadline of an SVR leftover plan (0 = 60 s, never above WaitDeadlineSec).
	// The auction write comes seconds after the primary round, else the price turns public by the cutoff (30 s,
	// results/57) and the slot is never written: a short deadline frees the lane (the Sender re-parks only
	// while the deadline is ahead).
	SVRDeadlineSec uint64

	Bid bid.Rule // W5.2 priority fee; the zero Rule = no tip (bid 0)
	// BidWaiting: the rule for waiting (validity) plans; the zero Rule = Bid. A lost validity tx costs $0, so
	// a waiting plan can offer a bigger share than a normal tx (tune from the W6.1 bid audit)
	BidWaiting bid.Rule

	// LaneModel (X4): how waiting plans are ranked for the lanes. "" / "closeness" = LanePriority (NET x
	// closeness, ASSUMED weights); "first-passage" = NET x P(the price reaches the trigger within LaneWindowSec)
	// from the feed's own volatility (falls back to closeness while a feed has < 5 updates).
	LaneModel     string
	LaneWindowSec float64 // 0 = 20 s (the validity bound: 10 blocks)

	// WaitBatch (X6, OFF by default): waiting positions of one market on the same feed round share ONE parked
	// tx (one lane, less gas per liquidation). Members = positions within max(first's gap, WaitBatchStepBps)
	// of the current answer: a deviation update moves the answer by >= the step, so they fire together
	// (ASSUMED step: 50 bps = alt feeds, R2). Safety: minProfit = what the FIRST alone earns on the batch route,
	// so a fire where the others are skipped never reverts on LowProfit; if that cannot pay gas + tip, the
	// plan falls back to the first alone.
	WaitBatch        bool
	WaitBatchStepBps uint64 // 0 = 50
	// BidLevels (X2 experiment, OFF when < 2 levels): each waiting plan bids one of these shares of NET, chosen
	// by ArmOf(borrower): the same borrower always gets the same level, so the win rate per level can be
	// measured live (a lost validity tx costs $0). Floor / cap of the waiting rule stay.
	BidLevels []uint64

	// WinP (W6.6 step 4, nil = off): P(win the fee race at tipWei) for a plan of this GROSS (USD), from the OBSERVED
	// winners (bid.WinModel). A waiting plan's lane priority is multiplied by it; ok=false keeps the old priority.
	WinP func(grossUSD float64, tipWei uint64) (p float64, ok bool)

	// ---- W6.6b (results/65): four experiments on SVR leftover plans, each OFF by default ----
	// MaxTxGasCents = the Runner's per-tx gas + tip cap (max_tx_gas_usd; 0 = unknown). Only SVRBatchAll reads it:
	// the cap itself stays with the Runner and is never raised here.
	MaxTxGasCents int64
	// SVRBatchAll (flag 1): an SVR round's leftovers of one market are ONE liquidateMorphoBatch that is FITTED to
	// the caps: the longest prefix (the planner's order) whose gas + tip stays under MaxTxGasCents and whose first
	// borrower alone still pays for it. Off = step 3: a batch that does not fit falls back to its first borrower.
	SVRBatchAll bool
	// SVRSizePerBorrower (flag 2): inside an SVR batch MaxSizeCents caps EACH borrower's repay, not the tx total
	// (the Runner must run with Limits.SizePerBorrower, else it refuses the plan). Every other per-tx cap stays.
	SVRSizePerBorrower bool
	// SVRShareSec (flag 3, 0 = off): an SVR plan holds a lane only until its primary round's block time + this
	// (= the feed's cutoffTime, 30 s since 2026-11-04, OBSERVED results/57: after it the price turns public with
	// no slot write, so the tx can never fire). Deadline = Cond.Until = that time; the Sender never re-parks it
	// after and lets it borrow a lane from a normal waiting plan meanwhile (validity.Cond.Share).
	SVRShareSec uint64

	// LoanOK (AUDIT A1-1): has the Liquidator's OWNER approved Morpho for this loan token (approveSpender)?
	// Without the allowance Morpho's transferFrom reverts at the END of our tx (full gas paid, nothing won).
	// nil = no check (no contract deployed: dry-run). err != nil = the allowance could not be READ (RPC): the plan
	// is dropped too (fail closed), but as "not readable" - the scanner hands it again, "not approved" it does not.
	LoanOK func(ctx context.Context, loan morpho.Addr) (bool, error)
}

// ArmOf is the X2 experiment arm of a borrower: FNV-1a (32 bit) of its lowercase 0x address mod n. Python
// (tools/bid_experiment.py) computes the same arm from races.csv. Pure: tested in both languages.
func ArmOf(user morpho.Addr, n int) int {
	if n <= 1 {
		return 0
	}
	h := uint32(2166136261)
	for _, c := range []byte(strings.ToLower(user.String())) {
		h ^= uint32(c)
		h *= 16777619
	}
	return int(h % uint32(n))
}

type M1 struct {
	cfg     Config
	env     Env
	quote   Quoter
	gas     Gas
	router  Router
	buf     []byte                  // calldata buffer, reused (no allocation once grown)
	cooling func(group string) bool // O5: the Runner's revert cooldown (nil = none)
}

// SetCooling hands M1 the Runner's cooldown check (call before the first event): a borrower whose tx
// reverted recently is left out of a batch, so one broken position does not stop the others.
func (m *M1) SetCooling(f func(group string) bool) { m.cooling = f }

// lanePriority ranks a waiting plan for the lanes (Cond.Priority) with the configured model. In first-passage
// mode a plan whose feed has no volatility yet uses closeness ON THE SAME SCALE (x 1e6, closeness weight as its
// probability), so the two kinds compare fairly in one queue.
func (m *M1) lanePriority(net int64, w *Watch) int64 {
	if m.cfg.LaneModel != "first-passage" {
		return LanePriority(net, w.Gap)
	}
	if w.Sigma > 0 {
		t := m.cfg.LaneWindowSec
		if t <= 0 {
			t = 20
		}
		return FirstPassagePriority(net, w.Gap, w.Sigma, t)
	}
	return LanePriority(net, w.Gap) * 1_000_000
}

// PosGroup is the cooldown unit of one position (Opportunity.Groups).
func PosGroup(k morpho.PosKey) string { return k.Market.String() + ":" + k.User.String() }

func New(cfg Config, env Env, q Quoter, g Gas, r Router) *M1 {
	if cfg.DeadlineSec == 0 {
		cfg.DeadlineSec = 10
	}
	if cfg.FlashBufBps == 0 {
		cfg.FlashBufBps = 1 // ASSUMED: 0.01 %; unused flash comes straight back (counted in the profit)
	}
	if cfg.WaitDeadlineSec == 0 {
		cfg.WaitDeadlineSec = 360 // covers re-parks until the plan is re-priced (150 blocks ~ 300 s) + one 60 s bound
	}
	if cfg.SVRDeadlineSec == 0 {
		cfg.SVRDeadlineSec = 60
	}
	if cfg.SVRDeadlineSec > cfg.WaitDeadlineSec {
		cfg.SVRDeadlineSec = cfg.WaitDeadlineSec
	}
	if cfg.GasFirst == 0 {
		cfg.GasFirst = 600_000
	}
	if cfg.GasPerExtra == 0 {
		cfg.GasPerExtra = 150_000
	}
	return &M1{cfg: cfg, env: env, quote: q, gas: g, router: r}
}

func (m *M1) Name() string { return Name }

// cand is one opportunity's payload: the hits (one market), their block and the prices of that block.
type cand struct {
	hits  []liq.MorphoHit
	block chain.Header
	env   Env
	watch *Watch // non-nil = a validity tx waiting for the price update (one hit)
}

// plan is the chosen size and sale (Plan.Payload).
type plan struct {
	c         *cand
	liqs      []morpho.Liq // one per hit, at sizeBps
	sale      Sale
	repaid    uint256.Int // total loan units the liquidations repay
	minProfit uint256.Int // loan units: the contract reverts below this
	sizeBps   uint64
	tipWei    uint64 // priority fee per gas (W5.2)
	gasLimit  uint64 // W6.7: this plan's own limit (0 = the flat GasLimit(n))
	// W6.6b: bps[i] = borrower i's own share (nil = sizeBps for all); member[i] = its part of the profit before
	// gas and bid, in cents (its share of the ONE sale by collateral, minus its repay; ESTIMATED split)
	bps    []uint64
	member []int64
}

func amount(x *uint256.Int, dec uint8) float64 { return liq.Float(x) / math.Pow10(int(dec)) }

func cents(usd float64) int64 { return int64(math.Round(usd * 100)) }

// Detect: verified markets, GROSS bonus >= MinGrossUSD; one candidate per market.
func (m *M1) Detect(_ context.Context, ev strategy.Event) []strategy.Opportunity {
	if a, ok := ev.Payload.(*Anticipated); ok && a != nil {
		return m.detectWaiting(ev, a)
	}
	b, ok := ev.Payload.(*Batch)
	if !ok || b == nil {
		return nil
	}
	env := b.Env
	if env == nil {
		env = m.env
	}
	type group struct {
		hits  []liq.MorphoHit
		gross float64
	}
	// H1 (wave night, OBSERVED: 135 NEW hits of one market in one scan): a full batch starts the NEXT candidate
	// of that market. The scanner hands a position over only once (when it becomes unhealthy), so a hit left
	// out here never got a plan.
	type chunk struct {
		id morpho.ID
		g  *group
		n  int // 1 = the market's first candidate
	}
	open := map[morpho.ID]*chunk{}
	var order []*chunk // keep the scanner's order: deterministic output
	for i := range b.Hits {
		h := &b.Hits[i]
		if h.Liq.SeizedAssets.IsZero() || !env.Verified(h.Key.Market, &h.Market) {
			continue
		}
		if m.cooling != nil && m.cooling(PosGroup(h.Key)) { // reverted recently: the rest of the batch goes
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
		c := open[h.Key.Market]
		if c == nil || len(c.g.hits) >= liqtx.MaxBatch {
			n := 1
			if c != nil {
				n = c.n + 1
			}
			c = &chunk{id: h.Key.Market, g: &group{}, n: n}
			open[h.Key.Market] = c
			order = append(order, c)
		}
		c.g.hits, c.g.gross = append(c.g.hits, *h), c.g.gross+gross
	}
	out := make([]strategy.Opportunity, 0, len(order))
	for _, c := range order {
		id, g := c.id, c.g
		key := id.String() + ":" + g.hits[0].Key.User.String()
		if len(g.hits) > 1 {
			key = fmt.Sprintf("%s:batch%d", id.String(), len(g.hits))
			if c.n > 1 { // a 2nd full batch would repeat the key: the Runner handles a key once per event
				key += fmt.Sprintf(":c%d", c.n)
			}
		}
		gs := make([]string, len(g.hits))
		for i := range g.hits {
			gs[i] = PosGroup(g.hits[i].Key)
		}
		out = append(out, strategy.Opportunity{Module: Name, Chain: ev.Chain, Block: b.Block.Number, Key: key,
			EstNetCents: cents(g.gross), Payload: &cand{hits: g.hits, block: b.Block, env: env}, Groups: gs})
	}
	return out
}

// detectWaiting: one candidate per virtual hit, or (WaitBatch) one per group of positions of the same market
// waiting on the same feed round that fire together (X6).
func (m *M1) detectWaiting(ev strategy.Event, a *Anticipated) []strategy.Opportunity {
	env := a.Env
	if env == nil {
		env = m.env
	}
	type item struct {
		h     *liq.MorphoHit
		w     Watch
		gross float64
	}
	var items []item
	for i := range a.Hits {
		h := &a.Hits[i]
		if i >= len(a.Watches) || h.Liq.SeizedAssets.IsZero() || !env.Verified(h.Key.Market, &h.Market) {
			continue
		}
		if m.cooling != nil && m.cooling(PosGroup(h.Key)) {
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
		items = append(items, item{h: h, w: a.Watches[i], gross: gross})
	}
	emit := func(out []strategy.Opportunity, g []item) []strategy.Opportunity {
		w := g[0].w
		c := &cand{block: a.Block, env: env, watch: &w}
		var est float64
		gs := make([]string, 0, len(g))
		for _, it := range g {
			c.hits = append(c.hits, *it.h)
			est += it.gross
			gs = append(gs, PosGroup(it.h.Key))
		}
		h := g[0].h
		return append(out, strategy.Opportunity{Module: Name, Chain: ev.Chain, Block: a.Block.Number,
			Key: WaitKey(h.Key, &w), EstNetCents: cents(est), Payload: c, Groups: gs})
	}
	var out []strategy.Opportunity
	// W6.6 step 3: an SVR round's leftovers always share ONE tx per market (1 lane = 1 batch); its order is the
	// planner's (the auction tx takes the biggest, cmd/liqbot svrRank), so the first is the likeliest left
	svr := len(items) > 0 && items[0].w.SVRRound != 0
	if !m.cfg.WaitBatch && !svr {
		for _, it := range items {
			out = emit(out, []item{it})
		}
		return out
	}
	step := float64(m.cfg.WaitBatchStepBps)
	if step == 0 {
		step = 50
	}
	step /= 1e4
	type gkey struct {
		market morpho.ID
		agg    string
		round  uint32
		svr    uint32
	}
	groups := map[gkey][]item{}
	var order []gkey
	for _, it := range items {
		k := gkey{it.h.Key.Market, it.w.Aggregator, it.w.NextRound, it.w.SVRRound}
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], it)
	}
	for _, k := range order {
		g := groups[k]
		sort.SliceStable(g, func(i, j int) bool { return g[i].w.ChainGap < g[j].w.ChainGap }) // closest (highest X) first
		for i := 0; i < len(g); {
			j, limit := i+1, max(g[i].w.ChainGap, step)
			for j < len(g) && g[j].w.ChainGap <= limit && j-i < liqtx.MaxBatch {
				j++
			}
			out = emit(out, g[i:j])
			i = j
		}
	}
	return out
}

// WaitKey is a waiting plan's decision key: "v:<market>:<user>:r<next round>", or ":s<round>" for an SVR
// leftover plan (W6.6: waits for that round's secondary write).
func WaitKey(k morpho.PosKey, w *Watch) string {
	if w.SVRRound != 0 {
		return fmt.Sprintf("v:%s:%s:s%d", k.Market.String(), k.User.String(), w.SVRRound)
	}
	return fmt.Sprintf("v:%s:%s:r%d", k.Market.String(), k.User.String(), w.NextRound)
}

// firstOnly (X6): the guaranteed minProfit of a waiting batch = the FIRST borrower's sale on the batch's route
// minus its repay and the slippage buffer (loan units). ok=false: no RouteQuoter, no profit, or it cannot pay gas.
func (m *M1) firstOnly(ctx context.Context, c *cand, l *morpho.Liq, route dexquote.Route, gasLoan *uint256.Int) (uint256.Int, bool) {
	var zero uint256.Int
	rq, ok := m.quote.(RouteQuoter)
	if !ok {
		return zero, false
	}
	outs, err := rq.SellOn(ctx, route, []*uint256.Int{&l.SeizedAssets}, c.block.Hash)
	if err == nil && len(outs) == 1 && c.watch != nil {
		outs[0] = c.watch.atFire(outs[0], &l.SeizedAssets, &c.hits[0].Price)
	}
	if err != nil || len(outs) != 1 || outs[0] == nil || !outs[0].Gt(&l.RepaidAssets) {
		return zero, false
	}
	profit := new(uint256.Int).Sub(outs[0], &l.RepaidAssets)
	slip := new(uint256.Int).Div(new(uint256.Int).Mul(outs[0], uint256.NewInt(m.cfg.SlipBps)), uint256.NewInt(10_000))
	if !profit.Gt(slip) {
		return zero, false
	}
	minP := new(uint256.Int).Sub(profit, slip)
	if minP.Lt(gasLoan) {
		return zero, false
	}
	return *minP, true
}

// atTrigger (AUDIT A4-2): what a sale quoted NOW brings when the waiting tx fires. The tx fires only after the
// oracle price fell by `gap` (Watch.ChainGap), and the DEX price falls with it, so the quote is cut by the
// same share (bps rounded up; ASSUMED: the DEX follows the oracle 1:1 - a DEX that already fell is cut twice,
// which only lowers NET and minProfit, never causes a revert). Without the cut every plan with a gap above
// SlipBps reverted LowProfit when it fired (whole gas paid). gap <= 0: unchanged. A new value: the quote stays.
func atTrigger(out *uint256.Int, gap float64) *uint256.Int {
	if out == nil || !(gap > 0) {
		return out
	}
	bps := uint64(10_000)
	if gap < 1 {
		bps = uint64(math.Ceil(gap * 1e4))
	}
	v := new(uint256.Int).Mul(out, uint256.NewInt(10_000-bps))
	return v.Div(v, uint256.NewInt(10_000))
}

// atFire: what a sale of `seized` quoted NOW brings when the waiting tx fires. Event feeds: cut by the gap
// still to go (atTrigger). SVR leftovers (W6.6): round r's answer IS today's market price (Chainlink's nodes
// observed it before the transmit; only the secondary proxy hides it), so the A4-2 cut would count the move
// twice; instead the sale is capped at the oracle value at round r, seized x price_r / 1e36 (EXACT, floored):
// a DEX still above it (lagging) is assumed to fall to it by the fire (ASSUMED), one below keeps its quote.
// Never above today's quote.
func (w *Watch) atFire(out, seized, price *uint256.Int) *uint256.Int {
	if w.SVRRound == 0 {
		return atTrigger(out, w.ChainGap)
	}
	if out == nil {
		return nil
	}
	var v uint256.Int
	if _, over := v.MulDivOverflow(seized, price, oracleScale); over || !v.Lt(out) {
		return out
	}
	return &v
}

var oracleScale = new(uint256.Int).Exp(uint256.NewInt(10), uint256.NewInt(36)) // Morpho ORACLE_PRICE_SCALE

// alone: the same opportunity with only its first borrower (the batch fallback).
func alone(o strategy.Opportunity) strategy.Opportunity { return firstN(o, 1) }

// firstN: the same opportunity with only its first n borrowers (the planner's order).
func firstN(o strategy.Opportunity, n int) strategy.Opportunity {
	c := *o.Payload.(*cand)
	if n < len(c.hits) {
		c.hits = c.hits[:n]
	}
	o.Payload = &c
	if len(o.Groups) > n {
		o.Groups = o.Groups[:n]
	}
	return o
}

// svrBatch: an SVR round's leftovers of one market in one tx (W6.6 step 3).
func (c *cand) svrBatch() bool { return c.watch != nil && c.watch.SVRRound != 0 && len(c.hits) > 1 }

// waitRule: the bid rule of a waiting plan (BidWaiting, else Bid).
func (m *M1) waitRule() bid.Rule {
	if m.cfg.BidWaiting != (bid.Rule{}) {
		return m.cfg.BidWaiting
	}
	return m.cfg.Bid
}

// fitGas (W6.6b flag 1): the most borrowers whose gas + tip can stay under MaxTxGasCents at all, priced with the
// LEAST such a tx costs: gas without the swap, tip at the bid floor (no quotes, no RPC beyond the gas price).
// The exact check (real swap gas, real tip) runs after the quote; this only saves quote passes.
func (m *M1) fitGas(ctx context.Context, c *cand) int {
	n := len(c.hits)
	if m.cfg.MaxTxGasCents <= 0 {
		return n
	}
	floor := m.waitRule().FloorWei
	for ; n > 1; n-- {
		units := m.gas.Used(n)
		wei, err := m.gas.CostWei(ctx, c.block, n)
		if m.cfg.GasBase > 0 {
			units = m.cfg.GasBase + m.cfg.GasPerExtra*uint64(n-1)
			if gf, ok := m.gas.(GasFor); ok {
				wei, err = gf.CostWeiFor(ctx, c.block, n, units)
			}
		}
		if err != nil {
			return n // the gas price is not readable here: Simulate reports it
		}
		usd := (liq.Float(wei) + float64(units)*float64(floor)) / 1e18 * c.env.NativeUSD()
		if cents(usd) <= m.cfg.MaxTxGasCents {
			break
		}
	}
	return n
}

var (
	ErrNoRoute  = errors.New("no DEX route sells the collateral")
	ErrNoMargin = errors.New("no size is profitable after gas and the slippage buffer")
	// ErrLoanNotApproved: the OWNER must run approveSpender(loanToken, MORPHO, max) once (docs/W6_DAY1.md step 4)
	ErrLoanNotApproved = errors.New("loan token not approved for Morpho on the Liquidator")
	// ErrLoanUnread: the allowance read failed (RPC). Not a verdict about the market: retried
	ErrLoanUnread = errors.New("loan approval not readable")
)

// Simulate prices every size exactly (the same share of each borrower's max), sells the total collateral
// once at the block's quotes, and keeps the best NET.
func (m *M1) Simulate(ctx context.Context, o strategy.Opportunity) (strategy.Plan, error) {
	c, ok := o.Payload.(*cand)
	if !ok || len(c.hits) == 0 {
		return strategy.Plan{}, fmt.Errorf("payload is %T, not an M1 candidate", o.Payload)
	}
	mk := &c.hits[0].Market
	loanUSD, loanDec, ok := c.env.Token(mk.Params.LoanToken)
	if !ok || loanUSD <= 0 {
		return strategy.Plan{}, errors.New("loan token has no USD price")
	}
	if m.cfg.LoanOK != nil {
		switch ok, err := m.cfg.LoanOK(ctx, mk.Params.LoanToken); {
		case err != nil:
			return strategy.Plan{}, fmt.Errorf("%w (%x): %w", ErrLoanUnread, mk.Params.LoanToken, err)
		case !ok:
			return strategy.Plan{}, fmt.Errorf("%w: %x", ErrLoanNotApproved, mk.Params.LoanToken)
		}
	}
	fit := m.cfg.SVRBatchAll && c.svrBatch() // W6.6b flag 1: the batch is fitted to the tx gas cap
	if fit {
		if n := m.fitGas(ctx, c); n < len(c.hits) {
			return m.Simulate(ctx, firstN(o, n))
		}
	}
	// smaller: the batch fallback. Step 3 = the first borrower alone; fitted = one borrower less (the pre-trim
	// leaves few, so few quote passes)
	smaller := func() (strategy.Plan, error) {
		if fit && len(c.hits) > 2 {
			return m.Simulate(ctx, firstN(o, len(c.hits)-1))
		}
		return m.Simulate(ctx, alone(o))
	}
	type size struct {
		bps            uint64
		each           []uint64 // W6.6b flag 2: borrower i's own share (nil = bps for all)
		liqs           []morpho.Liq
		seized, repaid uint256.Int
		biggest        int64 // cents: the largest single repay
	}
	var sizes []size
	usdCents := func(r *uint256.Int) int64 { return cents(amount(r, loanDec) * loanUSD) } // = Plan.SizeCents
	capC := m.cfg.MaxSizeCents
	// W6.6b flag 2: the size cap is per borrower inside an SVR batch. capBps[i] = the largest share of borrower
	// i's max liquidation whose repay stays under the cap (floored: never above it)
	var capBps []uint64
	if m.cfg.SVRSizePerBorrower && c.svrBatch() && capC > 0 {
		capBps = make([]uint64, len(c.hits))
		for i := range c.hits {
			capBps[i] = 10000
			if full := usdCents(&c.hits[i].Liq.RepaidAssets); full > capC {
				capBps[i] = uint64(capC * 10000 / full)
			}
		}
	}
	grid := Sizes
	for gi := 0; gi < len(grid); gi++ {
		b := grid[gi]
		sz := size{bps: b}
		for i := range c.hits {
			h := &c.hits[i]
			bi := b
			if capBps != nil {
				bi = min(b, capBps[i])
				sz.each = append(sz.each, bi)
			}
			l, err := morpho.LiqPart(&h.Pos, &h.Market, &h.Price, &h.Liq, bi)
			if err != nil || l.SeizedAssets.IsZero() {
				sz.liqs = nil
				break // every borrower at the same share, or this size is skipped
			}
			sz.liqs = append(sz.liqs, l)
			sz.seized.Add(&sz.seized, &l.SeizedAssets)
			sz.repaid.Add(&sz.repaid, &l.RepaidAssets)
			sz.biggest = max(sz.biggest, usdCents(&l.RepaidAssets))
		}
		if len(sz.liqs) != len(c.hits) {
			continue
		}
		if capBps != nil {
			if sz.biggest > capC || (len(sizes) > 0 && sizes[len(sizes)-1].seized.Eq(&sz.seized)) {
				continue // above the cap (never, by construction) or the same amounts as the size before (all capped)
			}
			sizes = append(sizes, sz)
			continue
		}
		if capC > 0 && b == 10000 { // the largest share under the cap, once (floored: never above it)
			if full := usdCents(&sz.repaid); full > capC {
				if cb := uint64(capC * 10000 / full); cb > 0 && cb < 10000 && !slices.Contains(grid, cb) {
					grid = append(slices.Clone(grid), cb)
				}
			}
		}
		if capC > 0 && usdCents(&sz.repaid) > capC {
			continue // the Runner would refuse it
		}
		sizes = append(sizes, sz)
	}
	if len(sizes) == 0 {
		return strategy.Plan{}, errors.New("no size can be liquidated")
	}
	amounts := make([]*uint256.Int, len(sizes))
	for i := range sizes {
		amounts[i] = &sizes[i].seized
	}
	sales, err := m.quote.Sell(ctx, mk.Params.CollateralToken, mk.Params.LoanToken, amounts, c.block.Hash)
	if err != nil {
		return strategy.Plan{}, fmt.Errorf("quote: %w", err)
	}
	if c.watch != nil { // AUDIT A4-2: the sale happens AFTER the price fell to the trigger
		for i := range sales {
			if i < len(sizes) {
				sales[i].Out = c.watch.atFire(sales[i].Out, &sizes[i].seized, &c.hits[0].Price)
			}
		}
	}
	n := len(c.hits)
	flatWei, err := m.gas.CostWei(ctx, c.block, n)
	if err != nil {
		return strategy.Plan{}, fmt.Errorf("gas: %w", err)
	}
	// W6.7: each size is priced at its OWN gas (base + its swap estimate); flat when unknown or off
	gasOf := func(i int) (units uint64, usd float64, err error) {
		units, wei := m.gas.Used(n), flatWei
		if g := m.planGas(n, sales[i].SwapGas); g != units {
			gf, ok := m.gas.(GasFor)
			if !ok {
				return units, liq.Float(wei) / 1e18 * c.env.NativeUSD(), nil
			}
			if wei, err = gf.CostWeiFor(ctx, c.block, n, g); err != nil {
				return 0, 0, fmt.Errorf("gas: %w", err)
			}
			units = g
		}
		usd = liq.Float(wei) / 1e18 * c.env.NativeUSD()
		if math.IsNaN(usd) || usd < 0 {
			return 0, 0, errors.New("gas token has no USD price")
		}
		return units, usd, nil
	}
	best, bestNet := -1, int64(math.MinInt64)
	var bestMin uint256.Int
	var bestUnits uint64
	var gasUSD float64
	var gasLoan *uint256.Int
	quoted := false
	for i := range sizes {
		if i >= len(sales) || sales[i].Out == nil {
			continue
		}
		quoted = true
		units, gUSD, err := gasOf(i)
		if err != nil {
			return strategy.Plan{}, err
		}
		gLoan := loanUnitsUp(gUSD, loanUSD, loanDec) // gas in loan units (rounded up): a landed tx must pay for itself
		out, repaid := sales[i].Out, &sizes[i].repaid
		if !out.Gt(repaid) {
			continue
		}
		profit := new(uint256.Int).Sub(out, repaid) // loan units, EXACT at the quote
		slip := new(uint256.Int).Div(new(uint256.Int).Mul(out, uint256.NewInt(m.cfg.SlipBps)), uint256.NewInt(10_000))
		if !profit.Gt(slip) {
			continue
		}
		minP := new(uint256.Int).Sub(profit, slip)
		if minP.Lt(gLoan) {
			continue // after the buffer it would not even pay its gas
		}
		net := cents(amount(profit, loanDec)*loanUSD - gUSD)
		if net > bestNet {
			best, bestNet, bestMin = i, net, *minP
			bestUnits, gasUSD, gasLoan = units, gUSD, gLoan
		}
	}
	if !quoted {
		return strategy.Plan{}, ErrNoRoute
	}
	if best < 0 {
		return strategy.Plan{}, ErrNoMargin
	}
	batch := c.watch != nil && len(c.hits) > 1 // X6: a waiting batch guarantees only its first borrower
	if batch {
		minFirst, ok := m.firstOnly(ctx, c, &sizes[best].liqs[0], sales[best].Route, gasLoan)
		if !ok {
			return smaller()
		}
		bestMin = minFirst
	}
	gasCents := cents(gasUSD)
	var tip uint64
	rule := m.cfg.Bid
	if c.watch != nil && m.cfg.BidWaiting != (bid.Rule{}) {
		rule = m.cfg.BidWaiting
	}
	if c.watch != nil && len(m.cfg.BidLevels) > 1 && rule != (bid.Rule{}) {
		rule.ShareBps = m.cfg.BidLevels[ArmOf(c.hits[0].Key.User, len(m.cfg.BidLevels))]
	}
	if rule != (bid.Rule{}) {
		t, cost, ok := rule.Tip(bestNet, bestUnits, c.env.NativeUSD())
		if !ok {
			return strategy.Plan{}, ErrNoMargin
		}
		tip, bestNet, gasCents = t, bestNet-cost, gasCents+cost
		// the contract must also refuse a fill that would not pay gas + bid (loan units, rounded up)
		floor := loanUnitsUp(float64(gasCents)/100, loanUSD, loanDec)
		if bestMin.Lt(floor) {
			if batch { // raising minProfit above the first's guarantee could make a partial fire revert
				return smaller()
			}
			bestMin = *floor
		}
	}
	if fit && m.cfg.MaxTxGasCents > 0 && gasCents > m.cfg.MaxTxGasCents {
		return smaller() // the Runner's tx gas cap: one borrower less (down to the first alone), the bid unchanged
	}
	sz := &sizes[best]
	// each borrower's part of the profit before gas and bid: its share of the one sale (by collateral) - its repay
	member := make([]int64, len(sz.liqs))
	for i := range sz.liqs {
		var part uint256.Int
		if _, over := part.MulDivOverflow(sales[best].Out, &sz.liqs[i].SeizedAssets, &sz.seized); over {
			member = nil
			break
		}
		member[i] = cents((amount(&part, loanDec) - amount(&sz.liqs[i].RepaidAssets, loanDec)) * loanUSD)
	}
	var biggest int64
	if sz.each != nil {
		biggest = sz.biggest
	}
	var limit uint64
	if bestUnits != m.gas.Used(n) { // W6.7: its own gas -> its own limit (1.5x headroom, like GasLimit)
		limit = bestUnits + bestUnits/2
	}
	return strategy.Plan{Opp: o, NetCents: bestNet, GasCostCents: gasCents, TipCents: gasCents - cents(gasUSD), Waiting: c.watch != nil,
		GasUnits:  bestUnits,
		SizeCents: cents(amount(&sz.repaid, loanDec) * loanUSD), MaxBorrowerCents: biggest,
		Payload: &plan{c: c, liqs: sz.liqs, sale: sales[best], repaid: sz.repaid, minProfit: bestMin,
			sizeBps: sz.bps, tipWei: tip, gasLimit: limit, bps: sz.each, member: member}}, nil
}

// bpsOf: borrower i's share of its max liquidation (W6.6b flag 2: its own; else the plan's).
func (pl *plan) bpsOf(i int) uint64 {
	if i < len(pl.bps) {
		return pl.bps[i]
	}
	return pl.sizeBps
}

// args is Morpho's "exactly one of seizedAssets / repaidShares": a full repay-all passes repaidShares
// (no rounding past the debt), every other size passes seizedAssets.
func args(l *morpho.Liq, bps uint64) (seized, shares *uint256.Int) {
	if bps == 10000 && !l.BySeize {
		return &uint256.Int{}, &l.RepaidShares
	}
	return &l.SeizedAssets, &uint256.Int{}
}

// Build encodes liquidateMorpho (1 borrower) or liquidateMorphoBatch (2+, flash = repays + FlashBufBps + 1).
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
	deadline := pl.c.block.Timestamp + m.cfg.DeadlineSec
	var until uint64 // W6.6b flag 3: the end of an SVR plan's lane window (0 = none)
	if pl.c.watch != nil {
		deadline = pl.c.block.Timestamp + m.cfg.WaitDeadlineSec
		if w := pl.c.watch; w.SVRRound != 0 {
			deadline = pl.c.block.Timestamp + m.cfg.SVRDeadlineSec
			if m.cfg.SVRShareSec > 0 && w.SVRRoundTs > 0 {
				until = w.SVRRoundTs + m.cfg.SVRShareSec
				if until <= pl.c.block.Timestamp+svrShareSpareSec {
					return strategy.Tx{}, fmt.Errorf("SVR window over: round at %d + %d s, block time %d", w.SVRRoundTs, m.cfg.SVRShareSec, pl.c.block.Timestamp)
				}
				deadline = min(deadline, until) // never later than the old deadline
				until = deadline
			}
		}
	}
	mp := &pl.c.hits[0].Market.Params
	if len(pl.liqs) == 1 {
		seized, shares := args(&pl.liqs[0], pl.bpsOf(0))
		m.buf = liqtx.AppendLiquidateMorpho(m.buf[:0], mp, pl.c.hits[0].Key.User, seized, shares, &pl.minProfit, deadline, route)
	} else {
		bl := make([]liqtx.BatchLiq, len(pl.liqs))
		for i := range pl.liqs {
			seized, shares := args(&pl.liqs[i], pl.bpsOf(i))
			bl[i] = liqtx.BatchLiq{Borrower: pl.c.hits[i].Key.User, Seized: *seized, RepaidShares: *shares}
		}
		m.buf = liqtx.AppendLiquidateMorphoBatch(m.buf[:0], mp, bl, FlashAssets(&pl.repaid, m.cfg.FlashBufBps),
			&pl.minProfit, deadline, route)
	}
	data := append([]byte(nil), m.buf...) // the Tx outlives the next Build
	limit := pl.gasLimit
	if limit == 0 {
		limit = m.GasLimit(len(pl.liqs))
	}
	tx := strategy.Tx{To: m.cfg.Liquidator, Data: data, GasLimit: limit, MaxPriorityWei: pl.tipWei, Deadline: deadline, Plan: p}
	if w := pl.c.watch; w != nil {
		prio := m.lanePriority(p.NetCents, w)
		if m.cfg.WinP != nil {
			if pw, ok := m.cfg.WinP(float64(p.Opp.EstNetCents)/100, pl.tipWei); ok && pw >= 0 && pw <= 1 {
				prio = int64(float64(prio) * pw)
			}
		}
		c := &validity.Cond{Key: p.Opp.Key, Head: pl.c.block, Preds: w.preds(&pl.c.hits[0]), Priority: prio}
		if w.SVRRound == 0 {
			// an event-feed plan: the lane key is the POSITION, not the round (review 2026-11-14): the scanner hands a
			// position again on every new round (Opp.Key ...:r<N>), and a parked tx now rolls to the next round by
			// itself, so a key with the round let one position take two lanes on the same round. Opp.Key keeps the
			// round (logs, races.csv, the journal)
			c.Key = "v:" + PosGroup(pl.c.hits[0].Key)
			// 2026-11-13: lets the sender move this same tx to the next round when round NextRound passes uncrossed
			c.Round = &validity.Round{Aggregator: w.Aggregator, Base: w.TxSlotBase, R: w.NextRound}
		}
		// an SVR leftover plan (W6.6) keeps its round in the key and never rolls: it waits for the write of exactly
		// round SVRRound (its price), and two rounds of one position cannot both fire (the position word pins it)
		c.Until, c.Share = until, until > 0
		tx.Cond = c
	}
	return tx, nil
}

// svrShareSpareSec: an SVR window with less than this left is not worth a park (send + promotion need time).
const svrShareSpareSec = 2

// planGas (W6.7): GasBase + the swap's quoter estimate + GasPerExtra per extra borrower; the flat Used(n) when
// GasBase is off or the swap has no estimate.
func (m *M1) planGas(n int, swapGas uint64) uint64 {
	if m.cfg.GasBase == 0 || swapGas == 0 {
		return m.gas.Used(n)
	}
	return m.cfg.GasBase + swapGas + m.cfg.GasPerExtra*uint64(max(n-1, 0))
}

// GasLimit for a tx with n liquidations (1.5x headroom).
func (m *M1) GasLimit(n int) uint64 {
	if n < 1 {
		n = 1
	}
	g := m.cfg.GasFirst + m.cfg.GasPerExtra*uint64(n-1)
	return g + g/2
}

// FlashAssets = repaid + repaid x bufBps / 10000 + 1 (covers a unit of rounding per liquidation as
// Morpho re-accrues between them; unused flash comes back to Morpho, not lost).
func FlashAssets(repaid *uint256.Int, bufBps uint64) *uint256.Int {
	f := new(uint256.Int).Mul(repaid, uint256.NewInt(bufBps))
	f.Div(f, uint256.NewInt(10_000))
	f.Add(f, repaid)
	return f.Add(f, uint256.NewInt(1))
}

// loanUnitsUp (AUDIT A2-1): usd in loan-token units, rounded UP, as a uint256. Never through uint64: an
// 18-decimal $1 token passes 2^64 at $18.45, and a float above it converts to 9.2e18 (amd64), so the
// minProfit floor fell BELOW gas + tip and a losing fill could land. No usable price -> the max (a floor
// nothing reaches: the plan is refused), never 0.
func loanUnitsUp(usd, loanUSD float64, dec uint8) *uint256.Int {
	x := usd / loanUSD
	if !(loanUSD > 0) || !(x >= 0) || math.IsInf(x, 0) {
		return new(uint256.Int).SetAllOne()
	}
	f := new(big.Float).SetPrec(320).SetFloat64(x)
	f.Mul(f, new(big.Float).SetPrec(320).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(dec)), nil)))
	i, acc := f.Int(nil)
	if acc == big.Below {
		i.Add(i, big.NewInt(1))
	}
	out, overflow := uint256.FromBig(i)
	if overflow {
		return new(uint256.Int).SetAllOne()
	}
	return out
}
