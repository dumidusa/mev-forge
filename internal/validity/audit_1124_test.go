package validity

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/strategy"
	"github.com/holiman/uint256"
)

// AUDIT 2026-11-24 (A1 live, 5 days, 0 wins): the life of ONE waiting position on Base, like the live bot runs it.
//
//	M1 re-prices a still-near position every 300 s (-m1-wait-every 1500 blocks of 200 ms); its calldata deadline is
//	360 s (WaitDeadlineSec); the lane bound is 20 s; the live loop ticks every 2 s (Settle, then Refill).
//
//	before: t=300 the re-priced plan hit ErrParked and the Runner dropped it · t=338 the parked calldata reached its
//	        deadline ("contract deadline": dropped, lane age reset) · t=338..600 the position had NO tx anywhere
//	after:  the re-priced plan waits in the queue and takes over at the lane's next bound: no gap
type sim struct {
	t   uint64 // seconds since T0
	s   *Sender
	f   *fake
	ctx context.Context
}

const simT0 = uint64(1_800_000_000)

func newSim(t *testing.T, lanes int) *sim {
	// no pool replacement rule in this fake: a tx past its block bound leaves the real pool (A1: ~40k same-nonce,
	// same-tip re-parks accepted after each bound, OBSERVED), which this fake does not model
	f := &fake{nonces: map[string]uint64{a0: 7, a1: 3}, store: map[string]string{}}
	keys := []string{k0, k1}[:lanes]
	s, err := NewSender(f, f, signers(t, keys...))
	if err != nil {
		t.Fatal(err)
	}
	x := &sim{s: s, f: f, ctx: context.Background()}
	s.BlockMs, s.ExpiryBlocks, s.TipCapWei = 200, 100, 23*gwei // Base: 200 ms blocks, 20 s bound, bid cap 23 gwei (W6 file)
	s.SetClock(func() time.Time { return time.Unix(int64(simT0+x.t), 0) })
	return x
}

func (x *sim) head() chain.Header {
	return chain.Header{Number: 1000 + x.t*5, BaseFee: 5_000_000, Timestamp: simT0 + x.t}
}

// plan: what M1 builds for key now (deadline = plan block time + 360 s, tip at the 15.5 gwei floor).
func (x *sim) plan(key string, prio int64) strategy.Tx {
	h := x.head()
	tx := gtx(key, h.Number, prio, 15_500_000_000)
	tx.Cond.(*Cond).Head = h
	tx.Deadline = h.Timestamp + 360
	return tx
}

func (x *sim) tick() {
	h := x.head()
	rs, _ := x.s.Settle(x.ctx, h.Number)
	x.s.Refill(x.ctx, h, rs)
}

func (x *sim) holds(key string) bool {
	for _, p := range x.s.Waiting() {
		if p.Key == key {
			return true
		}
	}
	return false
}

// Hand numbers: 30 min, one 2 s tick each, M1 re-prices at t = 0, 300, 600 ... Before the fix the position was parked
// t in [0, ~338] of every 600 s (~56 %; the old code gave 528 of 900 ticks = 59 %, OBSERVED with this test on e872edd);
// after, every tick.
func TestAParkedPositionIsCoveredBetweenRepricings(t *testing.T) {
	x := newSim(t, 1)
	covered, ticks := 0, 0
	for x.t = 0; x.t < 1800; x.t += 2 {
		if x.t%300 == 0 {
			err := x.s.Send(x.ctx, "M1", x.plan("A", 1000))
			if x.t > 0 && !errors.Is(err, ErrParkedNewer) {
				t.Fatalf("t=%d: a re-priced plan of the parked position must be KEPT (ErrParkedNewer), got %v", x.t, err)
			}
		}
		x.tick()
		ticks++
		if x.holds("A") {
			covered++
		}
	}
	if covered != ticks {
		t.Fatalf("the position had a waiting tx in %d of %d ticks (%.0f %%): a near position must never be left without one",
			covered, ticks, 100*float64(covered)/float64(ticks))
	}
	// the lane now carries the NEWEST calldata (priced at t=1500, block 1000 + 1500 x 5)
	if w := x.s.Waiting(); len(w) != 1 || built(w[0].Tx) != 8500 {
		t.Fatalf("the parked tx must be the latest re-priced plan: %+v", w)
	}
}

