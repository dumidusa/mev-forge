package liquidation

// W6.6b (results/65): the SVR leftover experiments, each behind its own flag, OFF by default.
//
// Fixture (m1_test.go hit, anticipate_test.go waiting): every borrower owes 18,000 USDC against 10 WETH, the SVR
// round answers $2,090, LIF = 1 / (1 - 0.3 x 0.14) = 1.043841. A DEX at $2,090 sells the seized WETH for
// repaid x LIF, so the profit of a repay R is R x 0.043841. ETH (gas token) = $2,000.

import (
	"context"
	"strings"
	"testing"

	"github.com/dumidu/mev-sim/internal/bid"
	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/dexquote"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/dumidu/mev-sim/internal/strategy"
	"github.com/dumidu/mev-sim/internal/validity"
	"github.com/holiman/uint256"
)

// svrEvent: n leftovers of one market on SVR round 2242 (users 0xa0, 0xa1, ... in the planner's order).
func svrEvent(t *testing.T, n int, roundTs uint64) *Anticipated {
	t.Helper()
	o, h, _ := waiting(t)
	tr := validity.Trigger{Feed: 0, Answer: *uint256.NewInt(209_000_000_000), Below: true}
	ev := &Anticipated{Block: chain.Header{Number: 500, Timestamp: 1_000, BaseFee: 5_000_000, Hash: "0xb"}}
	for i := 0; i < n; i++ {
		k := h.Key
		k.User = morpho.Addr{byte(0xa0 + i)}
		v, err := VirtualHit(o, tr, k, &h.Pos, &h.Market)
		if err != nil {
			t.Fatal(err)
		}
		ev.Hits = append(ev.Hits, v)
		ev.Watches = append(ev.Watches, Watch{Aggregator: "0xagg", Morpho: "0xmorpho", Trigger: tr, NextRound: 2242, SVRRound: 2242,
			SVRRoundTs: roundTs, ChainGap: 0.05})
	}
	return ev
}

// countQuoter counts the quote passes (each one is an RPC round trip live).
type countQuoter struct {
	rquoter
	sells *int
}

func (q countQuoter) Sell(ctx context.Context, c, l morpho.Addr, a []*uint256.Int, h string) ([]Sale, error) {
	*q.sells++
	return q.rquoter.Sell(ctx, c, l, a, h)
}

func (q countQuoter) SellOn(ctx context.Context, r dexquote.Route, a []*uint256.Int, h string) ([]*uint256.Int, error) {
	return q.rquoter.SellOn(ctx, r, a, h)
}

func svrPlan(t *testing.T, cfg Config, ev *Anticipated, q Quoter) (strategy.Plan, *M1) {
	t.Helper()
	cfg.MinGrossUSD, cfg.Liquidator, cfg.GasBase, cfg.GasPerExtra = 1, morpho.Addr{0x77}, 175_000, 150_000
	m := New(cfg, env{}, q, gasFor{gas{wei: 1e14}}, router{})
	ops := m.Detect(context.Background(), strategy.Event{Payload: ev})
	if len(ops) != 1 {
		t.Fatalf("one batch for the round, got %d ops", len(ops))
	}
	p, err := m.Simulate(context.Background(), ops[0])
	if err != nil {
		t.Fatal(err)
	}
	return p, m
}

