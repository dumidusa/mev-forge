package validity

// W5.1b: the validity-tx sender. A validity tx waits ("parked") inside the Base sequencer until its
// predicates are true, then is promoted right after the tx that made them true. While it waits, its
// sender's nonce lane is blocked (docs/BASE_ORDERING.md §2), so:
//
//	one LANE = one wallet = at most one waiting tx
//	park     lane free -> nonce = getTransactionCount(latest), sign, base_sendRawTransactionValidity
//	         predicates + block_number <= head + ExpiryBlocks (20 s of blocks; Base refuses bounds > 60 s ahead)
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
	"github.com/dumidu/mev-sim/internal/eth"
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

	// Round (2026-11-13, optional): the plan waits for Chainlink round R of this aggregator (its two round-slot
	// predicates). When round R is written WITHOUT crossing the trigger, the same tx waits for R+1 instead of
	// dying "awaited round already happened" (258x in the first live night): no re-pricing, no 7-20 s gap.
	Round *Round

	reparks int // set by Repark / Refill
}

// Round names the aggregator round a waiting plan's round predicates point at.
type Round struct {
	Aggregator string
	Base       uint64 // s_transmissions mapping slot
	R          uint32
}

// maxRolls: rounds one park may skip ahead (a price drifting away is re-priced by M1 on its own schedule).
const maxRolls = 8

// next returns a copy of c whose round-slot predicates (this aggregator, slot of round R) point at round R+1.
func (c *Cond) next() *Cond {
	from, to := TransmissionSlot(c.Round.Base, c.Round.R), TransmissionSlot(c.Round.Base, c.Round.R+1)
	n := *c
	n.Preds = make([]Predicate, len(c.Preds))
	for i, p := range c.Preds {
		if p.Type == "storage" && strings.EqualFold(p.Params["address"], c.Round.Aggregator) && p.Params["slot"] == hexOf(&from) {
			q := Predicate{Type: p.Type, Params: make(map[string]string, len(p.Params))}
			for k, v := range p.Params {
				q.Params[k] = v
			}
			q.Params["slot"] = hexOf(&to)
			p = q
		}
		n.Preds[i] = p
	}
	r := *c.Round
	r.R++
	n.Round = &r
	return &n
}

// rollPassed: while round R is written and did NOT cross the trigger, move the plan to R+1 (at most maxRolls).
// Not written yet, crossed (it fires at once) or a read error: the plan stays as it is.
func (s *Sender) rollPassed(ctx context.Context, c *Cond) *Cond {
	if c == nil || c.Round == nil {
		return c
	}
	for i := 0; i < maxRolls; i++ {
		slot := TransmissionSlot(c.Round.Base, c.Round.R)
		var h string
		if err := s.Chain.Call(ctx, "eth_getStorageAt", []any{c.Round.Aggregator, hexOf(&slot), "latest"}, &h); err != nil {
			return c
		}
		word := new(uint256.Int)
		if err := word.SetFromHex(trimHex(h)); err != nil {
			return c
		}
		ans := new(uint256.Int).And(word, &AnswerMask)
		if ans.IsZero() || crosses(c, hexOf(&slot), ans) {
			return c
		}
		c = c.next()
	}
	return c
}

// crosses: does the answer satisfy the plan's trigger predicate on that slot ("<=" / ">=" X)? No such predicate = true
// (never roll a plan we cannot judge).
func crosses(c *Cond, slot string, ans *uint256.Int) bool {
	for _, p := range c.Preds {
		if p.Type != "storage" || p.Params["slot"] != slot || !strings.EqualFold(p.Params["address"], c.Round.Aggregator) {
			continue
		}
		var x uint256.Int
		if x.SetFromHex(p.Params["value"]) != nil {
			continue
		}
		switch p.Params["op"] {
		case "<=":
			return !ans.Gt(&x)
		case ">=":
			return !ans.Lt(&x)
		}
	}
	return true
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
	// seen (review 2026-11-14): the highest next-nonce any read gave for this wallet. A nonce never goes back, so
	// a lower "latest" answer comes from an endpoint that lags (RPC pool / fallback): never sign with it.
	seen uint64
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
	ErrExpiry   = errors.New("validity: expiry must be 1 block .. 58 s of blocks (Base: <= 60 s ahead)")
	ErrLanePoor = errors.New("validity: the lane cannot pay even the base fee part of gas limit x max fee (refill it)")
	maxExpiryMs = uint64(58_000) // Base refuses bounds > 60 s ahead (base/base txpool validity.rs, read 2026-11-10)
	defaultMul  = uint64(4)      // maxFee = 4 x base fee + tip: still valid if the base fee rises while parked
	defaultExMs = uint64(20_000) // ASSUMED 20 s: short = a dead tx (round moved, price stayed) frees its lane fast
)

