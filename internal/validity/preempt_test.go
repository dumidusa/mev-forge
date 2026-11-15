package validity

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dumidu/mev-sim/internal/strategy"
	"github.com/ethereum/go-ethereum/core/types"
)

// Lane PREEMPTION (2026-11-14). Every lane busy + a new plan clearly better than the weakest parked one:
//
//	lane 1  [ weak   tip 15.5 ]  ──►  [ strong  tip 17.05+ ]   same wallet, same nonce, re-signed
//	lane 2  [ mid    tip 15.5 ]       [ mid     tip 15.5  ]   untouched
//	queue   [ ]                       [ weak ]                 it can come back at the next free lane
//
// The fake sequencer enforces the pool's replacement rule (tip AND max fee >= 1.1 x the old ones).

const (
	gwei = uint64(1_000_000_000)
	a1   = "0x70997970c51812dc3a010c7d01b50e0d17dc79c8" // wallet of k1
)

// gtx: a waiting plan with a lane priority and a tip in wei (base fee 0.005 gwei -> max fee = 0.02 gwei + tip).
func gtx(key string, head uint64, prio int64, tipWei uint64) strategy.Tx {
	tx := ptx(key, head, prio)
	tx.MaxPriorityWei = tipWei
	return tx
}

func fromOf(t *testing.T, tx *types.Transaction) string {
	a, err := types.Sender(types.LatestSignerForChainID(big.NewInt(8453)), tx)
	if err != nil {
		t.Fatal(err)
	}
	return strings.ToLower(a.Hex())
}

// two lanes, both busy at the 15.5 gwei floor: "weak" (priority 100) on lane 1 (nonce 7), "mid" (400) on lane 2
func twoBusyLanes(t *testing.T, capWei uint64) (*fake, *Sender) {
	f := &fake{nonces: map[string]uint64{a0: 7, a1: 3}, store: map[string]string{}, bumpPct: 110}
	s, err := NewSender(f, f, signers(t, k0, k1))
	if err != nil {
		t.Fatal(err)
	}
	s.TipCapWei = capWei
	ctx := context.Background()
	if err := s.Send(ctx, "M1", gtx("weak", 100, 100, 15_500_000_000)); err != nil {
		t.Fatal(err)
	}
	if err := s.Send(ctx, "M1", gtx("mid", 100, 400, 15_500_000_000)); err != nil {
		t.Fatal(err)
	}
	return f, s
}

