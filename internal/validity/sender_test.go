package validity

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/signer"
	"github.com/dumidu/mev-sim/internal/strategy"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/holiman/uint256"
)

// fake sequencer + chain: nonce per address, records what was parked
type fake struct {
	mu          sync.Mutex
	nonces      map[string]uint64
	reject      string
	sent        []*types.Transaction
	preds       [][]Predicate
	fail        bool              // chain reads fail
	stale       map[string]uint64 // a lagging node: what "latest" still answers for an address (A4-3)
	tags        []string          // block tags of the nonce reads
	hang        bool              // the sequencer takes the tx but the answer never arrives (A4-6)
	store       map[string]string // eth_getStorageAt: slot -> 32-byte hex value
	bal         map[string]string // eth_getBalance: address -> hex wei (missing = the read fails)
	failStorage bool              // only eth_getStorageAt fails
	// the pool's replacement rule (bumpPct > 0): a tx on a wallet + nonce that already has one must carry
	// tip AND max fee >= old x bumpPct / 100 (110 = the 10 % rule), else "replacement transaction underpriced"
	bumpPct  int64
	pool     map[string]*types.Transaction // wallet:nonce -> the tx the sequencer holds
	replaced []string                      // hashes thrown out by a replacement
}

func (f *fake) Call(_ context.Context, method string, params []any, out any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch method {
	case "eth_getStorageAt":
		if f.fail || f.failStorage {
			return errors.New("429")
		}
		v, ok := f.store[params[1].(string)]
		if !ok {
			v = "0x" + strings.Repeat("0", 64)
		}
		*(out.(*string)) = v
	case "eth_getBalance":
		v, ok := f.bal[params[0].(string)]
		if !ok || f.fail {
			return errors.New("429")
		}
		*(out.(*string)) = v
	case "eth_getTransactionCount":
		if f.fail {
			return errors.New("429")
		}
		tag, _ := params[1].(string)
		f.tags = append(f.tags, tag)
		n := f.nonces[params[0].(string)]
		if old, ok := f.stale[params[0].(string)]; ok && tag == "latest" {
			n = old
		}
		*(out.(*string)) = fmt.Sprintf("0x%x", n)
	case "base_sendRawTransactionValidity":
		if f.reject != "" {
			return &eth.RPCError{Code: -32000, Message: f.reject} // the sequencer's own answer: a refusal
		}
		b, _ := hex.DecodeString(strings.TrimPrefix(params[0].(string), "0x"))
		var tx types.Transaction
		if err := tx.UnmarshalBinary(b); err != nil {
			return err
		}
		// the second param must marshal to exactly {"validity":[...]} (docs: Validity Transaction RPC)
		j, _ := json.Marshal(params[1])
		var v struct{ Validity []Predicate }
		if err := json.Unmarshal(j, &v); err != nil || !strings.HasPrefix(string(j), `{"validity":[`) {
			return fmt.Errorf("bad validity param %s", j)
		}
		if f.bumpPct > 0 {
			from, err := types.Sender(types.LatestSignerForChainID(big.NewInt(8453)), &tx)
			if err != nil {
				return err
			}
			slot := fmt.Sprintf("%s:%d", strings.ToLower(from.Hex()), tx.Nonce())
			if tx.Nonce() < f.nonces[strings.ToLower(from.Hex())] {
				return &eth.RPCError{Code: -32000, Message: "nonce too low"}
			}
			if old := f.pool[slot]; old != nil {
				need := func(v *big.Int) *big.Int {
					return new(big.Int).Div(new(big.Int).Mul(v, big.NewInt(f.bumpPct)), big.NewInt(100))
				}
				if tx.GasTipCap().Cmp(need(old.GasTipCap())) < 0 || tx.GasFeeCap().Cmp(need(old.GasFeeCap())) < 0 {
					return &eth.RPCError{Code: -32000, Message: "replacement transaction underpriced"}
				}
				f.replaced = append(f.replaced, old.Hash().Hex())
			}
			if f.pool == nil {
				f.pool = map[string]*types.Transaction{}
			}
			f.pool[slot] = &tx
		}
		f.sent, f.preds = append(f.sent, &tx), append(f.preds, v.Validity)
		if f.hang {
			return context.DeadlineExceeded
		}
		*(out.(*string)) = tx.Hash().Hex()
	default:
		return fmt.Errorf("unexpected %s", method)
	}
	return nil
}