// Flag 2: the $2,000 size cap applies to EACH borrower of an SVR batch.
//
//	OFF  3 borrowers share one $2,000: 370 bps of 18,000 = 666 USDC each, total 1,998 (the cap share, floored)
//	ON   each borrower 1,111 bps = 1,999.80 USDC, total 5,999.40; profit 3 x 1,999.80 x 0.043841 = $263.02,
//	     gas 621,413 x 1 gwei x $2,000 = $1.24 -> NET $261.78
func TestSVRSizeCapPerBorrower(t *testing.T) {
	q := rquoter{quoter{px: 2090, swapGas: 146_413}}
	off, _ := svrPlan(t, Config{MaxSizeCents: 200_000}, svrEvent(t, 3, 0), q)
	if n := len(off.Payload.(*plan).liqs); n != 3 || off.SizeCents > 200_000 || off.SizeCents < 199_000 || off.MaxBorrowerCents != 0 {
		t.Fatalf("OFF: %d liqs, total size %d cents (hand 199,800), per-borrower mark %d", n, off.SizeCents, off.MaxBorrowerCents)
	}
	on, m := svrPlan(t, Config{MaxSizeCents: 200_000, SVRSizePerBorrower: true}, svrEvent(t, 3, 0), q)
	pl := on.Payload.(*plan)
	if len(pl.liqs) != 3 || on.SizeCents != 599_940 || on.MaxBorrowerCents != 199_980 {
		t.Fatalf("ON: %d liqs, total %d cents (hand 599,940), biggest borrower %d (hand 199,980)", len(pl.liqs), on.SizeCents, on.MaxBorrowerCents)
	}
	if on.NetCents < 26_150 || on.NetCents > 26_200 {
		t.Fatalf("NET %d cents, hand $261.78", on.NetCents)
	}
	// the profit split the backtest uses: 3 equal borrowers, each ~ $87.67 before gas
	ms := Members(on)
	if len(ms) != 3 || ms[0].Key.User != (morpho.Addr{0xa0}) || ms[0].ProfitCents < 8_750 || ms[0].ProfitCents > 8_780 || ms[2].ProfitCents != ms[0].ProfitCents {
		t.Fatalf("members %+v, hand 8,767 cents each", ms)
	}
	// each borrower is a PARTIAL liquidation by seized collateral (never the repay-all path at a capped share)
	tx, err := m.Build(context.Background(), on)
	if err != nil || len(tx.Data) == 0 {
		t.Fatalf("build: %v", err)
	}
	// a borrower smaller than the cap keeps its own full size while a big one is capped
	ev := svrEvent(t, 2, 0)
	small := ev.Hits[1]
	small.Pos.BorrowShares, small.Pos.Collateral = u("900000000000000"), u("500000000000000000") // 900 USDC against 0.5 WETH
	small.Market = ev.Hits[0].Market
	o, _, _ := waiting(t)
	v, err := VirtualHit(o, ev.Watches[1].Trigger, small.Key, &small.Pos, &small.Market)
	if err != nil {
		t.Fatal(err)
	}
	ev.Hits[1] = v
	mix, _ := svrPlan(t, Config{MaxSizeCents: 200_000, SVRSizePerBorrower: true}, ev, q)
	if mix.MaxBorrowerCents != 199_980 || mix.SizeCents != 199_980+90_000 {
		t.Fatalf("mixed batch: biggest %d, total %d cents (hand 199,980 + 90,000)", mix.MaxBorrowerCents, mix.SizeCents)
	}
	if bps := mix.Payload.(*plan).bps; len(bps) != 2 || bps[0] != 1111 || bps[1] != 10000 {
		t.Fatalf("shares %v, hand [1111 10000]", bps)
	}
	// a single SVR plan and a normal waiting batch are untouched by the flag
	one, _ := svrPlan(t, Config{MaxSizeCents: 200_000, SVRSizePerBorrower: true}, svrEvent(t, 1, 0), q)
	if one.MaxBorrowerCents != 0 || one.SizeCents != 199_980 {
		t.Fatalf("single: %d / %d", one.MaxBorrowerCents, one.SizeCents)
	}
}

// Flag 1: the batch is fitted to max_tx_gas_usd instead of being refused by the Runner.
// Waiting bid 40 % of NET, floor 15.5, cap 23 gwei. Per-borrower size on (else a batch earns nothing extra).
//
//	5 leftovers, cap $25:  n  gas units   gas $   tip at 23 gwei   total
//	                       3  621,413     1.24    28.58            29.83  > 25
//	                       2  471,413     0.94    21.69            22.63  <= 25  -> 2 borrowers, the planner's first two
//	pre-trim at the floor tip (no quotes): n = 4 needs 475,000 x 15.5 gwei x $2,000 = $14.7 + ... -> fits, 5 fits too
//	(625k + 150k: 775,000 x 15.501 gwei = $24.03), so the quotes start at 5 and stop at 2: at most 4 passes.
func TestSVRBatchFitsTheTxGasCap(t *testing.T) {
	rule := bid.Rule{ShareBps: 4000, FloorWei: 15_500_000_000, CapWei: 23_000_000_000}
	base := Config{MaxSizeCents: 200_000, SVRSizePerBorrower: true, BidWaiting: rule, Bid: rule, MaxTxGasCents: 2_500}
	q := rquoter{quoter{px: 2090, swapGas: 146_413}}
	off, _ := svrPlan(t, base, svrEvent(t, 5, 0), q)
	if off.GasCostCents <= 2_500 || len(off.Payload.(*plan).liqs) != 5 {
		t.Fatalf("OFF (step 3): the 5-batch goes out as it is and the Runner refuses it: gas+tip %d cents, %d liqs",
			off.GasCostCents, len(off.Payload.(*plan).liqs))
	}
	cfg := base
	cfg.SVRBatchAll = true
	sells := 0
	on, _ := svrPlan(t, cfg, svrEvent(t, 5, 0), countQuoter{q, &sells})
	pl := on.Payload.(*plan)
	if len(pl.liqs) != 2 || on.GasCostCents > 2_500 || on.GasCostCents < 2_200 || on.GasUnits != 471_413 {
		t.Fatalf("ON: %d liqs, gas+tip %d cents (hand 2,263), units %d (hand 471,413)", len(pl.liqs), on.GasCostCents, on.GasUnits)
	}
	if pl.c.hits[0].Key.User != (morpho.Addr{0xa0}) || pl.c.hits[1].Key.User != (morpho.Addr{0xa1}) || len(on.Opp.Groups) != 2 {
		t.Fatalf("the fitted batch = the planner's first two, groups %v", on.Opp.Groups)
	}
	if pl.tipWei != 23_000_000_000 {
		t.Fatalf("tip %d: the bid rule is unchanged (cap 23 gwei)", pl.tipWei)
	}
	if sells > 4 {
		t.Fatalf("%d quote passes: bounded (pre-trim by gas, then one borrower less per pass)", sells)
	}
	// hand NET: 2 x $87.67 - $0.94 gas - $21.69 tip = $152.71
	if on.NetCents < 15_200 || on.NetCents > 15_320 {
		t.Fatalf("NET %d cents, hand $152.71", on.NetCents)
	}
	// 40 borrowers of a round: never more than the contract's MAX_BATCH, and the gas pre-trim cuts before any quote
	sells = 0
	big, _ := svrPlan(t, cfg, svrEvent(t, 32, 0), countQuoter{q, &sells})
	if len(big.Payload.(*plan).liqs) != 2 || sells > 5 {
		t.Fatalf("32 leftovers: %d liqs after %d quote passes", len(big.Payload.(*plan).liqs), sells)
	}
	// no cap known (0): the flag changes nothing
	cfg.MaxTxGasCents = 0
	free, _ := svrPlan(t, cfg, svrEvent(t, 5, 0), q)
	if len(free.Payload.(*plan).liqs) != 5 {
		t.Fatalf("no cap: %d liqs", len(free.Payload.(*plan).liqs))
	}
}

