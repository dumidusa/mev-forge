package validity

// AUDIT 2026-11 area A4 (docs/AUDIT_2026-11.md): one test per finding, each failed before its fix.

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/strategy"
)

// A4-1: the kill switch must also stop RE-PARKS. Refill re-sends old calldata without the Runner, so a
// module killed by a loss kept parking its queued / expired plans until their contract deadline (360 s).
func TestRefillAsksTheRunnerFirst(t *testing.T) {
	f := &fake{nonces: map[string]uint64{a0: 7}}
	s, _ := NewSender(f, f, signers(t, k0))
	ctx := context.Background()
	tx := ptx("m:u1", 100, 5)
	tx.Deadline = 1_360
	if err := s.Send(ctx, "M1", tx); err != nil {
		t.Fatal(err)
	}
	q := ptx("m:u2", 100, 9) // no lane: queued for the next free one
	q.Deadline = 1_360
	if err := s.Send(ctx, "M1", q); !errors.Is(err, ErrNoLane) || s.Queued() != 1 {
		t.Fatalf("queued: %v", err)
	}
	rs, _ := s.Settle(ctx, 111)
	if len(rs) != 1 || rs[0].Included {
		t.Fatalf("expired unused: %+v", rs)
	}
	var asked []string
	s.Allow = func(module string, p strategy.Plan) string { // the Runner: M1 was killed meanwhile
		asked = append(asked, module)
		return "killed: loss today above the limit"
	}
	s.now = func() time.Time { return time.Unix(1_022, 0) } // the head is fresh (the deadline guard counts from the clock)
	notes := s.Refill(ctx, chain.Header{Number: 111, Timestamp: 1_022, BaseFee: 5_000_000}, rs)
	if len(f.sent) != 1 || len(s.Waiting()) != 0 {
		t.Fatalf("a killed module must park nothing again: %d txs sent, %d waiting", len(f.sent), len(s.Waiting()))
	}
	if len(asked) != 2 || s.Queued() != 0 || len(notes) != 2 || !strings.Contains(notes[0], "killed") {
		t.Fatalf("both candidates asked and dropped with the reason: asked %v queued %d notes %v", asked, s.Queued(), notes)
	}
	// Repark (the single-tx path) asks too
	if ok, why := s.Repark(ctx, chain.Header{Number: 111, Timestamp: 1_022, BaseFee: 5_000_000}, rs[0]); ok || !strings.Contains(why, "killed") {
		t.Fatalf("repark: %v %q", ok, why)
	}
	// allowed again -> parks as before
	s.Allow = func(string, strategy.Plan) string { return "" }
	if ok, why := s.Repark(ctx, chain.Header{Number: 111, Timestamp: 1_022, BaseFee: 5_000_000}, rs[0]); !ok {
		t.Fatalf("allowed: %q", why)
	}
}

// A4-3: Settle decided "included or not" from the nonce at "latest". A node one block behind still answers
// the old nonce -> a tx that LANDED is booked as "expired unused": its receipt is never read, so its gas /
// loss never reaches the Runner (kill switch and day limits blind). The nonce must be read AT the settle
// block (> the bound): a node that does not have that block yet answers an error, and the lane just waits.
func TestSettleReadsTheNonceAtItsBlock(t *testing.T) {
	f := &fake{nonces: map[string]uint64{a0: 7}}
	s, _ := NewSender(f, f, signers(t, k0))
	ctx := context.Background()
	if err := s.Send(ctx, "M1", vtx("m:u1", 100)); err != nil {
		t.Fatal(err)
	}
	f.nonces[a0] = 8                   // promoted and landed in block 110
	f.stale = map[string]uint64{a0: 7} // ... but the node behind "latest" has not seen it
	rs, err := s.Settle(ctx, 111)
	if err != nil || len(rs) != 1 || !rs[0].Included {
		t.Fatalf("a landed tx must settle as included: %+v %v", rs, err)
	}
	if got := f.tags[len(f.tags)-1]; got != "0x6f" {
		t.Fatalf("nonce read at tag %q, want the settle block 0x6f (111)", got)
	}
}

