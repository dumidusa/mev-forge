// Package sender signs a module's tx and broadcasts it (W5.1). It is a strategy.Sender: the Runner only
// calls it for a LIVE module (dry-run modules never reach it), after every safety check.
//
//	nonce   a local counter, loaded once from the chain ("pending"); no RPC round trip per tx. A tx that
//	        no endpoint accepted, or a "nonce too low" answer, re-reads it from the chain (no stuck gap)
//	fee     EIP-1559: maxFee = FeeCapMul x latest base fee + tip; tip = the module's bid (W5.2)
//	send    eth_sendRawTransaction to every endpoint at once; accepted by ANY = sent ("already known" too)
//	pending every sent tx is remembered (hash, nonce, module) for the receipt watcher (W5.5)
package sender

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dumidu/mev-sim/internal/signer"
	"github.com/dumidu/mev-sim/internal/strategy"
)

// RPC is the JSON-RPC call eth.Client provides.
type RPC interface {
	Call(ctx context.Context, method string, params []any, out any) error
}

// Nonces is the bot address's next nonce, kept locally.
type Nonces struct {
	RPC  RPC
	Addr string // 0x.. (the signer's address)

	mu      sync.Mutex
	next    uint64
	loaded  bool
	Resyncs int
}

func hexQty(s string) (uint64, error) {
	return strconv.ParseUint(strings.TrimPrefix(s, "0x"), 16, 64)
}

func (n *Nonces) load(ctx context.Context) error {
	var s string
	if err := n.RPC.Call(ctx, "eth_getTransactionCount", []any{n.Addr, "pending"}, &s); err != nil {
		return fmt.Errorf("nonce: %w", err)
	}
	v, err := hexQty(s)
	if err != nil {
		return fmt.Errorf("nonce: %q: %w", s, err)
	}
	n.next, n.loaded = v, true
	return nil
}

// Reserve returns the nonce to use and moves the counter on.
func (n *Nonces) Reserve(ctx context.Context) (uint64, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.loaded {
		if err := n.load(ctx); err != nil {
			return 0, err
		}
	}
	v := n.next
	n.next++
	return v, nil
}

// Resync forgets the local counter: the next Reserve reads the chain again.
func (n *Nonces) Resync() {
	n.mu.Lock()
	n.loaded = false
	n.Resyncs++
	n.mu.Unlock()
}

// Pending is one broadcast tx waiting for its receipt.
type Pending struct {
	Hash   [32]byte
	Nonce  uint64
	Module string
	SentAt time.Time
	Plan   strategy.Plan
}

// Sender implements strategy.Sender.
type Sender struct {
	Signer    *signer.Signer
	Endpoints []RPC // >= 1; the first also gives the base fee
	Nonces    *Nonces
	FeeCapMul uint64        // maxFee = FeeCapMul x base fee + tip (0 = 2)
	Timeout   time.Duration // per broadcast (0 = 2 s)

	mu      sync.Mutex
	pending map[[32]byte]Pending
	Sent    int
}

func New(s *signer.Signer, endpoints []RPC) (*Sender, error) {
	if s == nil || len(endpoints) == 0 {
		return nil, errors.New("sender: needs a signer and at least one endpoint")
	}
	a := s.Address()
	return &Sender{Signer: s, Endpoints: endpoints, pending: map[[32]byte]Pending{},
		Nonces: &Nonces{RPC: endpoints[0], Addr: "0x" + hex.EncodeToString(a[:])}}, nil
}

func (s *Sender) baseFee(ctx context.Context) (*big.Int, error) {
	var h struct {
		BaseFee string `json:"baseFeePerGas"`
	}
	if err := s.Endpoints[0].Call(ctx, "eth_getBlockByNumber", []any{"latest", false}, &h); err != nil {
		return nil, fmt.Errorf("base fee: %w", err)
	}
	v, ok := new(big.Int).SetString(strings.TrimPrefix(h.BaseFee, "0x"), 16)
	if !ok {
		return nil, fmt.Errorf("base fee: %q", h.BaseFee)
	}
	return v, nil
}

// accepted: the node took the tx, or already has it (sent by us through another endpoint).
func accepted(err error) bool {
	if err == nil {
		return true
	}
	m := strings.ToLower(err.Error())
	return strings.Contains(m, "already known") || strings.Contains(m, "known transaction")
}

func nonceTooLow(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "nonce too low")
}

// Send signs the tx with the next nonce and broadcasts it to every endpoint at once.
func (s *Sender) Send(ctx context.Context, module string, tx strategy.Tx) error {
	switch {
	case tx.GasLimit == 0:
		return errors.New("sender: tx has no gas limit")
	case tx.Deadline == 0:
		return errors.New("sender: tx has no deadline")
	case tx.To == ([20]byte{}):
		return errors.New("sender: tx has no recipient")
	}
	base, err := s.baseFee(ctx)
	if err != nil {
		return err
	}
	mul := s.FeeCapMul
	if mul == 0 {
		mul = 2
	}
	tip := new(big.Int).SetUint64(tx.MaxPriorityWei)
	maxFee := new(big.Int).Add(new(big.Int).Mul(base, new(big.Int).SetUint64(mul)), tip)
	nonce, err := s.Nonces.Reserve(ctx)
	if err != nil {
		return err
	}
	raw, hash, err := s.Signer.Sign(ctx, signer.TxParams{Nonce: nonce, To: tx.To, Data: tx.Data, GasLimit: tx.GasLimit,
		MaxFeePerGas: maxFee, MaxPriorityFee: tip})
	if err != nil {
		s.Nonces.Resync()
		return err
	}
	rawHex := "0x" + hex.EncodeToString(raw)
	timeout := s.Timeout
	if timeout == 0 {
		timeout = 2 * time.Second
	}
	errs := make([]error, len(s.Endpoints))
	var wg sync.WaitGroup
	for i, ep := range s.Endpoints {
		wg.Add(1)
		go func(i int, ep RPC) {
			defer wg.Done()
			c, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			var got string
			errs[i] = ep.Call(c, "eth_sendRawTransaction", []any{rawHex}, &got)
		}(i, ep)
	}
	wg.Wait()
	ok, low := false, false
	for _, e := range errs {
		ok = ok || accepted(e)
		low = low || nonceTooLow(e)
	}
	if !ok {
		s.Nonces.Resync() // the nonce was not used: read it again (also after "nonce too low")
		return fmt.Errorf("sender: no endpoint accepted the tx: %w", errors.Join(errs...))
	}
	if low { // one endpoint is behind or another sender used the nonce: re-read before the next tx
		s.Nonces.Resync()
	}
	s.mu.Lock()
	s.pending[hash] = Pending{Hash: hash, Nonce: nonce, Module: module, SentAt: time.Now(), Plan: tx.Plan}
	s.Sent++
	s.mu.Unlock()
	return nil
}

// TakePending returns and forgets the txs waiting for a receipt (the receipt watcher, W5.5).
func (s *Sender) TakePending() []Pending {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Pending, 0, len(s.pending))
	for _, p := range s.pending {
		out = append(out, p)
	}
	clear(s.pending)
	return out
}
