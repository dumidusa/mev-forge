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

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/signer"
	"github.com/dumidu/mev-sim/internal/strategy"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/holiman/uint256"
)

// fake sequencer + chain: nonce per address, records what was parked
type fake struct {
	mu     sync.Mutex
	nonces map[string]uint64
	reject string
	sent   []*types.Transaction
	preds  [][]Predicate
	fail   bool // chain reads fail
}

func (f *fake) Call(_ context.Context, method string, params []any, out any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch method {
	case "eth_getTransactionCount":
		if f.fail {
			return errors.New("429")
		}
		if params[1] != "latest" {
			return fmt.Errorf("want latest, got %v", params[1])
		}
		*(out.(*string)) = fmt.Sprintf("0x%x", f.nonces[params[0].(string)])
	case "base_sendRawTransactionValidity":
		if f.reject != "" {
			return errors.New(f.reject)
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
		f.sent, f.preds = append(f.sent, &tx), append(f.preds, v.Validity)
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
