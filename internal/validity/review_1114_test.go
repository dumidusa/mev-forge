package validity

import (
	"context"
	"errors"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/ethereum/go-ethereum/core/types"
)

// Adversarial review 2026-11-14 of the live-path commits (2 lanes, lane clamp, round roll, RPC pool).

const a1 = "0x70997970c51812dc3a010c7d01b50e0d17dc79c8" // Anvil test key #1

func fromOf(t *testing.T, tx *types.Transaction) string {
	t.Helper()
	from, err := types.Sender(types.LatestSignerForChainID(big.NewInt(8453)), tx)
	if err != nil {
		t.Fatal(err)
	}
	return strings.ToLower(from.Hex())
}

// R1 (2 lanes x lane clamp): Send took the FIRST free lane and clamped the bid to that wallet only. A first lane
// that just paid a win's gas (or was funded less) made every plan fail ErrLanePoor, or bid less, while the second
// lane sat free with enough ETH. Hand numbers as TestTipClampedToTheLaneBalance: limit 900k, base 0.005 gwei x 4.
func TestClampUsesTheLaneThatAffordsTheBid(t *testing.T) {
	ctx := context.Background()
	send := func(bal0, bal1 string, tip uint64) (*fake, *Sender, error) {
		f := &fake{nonces: map[string]uint64{a0: 7, a1: 3}, bal: map[string]string{a0: bal0, a1: bal1}}
		s, err := NewSender(f, f, signers(t, k0, k1))
		if err != nil {
			t.Fatal(err)
		}
		s.ClampToBalance = true
		tx := vtx("m:u", 100)
		tx.MaxPriorityWei = tip
		return f, s, s.Send(ctx, "M1", tx)
	}
	// lane 1 cannot pay even the base fee part; lane 2 holds 0.01 ETH: the plan goes out on lane 2, bid untouched
	f, s, err := send("0x10", "0x2386f26fc10000", 1_000_000_000)
	if err != nil || len(f.sent) != 1 {
		t.Fatalf("a poor first lane must not stop the park while lane 2 can pay: %v (sent %d)", err, len(f.sent))
	}
	if fromOf(t, f.sent[0]) != a1 || f.sent[0].Nonce() != 3 || f.sent[0].GasTipCap().Uint64() != 1_000_000_000 {
		t.Fatalf("from %s nonce %d tip %s, want lane 2 (%s), nonce 3, tip 1 gwei", fromOf(t, f.sent[0]), f.sent[0].Nonce(), f.sent[0].GasTipCap(), a1)
	}
	if w := s.Waiting(); len(w) != 1 || w[0].Lane != 1 {
		t.Fatalf("waiting %+v, want one tx on lane index 1", w)
	}
	// the poor lane is free again (its reservation was dropped): a later plan that it affords can use it
	f.bal[a0] = "0x2386f26fc10000"
	if err := s.Send(ctx, "M1", vtx("m:u2", 100)); err != nil || fromOf(t, f.sent[1]) != a0 {
		t.Fatalf("lane 1 must be free for the next plan: %v", err)
	}

	// lane 1 affords only 11.09 gwei of the 50 gwei bid, lane 2 (0.1 ETH) the whole bid: bid 50 gwei on lane 2
	f, _, err = send("0x2386f26fc10000", "0x16345785d8a0000", 50_000_000_000)
	if err != nil || len(f.sent) != 1 {
		t.Fatal(err)
	}
	if fromOf(t, f.sent[0]) != a1 || f.sent[0].GasTipCap().Uint64() != 50_000_000_000 {
		t.Fatalf("from %s tip %s, want the whole 50 gwei bid on lane 2", fromOf(t, f.sent[0]), f.sent[0].GasTipCap())
	}

	// both lanes clamp: the one that affords MORE carries the bid (lane 2: 0.02 ETH -> 22,222,222,222 - 20,000,000)
	f, _, err = send("0x2386f26fc10000", "0x470de4df820000", 50_000_000_000)
	if err != nil || fromOf(t, f.sent[0]) != a1 || f.sent[0].GasTipCap().Uint64() != 22_202_222_222 {
		t.Fatalf("%v from %s tip %s, want lane 2 at 22,202,222,222 wei", err, fromOf(t, f.sent[0]), f.sent[0].GasTipCap())
	}

	// no lane can pay: refused, nothing sent, and no lane stays reserved
	f, s, err = send("0x10", "0x10", 1_000_000_000)
	if !errors.Is(err, ErrLanePoor) || len(f.sent) != 0 {
		t.Fatalf("two poor lanes: %v sent %d", err, len(f.sent))
	}
	s.ClampToBalance = false
	if err := s.Send(ctx, "M1", vtx("m:u3", 100)); err != nil || fromOf(t, f.sent[0]) != a0 {
		t.Fatalf("a refused park must free every lane it looked at: %v", err)
	}
}