// Hand numbers (EXACT): old tip 15.5 gwei, old max fee 4 x 0.005 + 15.5 = 15.52 gwei.
//
//	new tip     = max(plan 16.0, 15.5 x 1.1 + 1 wei)  = 17,050,000,001 wei
//	new max fee = max(0.02 + 17.05.., 15.52 x 1.1 + 1) = 17,072,000,001 wei   (the max-fee floor binds)
func TestPreemptReplacesTheWeakestParked(t *testing.T) {
	f, s := twoBusyLanes(t, 23*gwei)
	ctx := context.Background()
	weak := s.Waiting()[0]
	if weak.Key != "weak" || weak.TipWei != 15_500_000_000 || weak.MaxFeeWei != 15_520_000_000 {
		t.Fatalf("a parked tx remembers what it carries: %+v", weak)
	}
	if err := s.Send(ctx, "M1", gtx("strong", 105, 900, 16*gwei)); err != nil {
		t.Fatalf("a clearly better plan must replace the weakest parked tx at once: %v", err)
	}
	g := f.sent[2]
	if fromOf(t, g) != a0 || g.Nonce() != 7 {
		t.Fatalf("same lane, same nonce: from %s nonce %d", fromOf(t, g), g.Nonce())
	}
	if g.GasTipCap().Uint64() != 17_050_000_001 || g.GasFeeCap().Uint64() != 17_072_000_001 {
		t.Fatalf("tip %s max fee %s, want 17050000001 / 17072000001", g.GasTipCap(), g.GasFeeCap())
	}
	if len(f.replaced) != 1 || f.replaced[0] != fmt.Sprintf("0x%x", weak.Hash) {
		t.Fatalf("the sequencer must have thrown out the old tx: %v", f.replaced)
	}
	// journal view: the old hash is gone, the new one is pending, "mid" is untouched, "weak" waits in the queue
	w := s.Waiting()
	if len(w) != 2 || w[0].Key != "strong" || w[0].Hash != [32]byte(g.Hash()) || w[0].Lane != 0 || w[0].Nonce != 7 ||
		w[0].TipWei != 17_050_000_001 || w[0].MaxBlock != 115 || w[0].Old != nil || w[1].Key != "mid" {
		t.Fatalf("lanes after the preemption: %+v", w)
	}
	if s.Queued() != 1 || s.Preempted != 1 {
		t.Fatalf("the preempted plan is queued, not lost: queued %d preempted %d", s.Queued(), s.Preempted)
	}
	// Settle: the lane's nonce moves -> the NEW hash is the included one; nothing is reported for the old hash
	f.nonces[a0] = 8
	rs, err := s.Settle(ctx, 116)
	if err != nil || len(rs) != 2 {
		t.Fatalf("settle: %v %+v", err, rs)
	}
	for _, r := range rs {
		if r.Hash == weak.Hash || (r.Key == "strong") != r.Included {
			t.Fatalf("settle result %s included %v hash %x", r.Key, r.Included, r.Hash[:4])
		}
	}
}

func TestPreemptOnlyForAClearlyBetterPlan(t *testing.T) {
	f, s := twoBusyLanes(t, 23*gwei)
	ctx := context.Background()
	// 140 vs the weakest 100: better, not CLEARLY better (< 1.5 x, ASSUMED margin): no churn, queued
	if err := s.Send(ctx, "M1", gtx("bit-better", 105, 140, 16*gwei)); !errors.Is(err, ErrNoLane) || len(f.sent) != 2 || s.Queued() != 1 {
		t.Fatalf("not clearly better: %v sent %d queued %d", err, len(f.sent), s.Queued())
	}
	// aged: "weak" held lanes for 30 min -> 100 / 4 = 25; now 140 is clearly better
	s.mu.Lock()
	s.firstPark["weak"] = time.Now().Add(-30 * time.Minute)
	s.mu.Unlock()
	if err := s.Send(ctx, "M1", gtx("bit-better", 106, 140, 16*gwei)); err != nil || parkedKeys(s)[0] != "bit-better" {
		t.Fatalf("the AGED priority decides: %v %v", err, parkedKeys(s))
	}
	// no bid cap configured = preemption off (tests, the e2e tool)
	f2, s2 := twoBusyLanes(t, 0)
	if err := s2.Send(ctx, "M1", gtx("strong", 105, 900, 16*gwei)); !errors.Is(err, ErrNoLane) || len(f2.sent) != 2 {
		t.Fatalf("no cap = no preemption: %v", err)
	}
}

// the bump may never go above the bid cap: 21 gwei x 1.1 = 23.1 > 23 -> do not preempt
func TestPreemptNeverAboveTheBidCap(t *testing.T) {
	f := &fake{nonces: map[string]uint64{a0: 7}, bumpPct: 110}
	s, _ := NewSender(f, f, signers(t, k0))
	s.TipCapWei = 23 * gwei
	ctx := context.Background()
	if err := s.Send(ctx, "M1", gtx("weak", 100, 100, 21*gwei)); err != nil {
		t.Fatal(err)
	}
	before := s.Waiting()[0].Hash
	err := s.Send(ctx, "M1", gtx("strong", 105, 900, 23*gwei))
	if !errors.Is(err, ErrNoLane) || !strings.Contains(err.Error(), "cap") {
		t.Fatalf("bump above the cap: %v", err)
	}
	if len(f.sent) != 1 || s.Waiting()[0].Hash != before || s.Queued() != 1 || s.Preempted != 0 {
		t.Fatalf("nothing sent, the parked tx stays, the plan is queued: sent %d queued %d", len(f.sent), s.Queued())
	}
	// 20.9 gwei x 1.1 = 22.99 <= 23: allowed, and the plan's own higher tip (23) is used
	f = &fake{nonces: map[string]uint64{a0: 7}, bumpPct: 110}
	s, _ = NewSender(f, f, signers(t, k0))
	s.TipCapWei = 23 * gwei
	_ = s.Send(ctx, "M1", gtx("weak", 100, 100, 20_900_000_000))
	if err := s.Send(ctx, "M1", gtx("strong", 105, 900, 23*gwei)); err != nil || f.sent[1].GasTipCap().Uint64() != 23*gwei {
		t.Fatalf("bump inside the cap: %v", err)
	}
}

