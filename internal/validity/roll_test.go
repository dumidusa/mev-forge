package validity

import (
	"context"
	"testing"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/strategy"
	"github.com/holiman/uint256"
)

// 2026-11-13 live: 258 waiting plans died "awaited round already happened": the plan for round r was priced
// 7-20 s after round r-1, and by then round r had passed WITHOUT crossing the trigger. The same tx can simply wait
// for round r+1: only the two round-slot predicates move; calldata, position word and caps stay.
func rollTx(t *testing.T) (strategy.Tx, uint256.Int, uint256.Int) {
	t.Helper()
	pl := LiquidationPlan{Aggregator: "0xagg", NextRound: 5, TxSlotBase: 2, Morpho: "0xmorpho",
		Trigger: Trigger{Answer: *uint256.NewInt(200), Below: true}}
	s5, s6 := TransmissionSlot(2, 5), TransmissionSlot(2, 6)
	tx := strategy.Tx{To: [20]byte{0x77}, Data: []byte{0xab}, GasLimit: 900_000, MaxPriorityWei: 1, Deadline: 99_999,
		Cond: &Cond{Key: "m:u", Head: chain.Header{Number: 100, BaseFee: 5_000_000}, Preds: pl.Watch(),
			Round: &Round{Aggregator: "0xagg", Base: 2, R: 5}}}
	return tx, s5, s6
}

func TestRollToNextRoundWhenTheRoundPassedWithoutCrossing(t *testing.T) {
	tx, s5, s6 := rollTx(t)
	// round 5 written with answer 250 (> trigger 200: did not cross); round 6 not written yet
	f := &fake{nonces: map[string]uint64{a0: 7}, store: map[string]string{s5.Hex(): word(250)}}
	s, _ := NewSender(f, f, signers(t, k0))
	if err := s.Send(context.Background(), "M1", tx); err != nil {
		t.Fatal(err)
	}
	p := f.preds[0]
	if p[0].Params["slot"] != s6.Hex() || p[1].Params["slot"] != s6.Hex() {
		t.Fatalf("round slots %s / %s, want round 6 %s", p[0].Params["slot"], p[1].Params["slot"], s6.Hex())
	}
	if p[2].Params["address"] != "0xmorpho" || p[1].Params["value"] != uint256.NewInt(200).Hex() {
		t.Fatal("the position predicate and the trigger must not change")
	}
	if w := s.Waiting(); len(w) != 1 || w[0].Tx.Cond.(*Cond).Round.R != 6 {
		t.Fatal("the parked tx must remember round 6 (the next roll starts there)")
	}
}

func TestNoRollWhenTheRoundCrossedOrIsNotWritten(t *testing.T) {
	for name, store := range map[string]map[string]string{
		"crossed (fires at once)": {},
		"not written yet":         {},
	} {
		tx, s5, _ := rollTx(t)
		if name == "crossed (fires at once)" {
			store[s5.Hex()] = word(150) // <= 200: the plan is valid NOW
		}
		f := &fake{nonces: map[string]uint64{a0: 7}, store: store}
		s, _ := NewSender(f, f, signers(t, k0))
		if err := s.Send(context.Background(), "M1", tx); err != nil {
			t.Fatal(err)
		}
		if got := f.preds[0][0].Params["slot"]; got != s5.Hex() {
			t.Fatalf("%s: slot %s, want round 5", name, got)
		}
	}
}

func TestRollStopsAtTheLimitAndOnReadErrors(t *testing.T) {
	tx, _, _ := rollTx(t)
	store := map[string]string{}
	for r := uint32(5); r < 5+maxRolls+3; r++ { // every round written, none crossing
		sl := TransmissionSlot(2, r)
		store[sl.Hex()] = word(999)
	}
	f := &fake{nonces: map[string]uint64{a0: 7}, store: store}
	s, _ := NewSender(f, f, signers(t, k0))
	_ = s.Send(context.Background(), "M1", tx)
	want := TransmissionSlot(2, 5+maxRolls)
	if got := f.preds[0][0].Params["slot"]; got != want.Hex() {
		t.Fatalf("rolled to %s, want at most %d rolls (%s)", got, maxRolls, want.Hex())
	}
	// a read error = park as planned (never block a park on a read)
	tx2, s5, _ := rollTx(t)
	f2 := &fake{nonces: map[string]uint64{a0: 7}, store: map[string]string{}, fail: false}
	f2.failStorage = true
	s2, _ := NewSender(f2, f2, signers(t, k0))
	if err := s2.Send(context.Background(), "M1", tx2); err != nil || f2.preds[0][0].Params["slot"] != s5.Hex() {
		t.Fatalf("read error: %v", err)
	}
}