// R3 (RPC pool x nonce): after a win Settle reads the lane's nonce AT the settle block (8). The next park read it
// at "latest", which an overflow / benched-main endpoint a few blocks behind still answers with 7: the tx was
// signed with the spent nonce (refused "nonce too low" = the best queued plan dropped; or parked dead and later
// booked as INCLUDED). A nonce the sender has seen can never go back.
func TestParkAfterAWinNeverSignsTheSpentNonce(t *testing.T) {
	f := &fake{nonces: map[string]uint64{a0: 7}}
	s, _ := NewSender(f, f, signers(t, k0))
	ctx := context.Background()
	if err := s.Send(ctx, "M1", vtx("m:u1", 100)); err != nil {
		t.Fatal(err)
	}
	f.nonces[a0] = 8 // promoted and landed
	if rs, err := s.Settle(ctx, 111); err != nil || len(rs) != 1 || !rs[0].Included {
		t.Fatalf("settle: %v %+v", err, rs)
	}
	f.stale = map[string]uint64{a0: 7} // the endpoint that answers "latest" now lags behind the settle block
	if err := s.Send(ctx, "M1", vtx("m:u2", 111)); err != nil {
		t.Fatal(err)
	}
	if got := f.sent[1].Nonce(); got != 8 {
		t.Fatalf("the park after a win signed nonce %d, want 8 (7 is spent: Settle saw 8)", got)
	}
}

// R4 (stale head x contract deadline): the block bound counts from the CLOCK (W6 day 1 fix) but the deadline guard
// counted from the head's timestamp. A head that is 15 s old (a lagging pool endpoint answers "latest", or the tick's
// own reads were throttled) passed the guard: 1,000 + 20 + 2 = 1,022 < 1,030, while the bound really ends at block
// 1,000 + 75 + 100 = time 1,035 > the contract deadline 1,030 -> the tx can fire late and revert Expired (gas + tip
// paid, a revert for the kill switch).
func TestDeadlineGuardCountsFromNowNotFromAStaleHead(t *testing.T) {
	f := &fake{nonces: map[string]uint64{a0: 7}}
	s, _ := NewSender(f, f, signers(t, k0))
	s.BlockMs = 200
	s.now = func() time.Time { return time.Unix(1_015, 0) }
	head := chain.Header{Number: 1_000, Timestamp: 1_000, BaseFee: 5_000_000} // 15 s old
	tx := vtx("m:u", 900)
	tx.Deadline = 1_030
	if !s.tooLate(head, tx) {
		t.Fatal("bound ends at 1,015 + 20 = 1,035 > deadline 1,030: too late to park")
	}
	s.mu.Lock()
	s.queue["m:u"] = queued{tx: tx, module: "M1"}
	s.mu.Unlock()
	s.Refill(context.Background(), head, nil)
	if len(f.sent) != 0 {
		t.Fatalf("parked a tx whose bound (block %s) ends after its contract deadline", f.preds[0][len(f.preds[0])-1].Params["value"])
	}
	// a fresh head: 1,015 + 20 + 2 = 1,037 < 1,040 -> still parks
	tx.Deadline = 1_040
	fresh := chain.Header{Number: 1_075, Timestamp: 1_015, BaseFee: 5_000_000}
	if s.tooLate(fresh, tx) {
		t.Fatal("a fresh head with 3 s to spare is not too late")
	}
}
