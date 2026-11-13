package validity

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/dumidu/mev-sim/internal/strategy"
	"github.com/holiman/uint256"
)

// W6.6 step 2: an SVR DualAggregator keeps latestSecondaryRoundId in storage slot 13 (s_hotVars), bits 80..111
// (results/60-svr-slot: PASS on 10 aggregators, OBSERVED). Hand-computed hex:
//
//	mask  = 0xffffffff << 80 = 0xffffffff + 20 hex zeros (80 bits = 20 hex digits)
//	r     = 2242 (SOL/USD 0x57b8…, block 56,493,304) = 0x8c2 -> value 0x8c2 + 20 zeros
func TestSecondaryRoundMaskAndValue(t *testing.T) {
	if SVRHotVarsSlot != 13 || SVRSecondaryShift != 80 {
		t.Fatalf("slot %d shift %d, results/60 says 13 / 80", SVRHotVarsSlot, SVRSecondaryShift)
	}
	if got, want := SecondaryRoundMask.Hex(), "0xffffffff"+strings.Repeat("0", 20); got != want {
		t.Fatalf("mask %s, want %s", got, want)
	}
	v := SecondaryRoundValue(2242)
	if got, want := v.Hex(), "0x8c2"+strings.Repeat("0", 20); got != want {
		t.Fatalf("value %s, want %s", got, want)
	}
	if v := SecondaryRoundValue(0xffffffff); !v.Eq(&SecondaryRoundMask) {
		t.Fatal("the largest uint32 round fills the mask exactly")
	}
	// a full s_hotVars word: epochAndRound 0x1234567890 (bits 0..39), threshold 5 (40..47),
	// latestAggregatorRoundId 15,620 (48..79: the primary round is already written), latestSecondaryRoundId 15,618
	w := hotVars(0x1234567890, 5, 15_620, 15_618)
	if r := SecondaryRoundOf(&w); r != 15_618 {
		t.Fatalf("secondary round %d, want 15,618 (the other fields must not leak in)", r)
	}
	var m uint256.Int
	m.And(&w, &SecondaryRoundMask)
	want := SecondaryRoundValue(15_620)
	if m.Eq(&want) {
		t.Fatal("before the auction tx the masked word must not equal round 15,620")
	}
	w2 := hotVars(0x1234567890, 5, 15_620, 15_620)
	m.And(&w2, &SecondaryRoundMask)
	if !m.Eq(&want) {
		t.Fatal("after the auction tx (secondary = 15,620) the masked word equals the value")
	}
}

func hotVars(epochRound, threshold, primary, secondary uint64) uint256.Int {
	var w, x uint256.Int
	w.SetUint64(epochRound)
	w.Or(&w, x.Lsh(uint256.NewInt(threshold), 40))
	w.Or(&w, x.Lsh(uint256.NewInt(primary), 48))
	w.Or(&w, x.Lsh(uint256.NewInt(secondary), 80))
	return w
}

// The leftover plan = 2 predicates (the Sender adds the block bound): slot 13 masked == r<<80 (awaited) and the
// Morpho position word unchanged (must hold now). The await flag never reaches the JSON the sequencer reads.
func TestSVRLeftoverPlan(t *testing.T) {
	var id morpho.ID
	id[0] = 1
	pos := morpho.Position{BorrowShares: *uint256.NewInt(5), Collateral: *uint256.NewInt(7)}
	l := SVRLeftoverPlan{Aggregator: "0x57b823541ab83ecdcd0b25a23d8fd572764d4ad9", Round: 2242,
		Morpho: "0xbbbbbbbbbb9cc5e90e3b3af64bdaf62c37eeffcb", Market: id, Position: pos}
	ps := l.Watch()
	if len(ps) != 2 {
		t.Fatalf("predicates %+v", ps)
	}
	p0 := ps[0].Params
	if ps[0].Type != "storage" || p0["address"] != l.Aggregator || p0["slot"] != "0xd" || p0["op"] != "=" ||
		p0["mask"] != "0xffffffff"+strings.Repeat("0", 20) || p0["value"] != "0x8c2"+strings.Repeat("0", 20) || !ps[0].Await {
		t.Fatalf("round predicate %+v await %v", p0, ps[0].Await)
	}
	ws, pw := MorphoPositionSlot(id, morpho.Addr{}), MorphoPositionWord(&pos)
	if p1 := ps[1].Params; p1["address"] != l.Morpho || p1["slot"] != ws.Hex() || p1["op"] != "=" || p1["value"] != pw.Hex() ||
		p1["mask"] != "" || ps[1].Await {
		t.Fatalf("position predicate %+v", p1)
	}
	body, err := Request(1, []byte{0x02}, append(ps, BlockNumber("<=", 1000)))
	if err != nil || strings.Contains(strings.ToLower(string(body)), "await") {
		t.Fatalf("request %s %v", body, err)
	}
}

