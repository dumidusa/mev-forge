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
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/signer"
	"github.com/dumidu/mev-sim/internal/strategy"
	"github.com/holiman/uint256"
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

	// Priority decides which plans get the few lanes (higher first). M1: NET x closeness to the trigger
	// (ESTIMATED). 0 = lowest. Without it the first plan would keep a lane through every re-park.
	Priority int64

	reparks int // set by Repark / Refill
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
	Module   string
	Tx       strategy.Tx // what was parked: Repark sends the same calldata again with a new block bound
	Reparks  int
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

// queued is a plan refused for lack of a lane: a candidate for the next free one (Refill). It leaves when
// its contract deadline is too close to park it again (the same rule as a re-park), or when better plans
// fill the bounded queue.
type queued struct {
	tx     strategy.Tx
	module string
}

const maxQueued = 64 // bounded: the lowest priority leaves first

var (
	ErrNoLane   = errors.New("validity: every lane has a waiting tx (queued for the next free lane)")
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
	// Allow (AUDIT A3-1): asked before a plan is parked AGAIN by Refill / Repark (strategy.Runner.Allowed):
	// "" = go. Without it the kill switch, the day caps and the cooldown stop only NEW plans, while queued
	// and expired ones keep going out until their contract deadline. nil = no gate (tests, dry tools).
	// Set it before the first Send.
	Allow func(module string, p strategy.Plan) string

	mu    sync.Mutex
	lanes []lane
	queue map[string]queued
	Sent  int
}

func NewSender(seq, chainRPC RPC, signers []*signer.Signer) (*Sender, error) {
	if seq == nil || chainRPC == nil || len(signers) == 0 {
		return nil, errors.New("validity: needs a sequencer, a chain RPC and at least one signer")
	}
	s := &Sender{Sequencer: seq, Chain: chainRPC, queue: map[string]queued{}}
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
		s.enqueue(module, tx, c)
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
	ln.parked = &Parked{Key: c.Key, Lane: li, Nonce: nonce, MaxBlock: maxBlock, Hash: hash, SentAt: time.Now(), Plan: tx.Plan,
		Module: module, Tx: tx, Reparks: c.reparks}
	s.Sent++
	delete(s.queue, c.Key)
	s.mu.Unlock()
	return nil
}

// built is the block a plan was priced at: its quotes and calldata are from then. Not Cond.Head, which a
// re-park moves forward with the same (old) calldata.
func built(tx strategy.Tx) uint64 {
	if b := tx.Plan.Opp.Block; b > 0 {
		return b
	}
	return tx.Cond.(*Cond).Head.Number
}

// enqueue keeps a plan that found no free lane (call with s.mu held). The same key keeps only its newest
// plan; when the queue is full the lowest priority leaves (or the new plan, if it is the lowest).
func (s *Sender) enqueue(module string, tx strategy.Tx, c *Cond) {
	if s.queue == nil {
		s.queue = map[string]queued{}
	}
	if old, ok := s.queue[c.Key]; ok && built(old.tx) > built(tx) {
		return // a newer plan for this key is already queued
	}
	if _, ok := s.queue[c.Key]; !ok && len(s.queue) >= maxQueued {
		low, lowKey := c.Priority, ""
		for k, q := range s.queue {
			if p := q.tx.Cond.(*Cond).Priority; p < low {
				low, lowKey = p, k
			}
		}
		if lowKey == "" {
			return // the new plan is the lowest: not kept
		}
		delete(s.queue, lowKey)
	}
	s.queue[c.Key] = queued{tx: tx, module: module}
}

// Queued is how many plans wait for a lane (status line).
func (s *Sender) Queued() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.queue) }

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

// stillValid: can this waiting tx still fire if parked again at head? Not when:
//   - the contract deadline would pass before the new bound (the tx would revert Expired)
//   - an "=" predicate no longer holds (the position changed: liquidated / repaid by someone else)
//   - a ">" predicate is already true (the awaited round happened and did not cross: this tx can never fire)
//
// One eth_getStorageAt per storage predicate; any read error = not valid (never park blind).
func (s *Sender) stillValid(ctx context.Context, head chain.Header, tx strategy.Tx) (bool, string) {
	c, ok := tx.Cond.(*Cond)
	if !ok || c == nil {
		return false, "no conditions"
	}
	if s.tooLate(head, tx) {
		return false, "contract deadline"
	}
	for _, p := range c.Preds {
		if p.Type != "storage" {
			continue
		}
		var h string
		if err := s.Chain.Call(ctx, "eth_getStorageAt", []any{p.Params["address"], p.Params["slot"], "latest"}, &h); err != nil {
			return false, "storage read: " + err.Error()
		}
		cur := new(uint256.Int)
		if err := cur.SetFromHex(trimHex(h)); err != nil {
			return false, "storage value: " + err.Error()
		}
		if m, ok := p.Params["mask"]; ok {
			var mask uint256.Int
			if err := mask.SetFromHex(m); err != nil {
				return false, "mask: " + err.Error()
			}
			cur.And(cur, &mask)
		}
		var want uint256.Int
		if err := want.SetFromHex(p.Params["value"]); err != nil {
			return false, "value: " + err.Error()
		}
		switch p.Params["op"] {
		case "=":
			if !cur.Eq(&want) {
				return false, "position changed"
			}
		case ">":
			if cur.Gt(&want) {
				return false, "awaited round already happened"
			}
		}
	}
	return true, ""
}

