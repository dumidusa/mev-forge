package seqsim

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/signer"
	"github.com/dumidu/mev-sim/internal/strategy"
	"github.com/dumidu/mev-sim/internal/validity"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/holiman/uint256"
)

const testChain = 84530001 // not a real chain: a tx signed here is invalid everywhere else

// fakeChain: storage, balances and nonces in maps. Include applies the tx (nonce + 1) and an optional effect.
type fakeChain struct {
	mu       sync.Mutex
	head     uint64
	baseFee  uint64
	storage  map[string]uint256.Int // "addr|slot"
	balance  map[[20]byte]*big.Int
	nonce    map[[20]byte]uint64
	included [][32]byte
	effect   func(c *fakeChain, hash [32]byte) // runs inside Include (c.mu held)
}

func newFake() *fakeChain {
	return &fakeChain{head: 1000, baseFee: 10, storage: map[string]uint256.Int{}, balance: map[[20]byte]*big.Int{}, nonce: map[[20]byte]uint64{}}
}

func skey(addr [20]byte, slot *uint256.Int) string { return string(addr[:]) + "|" + slot.Hex() }

func (c *fakeChain) Head(context.Context) (Head, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return Head{Number: c.head, NextBaseFee: new(big.Int).SetUint64(c.baseFee)}, nil
}
func (c *fakeChain) StorageAt(_ context.Context, a [20]byte, slot *uint256.Int) (uint256.Int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.storage[skey(a, slot)], nil
}
func (c *fakeChain) Balance(_ context.Context, a [20]byte) (*big.Int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if b := c.balance[a]; b != nil {
		return new(big.Int).Set(b), nil
	}
	return new(big.Int), nil
}
func (c *fakeChain) Nonce(_ context.Context, a [20]byte) (uint64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.nonce[a], nil
}
func (c *fakeChain) Include(_ context.Context, raw []byte) error {
	tx, from, err := Decode(raw, testChain)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nonce[from]++
	c.included = append(c.included, tx.Hash)
	if c.effect != nil {
		c.effect(c, tx.Hash)
	}
	return nil
}
func (c *fakeChain) set(a [20]byte, slot uint64, v uint64) {
	c.mu.Lock()
	c.storage[skey(a, uint256.NewInt(slot))] = *uint256.NewInt(v)
	c.mu.Unlock()
}

type wallet struct {
	s    *signer.Signer
	addr [20]byte
}

func newWallet(t *testing.T) wallet {
	t.Helper()
	k, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return walletOf(k)
}

func walletOf(k *ecdsa.PrivateKey) wallet {
	s := signer.New(k, testChain)
	return wallet{s: s, addr: s.Address()}
}

var (
	target  = [20]byte{0xaa}
	feed    = [20]byte{0xfe, 0xed}
	feedHex = "0x" + hex.EncodeToString(feed[:])
)

func (w wallet) tx(t *testing.T, nonce, gas, maxFee, tip uint64) ([]byte, [32]byte) {
	t.Helper()
	raw, h, err := w.s.Sign(context.Background(), signer.TxParams{Nonce: nonce, To: target, Data: []byte{1}, GasLimit: gas,
		MaxFeePerGas: new(big.Int).SetUint64(maxFee), MaxPriorityFee: new(big.Int).SetUint64(tip)})
	if err != nil {
		t.Fatal(err)
	}
	return raw, h
}

// the usual predicate set: feed slot 7 <= 50, and a block bound
func preds(bound uint64) []validity.Predicate {
	return []validity.Predicate{
		validity.Storage(feedHex, uint256.NewInt(7), nil, ">", uint256.NewInt(0)),
		validity.Storage(feedHex, uint256.NewInt(7), nil, "<=", uint256.NewInt(50)),
		validity.BlockNumber("<=", bound),
	}
}

func newSeq(c *fakeChain) *Sequencer { return &Sequencer{Chain: c, ChainID: testChain, BlockMs: 200} }

func fund(c *fakeChain, w wallet, wei uint64) { c.balance[w.addr] = new(big.Int).SetUint64(wei) }