// The lane age survives the calldata's own deadline: a position that keeps being re-priced is the SAME position
// (e872edd fixed the 6 h prune; the deadline drop was the second reset, every ~10 min).
func TestLaneAgeSurvivesTheCalldataDeadline(t *testing.T) {
	x := newSim(t, 1)
	if err := x.s.Send(x.ctx, "M1", x.plan("A", 1000)); err != nil {
		t.Fatal(err)
	}
	first := x.s.heldSince()["A"]
	for x.t = 2; x.t < 400; x.t += 2 { // never re-priced: its calldata reaches the deadline at ~338 s and dies
		x.tick()
	}
	if x.holds("A") {
		t.Fatal("calldata past its deadline must not be parked again")
	}
	if got, ok := x.s.heldSince()["A"]; !ok || !got.Equal(first) {
		t.Fatalf("the lane age must stay (first park %v), got %v %v", first, got, ok)
	}
	// so when M1 hands it again, it competes with its REAL age: 1000 x 600 / (600 + 400) = 600, not 1000
	x.t = 400
	if err := x.s.Send(x.ctx, "M1", x.plan("A", 1000)); err != nil {
		t.Fatal(err)
	}
	if a := agedPriority(1000, x.s.heldLocked("A")); a != 600 {
		t.Fatalf("aged priority %d, want 600", a)
	}
}

// A hog (held 6 h) never wins the lane back from a fresh plan by resetting its age (A1: 4 positions held both lanes
// for 5 days). Hand numbers: hog 1000 x 600 / (600 + 21,600) = 27; fresh 200 -> the fresh plan takes the lane at
// the hog's next bound and keeps it while 200 x 600 / (600 + x) > 1000 x 600 / (22,200 + x), i.e. x < 4,800 s.
func TestAnOldHogDoesNotTakeTheLaneBackFromAFreshPlan(t *testing.T) {
	x := newSim(t, 1)
	x.t = 0
	if err := x.s.Send(x.ctx, "M1", x.plan("hog", 1000)); err != nil {
		t.Fatal(err)
	}
	x.s.mu.Lock()
	x.s.firstPark["hog"] = time.Unix(int64(simT0)-6*3600, 0) // parked on and off for 6 h already
	x.s.mu.Unlock()
	freshHeld, ticks := 0, 0
	for x.t = 0; x.t < 3600; x.t += 2 {
		if x.t%300 == 0 {
			x.s.Send(x.ctx, "M1", x.plan("hog", 1000))
			x.s.Send(x.ctx, "M1", x.plan("fresh", 200))
		}
		x.tick()
		if x.t >= 60 {
			ticks++
			if x.holds("fresh") {
				freshHeld++
			}
		}
	}
	if freshHeld != ticks {
		t.Fatalf("the fresh plan held the lane %d of %d ticks after its first minute: the 6 h hog won it back", freshHeld, ticks)
	}
}

// Safety of the fix above: a parked tx FIRES (its nonce moved) while a re-priced plan of the same position waits in the
// queue. The live tick runs Settle -> Refill -> receipts, so a revert's cooldown is booked only after Refill: the queued
// plan must not re-park in that tick (it could fire and revert again before the cooldown exists).
func TestAFiredKeyDoesNotReparkItsQueuedPlanBeforeTheReceipt(t *testing.T) {
	x := newSim(t, 1)
	if err := x.s.Send(x.ctx, "M1", x.plan("A", 1000)); err != nil {
		t.Fatal(err)
	}
	x.t = 10
	if err := x.s.Send(x.ctx, "M1", x.plan("A", 1000)); !errors.Is(err, ErrParkedNewer) {
		t.Fatalf("re-priced plan: %v", err)
	}
	x.f.nonces[a0] = 8 // the parked tx landed (won or reverted: the receipt says which)
	x.t = 30           // past its 20 s bound
	rs, _ := x.s.Settle(x.ctx, x.head().Number)
	if len(rs) != 1 || !rs[0].Included {
		t.Fatalf("settle: %+v", rs)
	}
	x.s.Refill(x.ctx, x.head(), nil)
	if x.holds("A") || x.s.Queued() != 0 {
		t.Fatalf("a fired position re-parked before its receipt was booked: lanes %v queued %d", parkedKeys(x.s), x.s.Queued())
	}
}

