package validity

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/strategy"
)

// W6.6b flag 3 (results/65): lane time-sharing for SVR leftover plans.
//
//	primary round r at T ──────────────► T + 30 s (cutoffTime): the price turns public, the slot is never written
//	          │ SVR plan: Cond.Until = T + 30, Cond.Share                │
//	lane 1  [ normal plan A ]─►[ SVR plan (borrowed) ]───────────────────┴─►[ A again (from the queue) ]
//	lane 2  [ normal plan B ]   untouched: at most half of the lanes (min 1) are lent at one time
//
// Never looser than before: the replacement still needs tip and max fee >= 1.1 x the old ones, <= the bid cap.

// stx: a shared SVR plan (window end `until`, unix s) built at block `head` with time 1,000.
func stx(key string, head uint64, prio int64, tipWei, until uint64) strategy.Tx {
	tx := gtx(key, head, prio, tipWei)
	c := tx.Cond.(*Cond)
	c.Head.Timestamp, c.Until, c.Share = 1_000, until, true
	tx.Deadline = until
	return tx
}

// The block bound of a windowed plan ends at Until (2 s spare for clock skew), not at head + the 20 s expiry,
// and it is one park: nothing parks it again after.
func TestShareWindowIsTheBlockBound(t *testing.T) {
	f := &fake{nonces: map[string]uint64{a0: 7}, store: map[string]string{}}
	s, _ := NewSender(f, f, signers(t, k0))
	s.now = func() time.Time { return time.Unix(1_000, 0) }
	ctx := context.Background()
	// 2 s blocks (test default). Until 1,014: (14 - 2) s / 2 s = 6 blocks -> bound 106 (the plain expiry would be 110)
	if err := s.Send(ctx, "M1", stx("svr", 100, 50, 16*gwei, 1_014)); err != nil {
		t.Fatal(err)
	}
	if w := s.Waiting(); len(w) != 1 || w[0].MaxBlock != 106 {
		t.Fatalf("bound %+v, hand 100 + 6", w)
	}
	// Until 1,030: longer than the 20 s expiry, still ONE park: (30 - 2) / 2 = 14 blocks
	s2, _ := NewSender(f, f, signers(t, k1))
	s2.now = s.now
	if err := s2.Send(ctx, "M1", stx("svr30", 100, 50, 16*gwei, 1_030)); err != nil {
		t.Fatal(err)
	}
	if w := s2.Waiting(); w[0].MaxBlock != 114 {
		t.Fatalf("bound %d, hand 100 + 14", w[0].MaxBlock)
	}
	// 5 s after the head (10 s to go, 2 s spare): 100 + 2 blocks since + 4 = 106 again; 0 blocks left = refused
	s3, _ := NewSender(f, f, signers(t, k1))
	s3.now = func() time.Time { return time.Unix(1_013, 0) }
	if err := s3.Send(ctx, "M1", stx("late", 100, 50, 16*gwei, 1_014)); !errors.Is(err, ErrWindow) || len(s3.Waiting()) != 0 {
		t.Fatalf("a window that is over is never parked: %v", err)
	}
	// expired unused at its bound -> not parked again (the window is over), the lane is free for the normal plans
	s.now = func() time.Time { return time.Unix(1_013, 0) }
	rs, _ := s.Settle(ctx, 107)
	if len(rs) != 1 || rs[0].Included {
		t.Fatalf("settle %+v", rs)
	}
	n := len(f.sent)
	s.Refill(ctx, chain.Header{Number: 107, Timestamp: 1_013, BaseFee: 5_000_000}, rs)
	if len(f.sent) != n || len(s.Waiting()) != 0 || s.Queued() != 0 {
		t.Fatalf("no re-park after the window: sent %d waiting %d queued %d", len(f.sent)-n, len(s.Waiting()), s.Queued())
	}
	if ok, why := s.Repark(ctx, chain.Header{Number: 107, Timestamp: 1_013, BaseFee: 5_000_000}, rs[0]); ok {
		t.Fatalf("Repark after the window: %v %q", ok, why)
	}
}