func signers(t *testing.T, keys ...string) []*signer.Signer {
	var out []*signer.Signer
	for _, k := range keys {
		pk, err := crypto.HexToECDSA(k)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, signer.New(pk, 8453))
	}
	return out
}

// public Anvil test keys #0 and #1 (never funded on a real chain)
const (
	k0 = "ac0974bec39a17e36ba4a6b4d238ff944bacb478cbed5efcae784d7bf4f2ff80"
	k1 = "59c6995e998f97a5a0044966f0945389dc9e86dae88c7a8412f4603b6b78690d"
	a0 = "0xf39fd6e51aad88f6f4ce6ab8827279cfffb92266"
)

func vtx(key string, head uint64) strategy.Tx {
	pred := Storage("0xagg", uint256.NewInt(5), &AnswerMask, "<=", uint256.NewInt(200_000_000))
	return strategy.Tx{To: [20]byte{0x77}, Data: []byte{1}, GasLimit: 900_000, MaxPriorityWei: 1_000_000, Deadline: 99,
		Cond: &Cond{Key: key, Head: chain.Header{Number: head, BaseFee: 5_000_000}, Preds: []Predicate{pred}}}
}

func TestParkAndSettle(t *testing.T) {
	f := &fake{nonces: map[string]uint64{a0: 7}}
	s, err := NewSender(f, f, signers(t, k0))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := s.Send(ctx, "M1", vtx("m:u1", 100)); err != nil {
		t.Fatal(err)
	}
	g := f.sent[0]
	// maxFee = 4 x 0.005 gwei + 0.001 gwei = 21,000,000 wei; nonce from "latest"
	if g.Nonce() != 7 || g.GasFeeCap().Cmp(big.NewInt(21_000_000)) != 0 || g.GasTipCap().Int64() != 1_000_000 {
		t.Fatalf("nonce %d cap %s", g.Nonce(), g.GasFeeCap())
	}
	from, _ := types.Sender(types.LatestSignerForChainID(big.NewInt(8453)), g)
	if strings.ToLower(from.Hex()) != a0 {
		t.Fatal("signer")
	}
	p := f.preds[0]
	if len(p) != 2 || p[1].Type != "block_number" || p[1].Params["op"] != "<=" || p[1].Params["value"] != "0x6e" { // 100 + 10
		t.Fatalf("block bound: %+v", p)
	}
	// one lane: busy
	if err := s.Send(ctx, "M1", vtx("m:u2", 100)); !errors.Is(err, ErrNoLane) {
		t.Fatalf("second tx on a busy lane: %v", err)
	}
	if err := s.Send(ctx, "M1", vtx("m:u1", 100)); !errors.Is(err, ErrParked) {
		t.Fatalf("same key twice: %v", err)
	}
	// block 110 = the bound: still waiting
	if r, _ := s.Settle(ctx, 110); len(r) != 0 || len(s.Waiting()) != 1 {
		t.Fatal("still valid at the bound")
	}
	// 111, nonce unchanged -> expired unused, lane free, the SAME nonce is reused
	r, err := s.Settle(ctx, 111)
	if err != nil || len(r) != 1 || r[0].Included || len(s.Waiting()) != 0 {
		t.Fatalf("expire: %+v %v", r, err)
	}
	if err := s.Send(ctx, "M1", vtx("m:u2", 111)); err != nil || f.sent[1].Nonce() != 7 {
		t.Fatalf("reuse nonce 7: %v", err)
	}
	// promoted + landed: the chain nonce moves to 8 -> Included
	f.nonces[a0] = 8
	if r, _ := s.Settle(ctx, 122); len(r) != 1 || !r[0].Included || r[0].Key != "m:u2" {
		t.Fatalf("included: %+v", r)
	}
}