// never above what the lane affords (affordableTip). Gas limit 900k, max fee floor 0.02 gwei.
//
//	lane holds 900k x 16.02 gwei -> room for a 16.0 gwei tip < the 17.05 it needs -> no preemption
//	lane holds 900k x 18.02 gwei -> the plan's 23 gwei is clamped to 18.0 (>= 17.05) -> preempt at 18.0
func TestPreemptNeverAboveWhatTheLaneAffords(t *testing.T) {
	bal := func(perGasWei uint64) string {
		return fmt.Sprintf("0x%x", new(big.Int).Mul(big.NewInt(900_000), new(big.Int).SetUint64(perGasWei)))
	}
	f := &fake{nonces: map[string]uint64{a0: 7}, bumpPct: 110, bal: map[string]string{a0: bal(16_020_000_000)}}
	s, _ := NewSender(f, f, signers(t, k0))
	s.TipCapWei, s.ClampToBalance = 23*gwei, true
	ctx := context.Background()
	if err := s.Send(ctx, "M1", gtx("weak", 100, 100, 15_500_000_000)); err != nil {
		t.Fatal(err)
	}
	if err := s.Send(ctx, "M1", gtx("strong", 105, 900, 23*gwei)); !errors.Is(err, ErrNoLane) || len(f.sent) != 1 {
		t.Fatalf("the lane cannot pay the bump: %v sent %d", err, len(f.sent))
	}
	f.mu.Lock()
	f.bal[a0] = bal(18_020_000_000)
	f.mu.Unlock()
	if err := s.Send(ctx, "M1", gtx("strong", 106, 900, 23*gwei)); err != nil {
		t.Fatal(err)
	}
	g := f.sent[1]
	if g.GasTipCap().Uint64() != 18*gwei || g.GasFeeCap().Uint64() != 18_020_000_000 {
		t.Fatalf("tip %s max fee %s, want 18 gwei / 18.02 gwei", g.GasTipCap(), g.GasFeeCap())
	}
	if need := new(big.Int).Mul(g.GasFeeCap(), big.NewInt(900_000)); need.Cmp(new(big.Int).Mul(big.NewInt(900_000), big.NewInt(18_020_000_000))) > 0 {
		t.Fatalf("the replacement needs %s wei > the lane's balance", need)
	}
}

// the sequencer refuses the replacement (here: a pool that wants 20 %): the old tx is still the parked one
func TestPreemptRefusedKeepsTheOldTx(t *testing.T) {
	f, s := twoBusyLanes(t, 23*gwei)
	f.mu.Lock()
	f.bumpPct = 120
	f.mu.Unlock()
	before := s.Waiting()
	err := s.Send(context.Background(), "M1", gtx("strong", 105, 900, 16*gwei))
	if !errors.Is(err, ErrNoLane) || !strings.Contains(err.Error(), "underpriced") {
		t.Fatalf("refused replacement: %v", err)
	}
	after := s.Waiting()
	if len(after) != 2 || after[0].Hash != before[0].Hash || after[0].Key != "weak" || s.Queued() != 1 || s.Preempted != 0 {
		t.Fatalf("the old tx must stay parked and the new plan be queued: %+v queued %d", after, s.Queued())
	}
}