// Re-park (stillValid) of an SVR plan: its "=" on slot 13 is what it WAITS for, not a must-hold-now:
// below r = still waiting (re-park) · == r = the auction tx landed and ours was not included · above r = a
// newer round was written: it can never fire. The position "=" keeps its old meaning.
func TestReparkSVRAwait(t *testing.T) {
	var id morpho.ID
	id[0] = 1
	pos := morpho.Position{BorrowShares: *uint256.NewInt(5), Collateral: *uint256.NewInt(7)}
	l := SVRLeftoverPlan{Aggregator: "0xagg", Round: 15_620, Morpho: "0xmorpho", Market: id, Position: pos}
	ps := MorphoPositionSlot(id, morpho.Addr{})
	pw := MorphoPositionWord(&pos)
	hex32 := func(x uint256.Int) string { return fmt.Sprintf("0x%064x", x.ToBig()) }
	setup := func(secondary uint64) (*fake, *Sender, Result) {
		f := &fake{nonces: map[string]uint64{a0: 7}, store: map[string]string{ps.Hex(): hex32(pw),
			"0xd": hex32(hotVars(0x1234567890, 5, 15_620, secondary))}}
		s, _ := NewSender(f, f, signers(t, k0))
		s.now = func() time.Time { return time.Unix(1_000, 0) }
		tx := strategy.Tx{To: [20]byte{0x77}, Data: []byte{0xab}, GasLimit: 900_000, MaxPriorityWei: 1, Deadline: 1_060,
			Cond: &Cond{Key: "v:m:u:s15620", Head: chain.Header{Number: 100, Timestamp: 1_000, BaseFee: 5_000_000}, Preds: l.Watch()}}
		if err := s.Send(context.Background(), "M1", tx); err != nil {
			t.Fatal(err)
		}
		rs, _ := s.Settle(context.Background(), 111)
		if len(rs) != 1 || rs[0].Included {
			t.Fatalf("settle %+v", rs)
		}
		return f, s, rs[0]
	}
	head := chain.Header{Number: 111, Timestamp: 1_022, BaseFee: 5_000_000}
	f, s, r := setup(15_618)
	if ok, why := s.Repark(context.Background(), head, r); !ok || len(f.sent) != 2 {
		t.Fatalf("secondary 15,618 < 15,620: still waiting, re-parked: %v %q", ok, why)
	}
	_, s, r = setup(15_620)
	if ok, why := s.Repark(context.Background(), head, r); ok || why != "awaited round already happened" {
		t.Fatalf("secondary == r: %v %q", ok, why)
	}
	_, s, r = setup(15_621)
	if ok, why := s.Repark(context.Background(), head, r); ok || why != "awaited round passed" {
		t.Fatalf("secondary > r: %v %q", ok, why)
	}
	f, s, r = setup(15_618)
	f.store[ps.Hex()] = hex32(*uint256.NewInt(1)) // the auction winner (or the borrower) changed the position
	if ok, why := s.Repark(context.Background(), head, r); ok || why != "position changed" {
		t.Fatalf("position: %v %q", ok, why)
	}
	_, s, r = setup(15_618)
	late := head
	late.Timestamp = 1_040 // 1_040 + 20 + 2 >= 1_060: the short SVR deadline stops re-parks
	if ok, why := s.Repark(context.Background(), late, r); ok || why != "contract deadline" {
		t.Fatalf("deadline: %v %q", ok, why)
	}
}

// W6.6 step 3 self-review: the Await change must not touch NORMAL waiting plans. A plan built by the real
// LiquidationPlan.Watch() (no Await anywhere) whose position word changed is dropped at re-park; one whose
// awaited round already happened is dropped too; an unchanged one is re-parked.
func TestReparkNormalPlanStillDropsAChangedPosition(t *testing.T) {
	var id morpho.ID
	id[0] = 2
	pos := morpho.Position{BorrowShares: *uint256.NewInt(5), Collateral: *uint256.NewInt(7)}
	l := LiquidationPlan{Aggregator: "0xagg", NextRound: 8, TxSlotBase: 43, Trigger: Trigger{Below: true, Answer: *uint256.NewInt(200_000_000)},
		Morpho: "0xmorpho", Market: id, Position: pos}
	preds := l.Watch()
	for _, p := range preds {
		if p.Await {
			t.Fatal("a normal plan has no awaited predicate")
		}
	}
	ps, ts := MorphoPositionSlot(id, morpho.Addr{}), TransmissionSlot(43, 8)
	pw := MorphoPositionWord(&pos)
	hex32 := func(x uint256.Int) string { return fmt.Sprintf("0x%064x", x.ToBig()) }
	run := func(posWord, round uint256.Int) (bool, string) {
		f := &fake{nonces: map[string]uint64{a0: 7}, store: map[string]string{ps.Hex(): hex32(pw), ts.Hex(): hex32(uint256.Int{})}}
		s, _ := NewSender(f, f, signers(t, k0))
		s.now = func() time.Time { return time.Unix(1_000, 0) }
		tx := strategy.Tx{To: [20]byte{0x77}, Data: []byte{0xab}, GasLimit: 900_000, MaxPriorityWei: 1, Deadline: 1_360,
			Cond: &Cond{Key: "v:m:u:r8", Head: chain.Header{Number: 100, Timestamp: 1_000, BaseFee: 5_000_000}, Preds: preds}}
		if err := s.Send(context.Background(), "M1", tx); err != nil {
			t.Fatal(err)
		}
		rs, _ := s.Settle(context.Background(), 111)
		f.store[ps.Hex()], f.store[ts.Hex()] = hex32(posWord), hex32(round)
		return s.Repark(context.Background(), chain.Header{Number: 111, Timestamp: 1_022, BaseFee: 5_000_000}, rs[0])
	}
	if ok, why := run(pw, uint256.Int{}); !ok {
		t.Fatalf("unchanged position, round not written: re-park (%q)", why)
	}
	if ok, why := run(*uint256.NewInt(1), uint256.Int{}); ok || why != "position changed" {
		t.Fatalf("changed position: %v %q", ok, why)
	}
	if ok, why := run(pw, *uint256.NewInt(250_000_000)); ok || why != "awaited round already happened" {
		t.Fatalf("round r+1 written above X: %v %q", ok, why)
	}
}