func TestTwoLanes(t *testing.T) {
	f := &fake{nonces: map[string]uint64{}}
	s, _ := NewSender(f, f, signers(t, k0, k1))
	ctx := context.Background()
	if s.Send(ctx, "M1", vtx("a", 1)) != nil || s.Send(ctx, "M1", vtx("b", 1)) != nil {
		t.Fatal("two lanes = two waiting txs")
	}
	f0, _ := types.Sender(types.LatestSignerForChainID(big.NewInt(8453)), f.sent[0])
	f1, _ := types.Sender(types.LatestSignerForChainID(big.NewInt(8453)), f.sent[1])
	if f0 == f1 {
		t.Fatal("each lane signs with its own wallet")
	}
	if _, err := NewSender(f, f, signers(t, k0, k0)); err == nil {
		t.Fatal("the same wallet twice is one lane, not two")
	}
}

func TestRejectAndErrors(t *testing.T) {
	f := &fake{nonces: map[string]uint64{}, reject: "invalid predicate"}
	s, _ := NewSender(f, f, signers(t, k0))
	ctx := context.Background()
	if err := s.Send(ctx, "M1", vtx("a", 1)); err == nil {
		t.Fatal("rejected by the sequencer")
	}
	f.reject = ""
	if err := s.Send(ctx, "M1", vtx("a", 1)); err != nil {
		t.Fatalf("a rejected tx must free its lane: %v", err)
	}
	// nonce read fails at settle: keep the lane (never reuse a nonce on a guess)
	f.fail = true
	if _, err := s.Settle(ctx, 50); err == nil || len(s.Waiting()) != 1 {
		t.Fatal("unknown nonce: lane stays parked")
	}
	f.fail = false
	bad := map[string]func(*strategy.Tx){
		"no cond":     func(x *strategy.Tx) { x.Cond = nil },
		"no preds":    func(x *strategy.Tx) { x.Cond.(*Cond).Preds = nil },
		"no gas":      func(x *strategy.Tx) { x.GasLimit = 0 },
		"no base fee": func(x *strategy.Tx) { x.Cond.(*Cond).Head.BaseFee = 0 },
	}
	s2, _ := NewSender(f, f, signers(t, k1))
	for name, mod := range bad {
		x := vtx("z", 1)
		mod(&x)
		if err := s2.Send(ctx, "M1", x); err == nil {
			t.Errorf("%s must be refused", name)
		}
	}
	s2.ExpiryBlocks = 30
	if err := s2.Send(ctx, "M1", vtx("z", 1)); !errors.Is(err, ErrExpiry) {
		t.Fatal("expiry above 60 s")
	}
	var _ strategy.Sender = s
}

func word(v uint64) string { return fmt.Sprintf("0x%064x", v) }