// A4-5: Base makes a block every 200 ms (OBSERVED 2026-11-07 and 2026-11-10: 1,000 blocks in 200 s). The
// sender counted in 2 s blocks: bound = head + 10 = 2 s (the tx was dead most of the time, or refused as
// "expired" because the plan's block was already 10 blocks old), and at most 29 blocks = 5.8 s.
// base/base txpool validity.rs: max bound = 60 s x 1000 / block interval = 300 blocks ahead.
func TestExpiryFollowsTheBlockTime(t *testing.T) {
	f := &fake{nonces: map[string]uint64{a0: 7}}
	s, _ := NewSender(f, f, signers(t, k0))
	s.BlockMs = 200
	ctx := context.Background()
	if err := s.Send(ctx, "M1", vtx("m:u1", 1_000)); err != nil {
		t.Fatal(err)
	}
	if p := s.Waiting(); len(p) != 1 || p[0].MaxBlock != 1_100 { // 20 s = 100 blocks
		t.Fatalf("bound %+v, want head + 100 blocks (20 s)", p)
	}
	// 20 s + 2 s spare before the contract deadline: 1,000 + 22 = 1,022 is too late, 1,023 is not
	s.now = func() time.Time { return time.Unix(1_000, 0) } // a fresh head
	tx := vtx("m:u1", 1_000)
	tx.Deadline = 1_022
	if !s.tooLate(chain.Header{Timestamp: 1_000}, tx) {
		t.Fatal("deadline 22 s away: a 20 s bound + 2 s spare is too late")
	}
	tx.Deadline = 1_023
	if s.tooLate(chain.Header{Timestamp: 1_000}, tx) {
		t.Fatal("deadline 23 s away is fine (the old rule said 2 x 100 + 2 = 202 s)")
	}
	s2, _ := NewSender(f, f, signers(t, k1))
	s2.BlockMs, s2.ExpiryBlocks = 200, 290 // 58 s
	if err := s2.Send(ctx, "M1", vtx("z", 1)); err != nil {
		t.Fatalf("58 s = 290 blocks is inside Base's window: %v", err)
	}
	s3, _ := NewSender(f, f, signers(t, k1))
	s3.BlockMs, s3.ExpiryBlocks = 200, 291
	if err := s3.Send(ctx, "M1", vtx("y", 1)); !errors.Is(err, ErrExpiry) {
		t.Fatalf("above 58 s: %v", err)
	}
}

// A4-6: no ANSWER from the sequencer (timeout) is not a refusal: the tx may be parked. The lane was freed,
// so a tx that then fired was never settled or booked. Now the lane stays taken until the bound and the
// nonce decides. A real refusal (a JSON-RPC error) still frees the lane at once.
func TestNoAnswerKeepsTheLane(t *testing.T) {
	f := &fake{nonces: map[string]uint64{a0: 7}, hang: true}
	s, _ := NewSender(f, f, signers(t, k0))
	ctx := context.Background()
	if err := s.Send(ctx, "M1", vtx("m:u1", 100)); err != nil {
		t.Fatalf("maybe parked = treated as parked: %v", err)
	}
	if w := s.Waiting(); len(w) != 1 || w[0].MaxBlock != 110 || w[0].Nonce != 7 {
		t.Fatalf("the lane must stay taken: %+v", w)
	}
	f.nonces[a0] = 8 // it was parked, fired and landed
	if rs, _ := s.Settle(ctx, 111); len(rs) != 1 || !rs[0].Included {
		t.Fatalf("settled by the nonce: %+v", rs)
	}
	f.hang, f.reject = false, "insufficient funds for gas * price + value"
	if err := s.Send(ctx, "M1", vtx("m:u2", 111)); err == nil || len(s.Waiting()) != 0 {
		t.Fatalf("a refusal frees the lane: %v", err)
	}
}

func TestMaxFeeWei(t *testing.T) {
	// 4 x 0.005 gwei + 20 gwei = 20.02 gwei
	if got := MaxFeeWei(5_000_000, 0, 20_000_000_000).String(); got != "20020000000" {
		t.Fatal(got)
	}
	if got := MaxFeeWei(5_000_000, 2, 1).String(); got != "10000001" {
		t.Fatal(got)
	}
}