func TestParkedWhileThePredicateIsFalseThenPromotedAfterTheSlotChanges(t *testing.T) {
	c, w := newFake(), newWallet(t)
	s := newSeq(c)
	fund(c, w, 1e18)
	raw, hash := w.tx(t, 0, 100_000, 1000, 100)
	got, ref := s.Submit(context.Background(), raw, preds(1100))
	if ref != nil || got != hash {
		t.Fatalf("submit: %v, hash %x want %x", ref, got, hash)
	}
	if p, _ := s.Promote(context.Background()); len(p) != 0 || len(c.included) != 0 {
		t.Fatalf("included while the predicate is false: %v", p)
	}
	if n := len(s.Parked()); n != 1 {
		t.Fatalf("parked = %d, want 1", n)
	}
	c.set(feed, 7, 60) // a new answer above the trigger: still waiting
	if p, _ := s.Promote(context.Background()); len(p) != 0 {
		t.Fatalf("promoted at answer 60 > 50")
	}
	c.set(feed, 7, 50) // the price update: answer == X
	p, err := s.Promote(context.Background())
	if err != nil || len(p) != 1 || p[0].Hash != hash || len(c.included) != 1 {
		t.Fatalf("not promoted after the update: %v %v", p, err)
	}
	if p[0].Block != 1001 {
		t.Fatalf("promoted in block %d, want 1001 (the block being built)", p[0].Block)
	}
	if n := len(s.Parked()); n != 0 {
		t.Fatalf("still parked after promotion: %d", n)
	}
}

func TestLaneBalanceRuleIsGasLimitTimesMaxFeeExact(t *testing.T) {
	c, w := newFake(), newWallet(t)
	s := newSeq(c)
	raw, _ := w.tx(t, 0, 100_000, 1000, 100)
	fund(c, w, 100_000*1000-1) // 1 wei short
	if _, ref := s.Submit(context.Background(), raw, preds(1100)); ref == nil || !strings.Contains(ref.Message, "insufficient funds") {
		t.Fatalf("1 wei short was accepted: %v", ref)
	}
	fund(c, w, 100_000*1000)
	if _, ref := s.Submit(context.Background(), raw, preds(1100)); ref != nil {
		t.Fatalf("exact balance refused: %v", ref)
	}
}

func TestReplacementNeedsTenPercentMoreOnBothFees(t *testing.T) {
	c, w := newFake(), newWallet(t)
	s := newSeq(c)
	fund(c, w, 1e18)
	old, oldHash := w.tx(t, 0, 100_000, 1000, 100)
	if _, ref := s.Submit(context.Background(), old, preds(1100)); ref != nil {
		t.Fatal(ref)
	}
	for _, x := range []struct{ maxFee, tip uint64 }{{1100, 109}, {1099, 110}, {1000, 100}} {
		raw, _ := w.tx(t, 0, 100_001, x.maxFee, x.tip)
		if _, ref := s.Submit(context.Background(), raw, preds(1100)); ref == nil || !strings.Contains(ref.Message, "underpriced") {
			t.Fatalf("replacement max fee %d tip %d accepted (%v): both must be >= 1.1 x the old ones", x.maxFee, x.tip, ref)
		}
	}
	if p := s.Parked(); len(p) != 1 || p[0].Hash != oldHash {
		t.Fatalf("a refused replacement changed the pool: %v", p)
	}
	raw, newHash := w.tx(t, 0, 100_001, 1100, 110)
	if _, ref := s.Submit(context.Background(), raw, preds(1100)); ref != nil {
		t.Fatalf("a 10 %% bump on both fees refused: %v", ref)
	}
	if p := s.Parked(); len(p) != 1 || p[0].Hash != newHash {
		t.Fatalf("after the replacement the pool holds %v, want only the new tx", p)
	}
	if n := s.Count("replaced"); n != 1 {
		t.Fatalf("replaced = %d", n)
	}
	// the same tx again is "already known" (the validity sender treats that as accepted)
	if _, ref := s.Submit(context.Background(), raw, preds(1100)); ref == nil || !strings.Contains(ref.Message, "already known") {
		t.Fatalf("the same tx twice: %v", ref)
	}
}