// Repark: an expired, still-possible waiting tx is parked again with the same calldata and a new bound;
// a dead one (position changed / round already happened / contract deadline) is not.
func TestRepark(t *testing.T) {
	roundSlot, posSlot := uint256.NewInt(5), uint256.NewInt(9)
	cond := func() *Cond {
		return &Cond{Key: "m:u", Head: chain.Header{Number: 100, Timestamp: 1_000, BaseFee: 5_000_000}, Preds: []Predicate{
			Storage("0xagg", roundSlot, &AnswerMask, ">", new(uint256.Int)),             // next round exists
			Storage("0xagg", roundSlot, &AnswerMask, "<=", uint256.NewInt(200_000_000)), // and crosses X
			Storage("0xmorpho", posSlot, nil, "=", uint256.NewInt(77)),                  // position unchanged
		}}
	}
	setup := func() (*fake, *Sender, Result) {
		f := &fake{nonces: map[string]uint64{a0: 7}, store: map[string]string{posSlot.Hex(): word(77)}}
		s, _ := NewSender(f, f, signers(t, k0))
		s.now = func() time.Time { return time.Unix(1_000, 0) } // sent at the plan block's time: bound = 100 + 10
		tx := strategy.Tx{To: [20]byte{0x77}, Data: []byte{0xab}, GasLimit: 900_000, MaxPriorityWei: 1, Deadline: 1_360, Cond: cond()}
		if err := s.Send(context.Background(), "M1", tx); err != nil {
			t.Fatal(err)
		}
		rs, _ := s.Settle(context.Background(), 111) // bound 110 passed, nonce unchanged -> expired unused
		if len(rs) != 1 || rs[0].Included {
			t.Fatalf("settle %+v", rs)
		}
		return f, s, rs[0]
	}
	head := chain.Header{Number: 111, Timestamp: 1_022, BaseFee: 5_000_000}

	f, s, r := setup()
	ok, why := s.Repark(context.Background(), head, r)
	if !ok || len(f.sent) != 2 || f.sent[1].Nonce() != 7 || string(f.sent[1].Data()) != string(f.sent[0].Data()) {
		t.Fatalf("still possible -> re-parked with the same calldata and nonce: %v %q", ok, why)
	}
	if p := s.Waiting(); len(p) != 1 || p[0].MaxBlock != 121 || p[0].Reparks != 1 {
		t.Fatalf("new bound head+10 = 121: %+v", p)
	}

	f, s, r = setup()
	f.store[posSlot.Hex()] = word(78)
	if ok, why := s.Repark(context.Background(), head, r); ok || why != "position changed" {
		t.Fatalf("position changed: %v %q", ok, why)
	}
	f, s, r = setup()
	f.store[roundSlot.Hex()] = word(250_000_000) // round r+1 written, above X: our tx can never fire
	if ok, why := s.Repark(context.Background(), head, r); ok || why != "awaited round already happened" {
		t.Fatalf("round happened: %v %q", ok, why)
	}
	_, s, r = setup()
	late := head
	late.Timestamp = 1_340 // 1_340 + 2 x 10 + 2 >= 1_360
	if ok, why := s.Repark(context.Background(), late, r); ok || why != "contract deadline" {
		t.Fatalf("deadline: %v %q", ok, why)
	}
	f, s, r = setup()
	f.fail = true
	if ok, _ := s.Repark(context.Background(), head, r); ok {
		t.Fatal("a failed storage read never re-parks blind")
	}
}

func ptx(key string, head uint64, prio int64) strategy.Tx {
	tx := vtx(key, head)
	tx.Cond.(*Cond).Priority = prio
	tx.Plan.Opp.Block = head // priced at this block
	return tx
}

// a re-priced plan (fresh quotes, priced later) beats a re-park of the same key's old calldata, even when
// that re-park moved its Cond.Head past the fresh plan's block
func TestRefillPrefersTheRepricedPlan(t *testing.T) {
	f := &fake{nonces: map[string]uint64{a0: 3}}
	s, _ := NewSender(f, f, signers(t, k0))
	ctx := context.Background()
	old := ptx("v:m:u:r9", 100, 10) // priced at 100
	old.Data = []byte{0x01}
	if err := s.Send(ctx, "M1", old); err != nil {
		t.Fatal(err)
	}
	rs, _ := s.Settle(ctx, 111)
	s.Refill(ctx, chain.Header{Number: 111, BaseFee: 5_000_000}, rs) // re-parked: Cond.Head 111, calldata of block 100
	fresh := ptx("v:m:u:r9", 108, 10)                                // re-priced at 108, decided while the re-park waits
	fresh.Data = []byte{0x02}
	s.mu.Lock()
	s.queue["v:m:u:r9"] = queued{tx: fresh, module: "M1"}
	s.mu.Unlock()
	rs, _ = s.Settle(ctx, 122)
	s.Refill(ctx, chain.Header{Number: 122, BaseFee: 5_000_000}, rs)
	if got := f.sent[len(f.sent)-1].Data(); len(got) != 1 || got[0] != 0x02 {
		t.Fatalf("the re-priced calldata (block 108) must be parked, not the re-park of block 100: %x", got)
	}
}