func (s *Sender) blockMs() uint64 {
	if s.BlockMs == 0 {
		return 2000
	}
	return s.BlockMs
}

// blocksSince: whole blocks between a block's timestamp (unix s) and now; 0 without a timestamp.
func (s *Sender) blocksSince(ts uint64) uint64 {
	now := time.Now
	if s.now != nil {
		now = s.now
	}
	n := now().UnixMilli()
	if ts == 0 || n <= int64(ts)*1000 {
		return 0
	}
	return uint64(n-int64(ts)*1000) / s.blockMs()
}

// expiry: how many blocks a parked tx may wait (ExpiryBlocks, or 20 s of blocks), inside Base's window.
func (s *Sender) expiry() (uint64, error) {
	exp := s.ExpiryBlocks
	if exp == 0 {
		exp = max(defaultExMs/s.blockMs(), 1)
	}
	if exp*s.blockMs() > maxExpiryMs {
		return 0, ErrExpiry
	}
	return exp, nil
}

// Sender parks validity txs on lanes. It implements strategy.Sender (Tx.Cond must be a *Cond).
type Sender struct {
	Sequencer RPC // base_sendRawTransactionValidity (https://mainnet-sequencer.base.org)
	Chain     RPC // reads: nonces
	// ClampToBalance (W6.7 step 3): the sequencer only takes a validity tx whose lane holds gas limit x max fee
	// (EIP-1559, EXACT). On: read the lane's balance before each park and lower the tip to what it affords (a bid
	// it cannot afford would be refused = a sure loss); a balance read error sends the tip as planned.
	ClampToBalance bool
	FeeCapMul      uint64
	now            func() time.Time // tests; nil = time.Now
	ExpiryBlocks   uint64           // block bound = head + this (0 = 20 s of blocks)
	// BlockMs: the chain's block time in ms (0 = 2000). Base = 200 since Denim (OBSERVED 2026-11-07). The
	// bound is in blocks but Base's limit (60 s) and the contract deadline are in seconds (AUDIT A4-5).
	BlockMs uint64
	// Allow (AUDIT A4-1): asked before every RE-park (Refill / Repark), which does not pass the Runner again:
	// "" = go on, else the reason the plan may not go out now (module killed, day limits, cooldown).
	// nil = no check (tests, the e2e tool). Set it before the first Refill.
	Allow func(module string, p strategy.Plan) string

	mu        sync.Mutex
	lanes     []lane
	queue     map[string]queued
	firstPark map[string]time.Time // key -> its first park: lane priority ages from here (2026-11-14), reset when it fires or dies
	Sent      int
}

// MaxFeeWei is the maxFeePerGas Send signs: mul x base fee + tip (mul 0 = 4). The sequencer only takes a tx
// whose wallet holds gasLimit x this, whatever the tx pays in the end (AUDIT A4-4: the live gate checks it).
func MaxFeeWei(baseFee, mul, tipWei uint64) *big.Int {
	if mul == 0 {
		mul = defaultMul
	}
	f := new(big.Int).Mul(new(big.Int).SetUint64(baseFee), new(big.Int).SetUint64(mul))
	return f.Add(f, new(big.Int).SetUint64(tipWei))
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
	return s.nonceAt(ctx, addr, "latest")
}