// Flag 3: an SVR plan lives from its primary round until round time + cutoff (30 s): contract deadline and
// Cond.Until = that second, Cond.Share = it may borrow a lane. Off = block time + 60 s, no Until.
func TestSVRLaneShareWindow(t *testing.T) {
	q := rquoter{quoter{px: 2090, swapGas: 146_413}}
	off, m := svrPlan(t, Config{}, svrEvent(t, 1, 996), q)
	tx, err := m.Build(context.Background(), off)
	if err != nil {
		t.Fatal(err)
	}
	if c := tx.Cond.(*validity.Cond); tx.Deadline != 1_060 || c.Until != 0 || c.Share {
		t.Fatalf("OFF: deadline %d until %d share %v", tx.Deadline, c.Until, c.Share)
	}
	on, m := svrPlan(t, Config{SVRShareSec: 30}, svrEvent(t, 1, 996), q)
	if tx, err = m.Build(context.Background(), on); err != nil {
		t.Fatal(err)
	}
	if c := tx.Cond.(*validity.Cond); tx.Deadline != 1_026 || c.Until != 1_026 || !c.Share {
		t.Fatalf("ON: deadline %d until %d share %v, hand 996 + 30", tx.Deadline, c.Until, c.Share)
	}
	// the round is older than the window (seen late): nothing is built, the lane stays with the normal plans
	late, m := svrPlan(t, Config{SVRShareSec: 30}, svrEvent(t, 1, 969), q)
	if _, err = m.Build(context.Background(), late); err == nil || !strings.Contains(err.Error(), "window") {
		t.Fatalf("a round 31 s old must not be built: %v", err)
	}
	// no round time known (0): the old deadline, never a guess
	unk, m := svrPlan(t, Config{SVRShareSec: 30}, svrEvent(t, 1, 0), q)
	if tx, err = m.Build(context.Background(), unk); err != nil || tx.Deadline != 1_060 || tx.Cond.(*validity.Cond).Share {
		t.Fatalf("no round time: deadline %d err %v", tx.Deadline, err)
	}
	// a normal waiting plan never gets a window
	ev := batchEvent(t)
	ev.Hits, ev.Watches = ev.Hits[:1], ev.Watches[:1]
	n := New(Config{MinGrossUSD: 1, Liquidator: morpho.Addr{0x77}, SVRShareSec: 30}, env{}, quoter{px: 2090}, gas{wei: 1e14}, router{})
	ops := n.Detect(context.Background(), strategy.Event{Payload: ev})
	p, err := n.Simulate(context.Background(), ops[0])
	if err != nil {
		t.Fatal(err)
	}
	if tx, err = n.Build(context.Background(), p); err != nil || tx.Cond.(*validity.Cond).Until != 0 || tx.Cond.(*validity.Cond).Share {
		t.Fatalf("normal plan: %+v %v", tx.Cond, err)
	}
}