func parkedKeys(s *Sender) []string {
	var ks []string
	for _, p := range s.Waiting() {
		ks = append(ks, p.Key)
	}
	return ks
}

// W6 lanes: with one lane, a better plan takes it at the next expiry instead of the first plan keeping it
// through every re-park; the loser is queued (not lost); stale / dead candidates are dropped.
func TestRefillGivesTheLaneToTheBestPlan(t *testing.T) {
	f := &fake{nonces: map[string]uint64{a0: 7}, store: map[string]string{}}
	s, _ := NewSender(f, f, signers(t, k0))
	ctx := context.Background()
	if err := s.Send(ctx, "M1", ptx("low", 100, 100)); err != nil {
		t.Fatal(err)
	}
	if err := s.Send(ctx, "M1", ptx("high", 101, 500)); !errors.Is(err, ErrNoLane) || s.Queued() != 1 {
		t.Fatalf("no lane: refused and queued: %v, queued %d", err, s.Queued())
	}
	if n := s.Refill(ctx, chain.Header{Number: 102, BaseFee: 5_000_000}, nil); len(n) != 0 || len(f.sent) != 1 {
		t.Fatalf("no free lane: nothing happens: %v", n)
	}
	rs, _ := s.Settle(ctx, 111) // "low" expired unused (bound 110)
	notes := s.Refill(ctx, chain.Header{Number: 111, BaseFee: 5_000_000}, rs)
	if got := parkedKeys(s); len(got) != 1 || got[0] != "high" || s.Queued() != 1 || len(notes) != 1 || notes[0] != "high parked (priority 500)" {
		t.Fatalf("the better plan takes the lane, the expired one waits in the queue: %v queued %d %v", got, s.Queued(), notes)
	}
	if p := s.Waiting()[0]; p.Reparks != 0 || p.MaxBlock != 121 || f.sent[1].Nonce() != 7 {
		t.Fatalf("a queued plan's first park is not a re-park; new bound 111+10; same nonce: %+v", p)
	}
	rs, _ = s.Settle(ctx, 122) // "high" expires; it still beats "low"
	s.Refill(ctx, chain.Header{Number: 122, BaseFee: 5_000_000}, rs)
	if p := s.Waiting(); len(p) != 1 || p[0].Key != "high" || p[0].Reparks != 1 || s.Queued() != 1 {
		t.Fatalf("the best plan is re-parked, the other keeps waiting: %+v", p)
	}
	// the queued "low" leaves once its contract deadline (99) is too close: 80 + 2 x 10 + 2 >= 99, no RPC
	reads := len(f.sent)
	s.Refill(ctx, chain.Header{Number: 125, Timestamp: 80, BaseFee: 5_000_000}, nil)
	if s.Queued() != 0 || len(f.sent) != reads {
		t.Fatalf("a queued plan past its deadline is dropped without a send: queued %d", s.Queued())
	}
}

func TestRefillSkipsDeadPlans(t *testing.T) {
	posSlot := uint256.NewInt(9)
	f := &fake{nonces: map[string]uint64{a0: 1}, store: map[string]string{posSlot.Hex(): word(77)}}
	s, _ := NewSender(f, f, signers(t, k0))
	ctx := context.Background()
	dead := ptx("dead", 100, 900)
	dead.Cond.(*Cond).Preds = append(dead.Cond.(*Cond).Preds, Storage("0xmorpho", posSlot, nil, "=", uint256.NewInt(78)))
	if err := s.Send(ctx, "M1", ptx("first", 100, 1)); err != nil {
		t.Fatal(err)
	}
	_ = s.Send(ctx, "M1", dead)                  // queued, but its position already changed (77 != 78)
	_ = s.Send(ctx, "M1", ptx("alive", 100, 50)) // queued, still possible
	rs, _ := s.Settle(ctx, 111)
	notes := s.Refill(ctx, chain.Header{Number: 111, BaseFee: 5_000_000}, rs)
	if got := parkedKeys(s); len(got) != 1 || got[0] != "alive" {
		t.Fatalf("the dead top plan is skipped, the next best is parked: %v %v", got, notes)
	}
	if notes[0] != "dead not parked: position changed" || s.Queued() != 1 { // "first" (priority 1) waits
		t.Fatalf("notes %v queued %d", notes, s.Queued())
	}
}