// no answer to the replacement (timeout): the pool holds the old OR the new tx. Both are kept: Waiting shows
// the new one with Old set (journal), and an included nonce reports both hashes (the receipt says which).
func TestPreemptWithoutAnAnswerKeepsBothHashes(t *testing.T) {
	f, s := twoBusyLanes(t, 23*gwei)
	old := s.Waiting()[0]
	f.mu.Lock()
	f.hang = true
	f.mu.Unlock()
	ctx := context.Background()
	if err := s.Send(ctx, "M1", gtx("strong", 105, 900, 16*gwei)); err != nil {
		t.Fatalf("no answer = it may be parked: %v", err)
	}
	w := s.Waiting()[0]
	if w.Key != "strong" || w.Old == nil || w.Old.Hash != old.Hash || w.Old.Key != "weak" {
		t.Fatalf("both txs must be known: %+v", w)
	}
	if s.Queued() != 0 {
		t.Fatal("the old plan may still be parked: it is not queued a second time")
	}
	// neither the unknown lane nor its old key can be touched until the nonce decides
	if err := s.Send(ctx, "M1", gtx("weak", 106, 100, 15_500_000_000)); !errors.Is(err, ErrParked) {
		t.Fatalf("the old key may still be parked: %v", err)
	}
	f.mu.Lock()
	f.hang = false
	f.mu.Unlock()
	if err := s.Send(ctx, "M1", gtx("top", 106, 99_999, 23*gwei)); err != nil || parkedKeys(s)[0] != "strong" || parkedKeys(s)[1] != "top" {
		t.Fatalf("an unknown lane is not preempted again (the other lane is): %v %v", err, parkedKeys(s))
	}
	f.nonces[a0] = 8
	rs, _ := s.Settle(ctx, 200)
	var got *Result
	for i := range rs {
		if rs[i].Key == "strong" {
			got = &rs[i]
		}
	}
	if got == nil || !got.Included || got.Old == nil || got.Old.Hash != old.Hash {
		t.Fatalf("the result must carry both hashes: %+v", rs)
	}
}

// the Runner's limits see the BUMPED tip. Plan: tip 15.5 gwei = 1,000 cents, NET 5,000 cents.
// Bump to 17.050000001 gwei -> extra = ceil(1,000 x 1.550000001 / 15.5) = 101 cents -> tip 1,101, NET 4,899.
func TestPreemptAsksTheGateWithTheBumpedTip(t *testing.T) {
	f, s := twoBusyLanes(t, 23*gwei)
	ctx := context.Background()
	plan := func(key string, net int64) strategy.Tx {
		tx := gtx(key, 105, 900, 15_500_000_000)
		tx.Plan.NetCents, tx.Plan.TipCents, tx.Plan.GasCostCents = net, 1_000, 1_200
		return tx
	}
	var seen []strategy.Plan
	s.Allow = func(_ string, p strategy.Plan) string { seen = append(seen, p); return "tx gas cap: 1301 > 1300" }
	if err := s.Send(ctx, "M1", plan("strong", 5_000)); !errors.Is(err, ErrNoLane) || len(f.sent) != 2 {
		t.Fatalf("the gate refused the bumped plan: %v sent %d", err, len(f.sent))
	}
	if len(seen) != 1 || seen[0].TipCents != 1_101 || seen[0].GasCostCents != 1_301 || seen[0].NetCents != 4_899 {
		t.Fatalf("the gate must see the bumped plan: %+v", seen)
	}
	s.Allow = func(string, strategy.Plan) string { return "" }
	// a bump that eats the whole NET is never worth a lane
	if err := s.Send(ctx, "M1", plan("thin", 101)); !errors.Is(err, ErrNoLane) || len(f.sent) != 2 {
		t.Fatalf("NET 101 cents - 101 extra = 0: no preemption: %v", err)
	}
	if err := s.Send(ctx, "M1", plan("strong", 5_000)); err != nil {
		t.Fatal(err)
	}
	if p := s.Waiting()[0]; p.Key != "strong" || p.Plan.TipCents != 1_101 || p.Plan.NetCents != 4_899 {
		t.Fatalf("the parked plan carries the bumped numbers (journal, report): %+v", p.Plan)
	}
}

