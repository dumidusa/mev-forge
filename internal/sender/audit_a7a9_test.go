package sender

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/dumidu/mev-sim/internal/strategy"
)

func priced() func([20]byte) (float64, uint8, bool) {
	return func([20]byte) (float64, uint8, bool) { return 0, 0, false }
}

// AUDIT A9-1: a tx waiting for its receipt (or parked in the sequencer) when the bot restarts must still be
// booked by the next run. Before: pending lived only in memory -> a revert after a restart cost gas that no
// limit, kill switch or ledger ever saw.
func TestRestartKeepsPendingTxs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pending.json")
	now := time.Unix(1_000, 0)
	n := &rcNode{rcs: map[string]string{}}
	plan := strategy.Plan{Opp: strategy.Opportunity{Module: "M1", Key: "v:mkt:bob:r7", Groups: []string{"mkt:bob"}}}
	w1 := &Watcher{RPC: n, Path: path, Now: func() time.Time { return now }, NativeUSD: func() float64 { return 4000 }, Token: priced()}
	w1.Add(Pending{Hash: hash(1), Nonce: 4, Module: "M1", SentAt: now, Plan: plan})           // sent, no receipt yet
	w1.SetParked([]Pending{{Hash: hash(2), Nonce: 9, Module: "M1", SentAt: now, Plan: plan}}) // waiting in the sequencer
	if res, err := w1.Poll(context.Background()); err != nil || len(res) != 0 {
		t.Fatalf("nothing mined yet: %v %v", res, err)
	}

	// ---- the bot restarts; both txs are mined meanwhile and REVERT (2 cents of gas each)
	n.rcs[hx(hash(1))], n.rcs[hx(hash(2))] = receipt("0x0"), receipt("0x0")
	var got []strategy.Outcome
	w2 := &Watcher{RPC: n, Path: path, Now: func() time.Time { return now.Add(30 * time.Second) }, NativeUSD: func() float64 { return 4000 },
		Token: priced(), Record: func(m string, o strategy.Outcome) error {
			if m != "M1" {
				t.Fatalf("module %q", m)
			}
			got = append(got, o)
			return nil
		}}
	if k, err := w2.Restore(); err != nil || k != 2 {
		t.Fatalf("restored %d txs (%v), want 2", k, err)
	}
	res, err := w2.Poll(context.Background())
	if err != nil || len(res) != 2 || len(got) != 2 {
		t.Fatalf("both reverts must be booked after the restart: %d results, %d records, %v", len(res), len(got), err)
	}
	for _, o := range got {
		if !o.Reverted || o.NetCents != -2 || len(o.Groups) != 1 || o.Groups[0] != "mkt:bob" {
			t.Fatalf("outcome %+v", o)
		}
	}
	if res[0].Plan.Opp.Key != "v:mkt:bob:r7" {
		t.Fatalf("ledger key lost: %+v", res[0].Plan.Opp)
	}
	// booked once: a third run finds nothing
	w3 := &Watcher{RPC: n, Path: path}
	if k, err := w3.Restore(); err != nil || k != 0 {
		t.Fatalf("a booked tx must leave the journal: %d %v", k, err)
	}
}

// AUDIT A7-1: without a native (ETH) price the gas of a revert was booked as $0: NET 0, no loss, no gas
// budget used. It must wait for a price instead (first snapshot after a start, or a failed WETH price read).
func TestNoNativePriceIsNotFreeGas(t *testing.T) {
	native := 0.0
	n := &rcNode{rcs: map[string]string{hx(hash(1)): receipt("0x0")}}
	var got []strategy.Outcome
	w := &Watcher{RPC: n, Now: time.Now, NativeUSD: func() float64 { return native }, Token: priced(),
		Record: func(_ string, o strategy.Outcome) error { got = append(got, o); return nil }, Timeout: time.Nanosecond}
	w.Add(Pending{Hash: hash(1), Module: "M1", SentAt: time.Now().Add(-time.Hour)})
	res, err := w.Poll(context.Background())
	if len(res) != 0 || len(got) != 0 || err == nil {
		t.Fatalf("no ETH price: the revert must stay pending with an error, got %+v err %v", got, err)
	}
	native = 4000
	if res, _ = w.Poll(context.Background()); len(res) != 1 || len(got) != 1 || got[0].NetCents != -2 || got[0].GasCostCents != 2 {
		t.Fatalf("with a price the loss is booked: %+v", got)
	}
}

// AUDIT A9-2: a normal tx that was accepted and then dropped leaves a nonce gap: the local counter stayed one
// ahead, so every later tx waited behind the hole and never landed (until a restart).
func TestDroppedTxDoesNotLeaveANonceGap(t *testing.T) {
	nd := &node{count: 5, baseFee: 10_000_000}
	s, err := New(testSigner(t), []RPC{nd})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Send(context.Background(), "M1", tx()); err != nil { // nonce 5, accepted, then dropped: never mined
		t.Fatal(err)
	}
	now := time.Now()
	w := &Watcher{RPC: &rcNode{rcs: map[string]string{}}, Now: func() time.Time { return now }, NativeUSD: func() float64 { return 4000 },
		Token: priced(), Timeout: time.Minute, Dropped: func(Pending) { s.Nonces.Resync() }}
	w.Add(s.TakePending()...)
	now = now.Add(2 * time.Minute)
	if res, _ := w.Poll(context.Background()); len(res) != 1 || res[0].Status != "not-included" {
		t.Fatalf("want not-included, got %+v", res)
	}
	if err := s.Send(context.Background(), "M1", tx()); err != nil {
		t.Fatal(err)
	}
	if got := nd.got[len(nd.got)-1].Nonce(); got != 5 { // the chain still says 5
		t.Fatalf("next tx has nonce %d: stuck behind the dropped nonce 5", got)
	}
}