func TestBlockBoundMustBeAheadAndWithin60Seconds(t *testing.T) {
	c, w := newFake(), newWallet(t)
	s := newSeq(c)
	fund(c, w, 1e18)
	raw, _ := w.tx(t, 0, 100_000, 1000, 100)
	// head 1000, 200 ms blocks: 60 s = 300 blocks -> bounds 1001..1300 are fine
	if _, ref := s.Submit(context.Background(), raw, preds(1000)); ref == nil {
		t.Fatal("a bound that already passed (the head) was accepted")
	}
	if _, ref := s.Submit(context.Background(), raw, preds(1301)); ref == nil {
		t.Fatal("a bound 60.2 s ahead was accepted")
	}
	if _, ref := s.Submit(context.Background(), raw, preds(1300)); ref != nil {
		t.Fatalf("a bound exactly 60 s ahead refused: %v", ref)
	}
}

func TestNonceChainAndPredicateRules(t *testing.T) {
	c, w := newFake(), newWallet(t)
	s := newSeq(c)
	fund(c, w, 1e18)
	c.nonce[w.addr] = 5
	low, _ := w.tx(t, 4, 100_000, 1000, 100)
	if _, ref := s.Submit(context.Background(), low, preds(1100)); ref == nil || !strings.Contains(ref.Message, "nonce too low") {
		t.Fatalf("an old nonce (the lagging-node case) accepted: %v", ref)
	}
	gap, _ := w.tx(t, 6, 100_000, 1000, 100)
	if _, ref := s.Submit(context.Background(), gap, preds(1100)); ref == nil || !strings.Contains(ref.Message, "nonce") {
		t.Fatalf("a nonce gap accepted: %v", ref)
	}
	ok, _ := w.tx(t, 5, 100_000, 1000, 100)
	if _, ref := s.Submit(context.Background(), ok, nil); ref == nil {
		t.Fatal("no predicates accepted")
	}
	many := make([]validity.Predicate, 65)
	for i := range many {
		many[i] = validity.BlockNumber("<=", 1100)
	}
	if _, ref := s.Submit(context.Background(), ok, many); ref == nil {
		t.Fatal("65 predicates accepted (limit 64)")
	}
	bad := []validity.Predicate{{Type: "storage", Params: map[string]string{"address": feedHex, "slot": "0x7", "op": "~", "value": "0x1"}}}
	if _, ref := s.Submit(context.Background(), ok, bad); ref == nil {
		t.Fatal("an unknown op accepted")
	}
	other := signer.New(mustKey(t), 1) // signed for another chain
	raw, _, _ := other.Sign(context.Background(), signer.TxParams{Nonce: 0, To: target, GasLimit: 21000, MaxFeePerGas: big.NewInt(1000), MaxPriorityFee: big.NewInt(1)})
	if _, ref := s.Submit(context.Background(), raw, preds(1100)); ref == nil || !strings.Contains(ref.Message, "chain") {
		t.Fatalf("a tx of another chain accepted: %v", ref)
	}
	if _, ref := s.Submit(context.Background(), ok, preds(1100)); ref != nil {
		t.Fatalf("the right tx refused: %v", ref)
	}
}

func mustKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// two lanes wait for the same update AND pin the same position word (slot 9 == 1). The higher tip goes first;
// its liquidation changes the word, so the second is NOT included (no gas): the re-check after every tx.
func TestPromotionIsByTipAndRechecksAfterEveryIncludedTx(t *testing.T) {
	c, a, b := newFake(), newWallet(t), newWallet(t)
	s := newSeq(c)
	fund(c, a, 1e18)
	fund(c, b, 1e18)
	c.set(feed, 9, 1)
	pin := func(bound uint64) []validity.Predicate {
		return append(preds(bound), validity.Storage(feedHex, uint256.NewInt(9), nil, "=", uint256.NewInt(1)))
	}
	rawA, hashA := a.tx(t, 0, 100_000, 1000, 100)
	rawB, hashB := b.tx(t, 0, 100_000, 2000, 300)
	for _, raw := range [][]byte{rawA, rawB} { // the low tip arrives first
		if _, ref := s.Submit(context.Background(), raw, pin(1100)); ref != nil {
			t.Fatal(ref)
		}
	}
	c.effect = func(c *fakeChain, h [32]byte) { // whoever lands takes the position
		c.storage[skey(feed, uint256.NewInt(9))] = *uint256.NewInt(0)
	}
	c.set(feed, 7, 40)
	p, err := s.Promote(context.Background())
	if err != nil || len(p) != 1 || p[0].Hash != hashB {
		t.Fatalf("promoted %v (%v), want only the 300-tip tx %x", p, err, hashB[:4])
	}
	if len(c.included) != 1 {
		t.Fatalf("%d txs included, want 1: the loser's position predicate is false after the winner", len(c.included))
	}
	if q := s.Parked(); len(q) != 1 || q[0].Hash != hashA {
		t.Fatalf("the loser must stay parked until its bound: %v", q)
	}
	c.head = 1100 // block 1100 sealed: the next block is 1101 > the bound
	s.Sealed(context.Background())
	if len(s.Parked()) != 0 || s.Count("expired") != 1 {
		t.Fatalf("the loser did not expire after its bound: parked %d, expired %d", len(s.Parked()), s.Count("expired"))
	}
}

func TestMaskSelectsTheBitsThatAreCompared(t *testing.T) {
	c, w := newFake(), newWallet(t)
	s := newSeq(c)
	fund(c, w, 1e18)
	mask := uint256.NewInt(0xff)
	c.set(feed, 7, 0x1234) // low byte 0x34 = 52
	raw, _ := w.tx(t, 0, 100_000, 1000, 100)
	ps := []validity.Predicate{validity.Storage(feedHex, uint256.NewInt(7), mask, "<=", uint256.NewInt(52)), validity.BlockNumber("<=", 1100)}
	if _, ref := s.Submit(context.Background(), raw, ps); ref != nil {
		t.Fatal(ref)
	}
	// true at submission: a validity tx whose predicates hold goes into the block being built at once
	if len(c.included) != 1 {
		t.Fatalf("predicates true at submission (0x34 <= 52 under the mask): %d included, want 1", len(c.included))
	}
}

func TestATxWhoseNonceWasUsedOrWhoseLaneWasDrainedIsNotIncluded(t *testing.T) {
	c, w := newFake(), newWallet(t)
	s := newSeq(c)
	fund(c, w, 1e18)
	raw, _ := w.tx(t, 0, 100_000, 1000, 100)
	if _, ref := s.Submit(context.Background(), raw, preds(1100)); ref != nil {
		t.Fatal(ref)
	}
	fund(c, w, 5) // the lane was emptied while the tx waited
	c.set(feed, 7, 40)
	if p, _ := s.Promote(context.Background()); len(p) != 0 || len(c.included) != 0 {
		t.Fatal("a tx whose lane cannot pay was included")
	}
}

