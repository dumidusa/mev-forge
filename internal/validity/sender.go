package validity

// W5.1b: the validity-tx sender. A validity tx waits ("parked") inside the Base sequencer until its
// predicates are true, then is promoted right after the tx that made them true. While it waits, its
// sender's nonce lane is blocked (docs/BASE_ORDERING.md §2), so:
//
//	one LANE = one wallet = at most one waiting tx
//	park     lane free -> nonce = getTransactionCount(latest), sign, base_sendRawTransactionValidity
//	         predicates + block_number <= head + ExpiryBlocks (Base refuses bounds > 60 s ahead)
//	settle   every new block: a lane whose bound passed is free again; its nonce moved = INCLUDED
//	         (promoted and landed), else it expired unused (cost: nothing) and the nonce is reused
//
// A tx that never lands pays nothing, so the loop simply re-parks a still-near position after expiry
// (and after every AnswerUpdated, once the expiry is short). Several lanes need the contract to allow
// several bot addresses (Liquidator.sol has one BOT today -> 1 lane until that change).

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

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/signer"
	"github.com/dumidu/mev-sim/internal/strategy"
)

// RPC is the JSON-RPC call eth.Client provides.
type RPC interface {
	Call(ctx context.Context, method string, params []any, out any) error
}

// Cond is what a module puts in strategy.Tx.Cond for a validity tx.
type Cond struct {
	Key   string       // what the tx waits for (e.g. market:user); one waiting tx per key
	Head  chain.Header // block the plan was built on (expiry and fee base)
	Preds []Predicate  // without the block bound: the sender adds it
}

// Parked is one waiting tx.
type Parked struct {
	Key      string
	Lane     int
	Nonce    uint64
	MaxBlock uint64
	Hash     [32]byte
	SentAt   time.Time
	Plan     strategy.Plan
}

// Result of a parked tx after its bound passed.
type Result struct {
	Parked
	Included bool // the lane's nonce moved: promoted and landed (the receipt says won or reverted)
}

type lane struct {
	s      *signer.Signer
	addr   string
	parked *Parked
}

var (
	ErrNoLane   = errors.New("validity: every lane has a waiting tx")
	ErrParked   = errors.New("validity: this key already has a waiting tx")
	ErrExpiry   = errors.New("validity: expiry must be 1..29 blocks (Base: <= 60 s ahead)")
	maxExpiry   = uint64(29) // 58 s at 2 s blocks
	defaultMul  = uint64(4)  // maxFee = 4 x base fee + tip: still valid if the base fee rises while parked
	defaultExpi = uint64(10) // ASSUMED 20 s: short = a dead tx (round moved, price stayed) frees its lane fast
)

// Sender parks validity txs on lanes. It implements strategy.Sender (Tx.Cond must be a *Cond).
type Sender struct {
	Sequencer    RPC // base_sendRawTransactionValidity (https://mainnet-sequencer.base.org)
	Chain        RPC // reads: nonces
	FeeCapMul    uint64
	ExpiryBlocks uint64

	mu    sync.Mutex
	lanes []lane
	Sent  int
}

func NewSender(seq, chainRPC RPC, signers []*signer.Signer) (*Sender, error) {
	if seq == nil || chainRPC == nil || len(signers) == 0 {
		return nil, errors.New("validity: needs a sequencer, a chain RPC and at least one signer")
	}
	s := &Sender{Sequencer: seq, Chain: chainRPC}
	seen := map[[20]byte]bool{}
	for _, sg := range signers {
		a := sg.Address()
		if seen[a] {
			return nil, fmt.Errorf("validity: %s twice: one lane per wallet", sg)
		}
		seen[a] = true
		s.lanes = append(s.lanes, lane{s: sg, addr: "0x" + hex.EncodeToString(a[:])})
	}
	return s, nil
}

func (s *Sender) nonce(ctx context.Context, addr string) (uint64, error) {
	var h string
	if err := s.Chain.Call(ctx, "eth_getTransactionCount", []any{addr, "latest"}, &h); err != nil {
		return 0, fmt.Errorf("nonce: %w", err)
	}
	return strconv.ParseUint(strings.TrimPrefix(h, "0x"), 16, 64)
}