// "now" plans (results/76 §4): the position word is the only guard. Base 200 ms blocks; the Sender's own bound is
// 100 blocks (20 s), the now plan asks for 10 (2 s). Deadline = plan time + 20 s. Hand numbers:
//
//	t=0   parked, bound 1000 + 10 = 1010 (2 s), NOT 1100
//	re-parked after each bound while from + 2 s + 2 s spare < deadline (t < 16): never a bound past the deadline
//	the position word changes (a rival took it) -> dropped at the next re-park: "position changed"
//	a plan already 17 s old (deadline in 3 s < 2 s bound + 2 s spare) -> refused at Send, nothing sent
func nowTx(x *sim, key string, age uint64) strategy.Tx {
	h := x.head()
	h.Timestamp -= age
	h.Number -= age * 5
	pred := Storage("0xmorpho", uint256.NewInt(9), nil, "=", uint256.NewInt(42))
	return strategy.Tx{To: [20]byte{0x77}, Data: []byte{1}, GasLimit: 400_000, MaxPriorityWei: 15_500_000_000, Deadline: h.Timestamp + 20,
		Plan: strategy.Plan{Opp: strategy.Opportunity{Block: h.Number}},
		Cond: &Cond{Key: key, Head: h, Preds: []Predicate{pred}, Priority: 500, ExpiryBlocks: 10, Now: true}}
}

func TestNowPlanShortBoundRepark(t *testing.T) {
	x := newSim(t, 1)
	x.f.store[uint256.NewInt(9).Hex()] = word(42)
	tx := nowTx(x, "n:A", 0)
	if err := x.s.Send(x.ctx, "M1", tx); err != nil {
		t.Fatal(err)
	}
	if w := x.s.Waiting(); len(w) != 1 || w[0].MaxBlock != 1010 {
		t.Fatalf("the now plan's own 10-block bound: %+v", w)
	}
	for x.t = 2; x.t <= 30; x.t += 2 {
		x.tick()
	}
	if n := len(x.f.sent); n < 3 {
		t.Fatalf("re-parked while its deadline allows: %d parks", n)
	}
	for _, ps := range x.f.preds {
		for _, p := range ps {
			if p.Type != "block_number" {
				continue
			}
			var b uint256.Int
			_ = b.SetFromHex(p.Params["value"])
			if ts := simT0 + (b.Uint64()-1000)/5; ts+2 > tx.Deadline { // the bound's time + 2 s spare <= deadline
				t.Fatalf("a park ends at %d, after the deadline %d - 2 s: it could revert Expired", ts, tx.Deadline)
			}
		}
	}
	if x.holds("n:A") {
		t.Fatal("past its deadline the now plan is gone")
	}
	// a fresh one, then the rival takes the position: the next re-park drops it
	x.t = 40
	if err := x.s.Send(x.ctx, "M1", nowTx(x, "n:B", 0)); err != nil {
		t.Fatal(err)
	}
	x.f.store[uint256.NewInt(9).Hex()] = word(43)
	for x.t = 42; x.t <= 46; x.t += 2 {
		x.tick()
	}
	if x.holds("n:B") {
		t.Fatal("a now plan whose position word changed must not be parked again")
	}
	// too old: deadline in 3 s, bound 2 s + 2 s spare -> refused, nothing sent
	before := len(x.f.sent)
	x.t = 60
	if err := x.s.Send(x.ctx, "M1", nowTx(x, "n:C", 17)); !errors.Is(err, ErrNowTooOld) || len(x.f.sent) != before {
		t.Fatalf("an old now plan: %v, sent %d -> %d", err, before, len(x.f.sent))
	}
}