// the wire format: the REAL validity sender parks through the JSON-RPC endpoint, a second better plan
// replaces it (preemption), and the stand-in accepts the replacement only because it carries the 10 % bump.
func TestTheRealValiditySenderSpeaksToTheStandIn(t *testing.T) {
	c := newFake()
	s := newSeq(c)
	srv := httptest.NewServer(s)
	defer srv.Close()
	lane := newWallet(t)
	fund(c, lane, 1e18)
	reads := chainRPC{c}
	vs, err := validity.NewSender(eth.NewClient(srv.URL), reads, []*signer.Signer{lane.s})
	if err != nil {
		t.Fatal(err)
	}
	vs.BlockMs, vs.TipCapWei = 200, 1000
	head := chain.Header{Number: 1000, BaseFee: 10}
	plan := func(key string, tip uint64, prio int64) strategy.Tx {
		return strategy.Tx{To: target, Data: []byte{9}, GasLimit: 100_000, MaxPriorityWei: tip, Deadline: 1 << 40,
			Cond: &validity.Cond{Key: key, Head: head, Priority: prio, Preds: preds(0)[:2]}}
	}
	if err := vs.Send(context.Background(), "m1", plan("weak", 100, 10)); err != nil {
		t.Fatalf("park: %v", err)
	}
	if n := len(s.Parked()); n != 1 {
		t.Fatalf("stand-in holds %d txs, want 1", n)
	}
	if got := s.Parked()[0]; got.Tip != 100 || got.MaxFee != 4*10+100 || got.Bound != 1100 {
		t.Fatalf("parked tx tip %d max fee %d bound %d, want 100 / 140 / 1100 (20 s of 200 ms blocks)", got.Tip, got.MaxFee, got.Bound)
	}
	if err := vs.Send(context.Background(), "m1", plan("strong", 100, 100)); err != nil {
		t.Fatalf("preemption refused: %v", err)
	}
	p := s.Parked()
	if len(p) != 1 || p[0].Tip != 111 || s.Count("replaced") != 1 {
		t.Fatalf("after preemption: %+v replaced %d, want one tx with tip 111 (1.1 x 100 + 1)", p, s.Count("replaced"))
	}
	// a refusal reaches the sender as a JSON-RPC error = the lane is free again
	fund(c, lane, 1)
	c.nonce[lane.addr] = 1 // pretend the parked tx landed
	s.Sealed(context.Background())
	vs2, _ := validity.NewSender(eth.NewClient(srv.URL), reads, []*signer.Signer{lane.s})
	vs2.BlockMs = 200
	err = vs2.Send(context.Background(), "m1", plan("poor", 100, 1))
	if err == nil || !strings.Contains(err.Error(), "insufficient funds") {
		t.Fatalf("a lane that cannot pay: %v, want the stand-in's insufficient funds refusal", err)
	}
	if len(vs2.Waiting()) != 0 {
		t.Fatal("a refused tx left its lane taken")
	}
}

// chainRPC answers the sender's reads (nonce, balance) from the fake chain.
type chainRPC struct{ c *fakeChain }

func (r chainRPC) Call(_ context.Context, method string, params []any, out any) error {
	addr := func() [20]byte {
		var a [20]byte
		b, _ := hex.DecodeString(strings.TrimPrefix(params[0].(string), "0x"))
		copy(a[:], b)
		return a
	}
	p := out.(*string)
	switch method {
	case "eth_getTransactionCount":
		n, _ := r.c.Nonce(context.Background(), addr())
		*p = uint256.NewInt(n).Hex()
	case "eth_getBalance":
		b, _ := r.c.Balance(context.Background(), addr())
		*p = "0x" + b.Text(16)
	default:
		*p = "0x0"
	}
	return nil
}

func TestJSONRPCErrorsAndUnknownMethods(t *testing.T) {
	c := newFake()
	srv := httptest.NewServer(newSeq(c))
	defer srv.Close()
	post := func(body string) map[string]any {
		resp, err := http.Post(srv.URL, "application/json", bytes.NewReader([]byte(body)))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var m map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	if m := post(`{"jsonrpc":"2.0","id":1,"method":"eth_getBalance","params":[]}`); m["error"] == nil {
		t.Fatalf("a read was answered by the sequencer stand-in: %v", m)
	}
	if m := post(`{"jsonrpc":"2.0","id":1,"method":"base_sendRawTransactionValidity","params":["0x00",{"validity":[]}]}`); m["error"] == nil {
		t.Fatalf("garbage accepted: %v", m)
	}
	if m := post(`{"jsonrpc":"2.0","id":1,"method":"eth_chainId","params":[]}`); m["result"] != fmt.Sprintf("0x%x", testChain) {
		t.Fatalf("chain id: %v", m)
	}
}
