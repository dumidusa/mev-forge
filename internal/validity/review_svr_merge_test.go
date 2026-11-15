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

// Review 2026-11-14 of W6.6 (SVR leftovers) on the MERGED sender: the Await re-park rule (W6.6) next to the round
// roll (2026-11-13). A normal waiting plan as M1 builds it (LiquidationPlan.Watch + Cond.Round) whose position word
// changed must never be parked again: not on the plain re-park, not after its round rolled, not from the queue.
func TestMergedReparkNeverKeepsAChangedPosition(t *testing.T) {
	var id morpho.ID
	id[0] = 2
	pos := morpho.Position{BorrowShares: *uint256.NewInt(5), Collateral: *uint256.NewInt(7)}
	l := LiquidationPlan{Aggregator: "0xagg", NextRound: 8, TxSlotBase: 43, Trigger: Trigger{Below: true, Answer: *uint256.NewInt(200_000_000)},
		Morpho: "0xmorpho", Market: id, Position: pos}
	ps, s8, s9 := MorphoPositionSlot(id, morpho.Addr{}), TransmissionSlot(43, 8), TransmissionSlot(43, 9)
	pw := MorphoPositionWord(&pos)
	hex32 := func(x uint256.Int) string { return fmt.Sprintf("0x%064x", x.ToBig()) }
	head := chain.Header{Number: 111, Timestamp: 1_022, BaseFee: 5_000_000}
	// park at block 100, expire unused at 111, then change the chain and re-park (Repark or Refill)
	run := func(refill bool, posWord, round8 uint256.Int) (parked int, slot, why string) {
		f := &fake{nonces: map[string]uint64{a0: 7}, store: map[string]string{ps.Hex(): hex32(pw)}}
		s, _ := NewSender(f, f, signers(t, k0))
		s.now = func() time.Time { return time.Unix(1_000, 0) }
		tx := strategy.Tx{To: [20]byte{0x77}, Data: []byte{0xab}, GasLimit: 900_000, MaxPriorityWei: 1, Deadline: 1_360,
			Cond: &Cond{Key: "v:m:u", Head: chain.Header{Number: 100, Timestamp: 1_000, BaseFee: 5_000_000}, Preds: l.Watch(),
				Round: &Round{Aggregator: "0xagg", Base: 43, R: 8}}}
		if err := s.Send(context.Background(), "M1", tx); err != nil {
			t.Fatal(err)
		}
		rs, _ := s.Settle(context.Background(), 111)
		if len(rs) != 1 || rs[0].Included {
			t.Fatalf("settle %+v", rs)
		}
		f.store[ps.Hex()], f.store[s8.Hex()] = hex32(posWord), hex32(round8)
		if refill {
			why = strings.Join(s.Refill(context.Background(), head, rs), "; ")
		} else {
			_, why = s.Repark(context.Background(), head, rs[0])
		}
		if len(f.preds) == 2 {
			slot = f.preds[1][0].Params["slot"]
		}
		return len(f.sent) - 1, slot, why
	}
	changed, none, passed := *uint256.NewInt(1), uint256.Int{}, *uint256.NewInt(250_000_000) // 250e6 > X: round 8 did not cross
	for _, refill := range []bool{false, true} {
		if n, slot, why := run(refill, pw, none); n != 1 || slot != s8.Hex() {
			t.Fatalf("refill=%v unchanged position, round 8 not written: re-parked on round 8 (%d, %q)", refill, n, why)
		}
		if n, slot, why := run(refill, pw, passed); n != 1 || slot != s9.Hex() {
			t.Fatalf("refill=%v unchanged position, round 8 passed: the same tx waits for round 9 (%d, slot %s, %q)", refill, n, slot, why)
		}
		if n, _, why := run(refill, changed, none); n != 0 || !strings.Contains(why, "position changed") {
			t.Fatalf("refill=%v changed position: parked %d again (%q)", refill, n, why)
		}
		if n, _, why := run(refill, changed, passed); n != 0 || !strings.Contains(why, "position changed") {
			t.Fatalf("refill=%v changed position after a roll to round 9: parked %d again (%q)", refill, n, why)
		}
	}
}