// A shared plan borrows the weakest NORMAL lane even with a LOWER priority (no 1.5 x margin), by the pool's
// replacement rule: tip = max(16, 15.5 x 1.1 + 1 wei) = 17,050,000,001 wei. Only one of two lanes is lent.
func TestShareBorrowsALane(t *testing.T) {
	f, s := twoBusyLanes(t, 23*gwei) // lane 1 "weak" (priority 100), lane 2 "mid" (400), both at 15.5 gwei
	s.now = func() time.Time { return time.Unix(1_000, 0) }
	ctx := context.Background()
	if err := s.Send(ctx, "M1", stx("svr-a", 105, 50, 16*gwei, 1_030)); err != nil {
		t.Fatalf("a shared plan must borrow the weakest normal lane: %v", err)
	}
	g := f.sent[2]
	if fromOf(t, g) != a0 || g.Nonce() != 7 || g.GasTipCap().Uint64() != 17_050_000_001 {
		t.Fatalf("lane 1, same nonce, tip 17.05 gwei: from %s nonce %d tip %s", fromOf(t, g), g.Nonce(), g.GasTipCap())
	}
	if ks := parkedKeys(s); len(ks) != 2 || ks[0] != "svr-a" || ks[1] != "mid" || s.Queued() != 1 {
		t.Fatalf("lanes %v queued %d: the normal plan waits in the queue", ks, s.Queued())
	}
	// a 2nd shared plan (not 1.5 x better than the parked shared one): the other lane is NOT lent (max 1 of 2)
	if err := s.Send(ctx, "M1", stx("svr-b", 105, 60, 16*gwei, 1_030)); !errors.Is(err, ErrNoLane) || parkedKeys(s)[1] != "mid" {
		t.Fatalf("at most half of the lanes are lent: %v lanes %v", err, parkedKeys(s))
	}
	// the normal 1.5 x rule still works among shared plans: 200 >= 1.5 x 50 replaces svr-a, never "mid"
	if err := s.Send(ctx, "M1", stx("svr-c", 105, 200, 16*gwei, 1_030)); err != nil || parkedKeys(s)[0] != "svr-c" || parkedKeys(s)[1] != "mid" {
		t.Fatalf("a clearly better shared plan replaces the shared one: %v lanes %v", err, parkedKeys(s))
	}
}

// The fee rules of a replacement are not loosened: a normal tx parked at 22 gwei cannot be replaced under the
// 23 gwei cap (22 x 1.1 = 24.2), so the shared plan waits in the queue.
func TestShareNeverBreaksTheBidCap(t *testing.T) {
	f := &fake{nonces: map[string]uint64{a0: 7}, store: map[string]string{}, bumpPct: 110}
	s, _ := NewSender(f, f, signers(t, k0))
	s.TipCapWei = 23 * gwei
	s.now = func() time.Time { return time.Unix(1_000, 0) }
	ctx := context.Background()
	if err := s.Send(ctx, "M1", gtx("normal", 100, 400, 22*gwei)); err != nil {
		t.Fatal(err)
	}
	if err := s.Send(ctx, "M1", stx("svr", 105, 50, 16*gwei, 1_030)); !errors.Is(err, ErrNoLane) || len(f.sent) != 1 || s.Queued() != 1 {
		t.Fatalf("above the cap: %v sent %d queued %d", err, len(f.sent), s.Queued())
	}
	// preemption off (no bid cap set) = no lending either
	f2, s2 := twoBusyLanes(t, 0)
	s2.now = s.now
	if err := s2.Send(ctx, "M1", stx("svr", 105, 50, 16*gwei, 1_030)); !errors.Is(err, ErrNoLane) || len(f2.sent) != 2 {
		t.Fatalf("preemption off: %v", err)
	}
}

// Refill: a free lane goes to a queued shared plan before a higher-priority normal one (while fewer than
// half of the lanes are lent); with a shared tx already parked the order is the plain priority again.
func TestRefillLendsOneLane(t *testing.T) {
	f := &fake{nonces: map[string]uint64{a0: 7, a1: 3}, store: map[string]string{}}
	s, _ := NewSender(f, f, signers(t, k0, k1))
	s.now = func() time.Time { return time.Unix(1_000, 0) }
	ctx := context.Background()
	head := chain.Header{Number: 100, Timestamp: 1_000, BaseFee: 5_000_000}
	s.mu.Lock()
	for _, tx := range []strategy.Tx{gtx("n-900", 100, 900, 16*gwei), gtx("n-800", 100, 800, 16*gwei),
		stx("svr-50", 100, 50, 16*gwei, 1_030), stx("svr-40", 100, 40, 16*gwei, 1_030)} {
		tx.Deadline = max(tx.Deadline, 1_030)
		if !tx.Cond.(*Cond).Share {
			tx.Deadline = 1_360
		}
		s.enqueue("M1", tx, tx.Cond.(*Cond))
	}
	s.mu.Unlock()
	s.Refill(ctx, head, nil)
	ks := parkedKeys(s)
	if len(ks) != 2 || !((ks[0] == "svr-50" && ks[1] == "n-900") || (ks[0] == "n-900" && ks[1] == "svr-50")) {
		t.Fatalf("lanes %v: one lent to the best shared plan, one to the best normal plan", ks)
	}
	if s.Queued() != 2 {
		t.Fatalf("queued %d: n-800 and svr-40 wait", s.Queued())
	}
}
