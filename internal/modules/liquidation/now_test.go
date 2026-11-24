package liquidation

import (
	"context"
	"strings"
	"testing"

	"github.com/dumidu/mev-sim/internal/bid"
	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/liq"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/dumidu/mev-sim/internal/strategy"
	"github.com/dumidu/mev-sim/internal/validity"
)

// 2026-11-24 (results/76 §4): "now" validity plans for SVR leftovers. Two liquidatable borrowers of one market
// (the hand-set position of hit(), twice): with NowValidity each one is its OWN plan, guarded only by its position
// word, bound 10 blocks, deadline block time + 20 s, the NORMAL bid rule, lane priority = NET.
func nowBatch(t *testing.T, now bool) *Batch {
	a, b := hit(t), hit(t)
	b.Key.User = morpho.Addr{0xcc}
	return &Batch{Block: chain.Header{Number: 100, Hash: "0xb", Timestamp: 1_000}, Hits: []liq.MorphoHit{a, b}, Now: now}
}

func nowM1(on bool, morphoAddr string) *M1 {
	normal := bid.Rule{ShareBps: 300, FloorWei: 20_000_000, CapWei: 6_000_000_000}
	waiting := normal
	waiting.ShareBps = 4_000 // the waiting rule must NOT be used for a now plan
	return New(Config{Liquidator: morpho.Addr{0x77}, MinGrossUSD: 1, NowValidity: on, Morpho: morphoAddr,
		Bid: normal, BidWaiting: waiting}, env{}, quoter{px: 1995}, gas{wei: 1e14}, router{})
}

func TestNowPlansOnePerBorrowerGuardedByThePositionWord(t *testing.T) {
	ctx := context.Background()
	m := nowM1(true, "0xbbbbbbbbbb9cc5e90e3b3af64bdaf62c37eeffcb")
	ops := m.Detect(ctx, strategy.Event{Chain: "base", Payload: nowBatch(t, true)})
	if len(ops) != 2 {
		t.Fatalf("one plan per borrower (a batch has ONE position predicate): got %d", len(ops))
	}
	for _, o := range ops {
		if !o.Waiting || !strings.HasPrefix(o.Key, "n:") || len(o.Payload.(*cand).hits) != 1 || len(o.Groups) != 1 {
			t.Fatalf("now opportunity %+v", o)
		}
	}
	p, err := m.Simulate(ctx, ops[0])
	if err != nil || !p.Waiting || p.NetCents <= 0 {
		t.Fatalf("simulate: %v %+v", err, p)
	}
	// the same position as a NORMAL plan bids the same tip (normal rule, not the 40 % waiting share)
	np, err := m.Simulate(ctx, m.Detect(ctx, strategy.Event{Payload: batch(t)})[0])
	_, nowTip, _, _ := PlanInfo(p)
	_, normalTip, _, _ := PlanInfo(np)
	if err != nil || nowTip != normalTip || nowTip == 0 {
		t.Fatalf("now tip %d, normal tip %d (%v): a now plan uses the normal bid rule", nowTip, normalTip, err)
	}
	tx, err := m.Build(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	c, ok := tx.Cond.(*validity.Cond)
	h := ops[0].Payload.(*cand).hits[0]
	want := validity.PositionPredicate("0xbbbbbbbbbb9cc5e90e3b3af64bdaf62c37eeffcb", h.Key.Market, h.Key.User, &h.Pos)
	if !ok || !c.Now || c.Key != "n:"+PosGroup(h.Key) || c.ExpiryBlocks != 10 || c.Round != nil || c.Priority != p.NetCents ||
		len(c.Preds) != 1 || c.Preds[0].Params["slot"] != want.Params["slot"] || c.Preds[0].Params["value"] != want.Params["value"] ||
		c.Preds[0].Params["op"] != "=" || c.Head.Number != 100 {
		t.Fatalf("cond %+v", c)
	}
	if tx.Deadline != 1_000+20 {
		t.Fatalf("deadline %d, want block time + 20 s", tx.Deadline)
	}
}

func TestNowPlansAreOffByDefault(t *testing.T) {
	ctx := context.Background()
	// flag off: a Now batch is a normal batch (one tx, not waiting -> validity_only refuses it before Simulate)
	ops := nowM1(false, "0xmorpho").Detect(ctx, strategy.Event{Payload: nowBatch(t, true)})
	if len(ops) != 1 || ops[0].Waiting || !strings.Contains(ops[0].Key, ":batch2") {
		t.Fatalf("off: %+v", ops)
	}
	// flag on, but a batch the scanner did not mark Now (event-feed market): normal as well
	ops = nowM1(true, "0xmorpho").Detect(ctx, strategy.Event{Payload: nowBatch(t, false)})
	if len(ops) != 1 || ops[0].Waiting {
		t.Fatalf("not a now batch: %+v", ops)
	}
	// no Morpho address: Build refuses (the predicate would read the wrong slot)
	m := nowM1(true, "")
	o := m.Detect(ctx, strategy.Event{Payload: nowBatch(t, true)})[0]
	p, err := m.Simulate(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Build(ctx, p); err == nil {
		t.Fatal("a now plan without the Morpho address must not be built")
	}
}

// validity_only (W6): the Runner lets a now plan through (it is a validity tx) and refuses the same position as a
// normal tx before Simulate.
func TestValidityOnlyLetsNowPlansThrough(t *testing.T) {
	lim := strategy.Limits{Enabled: true, MinNetCents: 100, MaxSizeCents: 10_000_000, MaxGasDayCents: 10_000,
		MaxLossDayCents: 10_000, MaxRevertsInRow: 2, ValidityOnly: true}
	for _, c := range []struct {
		on   bool
		want string
	}{{true, "dry-run"}, {false, "validity-only"}} {
		r := strategy.NewRunner(nil, nil, nil)
		m := nowM1(c.on, "0xmorpho")
		if err := r.Add(m, lim); err != nil {
			t.Fatal(err)
		}
		ds := r.Handle(context.Background(), strategy.Event{Payload: nowBatch(t, true)})
		if len(ds) == 0 || !strings.HasPrefix(ds[0].Action, c.want) {
			t.Fatalf("now-validity %v: %+v, want %q", c.on, ds, c.want)
		}
	}
}
