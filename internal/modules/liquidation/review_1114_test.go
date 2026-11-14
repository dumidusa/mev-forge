package liquidation

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/liq"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/dumidu/mev-sim/internal/signer"
	"github.com/dumidu/mev-sim/internal/strategy"
	"github.com/dumidu/mev-sim/internal/validity"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/holiman/uint256"
)

// seqFake: the sequencer + chain reads a validity.Sender needs (storage by slot, nonce 0, every park accepted).
type seqFake struct {
	mu     sync.Mutex
	store  map[string]string
	parked int
	reads  int // eth_getStorageAt calls
}

func (f *seqFake) Call(_ context.Context, method string, params []any, out any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch method {
	case "eth_getStorageAt":
		f.reads++
		v, ok := f.store[params[1].(string)]
		if !ok {
			v = "0x" + strings.Repeat("0", 64)
		}
		*(out.(*string)) = v
	case "eth_getTransactionCount":
		*(out.(*string)) = "0x0"
	case "base_sendRawTransactionValidity":
		f.parked++
		*(out.(*string)) = "0x" + strings.Repeat("0", 64)
	default:
		return fmt.Errorf("unexpected %s", method)
	}
	return nil
}

// Review 2026-11-14 (round roll x 2 lanes). The scanner hands a position to M1 again on every new oracle round
// (wait.go: "a new oracle round re-prices at once"), and the lane key carried the round: v:<market>:<user>:r8, then
// ...:r9. Since the round roll the tx parked for round 8 moves to round 9 by itself, so with 2 lanes the SAME
// position held BOTH lanes on the same round: one position blocks the second lane, and when round 9 crosses both
// txs are promoted (the second one finds the position gone). One position = one lane, whatever the round.
func TestOnePositionNeverHoldsTwoLanesAcrossRounds(t *testing.T) {
	o, h, tr := waiting(t)
	v, err := VirtualHit(o, tr, h.Key, &h.Pos, &h.Market)
	if err != nil {
		t.Fatal(err)
	}
	m := New(Config{Liquidator: morpho.Addr{0x77}, MinGrossUSD: 1}, env{}, quoter{px: 2090}, gas{wei: 1e14}, router{})
	ctx := context.Background()
	build := func(round uint32, block uint64) strategy.Tx {
		t.Helper()
		w := Watch{Aggregator: "0xagg", TxSlotBase: 43, NextRound: round, Morpho: "0xmorpho", Trigger: tr}
		ops := m.Detect(ctx, strategy.Event{Payload: &Anticipated{Block: chain.Header{Number: block, Timestamp: 1_000, BaseFee: 5_000_000},
			Hits: []liq.MorphoHit{v}, Watches: []Watch{w}}})
		if len(ops) != 1 || !strings.HasSuffix(ops[0].Key, fmt.Sprintf(":r%d", round)) {
			t.Fatalf("ops %+v", ops)
		}
		p, err := m.Simulate(ctx, ops[0])
		if err != nil {
			t.Fatal(err)
		}
		tx, err := m.Build(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		return tx
	}
	tx8, tx9 := build(8, 500), build(9, 510) // the same position, handed again after round 8 was written
	if k8, k9 := tx8.Cond.(*validity.Cond).Key, tx9.Cond.(*validity.Cond).Key; k8 != k9 {
		t.Errorf("lane keys differ across rounds (%s / %s): the sender cannot see it is one position", k8, k9)
	}

	// round 8 is written at 2,150e8, above the trigger 209,302,325,589: it did not cross -> the round-8 tx rolls to 9
	s8 := validity.TransmissionSlot(43, 8)
	f := &seqFake{store: map[string]string{s8.Hex(): fmt.Sprintf("0x%064x", uint256.NewInt(2150e8).ToBig())}}
	var lanes []*signer.Signer
	for _, k := range []string{ // public Anvil test keys #0 and #1
		"ac0974bec39a17e36ba4a6b4d238ff944bacb478cbed5efcae784d7bf4f2ff80",
		"59c6995e998f97a5a0044966f0945389dc9e86dae88c7a8412f4603b6b78690d"} {
		pk, err := crypto.HexToECDSA(k)
		if err != nil {
			t.Fatal(err)
		}
		lanes = append(lanes, signer.New(pk, 8453))
	}
	vs, err := validity.NewSender(f, f, lanes)
	if err != nil {
		t.Fatal(err)
	}
	if err := vs.Send(ctx, Name, tx8); err != nil {
		t.Fatal(err)
	}
	if w := vs.Waiting(); len(w) != 1 || w[0].Tx.Cond.(*validity.Cond).Round.R != 9 {
		t.Fatalf("the round-8 tx must wait for round 9 now: %+v", w)
	}
	err = vs.Send(ctx, Name, tx9)
	if !errors.Is(err, validity.ErrParked) || len(vs.Waiting()) != 1 || f.parked != 1 {
		t.Fatalf("the same position took a second lane: err %v, %d waiting, %d parked (want ErrParked, 1, 1)", err, len(vs.Waiting()), f.parked)
	}
}

// Merge of W6.6 (SVR leftovers) with the round roll + the position lane key (review 2026-11-14). An SVR leftover
// plan waits for the write of exactly ONE round (its price is that round's answer): it must never roll to another
// round, its park must not spend a storage read on the roll check (it has seconds before the auction tx), and its
// lane key keeps the round (two rounds of one position can never both fire: the position word pins each).
func TestSVRLeftoverPlanNeverRolls(t *testing.T) {
	o, h, _ := waiting(t)
	tr := validity.Trigger{Feed: 0, Answer: *uint256.NewInt(209_000_000_000), Below: true}
	v, err := VirtualHit(o, tr, h.Key, &h.Pos, &h.Market)
	if err != nil {
		t.Fatal(err)
	}
	m := New(Config{Liquidator: morpho.Addr{0x77}, MinGrossUSD: 1}, env{}, quoter{px: 2090}, gas{wei: 1e14}, router{})
	ctx := context.Background()
	blk := chain.Header{Number: 500, Timestamp: 1_000, BaseFee: 5_000_000}
	w := Watch{Aggregator: "0x57b823541ab83ecdcd0b25a23d8fd572764d4ad9", Morpho: "0xmorpho", Trigger: tr, NextRound: 2242, SVRRound: 2242}
	ops := m.Detect(ctx, strategy.Event{Payload: &Anticipated{Block: blk, Hits: []liq.MorphoHit{v}, Watches: []Watch{w}}})
	if len(ops) != 1 {
		t.Fatalf("ops %+v", ops)
	}
	p, err := m.Simulate(ctx, ops[0])
	if err != nil {
		t.Fatal(err)
	}
	tx, err := m.Build(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	c := tx.Cond.(*validity.Cond)
	if c.Round != nil || !strings.HasSuffix(c.Key, ":s2242") || c.Key != ops[0].Key {
		t.Fatalf("SVR plan: Round %+v key %s, want no Round and the round-specific key %s", c.Round, c.Key, ops[0].Key)
	}
	pk, _ := crypto.HexToECDSA("ac0974bec39a17e36ba4a6b4d238ff944bacb478cbed5efcae784d7bf4f2ff80") // public Anvil key #0
	f := &seqFake{store: map[string]string{}}
	vs, err := validity.NewSender(f, f, []*signer.Signer{signer.New(pk, 8453)})
	if err != nil {
		t.Fatal(err)
	}
	if err := vs.Send(ctx, Name, tx); err != nil || f.parked != 1 || f.reads != 0 {
		t.Fatalf("park: %v, parked %d, storage reads %d (want 1 park, 0 reads before it)", err, f.parked, f.reads)
	}
	if got := vs.Waiting()[0].Tx.Cond.(*validity.Cond).Preds[0].Params["value"]; got != "0x8c2"+strings.Repeat("0", 20) {
		t.Fatalf("parked round value %s, want 2,242 << 80", got)
	}
}