func (s *Sender) nonceAt(ctx context.Context, addr, tag string) (uint64, error) {
	var h string
	if err := s.Chain.Call(ctx, "eth_getTransactionCount", []any{addr, tag}, &h); err != nil {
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
	exp, err := s.expiry()
	if err != nil {
		return err
	}
	if c.Round != nil { // a round that passed without crossing: wait for the next one (same tx)
		c = s.rollPassed(ctx, c)
		tx.Cond = c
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
	s.lanes[li].parked = &Parked{Key: c.Key, Lane: li} // reserve the lane while we sign and send
	s.mu.Unlock()

	tipWei := tx.MaxPriorityWei
	if s.ClampToBalance { // the free lane that affords the bid (not simply the first free one)
		if li, tipWei, err = s.pickLane(ctx, li, c.Key, tx.GasLimit, c.Head.BaseFee, tipWei); err != nil {
			return err
		}
	}
	ln := &s.lanes[li]
	release := func() { s.free(li) }
	nonce, err := s.nonce(ctx, ln.addr)
	if err != nil {
		release()
		return err
	}
	s.mu.Lock()
	if nonce < ln.seen { // a lagging endpoint answered "latest": the nonce Settle saw is the truth
		nonce = ln.seen
	}
	ln.seen = nonce
	s.mu.Unlock()
	tip := new(big.Int).SetUint64(tipWei)
	maxFee := MaxFeeWei(c.Head.BaseFee, s.FeeCapMul, tipWei)
	raw, hash, err := ln.s.Sign(ctx, signer.TxParams{Nonce: nonce, To: tx.To, Data: tx.Data, GasLimit: tx.GasLimit,
		MaxFeePerGas: maxFee, MaxPriorityFee: tip})
	if err != nil {
		release()
		return err
	}
	// W6 day 1 (2026-11-11, OBSERVED): a plan priced 20 s ago got "plan block + expiry" = a bound already passed,
	// and the sequencer refused it. Count from NOW: + the blocks since the plan block's timestamp. Base allows
	// 60 s ahead; expiry is 20 s and the header time is whole seconds (≤ 1 s = 5 blocks early), so this stays inside.
	maxBlock := c.Head.Number + s.blocksSince(c.Head.Timestamp) + exp
	preds := append(append(make([]Predicate, 0, len(c.Preds)+1), c.Preds...), BlockNumber("<=", maxBlock))
	if len(preds) > 64 {
		release()
		return fmt.Errorf("validity: %d predicates > 64", len(preds))
	}
	if err := ctx.Err(); err != nil { // out of time BEFORE anything went out: the lane is free (no 20 s hold for nothing)
		release()
		return fmt.Errorf("not sent: %w", err)
	}
	var got string
	err = s.Sequencer.Call(ctx, "base_sendRawTransactionValidity",
		[]any{"0x" + hex.EncodeToString(raw), map[string]any{"validity": preds}}, &got)
	// A JSON-RPC error is the sequencer's own answer = a refusal: the lane is free. Anything else (timeout,
	// connection cut) is NO answer: the tx may be parked, so the lane stays taken until the bound and the
	// nonce decides in Settle (AUDIT A4-6; freeing it lost the result of a tx that then fired).
	var refused *eth.RPCError
	if err != nil && errors.As(err, &refused) && !strings.Contains(strings.ToLower(err.Error()), "already known") {
		release()
		return fmt.Errorf("validity: sequencer: %w", err)
	}
	s.mu.Lock()
	ln.parked = &Parked{Key: c.Key, Lane: li, Nonce: nonce, MaxBlock: maxBlock, Hash: hash, SentAt: time.Now(), Plan: tx.Plan,
		Module: module, Tx: tx, Reparks: c.reparks}
	s.Sent++
	delete(s.queue, c.Key)
	if s.firstPark == nil {
		s.firstPark = map[string]time.Time{}
	}
	if _, ok := s.firstPark[c.Key]; !ok {
		s.firstPark[c.Key] = time.Now()
	}
	s.mu.Unlock()
	return nil
}

// affordableTip (W6.7 step 3): the highest tip <= want with gas limit x (base fee x mul + tip) <= the lane's balance.
// ErrLanePoor when even tip 0 does not fit; want unchanged when the balance cannot be read.
func (s *Sender) affordableTip(ctx context.Context, addr string, gasLimit, baseFee, want uint64) (uint64, error) {
	var h string
	if err := s.Chain.Call(ctx, "eth_getBalance", []any{addr, "latest"}, &h); err != nil {
		return want, nil
	}
	bal, ok := new(big.Int).SetString(strings.TrimPrefix(h, "0x"), 16)
	if !ok || gasLimit == 0 {
		return want, nil
	}
	perGas := new(big.Int).Div(bal, new(big.Int).SetUint64(gasLimit)) // the highest max fee the lane affords (floored)
	base := MaxFeeWei(baseFee, s.FeeCapMul, 0)
	if perGas.Cmp(base) <= 0 {
		return 0, ErrLanePoor
	}
	room := new(big.Int).Sub(perGas, base)
	if room.IsUint64() && room.Uint64() < want {
		return room.Uint64(), nil
	}
	return want, nil
}

// agedPriority (2026-11-14): a position's lane priority halves after staleAfter of holding lanes without firing
// (counted from its first park, across M1's re-pricings), so a plan that sits near its trigger for hours yields
// the lane to fresh plans.
const staleAfter = 10 * time.Minute

func agedPriority(prio int64, held time.Duration) int64 {
	if held <= 0 || prio <= 0 {
		return prio
	}
	return prio * int64(staleAfter/time.Second) / (int64(staleAfter/time.Second) + int64(held/time.Second))
}

// heldSince: a copy of the first-park times (Refill reads it while it holds s.mu for the queue: no second lock).
func (s *Sender) heldSince() map[string]time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]time.Time, len(s.firstPark))
	for k, t := range s.firstPark {
		out[k] = t
	}
	return out
}