// a parked tx whose block bound already passed is not preempted: Settle frees that lane at the next tick
func TestPreemptLeavesAnExpiredLaneToSettle(t *testing.T) {
	f, s := twoBusyLanes(t, 23*gwei) // bounds = 110
	late := gtx("strong", 111, 900, 16*gwei)
	if err := s.Send(context.Background(), "M1", late); !errors.Is(err, ErrNoLane) || len(f.sent) != 2 || s.Queued() != 1 {
		t.Fatalf("bound passed: queued for the lane Settle frees: %v", err)
	}
}

// go test -race: plans arrive from the scanner while the live loop settles. Invariants at every step:
// one tx per lane, and the tx the sequencer holds for a lane's nonce IS the one the sender says is parked.
func TestPreemptUnderRace(t *testing.T) {
	f := &fake{nonces: map[string]uint64{a0: 7, a1: 3}, store: map[string]string{}, bumpPct: 110}
	s, _ := NewSender(f, f, signers(t, k0, k1))
	s.TipCapWei = 23 * gwei
	ctx := context.Background()
	for _, k := range []string{"low1", "low2"} { // both lanes start with a weak plan: someone must replace it
		if err := s.Send(ctx, "M1", gtx(k, 100, 1, 15_500_000_000)); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			// 12 keys, each sent twice at once (the scanner re-prices a plan while the live loop refills it)
			_ = s.Send(ctx, "M1", gtx(fmt.Sprintf("p%d", i%12), 100, int64(100<<uint(i%12)), 15_500_000_000))
		}(i)
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				rs, _ := s.Settle(ctx, 105) // nothing is due at 105 (bounds = 110): must never free a lane
				if len(rs) != 0 {
					t.Errorf("settle before the bound returned %d results", len(rs))
				}
				_ = s.Waiting()
				_ = s.Queued()
			}
		}
	}()
	wg.Wait()
	close(stop)
	<-done
	w := s.Waiting()
	if len(w) != 2 || w[0].Lane == w[1].Lane {
		t.Fatalf("two lanes, one tx each: %+v", w)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range w {
		addr := []string{a0, a1}[p.Lane]
		held := f.pool[fmt.Sprintf("%s:%d", addr, p.Nonce)]
		if held == nil || [32]byte(held.Hash()) != p.Hash || held.GasTipCap().Uint64() != p.TipWei || p.TipWei > 23*gwei {
			t.Fatalf("lane %d: the sender says %x (tip %d), the sequencer holds %v", p.Lane, p.Hash[:4], p.TipWei, held)
		}
	}
	seen := map[string]bool{}
	for _, p := range w { // the same plan is never parked on two lanes at once
		if seen[p.Key] || strings.HasPrefix(p.Key, "low") {
			t.Fatalf("%s: parked twice, or a weak plan kept its lane against 24 better ones", p.Key)
		}
		seen[p.Key] = true
	}
	if s.Preempted < 2 || s.Preempted > 8 { // 15.5 -> 17.05 -> 18.76 -> 20.63 -> 22.69 gwei: at most 4 per lane under the cap
		t.Fatalf("preempted %d, want 2..8", s.Preempted)
	}
}

