package validity

import (
	"context"
	"strings"
	"testing"

	"github.com/dumidu/mev-sim/internal/chain"
)

// Live census 2026-11-14: "validity: v:… not parked: storage read: eth_getStorageAt: still rate-limited after 20
// waits". Refill could not READ a plan's predicates (the RPC was throttled) and threw the plan away; the scanner
// does not hand that position again for 1500 blocks (5 min) -> no waiting tx for it while the price moves.
// A plan we could not check is not parked blind, but it stays a candidate for the next tick.
func TestRefillKeepsAPlanItCouldNotCheck(t *testing.T) {
	f := &fake{nonces: map[string]uint64{a0: 7}, store: map[string]string{}}
	s, _ := NewSender(f, f, signers(t, k0))
	ctx := context.Background()
	if err := s.Send(ctx, "M1", ptx("first", 100, 100)); err != nil {
		t.Fatal(err)
	}
	_ = s.Send(ctx, "M1", ptx("good", 101, 500)) // no lane: queued
	rs, _ := s.Settle(ctx, 111)                  // "first" expired unused
	if len(rs) != 1 || s.Queued() != 1 {
		t.Fatalf("setup: %d results, %d queued", len(rs), s.Queued())
	}

	f.failStorage = true // the RPC is throttled: no predicate can be read
	notes := s.Refill(ctx, chain.Header{Number: 111, BaseFee: 5_000_000}, rs)
	if len(s.Waiting()) != 0 || len(f.sent) != 1 {
		t.Fatalf("nothing may be parked blind: waiting %d, sent %d", len(s.Waiting()), len(f.sent))
	}
	if s.Queued() != 2 {
		t.Fatalf("both plans must stay candidates for the next tick, queued %d (notes %v)", s.Queued(), notes)
	}
	for _, n := range notes {
		if !strings.Contains(n, "kept") {
			t.Fatalf("the note must say the plan is kept: %q", n)
		}
	}

	f.failStorage = false // the RPC answers again: the best plan takes the lane, nothing was lost
	s.Refill(ctx, chain.Header{Number: 112, BaseFee: 5_000_000}, nil)
	if got := parkedKeys(s); len(got) != 1 || got[0] != "good" || s.Queued() != 1 {
		t.Fatalf("after the RPC is back: parked %v, queued %d", got, s.Queued())
	}
}

// A park that runs out of time BEFORE the sequencer call (the live tick's limit, a plan's deadline) sent nothing:
// the lane must be free at once. Before, the dead context reached the sequencer call, its error counted as "no
// answer: the tx may be parked", and the lane stayed blocked for the whole expiry (20 s) with nothing in it.
func TestOutOfTimeBeforeTheSequencerFreesTheLane(t *testing.T) {
	f := &fake{nonces: map[string]uint64{a0: 7}, store: map[string]string{}}
	s, _ := NewSender(f, f, signers(t, k0))
	dead, cancel := context.WithCancel(context.Background())
	cancel()
	err := s.Send(dead, "M1", ptx("late", 100, 100))
	if err == nil || !strings.HasPrefix(err.Error(), "not sent: ") {
		t.Fatalf("out of time before the send: want a \"not sent\" error, got %v", err)
	}
	if len(f.sent) != 0 || len(s.Waiting()) != 0 {
		t.Fatalf("nothing may reach the sequencer and no lane may be held: sent %d, waiting %d", len(f.sent), len(s.Waiting()))
	}
	if err := s.Send(context.Background(), "M1", ptx("next", 101, 100)); err != nil {
		t.Fatalf("the lane must be free for the next plan: %v", err)
	}
}