// The same for an SVR leftover plan (SVRLeftoverPlan.Watch, no Cond.Round): while its round is still awaited
// (slot 13 secondary round below r) it is re-parked only if the position word is unchanged; the awaited "=" never
// stands in for the position "=". Real numbers: ETH/USD 0x05c8…, round 13,443 after 13,394 (results/60, OBSERVED).
func TestMergedReparkSVRPlanStillChecksThePosition(t *testing.T) {
	var id morpho.ID
	id[0] = 3
	pos := morpho.Position{BorrowShares: *uint256.NewInt(9), Collateral: *uint256.NewInt(11)}
	l := SVRLeftoverPlan{Aggregator: "0x05c84a58fe042275b37db038baacd15f410c7bb0", Round: 13_443, Morpho: "0xmorpho", Market: id, Position: pos}
	preds := l.Watch()
	if len(preds) != 2 || !preds[0].Await || preds[1].Await || preds[0].Params["slot"] != "0xd" ||
		preds[0].Params["mask"] != "0xffffffff"+strings.Repeat("0", 20) || preds[0].Params["value"] != "0x3483"+strings.Repeat("0", 20) {
		t.Fatalf("predicates %+v: want slot 0xd (13), mask bits 80..111, value 13,443 << 80, await only on the round", preds)
	}
	ps := MorphoPositionSlot(id, morpho.Addr{})
	pw := MorphoPositionWord(&pos)
	hex32 := func(x uint256.Int) string { return fmt.Sprintf("0x%064x", x.ToBig()) }
	run := func(posWord uint256.Int, secondary uint64) (int, string) {
		hot := hotVars(0x1234567890, 5, 13_443, 13_394) // primary 13,443 written, secondary still 13,394
		f := &fake{nonces: map[string]uint64{a0: 7}, store: map[string]string{ps.Hex(): hex32(pw), "0xd": hex32(hot)}}
		s, _ := NewSender(f, f, signers(t, k0))
		s.now = func() time.Time { return time.Unix(1_000, 0) }
		tx := strategy.Tx{To: [20]byte{0x77}, Data: []byte{0xab}, GasLimit: 900_000, MaxPriorityWei: 1, Deadline: 1_060,
			Cond: &Cond{Key: "v:m:u:s13443", Head: chain.Header{Number: 100, Timestamp: 1_000, BaseFee: 5_000_000}, Preds: preds}}
		if err := s.Send(context.Background(), "M1", tx); err != nil {
			t.Fatal(err)
		}
		rs, _ := s.Settle(context.Background(), 111)
		f.store[ps.Hex()], f.store["0xd"] = hex32(posWord), hex32(hotVars(0x1234567890, 5, 13_444, secondary))
		notes := s.Refill(context.Background(), chain.Header{Number: 111, Timestamp: 1_002, BaseFee: 5_000_000}, rs)
		return len(f.sent) - 1, strings.Join(notes, "; ")
	}
	if n, why := run(pw, 13_394); n != 1 {
		t.Fatalf("still waiting, position unchanged: re-parked (%d, %q)", n, why)
	}
	if n, why := run(*uint256.NewInt(1), 13_394); n != 0 || !strings.Contains(why, "position changed") {
		t.Fatalf("still waiting but the position changed: parked %d again (%q)", n, why)
	}
	if n, why := run(pw, 13_443); n != 0 || !strings.Contains(why, "awaited round already happened") {
		t.Fatalf("the auction write landed without us: parked %d again (%q)", n, why)
	}
	if n, why := run(pw, 13_444); n != 0 || !strings.Contains(why, "awaited round passed") {
		t.Fatalf("a newer round was written: parked %d again (%q)", n, why)
	}
}