func TestQueueBoundsAndNewestPlanPerKey(t *testing.T) {
	f := &fake{nonces: map[string]uint64{}}
	s, _ := NewSender(f, f, signers(t, k0))
	ctx := context.Background()
	_ = s.Send(ctx, "M1", ptx("busy", 1, 0))
	for i := 0; i < maxQueued; i++ {
		_ = s.Send(ctx, "M1", ptx(fmt.Sprintf("q%d", i), 1, int64(10+i)))
	}
	if s.Queued() != maxQueued {
		t.Fatalf("full queue: %d", s.Queued())
	}
	_ = s.Send(ctx, "M1", ptx("tiny", 1, 1)) // lower than everything queued: not kept
	_ = s.Send(ctx, "M1", ptx("big", 1, 9_999))
	s.mu.Lock()
	_, tiny := s.queue["tiny"]
	_, big := s.queue["big"]
	_, q0 := s.queue["q0"]
	s.mu.Unlock()
	if tiny || !big || q0 || s.Queued() != maxQueued {
		t.Fatalf("bounded: the lowest leaves (tiny %v big %v q0 %v, %d)", tiny, big, q0, s.Queued())
	}
	_ = s.Send(ctx, "M1", ptx("big", 5, 7))    // a newer plan of the same key replaces the old one
	_ = s.Send(ctx, "M1", ptx("big", 3, 8000)) // an older one does not
	s.mu.Lock()
	c := s.queue["big"].tx.Cond.(*Cond)
	s.mu.Unlock()
	if c.Head.Number != 5 || c.Priority != 7 {
		t.Fatalf("newest plan per key: head %d prio %d", c.Head.Number, c.Priority)
	}
}

// AUDIT A3-1: Refill / Repark send without the Runner. With Allow wired (Runner.Allowed), a plan the Runner
// would refuse NOW (kill switch, loss cap, cooldown) is dropped: nothing reaches the sequencer.
func TestRefillAndReparkAskTheGate(t *testing.T) {
	f := &fake{nonces: map[string]uint64{a0: 7}}
	s, _ := NewSender(f, f, signers(t, k0))
	ctx := context.Background()
	if err := s.Send(ctx, "M1", vtx("m:u1", 100)); err != nil {
		t.Fatal(err)
	}
	if err := s.Send(ctx, "M1", vtx("m:u2", 100)); !errors.Is(err, ErrNoLane) || s.Queued() != 1 {
		t.Fatalf("second plan must be queued: %v", err)
	}
	asked := 0
	s.Allow = func(module string, p strategy.Plan) string { asked++; return "killed: 3 reverts in a row" }
	rs, err := s.Settle(ctx, 111) // bound 110 passed, nonce still 7: expired unused
	if err != nil || len(rs) != 1 || rs[0].Included {
		t.Fatalf("settle: %v %+v", err, rs)
	}
	head := chain.Header{Number: 111, BaseFee: 5_000_000, Timestamp: 10}
	s.now = func() time.Time { return time.Unix(10, 0) } // a fresh head (the deadline guard counts from the clock)
	notes := s.Refill(ctx, head, rs)
	if len(f.sent) != 1 || s.Queued() != 0 || len(s.Waiting()) != 0 || asked != 2 {
		t.Fatalf("a refused plan must not be parked: sent %d queued %d asked %d notes %v", len(f.sent), s.Queued(), asked, notes)
	}
	if ok, why := s.Repark(ctx, head, rs[0]); ok || !strings.HasPrefix(why, "killed") || len(f.sent) != 1 {
		t.Fatalf("repark must ask the gate too: %v %q", ok, why)
	}
	s.Allow = func(string, strategy.Plan) string { return "" }
	if ok, why := s.Repark(ctx, head, rs[0]); !ok || len(f.sent) != 2 {
		t.Fatalf("an allowed plan parks again: %q", why)
	}
}

