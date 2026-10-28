package sender

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"testing"

	"github.com/dumidu/mev-sim/internal/signer"
	"github.com/dumidu/mev-sim/internal/strategy"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
)

// node is a fake endpoint: nonce count, base fee, and a scripted answer to eth_sendRawTransaction.
type node struct {
	mu      sync.Mutex
	count   uint64 // eth_getTransactionCount answer
	baseFee uint64
	reject  string // "" = accept
	got     []*types.Transaction
	counts  int // eth_getTransactionCount calls
}

func (n *node) Call(_ context.Context, method string, params []any, out any) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	switch method {
	case "eth_getTransactionCount":
		n.counts++
		*(out.(*string)) = fmt.Sprintf("0x%x", n.count)
	case "eth_getBlockByNumber":
		p := out.(*struct {
			BaseFee string `json:"baseFeePerGas"`
		})
		p.BaseFee = fmt.Sprintf("0x%x", n.baseFee)
	case "eth_sendRawTransaction":
		if n.reject != "" {
			return errors.New(n.reject)
		}
		b, _ := hex.DecodeString(strings.TrimPrefix(params[0].(string), "0x"))
		var tx types.Transaction
		if err := tx.UnmarshalBinary(b); err != nil {
			return err
		}
		n.got = append(n.got, &tx)
		*(out.(*string)) = tx.Hash().Hex()
	default:
		return fmt.Errorf("unexpected %s", method)
	}
	return nil
}

// public Anvil test key #0 (never funded on a real chain)
func testSigner(t *testing.T) *signer.Signer {
	k, err := crypto.HexToECDSA("ac0974bec39a17e36ba4a6b4d238ff944bacb478cbed5efcae784d7bf4f2ff80")
	if err != nil {
		t.Fatal(err)
	}
	return signer.New(k, 8453)
}

func tx() strategy.Tx {
	return strategy.Tx{To: [20]byte{0x77}, Data: []byte{1, 2, 3}, GasLimit: 900_000, MaxPriorityWei: 1_000_000, Deadline: 99}
}

func TestSendToTwoEndpoints(t *testing.T) {
	a, b := &node{count: 5, baseFee: 10_000_000}, &node{reject: "connection refused"}
	s, err := New(testSigner(t), []RPC{a, b})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Send(context.Background(), "M1", tx()); err != nil {
		t.Fatalf("one endpoint down must not stop the send: %v", err)
	}
	if err := s.Send(context.Background(), "M1", tx()); err != nil {
		t.Fatal(err)
	}
	if len(a.got) != 2 || a.got[0].Nonce() != 5 || a.got[1].Nonce() != 6 || a.counts != 1 {
		t.Fatalf("nonces from a local counter (one chain read): got %d txs, counts %d", len(a.got), a.counts)
	}
	g := a.got[0]
	// maxFee = 2 x 0.01 gwei + 0.001 gwei tip = 21,000,000 wei
	if g.GasFeeCap().Cmp(big.NewInt(21_000_000)) != 0 || g.GasTipCap().Cmp(big.NewInt(1_000_000)) != 0 || g.Gas() != 900_000 ||
		g.ChainId().Uint64() != 8453 || *g.To() != [20]byte{0x77} {
		t.Fatalf("fees / gas / chain: cap %s tip %s gas %d", g.GasFeeCap(), g.GasTipCap(), g.Gas())
	}
	from, _ := types.Sender(types.LatestSignerForChainID(big.NewInt(8453)), g)
	if from.Hex() != "0xf39Fd6e51aad88F6F4ce6aB8827279cffFb92266" {
		t.Fatalf("signed by %s", from.Hex())
	}
	if p := s.TakePending(); len(p) != 2 || p[0].Module != "M1" || len(s.TakePending()) != 0 {
		t.Fatal("pending list for the receipt watcher")
	}
}

func TestNobodyAcceptsResyncsTheNonce(t *testing.T) {
	a := &node{count: 5, baseFee: 1, reject: "insufficient funds"}
	b := &node{reject: "timeout"}
	s, _ := New(testSigner(t), []RPC{a, b})
	if err := s.Send(context.Background(), "M1", tx()); err == nil {
		t.Fatal("no endpoint accepted: must be an error")
	}
	if s.Nonces.Resyncs != 1 {
		t.Fatal("an unused nonce must be re-read, or every later tx waits behind a gap")
	}
	a.reject = ""
	if err := s.Send(context.Background(), "M1", tx()); err != nil || a.got[0].Nonce() != 5 || a.counts != 2 {
		t.Fatalf("after the resync the same nonce 5 is used again: %v", err)
	}
}

func TestAlreadyKnownAndNonceTooLow(t *testing.T) {
	a := &node{count: 3, baseFee: 1, reject: "already known"}
	s, _ := New(testSigner(t), []RPC{a})
	if err := s.Send(context.Background(), "M1", tx()); err != nil {
		t.Fatalf("'already known' = the node has it = sent: %v", err)
	}
	a.reject = "nonce too low"
	if err := s.Send(context.Background(), "M1", tx()); err == nil || s.Nonces.Resyncs != 1 {
		t.Fatalf("nonce too low: error + resync, got %v resyncs %d", err, s.Nonces.Resyncs)
	}
}

func TestRefusesIncompleteTx(t *testing.T) {
	s, _ := New(testSigner(t), []RPC{&node{baseFee: 1}})
	for name, mod := range map[string]func(*strategy.Tx){
		"no gas":       func(x *strategy.Tx) { x.GasLimit = 0 },
		"no deadline":  func(x *strategy.Tx) { x.Deadline = 0 },
		"no recipient": func(x *strategy.Tx) { x.To = [20]byte{} },
	} {
		x := tx()
		mod(&x)
		if err := s.Send(context.Background(), "M1", x); err == nil {
			t.Errorf("%s must be refused", name)
		}
	}
	if _, err := New(nil, nil); err == nil {
		t.Fatal("no signer / endpoints")
	}
}

// The Runner uses the Sender only for a LIVE module, and a dry-run module never reaches it.
func TestThroughRunner(t *testing.T) {
	a := &node{count: 0, baseFee: 1}
	s, _ := New(testSigner(t), []RPC{a})
	var _ strategy.Sender = s
	r := strategy.NewRunner(s, nil, nil)
	m := &mod{}
	_ = r.Add(m, strategy.Limits{Enabled: true, Live: true, MinNetCents: 1, MaxSizeCents: 1e9, MaxGasDayCents: 1e6,
		MaxLossDayCents: 1e6, MaxRevertsInRow: 3})
	d := r.Handle(context.Background(), strategy.Event{})
	if len(d) != 1 || d[0].Action != "sent" || len(a.got) != 1 {
		t.Fatalf("%+v", d)
	}
}

type mod struct{}

func (mod) Name() string { return "m" }
func (mod) Detect(context.Context, strategy.Event) []strategy.Opportunity {
	return []strategy.Opportunity{{Key: "k", EstNetCents: 100, Block: 1}}
}
func (mod) Simulate(_ context.Context, o strategy.Opportunity) (strategy.Plan, error) {
	return strategy.Plan{Opp: o, NetCents: 100, SizeCents: 1}, nil
}
func (mod) Build(_ context.Context, p strategy.Plan) (strategy.Tx, error) {
	x := tx()
	x.Plan = p
	return x, nil
}