// Send parks the tx (strategy.Sender).
func (s *Sender) Send(ctx context.Context, module string, tx strategy.Tx) error {
	c, ok := tx.Cond.(*Cond)
	switch {
	case !ok || c == nil:
		return errors.New("validity: tx has no validity conditions")
	case len(c.Preds) == 0:
		return errors.New("validity: no predicates (a validity tx without them is a normal tx)")
	case tx.GasLimit == 0 || tx.Deadline == 0 || tx.To == ([20]byte{}):
		return errors.New("validity: tx needs a gas limit, a deadline and a recipient")
	case c.Head.BaseFee == 0:
		return errors.New("validity: head has no base fee")
	}
	exp := s.ExpiryBlocks
	if exp == 0 {
		exp = defaultExpi
	}
	if exp > maxExpiry {
		return ErrExpiry
	}
	mul := s.FeeCapMul
	if mul == 0 {
		mul = defaultMul
	}

	s.mu.Lock()
	li := -1
	for i := range s.lanes {
		if p := s.lanes[i].parked; p != nil && p.Key == c.Key {
			s.mu.Unlock()
			return ErrParked
		}
		if li < 0 && s.lanes[i].parked == nil {
			li = i
		}
	}
	if li < 0 {
		s.mu.Unlock()
		return ErrNoLane
	}
	ln := &s.lanes[li]
	ln.parked = &Parked{Key: c.Key, Lane: li} // reserve the lane while we sign and send
	s.mu.Unlock()
	release := func() { s.mu.Lock(); ln.parked = nil; s.mu.Unlock() }

	nonce, err := s.nonce(ctx, ln.addr)
	if err != nil {
		release()
		return err
	}
	tip := new(big.Int).SetUint64(tx.MaxPriorityWei)
	maxFee := new(big.Int).Add(new(big.Int).Mul(new(big.Int).SetUint64(c.Head.BaseFee), new(big.Int).SetUint64(mul)), tip)
	raw, hash, err := ln.s.Sign(ctx, signer.TxParams{Nonce: nonce, To: tx.To, Data: tx.Data, GasLimit: tx.GasLimit,
		MaxFeePerGas: maxFee, MaxPriorityFee: tip})
	if err != nil {
		release()
		return err
	}
	maxBlock := c.Head.Number + exp
	preds := append(append(make([]Predicate, 0, len(c.Preds)+1), c.Preds...), BlockNumber("<=", maxBlock))
	if len(preds) > 64 {
		release()
		return fmt.Errorf("validity: %d predicates > 64", len(preds))
	}
	var got string
	err = s.Sequencer.Call(ctx, "base_sendRawTransactionValidity",
		[]any{"0x" + hex.EncodeToString(raw), map[string]any{"validity": preds}}, &got)
	if err != nil && !strings.Contains(strings.ToLower(err.Error()), "already known") {
		release()
		return fmt.Errorf("validity: sequencer: %w", err)
	}
	s.mu.Lock()
	ln.parked = &Parked{Key: c.Key, Lane: li, Nonce: nonce, MaxBlock: maxBlock, Hash: hash, SentAt: time.Now(), Plan: tx.Plan}
	s.Sent++
	s.mu.Unlock()
	return nil
}

// Settle frees every lane whose bound passed at head and says if its tx landed. Call it every block.
// A nonce read error keeps the lane parked (checked again next block): never reuse a nonce on a guess.
func (s *Sender) Settle(ctx context.Context, head uint64) ([]Result, error) {
	s.mu.Lock()
	var due []Parked
	for i := range s.lanes {
		if p := s.lanes[i].parked; p != nil && p.MaxBlock > 0 && head > p.MaxBlock {
			due = append(due, *p)
		}
	}
	s.mu.Unlock()
	var out []Result
	var errs []error
	for _, p := range due {
		n, err := s.nonce(ctx, s.lanes[p.Lane].addr)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		out = append(out, Result{Parked: p, Included: n > p.Nonce})
		s.mu.Lock()
		if cur := s.lanes[p.Lane].parked; cur != nil && cur.Hash == p.Hash {
			s.lanes[p.Lane].parked = nil
		}
		s.mu.Unlock()
	}
	return out, errors.Join(errs...)
}

// Waiting returns the parked txs (status line / report).
func (s *Sender) Waiting() []Parked {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Parked
	for i := range s.lanes {
		if p := s.lanes[i].parked; p != nil && p.MaxBlock > 0 {
			out = append(out, *p)
		}
	}
	return out
}