// W6 day 1 (2026-11-11, OBSERVED): the plan was priced at block 56,192,641 but sent 20 s later. The bound was
// plan block + 100 (20 s of 200 ms blocks) = already passed at send time -> the sequencer refused
// (-32602 block-number predicate). The bound must count from NOW: plan block + blocks since its timestamp + expiry.
func TestBoundCountsFromNowNotFromThePlanBlock(t *testing.T) {
	f := &fake{nonces: map[string]uint64{a0: 7}}
	s, err := NewSender(f, f, signers(t, k0))
	if err != nil {
		t.Fatal(err)
	}
	s.BlockMs = 200                                         // expiry = 20 s = 100 blocks
	s.now = func() time.Time { return time.Unix(1_020, 0) } // 20 s after the plan's block
	tx := vtx("m:u1", 1_000)
	tx.Cond.(*Cond).Head.Timestamp = 1_000
	if err := s.Send(context.Background(), "M1", tx); err != nil {
		t.Fatal(err)
	}
	// 1,000 + 100 blocks elapsed (20 s / 200 ms) + 100 blocks expiry = 1,200 = 0x4b0
	if got := f.preds[0][1].Params["value"]; got != "0x4b0" {
		t.Fatalf("bound %s, want 0x4b0 (1,200)", got)
	}
	if w := s.Waiting(); len(w) != 1 || w[0].MaxBlock != 1_200 {
		t.Fatalf("parked MaxBlock %+v", w)
	}
}

// W6.7 step 3: the sequencer refuses a validity tx unless the lane holds gas limit x max fee (EIP-1559, EXACT). A
// bid above what the lane affords would silently lose the race, so the sender bids the most it affords instead.
// Hand numbers: limit 900k, base fee 0.005 gwei x 4 = 0.02 gwei; lane 0.01 ETH -> max fee 1e16 / 900k =
// 11,111,111,111 wei -> tip = 11,111,111,111 - 20,000,000 = 11,091,111,111 wei (asked: 50 gwei).
func TestTipClampedToTheLaneBalance(t *testing.T) {
	send := func(bal string, tip uint64) (*fake, error) {
		f := &fake{nonces: map[string]uint64{a0: 7}, bal: map[string]string{}}
		if bal != "" {
			f.bal[a0] = bal
		}
		s, err := NewSender(f, f, signers(t, k0))
		if err != nil {
			t.Fatal(err)
		}
		s.ClampToBalance = true
		tx := vtx("m:u", 100)
		tx.MaxPriorityWei = tip
		return f, s.Send(context.Background(), "M1", tx)
	}
	f, err := send("0x2386f26fc10000", 50_000_000_000) // 0.01 ETH
	if err != nil {
		t.Fatal(err)
	}
	g := f.sent[0]
	if g.GasTipCap().Uint64() != 11_091_111_111 || g.GasFeeCap().Uint64() != 11_111_111_111 {
		t.Fatalf("tip %s cap %s, want 11091111111 / 11111111111", g.GasTipCap(), g.GasFeeCap())
	}
	if need := new(big.Int).Mul(g.GasFeeCap(), big.NewInt(900_000)); need.Cmp(big.NewInt(1e16)) > 0 {
		t.Fatalf("the clamped tx still needs %s wei > the lane's 1e16", need)
	}
	// enough balance: the tip is untouched
	f, err = send("0x2386f26fc10000", 1_000_000_000)
	if err != nil || f.sent[0].GasTipCap().Uint64() != 1_000_000_000 {
		t.Fatalf("affordable tip changed: %v", err)
	}
	// the lane cannot even pay the base fee part: not sent at all (the sequencer would refuse it)
	f, err = send("0x10", 1_000_000_000)
	if !errors.Is(err, ErrLanePoor) || len(f.sent) != 0 {
		t.Fatalf("poor lane: %v sent %d", err, len(f.sent))
	}
	// balance unknown (RPC error): send as planned, never block a park on a read
	f, err = send("", 50_000_000_000)
	if err != nil || f.sent[0].GasTipCap().Uint64() != 50_000_000_000 {
		t.Fatalf("unknown balance: %v", err)
	}
}