// RACE DRILL, 2 lanes (offline; the real Sender against the 10 % sequencer). W6 bid rule: floor 15.5, cap 23 gwei.
// Priorities = the plans of the replay of blocks 56,493,000-300 (results/63 report, OBSERVED there); tips = ASSUMED
// (small plans at the floor, the $115+ plans at the cap).
//
//	phase 1  two ~$11 plans sit on both lanes for 30 min at the floor (live 2026-11-14)   priority 1,100 -> aged 275
//	phase 2  block 009: the two $115 cbETH plans arrive (5,597 / 5,111, tip = cap)
//	phase 3  blocks 216-241: the $23 / $27 / $1.44 races (1,562 / 1,055 / 112, floor tip)
//	phase 4  block 244: the next round's $120 plans arrive (10,569 / 9,558, tip = cap)
func TestRaceDrillTwoLanes(t *testing.T) {
	type arrival struct {
		key  string
		head uint64
		prio int64
		tip  uint64
	}
	const floor = 15_500_000_000
	// block numbers are squeezed into ONE 20 s park (100 blocks of 200 ms): the drill is about who may take a lane,
	// expiry + Refill have their own tests
	arrivals := []arrival{
		{"cbETH-115a", 56_493_009, 5_597, 23 * gwei}, {"cbETH-115b", 56_493_009, 5_111, 23 * gwei},
		{"race-23", 56_493_014, 1_562, floor}, {"race-27", 56_493_014, 1_055, floor}, {"race-1", 56_493_014, 112, floor},
		{"cbETH-120a", 56_493_044, 10_569, 23 * gwei}, {"cbETH-120b", 56_493_044, 9_558, 23 * gwei},
	}
	run := func(capWei uint64) (held []string, tips []uint64, sent, queued, preempted int) {
		f := &fake{nonces: map[string]uint64{a0: 7, a1: 3}, store: map[string]string{}, bumpPct: 110}
		s, _ := NewSender(f, f, signers(t, k0, k1))
		s.TipCapWei, s.BlockMs = capWei, 200
		ctx := context.Background()
		for _, k := range []string{"squat-11a", "squat-11b"} {
			if err := s.Send(ctx, "M1", gtx(k, 56_493_000, 1_100, floor)); err != nil {
				t.Fatal(err)
			}
			s.mu.Lock()
			s.firstPark[k] = time.Now().Add(-30 * time.Minute)
			s.mu.Unlock()
		}
		for _, a := range arrivals {
			_ = s.Send(ctx, "M1", gtx(a.key, a.head, a.prio, a.tip))
		}
		for _, p := range s.Waiting() {
			held, tips = append(held, p.Key), append(tips, p.TipWei)
		}
		return held, tips, len(f.sent), s.Queued(), s.Preempted
	}
	held, _, sent, queued, pre := run(0)
	t.Logf("preemption OFF: lanes %v · %d txs sent · %d queued · %d preempted", held, sent, queued, pre)
	if fmt.Sprint(held) != "[squat-11a squat-11b]" || sent != 2 || queued != 7 {
		t.Fatalf("OFF: the squatters keep both lanes, every race plan waits: %v sent %d queued %d", held, sent, queued)
	}
	held, tips, sent, queued, pre := run(23 * gwei)
	t.Logf("preemption ON : lanes %v (tips %.2f / %.2f gwei) · %d txs sent · %d queued · %d preempted",
		held, float64(tips[0])/1e9, float64(tips[1])/1e9, sent, queued, pre)
	// ON: the $115 plans take both lanes at once (2 preemptions, tip = their own 23 gwei = the cap).
	// The $120 plans of block 244 are clearly better (10,569 >= 1.5 x 5,111) but a bump over 23 gwei would
	// break the cap -> NOT preempted: they wait for the 20 s expiry, as before. Small races never beat the holders.
	if fmt.Sprint(held) != "[cbETH-115a cbETH-115b]" || pre != 2 || sent != 4 || queued != 7 || tips[0] != 23*gwei || tips[1] != 23*gwei {
		t.Fatalf("ON: %v sent %d queued %d preempted %d tips %v", held, sent, queued, pre, tips)
	}
}