func heldFor(since map[string]time.Time, key string) time.Duration {
	if t, ok := since[key]; ok {
		return time.Since(t)
	}
	return 0
}

// free drops a lane's reservation (or its waiting tx).
func (s *Sender) free(li int) { s.mu.Lock(); s.lanes[li].parked = nil; s.mu.Unlock() }

// reserveAfter reserves the next free lane after index li for key (-1 = none).
func (s *Sender) reserveAfter(li int, key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := li + 1; i < len(s.lanes); i++ {
		if s.lanes[i].parked == nil {
			s.lanes[i].parked = &Parked{Key: key, Lane: i}
			return i
		}
	}
	return -1
}

// pickLane (review 2026-11-14, 2 lanes x clamp): the first free lane is not always the one that can pay. From
// `first` (already reserved) on: the first free lane that affords the whole bid, else the one that affords the
// highest tip. Lanes it looked at and does not use are freed. ErrLanePoor only when no free lane can pay the base
// fee part. One balance read when the first lane affords the bid (as before).
func (s *Sender) pickLane(ctx context.Context, first int, key string, gasLimit, baseFee, want uint64) (int, uint64, error) {
	best, bestTip := -1, uint64(0)
	var lastErr error
	for li := first; li >= 0; li = s.reserveAfter(li, key) {
		tip, err := s.affordableTip(ctx, s.lanes[li].addr, gasLimit, baseFee, want)
		switch {
		case err != nil:
			lastErr = err
			s.free(li)
		case tip >= want: // the whole bid (or the balance cannot be read: sent as planned)
			if best >= 0 {
				s.free(best)
			}
			return li, tip, nil
		case best < 0 || tip > bestTip:
			if best >= 0 {
				s.free(best)
			}
			best, bestTip = li, tip
		default:
			s.free(li)
		}
	}
	if best < 0 {
		return -1, 0, lastErr
	}
	return best, bestTip, nil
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
		// at block `head` (> the bound), not "latest": a node that lags answers an error, not an old nonce (A4-3)
		n, err := s.nonceAt(ctx, s.lanes[p.Lane].addr, fmt.Sprintf("0x%x", head))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		out = append(out, Result{Parked: p, Included: n > p.Nonce})
		s.mu.Lock()
		if n > s.lanes[p.Lane].seen {
			s.lanes[p.Lane].seen = n
		}
		if n > p.Nonce {
			delete(s.firstPark, p.Key) // it fired: a later plan of this position starts fresh
		}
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

// unread starts stillValid's reason when a predicate could not be READ (RPC error): the plan was not judged.
const unread = "storage read: "

// stillValid: can this waiting tx still fire if parked again at head? Not when:
//   - the contract deadline would pass before the new bound (the tx would revert Expired)
//   - an "=" predicate no longer holds (the position changed: liquidated / repaid by someone else)
//   - an awaited "=" (W6.6 SVR round) is already reached or passed: the auction tx landed without us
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
			return false, unread + err.Error()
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
		switch op := p.Params["op"]; {
		case op == "=" && p.Await: // W6.6: the awaited SVR round (masked, so the order of round ids holds)
			if cur.Eq(&want) {
				return false, "awaited round already happened"
			}
			if cur.Gt(&want) {
				return false, "awaited round passed"
			}
		case op == "=":
			if !cur.Eq(&want) {
				return false, "position changed"
			}
		case op == ">":
			if cur.Gt(&want) {
				return false, "awaited round already happened"
			}
		}
	}
	return true, ""
}