// 2026-11-14 live: two ~$11 plans stayed parked for days (never fired) while 12 in-time race plans waited in the
// queue ("every lane has a waiting tx"). A position's lane priority halves after 10 min of holding lanes without
// firing (from its first park, across re-pricings), so fresh plans take the lane at the next refill.
func TestStaleRepeatedReparksYieldTheLane(t *testing.T) {
	if got := agedPriority(600, 0); got != 600 {
		t.Fatalf("fresh plan: %d", got)
	}
	if got := agedPriority(600, 10*time.Minute); got != 300 {
		t.Fatalf("10 min held: %d, want half (300)", got)
	}
	if got := agedPriority(1000, 30*time.Minute); got >= 300 {
		t.Fatalf("a stale plan with a higher base (1000, 30 min = %d) must yield to a fresh 300", got)
	}
	f := &fake{nonces: map[string]uint64{a0: 7}, store: map[string]string{}}
	s, _ := NewSender(f, f, signers(t, k0))
	if err := s.Send(context.Background(), "M1", ptx("old", 100, 500)); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.firstPark["old"] = time.Now().Add(-30 * time.Minute) // it has held lanes for 30 min
	s.mu.Unlock()
	if err := s.Send(context.Background(), "M1", ptx("fresh", 101, 300)); !errors.Is(err, ErrNoLane) {
		t.Fatal(err)
	}
	rs, _ := s.Settle(context.Background(), 111) // "old" expired unused
	s.Refill(context.Background(), chain.Header{Number: 111, BaseFee: 5_000_000}, rs)
	if got := parkedKeys(s); len(got) != 1 || got[0] != "fresh" {
		t.Fatalf("the fresh plan must take the lane from the 30-min-old one: %v", got)
	}
	// a position that fires starts fresh again
	f.nonces[a0] = 8
	s.Settle(context.Background(), 200)
	s.mu.Lock()
	_, kept := s.firstPark["fresh"]
	s.mu.Unlock()
	if kept {
		t.Fatal("an included plan's age must be reset")
	}
}

// 2026-11-24 bug: a plan that keeps re-parking must keep its age past 6 h (the A1 lanes were held for 5 days).
func TestPruneKeepsAgeOfRepark(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	s := &Sender{}
	s.SetClock(func() time.Time { return now })
	s.firstPark = map[string]time.Time{"hog": now.Add(-48 * time.Hour), "gone": now.Add(-48 * time.Hour)}
	s.lastPark = map[string]time.Time{"hog": now.Add(-1 * time.Minute), "gone": now.Add(-7 * time.Hour)}
	s.pruneParkedLocked()
	if got, ok := s.firstPark["hog"]; !ok || !got.Equal(now.Add(-48*time.Hour)) {
		t.Fatalf("hog lost its age: %v %v", got, ok)
	}
	if _, ok := s.firstPark["gone"]; ok {
		t.Fatal("a position not parked for 7 h must be forgotten")
	}
	// after 48 h of holding: past the 30 min lane cap -> priority 0 (2026-11-26)
	if a := agedPriority(500, 48*time.Hour); a != 0 {
		t.Fatalf("aged priority %d, want 0 (lane cap)", a)
	}
}

// lane cap (2026-11-26): 29 min = still aged (600 x 600 / (600+1740) = 153), 30 min = 0
func TestLaneCap(t *testing.T) {
	if a := agedPriority(600, 29*time.Minute); a != 153 {
		t.Fatalf("29 min: %d, want 153", a)
	}
	if a := agedPriority(600, 30*time.Minute); a != 0 {
		t.Fatalf("30 min: %d, want 0", a)
	}
	if a := agedPriority(600, 0); a != 600 {
		t.Fatalf("fresh: %d", a)
	}
}