// tooLate: a new block bound from head would end after the contract deadline (2 s blocks): the tx would
// revert Expired. No RPC.
func (s *Sender) tooLate(head chain.Header, tx strategy.Tx) bool {
	exp := s.ExpiryBlocks
	if exp == 0 {
		exp = defaultExpi
	}
	return head.Timestamp+2*exp+2 >= tx.Deadline
}

// again: the same calldata with a new head (block bound + fee base); reparked counts one more re-park.
func again(tx strategy.Tx, head chain.Header, reparked bool) strategy.Tx {
	c := *tx.Cond.(*Cond)
	c.Head = head
	if reparked {
		c.reparks++
	}
	tx.Cond = &c
	return tx
}

// Repark: a parked tx expired unused (its price never crossed in time). If it is still worth waiting for
// (stillValid), park the SAME calldata again with a new block bound, no new quotes (the plan is re-priced
// on its own schedule). The live loop uses Refill, which also lets better plans take the lane.
func (s *Sender) Repark(ctx context.Context, head chain.Header, r Result) (bool, string) {
	if r.Included {
		return false, "included"
	}
	if s.Allow != nil {
		if why := s.Allow(r.Module, r.Tx.Plan); why != "" {
			return false, why
		}
	}
	if ok, why := s.stillValid(ctx, head, r.Tx); !ok {
		return false, why
	}
	if err := s.Send(ctx, r.Module, again(r.Tx, head, true)); err != nil {
		return false, "send: " + err.Error()
	}
	return true, ""
}

// Refill gives the free lanes to the most valuable candidates (Cond.Priority, then the newest plan):
// the waiting txs that just expired unused (re-park, same calldata) and the plans queued earlier because
// every lane was busy. Each one passes stillValid first. An expired plan that loses its lane to a better
// one is queued (it can come back), not lost. Call it after Settle, every block or tick. Returns notes.
func (s *Sender) Refill(ctx context.Context, head chain.Header, expired []Result) []string {
	type cand struct {
		tx       strategy.Tx
		module   string
		key      string
		prio     int64
		built    uint64
		reparked bool // it was parked before (expired unused)
	}
	byKey := map[string]cand{}
	add := func(tx strategy.Tx, module string, reparked bool) {
		c, ok := tx.Cond.(*Cond)
		if !ok || c == nil {
			return
		}
		if old, ok := byKey[c.Key]; ok && old.built >= built(tx) {
			return // keep the newest plan of a key (a re-priced one beats a re-park of old calldata)
		}
		byKey[c.Key] = cand{tx: tx, module: module, key: c.Key, prio: c.Priority, built: built(tx), reparked: reparked}
	}
	s.mu.Lock()
	free := 0
	for i := range s.lanes {
		if s.lanes[i].parked == nil {
			free++
		}
	}
	for k, q := range s.queue {
		if s.tooLate(head, q.tx) {
			delete(s.queue, k) // too close to its contract deadline: the plan is re-priced on its own schedule
			continue
		}
		add(q.tx, q.module, q.tx.Cond.(*Cond).reparks > 0)
	}
	s.mu.Unlock()
	for _, r := range expired {
		if !r.Included {
			add(r.Tx, r.Module, true)
		}
	}
	if len(byKey) == 0 {
		return nil
	}
	cs := make([]cand, 0, len(byKey))
	for _, c := range byKey {
		cs = append(cs, c)
	}
	sort.Slice(cs, func(i, j int) bool {
		if cs[i].prio != cs[j].prio {
			return cs[i].prio > cs[j].prio
		}
		if cs[i].built != cs[j].built {
			return cs[i].built > cs[j].built
		}
		return cs[i].key < cs[j].key
	})
	var notes []string
	drop := func(key string) { s.mu.Lock(); delete(s.queue, key); s.mu.Unlock() }
	for _, c := range cs {
		if free == 0 {
			s.mu.Lock() // no lane left: keep it as a candidate for the next free one
			s.enqueue(c.module, c.tx, c.tx.Cond.(*Cond))
			s.mu.Unlock()
			continue
		}
		if s.Allow != nil { // before any RPC: a killed module must not even read storage
			if why := s.Allow(c.module, c.tx.Plan); why != "" {
				drop(c.key)
				notes = append(notes, fmt.Sprintf("%s not parked: %s", c.key, why))
				continue
			}
		}
		if ok, why := s.stillValid(ctx, head, c.tx); !ok {
			drop(c.key)
			if why != "contract deadline" {
				notes = append(notes, fmt.Sprintf("%s not parked: %s", c.key, why))
			}
			continue
		}
		err := s.Send(ctx, c.module, again(c.tx, head, c.reparked))
		switch {
		case err == nil:
			free--
			notes = append(notes, fmt.Sprintf("%s parked (priority %d)", c.key, c.prio))
		case errors.Is(err, ErrNoLane): // another plan took the lane meanwhile: Send queued it
			free = 0
		case errors.Is(err, ErrParked):
			drop(c.key)
		default:
			drop(c.key)
			notes = append(notes, fmt.Sprintf("%s not parked: %v", c.key, err))
		}
	}
	return notes
}

// trimHex: eth_getStorageAt returns 32 bytes with leading zeros; uint256 SetFromHex wants no leading zeros.
func trimHex(h string) string {
	t := strings.TrimLeft(strings.TrimPrefix(h, "0x"), "0")
	if t == "" {
		return "0x0"
	}
	return "0x" + t
}