// tooLate: a new block bound from head would end after the contract deadline (bound in seconds, rounded up,
// + 2 s spare): the tx would revert Expired. No RPC. The bound counts from the CLOCK (Send: head + the blocks since
// its timestamp), so the guard does too (review 2026-11-14): a head that is seconds old (a lagging pool endpoint,
// a throttled tick) no longer passes a park that ends after the deadline.
func (s *Sender) tooLate(head chain.Header, tx strategy.Tx) bool {
	exp, err := s.expiry()
	if err != nil {
		return true
	}
	from := head.Timestamp + s.blocksSince(head.Timestamp)*s.blockMs()/1000
	return from+(exp*s.blockMs()+999)/1000+2 >= tx.Deadline
}

// allowed asks the Runner (Allow) whether a plan may be parked AGAIN ("" = yes).
func (s *Sender) allowed(module string, tx strategy.Tx) string {
	if s.Allow == nil {
		return ""
	}
	return s.Allow(module, tx.Plan)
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
	if why := s.allowed(r.Module, r.Tx); why != "" {
		return false, why
	}
	if c, ok := r.Tx.Cond.(*Cond); ok && c != nil && c.Round != nil {
		r.Tx.Cond = s.rollPassed(ctx, c)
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
	since := s.heldSince() // before s.mu is taken below
	add := func(tx strategy.Tx, module string, reparked bool) {
		c, ok := tx.Cond.(*Cond)
		if !ok || c == nil {
			return
		}
		if old, ok := byKey[c.Key]; ok && old.built >= built(tx) {
			return // keep the newest plan of a key (a re-priced one beats a re-park of old calldata)
		}
		byKey[c.Key] = cand{tx: tx, module: module, key: c.Key, prio: agedPriority(c.Priority, heldFor(since, c.Key)), built: built(tx), reparked: reparked}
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
	drop := func(key string) { s.mu.Lock(); delete(s.queue, key); delete(s.firstPark, key); s.mu.Unlock() }
	s.mu.Lock() // forget positions not parked for 6 h (bounded map)
	for k, t := range s.firstPark {
		if time.Since(t) > 6*time.Hour {
			delete(s.firstPark, k)
		}
	}
	s.mu.Unlock()
	// keep: the RPC did not answer (census 2026-11-14: "not parked: storage read: … still rate-limited after 20
	// waits" threw the plan away; the scanner hands a position again only after 1500 blocks). Nothing is parked
	// blind, but this plan and the ones behind it stay candidates; the lane stays free for the BEST plan at the
	// next tick instead of going to a worse one now.
	keep := func(i int, why string) {
		s.mu.Lock()
		for _, c := range cs[i:] {
			s.enqueue(c.module, c.tx, c.tx.Cond.(*Cond))
		}
		s.mu.Unlock()
		notes = append(notes, fmt.Sprintf("%s not parked now: %s (kept: %d plan(s) wait for the next tick)", cs[i].key, why, len(cs)-i))
	}
	for i, c := range cs {
		if free == 0 {
			s.mu.Lock() // no lane left: keep it as a candidate for the next free one
			s.enqueue(c.module, c.tx, c.tx.Cond.(*Cond))
			s.mu.Unlock()
			continue
		}
		if why := s.allowed(c.module, c.tx); why != "" { // A4-1: a killed / capped module parks nothing again
			drop(c.key)
			notes = append(notes, fmt.Sprintf("%s not parked: %s", c.key, why))
			continue
		}
		if cc, ok := c.tx.Cond.(*Cond); ok && cc != nil && cc.Round != nil {
			c.tx.Cond = s.rollPassed(ctx, cc)
		}
		if ok, why := s.stillValid(ctx, head, c.tx); !ok {
			if strings.HasPrefix(why, unread) {
				keep(i, why)
				break
			}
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
		case strings.HasPrefix(err.Error(), "nonce: ") || strings.HasPrefix(err.Error(), "not sent: "): // a read failed / out of time: nothing was sent
			keep(i, err.Error())
			return notes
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
