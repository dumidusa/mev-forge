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
//	preempt  (2026-11-14, TipCapWei > 0) every lane busy + a new plan clearly better than the weakest parked one:
//	         replace that tx at once on the SAME lane and nonce, tip and max fee >= 1.1 x the old ones (the pool's
//	         replacement rule), never above the bid cap or the lane's balance; the replaced plan goes to the queue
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

	// ExpiryBlocks (2026-11-24, 0 = the Sender's ExpiryBlocks): this tx's own block bound. A "now" plan (the position
	// is liquidatable already) needs a short one: it is valid at once or never, and a late try must die fast.
	ExpiryBlocks uint64
	// Now (2026-11-24, results/76): a liquidatable-NOW plan whose only guard is the position word (proven loss-free on
	// Base Sepolia by `liqbot validity-race`: a tx whose position was taken first is never included). The router
	// sends it to its own lanes.
	Now bool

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
	// what the signed tx carries (wei per gas): a replacement on the same nonce must beat both by 10 % (preemption)
	TipWei    uint64
	MaxFeeWei uint64
	// Old: the tx this one replaced when the sequencer gave NO answer to the replacement (timeout): either of the
	// two may be the one in the pool (same lane, same nonce), so both are journaled and looked up when the nonce moves.
	Old *Parked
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
	// incoming: key of the plan whose replacement of parked is on its way to the sequencer ("" = none). Such a
	// lane is not settled and not preempted again, and that key is not parked a second time.
	incoming string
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
	ErrNoLane = errors.New("validity: every lane has a waiting tx (queued for the next free lane)")
	ErrParked = errors.New("validity: this key already has a waiting tx")
	// ErrParkedNewer (AUDIT 2026-11-24) is ErrParked for a re-priced plan that is kept: it replaces the parked
	// calldata at that lane's next bound (<= 20 s), nothing is sent now.
	ErrParkedNewer = fmt.Errorf("%w (re-priced plan kept: it takes over at the lane's next bound)", ErrParked)
	ErrNowTooOld   = errors.New("validity: now plan too old: its contract deadline ends before its block bound")
	ErrExpiry      = errors.New("validity: expiry must be 1 block .. 58 s of blocks (Base: <= 60 s ahead)")
	ErrLanePoor    = errors.New("validity: the lane cannot pay even the base fee part of gas limit x max fee (refill it)")
	maxExpiryMs    = uint64(58_000) // Base refuses bounds > 60 s ahead (base/base txpool validity.rs, read 2026-11-10)
	defaultMul     = uint64(4)      // maxFee = 4 x base fee + tip: still valid if the base fee rises while parked
	defaultExMs    = uint64(20_000) // ASSUMED 20 s: short = a dead tx (round moved, price stayed) frees its lane fast
)

func (s *Sender) blockMs() uint64 {
	if s.BlockMs == 0 {
		return 2000
	}
	return s.BlockMs
}

// SetClock replaces the sender's clock (nil = time.Now). For replays and drills on a fork whose block timestamps
// are not the wall clock: the block bound, the deadline guard, SentAt and the lane ageing all read this one clock.
// Set it before the first Send.
func (s *Sender) SetClock(now func() time.Time) { s.now = now }

// clock: the sender's "now".
func (s *Sender) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// blocksSince: whole blocks between a block's timestamp (unix s) and now; 0 without a timestamp.
func (s *Sender) blocksSince(ts uint64) uint64 {
	n := s.clock().UnixMilli()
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

// expiryFor: the bound of this tx (its own ExpiryBlocks when shorter than the Sender's, still inside Base's window).
func (s *Sender) expiryFor(c *Cond) (uint64, error) {
	exp, err := s.expiry()
	if err != nil || c == nil || c.ExpiryBlocks == 0 || c.ExpiryBlocks >= exp {
		return exp, err
	}
	return c.ExpiryBlocks, nil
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
	// TipCapWei (2026-11-14, preemption): the bid cap (priority fee per gas). > 0 switches preemption ON: when every
	// lane is busy, a new plan with a clearly higher aged priority replaces the weakest parked tx at once (same lane,
	// same nonce, tip >= 1.1 x the old tip). A bump above this cap = no preemption. 0 = off (the plan is queued).
	TipCapWei uint64
	Logf      func(format string, a ...any) // preemption notes (nil = silent)

	mu        sync.Mutex
	lanes     []lane
	queue     map[string]queued
	firstPark map[string]time.Time // key -> its first park: lane priority ages from here (2026-11-14), reset when it fires or after 6 h without a park
	lastPark  map[string]time.Time // key -> its latest park: a firstPark entry is forgotten only 6 h after THIS (2026-11-24)
	Sent      int
	Preempted int // parked txs replaced by a better plan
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
	exp, err := s.expiryFor(c)
	if err != nil {
		return err
	}
	if c.Now && s.tooLate(c.Head, tx) { // true on arrival = it lands at once: a deadline before the bound could revert Expired
		return ErrNowTooOld
	}
	if c.Round != nil { // a round that passed without crossing: wait for the next one (same tx)
		c = s.rollPassed(ctx, c)
		tx.Cond = c
	}

	s.mu.Lock()
	li := -1
	for i := range s.lanes {
		if p := s.lanes[i].parked; (p != nil && (p.Key == c.Key || (p.Old != nil && p.Old.Key == c.Key))) || s.lanes[i].incoming == c.Key {
			// AUDIT 2026-11-24: a RE-PRICED plan of a parked position was thrown away here (the Runner booked "send: ...
			// already has a waiting tx"): the lane kept the old calldata until its contract deadline (360 s), then the
			// position had NO plan until the next re-price (up to ~260 s on a quiet feed), and that "contract deadline"
			// drop also reset the lane age, so the same few positions won the lanes back every ~10 min. Now the newer
			// plan waits in the queue and takes over at this lane's next bound (Refill keeps the newest plan per key).
			if p == nil || p.MaxBlock == 0 || p.Tx.Cond == nil || built(p.Tx) < built(tx) {
				s.enqueue(module, tx, c)
				s.mu.Unlock()
				return ErrParkedNewer
			}
			s.mu.Unlock()
			return ErrParked
		}
		if li < 0 && s.lanes[i].parked == nil {
			li = i
		}
	}
	if li < 0 {
		vi := s.victim(c)
		if vi < 0 {
			s.enqueue(module, tx, c)
			s.mu.Unlock()
			return ErrNoLane
		}
		old := *s.lanes[vi].parked
		s.lanes[vi].incoming = c.Key
		s.mu.Unlock()
		why := s.replace(ctx, module, tx, c, vi, old, exp)
		if why == "" {
			return nil
		}
		s.mu.Lock()
		s.lanes[vi].incoming = ""
		s.enqueue(module, tx, c)
		s.mu.Unlock()
		return fmt.Errorf("%w; %s not replaced: %s", ErrNoLane, old.Key, why)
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
	ln.parked = &Parked{Key: c.Key, Lane: li, Nonce: nonce, MaxBlock: maxBlock, Hash: hash, SentAt: s.clock(), Plan: tx.Plan,
		Module: module, Tx: tx, Reparks: c.reparks, TipWei: tipWei, MaxFeeWei: sat64(maxFee)}
	s.Sent++
	delete(s.queue, c.Key)
	if s.firstPark == nil {
		s.firstPark = map[string]time.Time{}
	}
	if _, ok := s.firstPark[c.Key]; !ok {
		s.firstPark[c.Key] = s.clock()
	}
	s.markParked(c.Key)
	s.mu.Unlock()
	return nil
}

// affordableTip (W6.7 step 3): the highest tip <= want with gas limit x (base fee x mul + tip) <= the lane's balance.
// ErrLanePoor when even tip 0 does not fit; want unchanged when the balance cannot be read.
func (s *Sender) affordableTip(ctx context.Context, addr string, gasLimit, baseFee, want uint64) (uint64, error) {
	return s.tipFor(s.balance(ctx, addr), gasLimit, baseFee, want)
}

// balance: the lane's wei, nil when it cannot be read (a park is never blocked on a read).
func (s *Sender) balance(ctx context.Context, addr string) *big.Int {
	var h string
	if err := s.Chain.Call(ctx, "eth_getBalance", []any{addr, "latest"}, &h); err != nil {
		return nil
	}
	bal, ok := new(big.Int).SetString(strings.TrimPrefix(h, "0x"), 16)
	if !ok {
		return nil
	}
	return bal
}

// tipFor: affordableTip on a balance already read (nil = unknown: want unchanged). No RPC.
func (s *Sender) tipFor(bal *big.Int, gasLimit, baseFee, want uint64) (uint64, error) {
	if bal == nil || gasLimit == 0 {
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

// ---- preemption (2026-11-14) ----

// preemptPct: "clearly better" = the new plan's aged priority is at least 1.5 x the weakest parked one's (ASSUMED
// margin: every replacement raises the lane's tip by 10 %, so near-equal plans must not push each other out).
const preemptPct = 150

// bump: the lowest fee a replacement may carry: 1.1 x the old one, rounded up, + 1 wei (so "at least" and
// "more than" 10 % both hold). Saturates.
func bump(v uint64) uint64 {
	b := v + v/10 + 1
	if b < v {
		return ^uint64(0)
	}
	return b
}

func sat64(v *big.Int) uint64 {
	if !v.IsUint64() {
		return ^uint64(0)
	}
	return v.Uint64()
}

func gweiStr(wei uint64) string { return strconv.FormatFloat(float64(wei)/1e9, 'f', 2, 64) }

// victim: the lane whose parked tx the plan c may replace now, or -1 (call with s.mu held). Rules:
//   - preemption is on (TipCapWei > 0) and c has a priority
//   - no lane's block bound has passed already (Settle frees that lane at its next tick: the plan waits for it)
//   - the weakest parked tx by AGED priority (lanes mid-send, mid-replacement or with an unknown tx are left alone)
//   - c's aged priority >= 1.5 x that one's
func (s *Sender) victim(c *Cond) int {
	if s.TipCapWei == 0 || c.Priority <= 0 {
		return -1
	}
	now := c.Head.Number + s.blocksSince(c.Head.Timestamp)
	vi, weak := -1, int64(0)
	for i := range s.lanes {
		p := s.lanes[i].parked
		if p == nil || p.MaxBlock == 0 || s.lanes[i].incoming != "" || p.Old != nil {
			continue
		}
		if now > p.MaxBlock {
			return -1
		}
		pc, ok := p.Tx.Cond.(*Cond)
		if !ok || pc == nil {
			continue
		}
		if a := agedPriority(pc.Priority, s.heldLocked(p.Key)); vi < 0 || a < weak {
			vi, weak = i, a
		}
	}
	ca := agedPriority(c.Priority, s.heldLocked(c.Key))
	if vi < 0 || ca <= 0 || ca*100 < max(weak, 0)*preemptPct { // a capped (priority 0) plan never replaces anyone
		return -1
	}
	return vi
}

// heldLocked: how long a key has held lanes (call with s.mu held).
func (s *Sender) heldLocked(key string) time.Duration {
	if t, ok := s.firstPark[key]; ok {
		return s.clock().Sub(t)
	}
	return 0
}

// replace sends tx as the replacement of old on lane li (same nonce). "" = the lane now holds the new tx (or,
// without an answer, the new tx with Old set); else why nothing changed (the lane still holds old). The caller
// set the lane's incoming key; replace clears it only when it changes the lane.
//
//	tip     = max(plan tip, old tip x 1.1 + 1)       > bid cap            -> no
//	          clamped to what the lane affords        < old tip x 1.1 + 1  -> no
//	max fee = max(mul x base fee + tip, old max fee x 1.1 + 1)   x gas limit > the lane's balance -> no
//	the plan with the extra tip: NET <= 0, or the Runner's limits (Allow) refuse it -> no
func (s *Sender) replace(ctx context.Context, module string, tx strategy.Tx, c *Cond, li int, old Parked, exp uint64) string {
	ln := &s.lanes[li]
	minTip := bump(old.TipWei)
	tip := max(tx.MaxPriorityWei, minTip)
	if tip > s.TipCapWei {
		return fmt.Sprintf("the replacement needs a %s gwei tip (1.1 x %s) > the %s gwei bid cap", gweiStr(tip), gweiStr(old.TipWei), gweiStr(s.TipCapWei))
	}
	var bal *big.Int
	if s.ClampToBalance {
		bal = s.balance(ctx, ln.addr)
		got, err := s.tipFor(bal, tx.GasLimit, c.Head.BaseFee, tip)
		if err != nil {
			return err.Error()
		}
		if got < minTip {
			return fmt.Sprintf("the lane affords a %s gwei tip, the replacement needs %s", gweiStr(got), gweiStr(minTip))
		}
		tip = got
	}
	maxFee := MaxFeeWei(c.Head.BaseFee, s.FeeCapMul, tip)
	if floor := new(big.Int).SetUint64(bump(old.MaxFeeWei)); maxFee.Cmp(floor) < 0 {
		maxFee = floor
	}
	if bal != nil && new(big.Int).Mul(maxFee, new(big.Int).SetUint64(tx.GasLimit)).Cmp(bal) > 0 {
		return "the lane cannot hold gas limit x the replacement's max fee"
	}
	plan := tx.Plan
	if tip > tx.MaxPriorityWei && tx.MaxPriorityWei > 0 && plan.TipCents > 0 {
		// the plan was priced at its own tip: add what the higher tip costs if it wins (rounded up)
		num := new(big.Int).Mul(big.NewInt(plan.TipCents), new(big.Int).SetUint64(tip-tx.MaxPriorityWei))
		den := new(big.Int).SetUint64(tx.MaxPriorityWei)
		num.Add(num, new(big.Int).Sub(den, big.NewInt(1)))
		extra := num.Div(num, den)
		if !extra.IsInt64() || extra.Int64() >= plan.NetCents {
			return "the higher tip would eat the plan's NET"
		}
		plan.TipCents += extra.Int64()
		plan.GasCostCents += extra.Int64()
		plan.NetCents -= extra.Int64()
		if s.Allow != nil {
			if why := s.Allow(module, plan); why != "" {
				return why
			}
		}
	}
	raw, hash, err := ln.s.Sign(ctx, signer.TxParams{Nonce: old.Nonce, To: tx.To, Data: tx.Data, GasLimit: tx.GasLimit,
		MaxFeePerGas: maxFee, MaxPriorityFee: new(big.Int).SetUint64(tip)})
	if err != nil {
		return err.Error()
	}
	maxBlock := c.Head.Number + s.blocksSince(c.Head.Timestamp) + exp
	preds := append(append(make([]Predicate, 0, len(c.Preds)+1), c.Preds...), BlockNumber("<=", maxBlock))
	if len(preds) > 64 {
		return fmt.Sprintf("%d predicates > 64", len(preds))
	}
	var got string
	err = s.Sequencer.Call(ctx, "base_sendRawTransactionValidity",
		[]any{"0x" + hex.EncodeToString(raw), map[string]any{"validity": preds}}, &got)
	var refused *eth.RPCError
	if err != nil && errors.As(err, &refused) && !strings.Contains(strings.ToLower(err.Error()), "already known") {
		return "sequencer: " + err.Error() // its own answer: the old tx is still the one in the pool
	}
	np := &Parked{Key: c.Key, Lane: li, Nonce: old.Nonce, MaxBlock: maxBlock, Hash: hash, SentAt: s.clock(), Plan: plan,
		Module: module, Tx: tx, Reparks: c.reparks, TipWei: tip, MaxFeeWei: sat64(maxFee)}
	if err != nil { // NO answer: the pool holds old or new. Keep both until the nonce and the receipt decide (A4-6)
		np.Old = &old
	}
	s.mu.Lock()
	ln.parked, ln.incoming = np, ""
	s.Sent++
	s.Preempted++
	delete(s.queue, c.Key)
	if s.firstPark == nil {
		s.firstPark = map[string]time.Time{}
	}
	if _, ok := s.firstPark[c.Key]; !ok {
		s.firstPark[c.Key] = s.clock()
	}
	s.markParked(c.Key)
	if oc, ok := old.Tx.Cond.(*Cond); ok && oc != nil && np.Old == nil {
		s.enqueue(old.Module, old.Tx, oc) // the replaced plan can come back on the next free lane
	}
	s.mu.Unlock()
	if s.Logf != nil {
		s.Logf("validity: %s replaced %s on lane %d (priority %d vs %d, tip %s -> %s gwei%s)", c.Key, old.Key, li+1, c.Priority,
			old.Tx.Cond.(*Cond).Priority, gweiStr(old.TipWei), gweiStr(tip), map[bool]string{true: "; NO answer: both hashes kept", false: ""}[np.Old != nil])
	}
	return ""
}

// agedPriority (2026-11-14): a position's lane priority halves after staleAfter of holding lanes without firing
// (counted from its first park, across M1's re-pricings), so a plan that sits near its trigger for hours yields
// the lane to fresh plans.
const staleAfter = 10 * time.Minute

// maxHold (lane cap, Dumidu 2026-11-26): a position that has held lanes this long without firing gets priority 0,
// so ANY other plan with a priority wins the next free lane (Refill) and may replace it (victim). It still parks when
// nothing else wants a lane (an empty lane earns nothing). A1 2026-11-26 (OBSERVED): one position (0x84662b…) held the
// only lane for hours while 1,469 other plans were queued.
const maxHold = 30 * time.Minute

func agedPriority(prio int64, held time.Duration) int64 {
	if held <= 0 || prio <= 0 {
		return prio
	}
	if held >= maxHold {
		return 0
	}
	return prio * int64(staleAfter/time.Second) / (int64(staleAfter/time.Second) + int64(held/time.Second))
}

// markParked: remember the latest park of key (caller holds s.mu).
func (s *Sender) markParked(key string) {
	if s.lastPark == nil {
		s.lastPark = map[string]time.Time{}
	}
	s.lastPark[key] = s.clock()
}

// pruneParkedLocked: forget positions NOT PARKED for 6 h (bounded maps). Bug fixed 2026-11-24 (A1, OBSERVED): the
// old loop measured 6 h from the FIRST park, so a plan that re-parked every round got its age reset to 0 every 6 h
// and won its lane back at full priority: 4 positions held the 2 lanes for 5 days (37k of ~40k "parked" lines).
// Caller holds s.mu.
func (s *Sender) pruneParkedLocked() {
	now := s.clock()
	for k, first := range s.firstPark {
		t, ok := s.lastPark[k]
		if !ok {
			t = first // set without a park record (tests, older state): age from the first park
		}
		if now.Sub(t) > 6*time.Hour {
			delete(s.firstPark, k)
			delete(s.lastPark, k)
		}
	}
	for k, t := range s.lastPark {
		if now.Sub(t) > 6*time.Hour {
			delete(s.lastPark, k)
		}
	}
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

func heldFor(since map[string]time.Time, key string, now time.Time) time.Duration {
	if t, ok := since[key]; ok {
		return now.Sub(t)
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

// holdsLocked: does a lane hold (or reserve, or replace towards) key right now? Caller holds s.mu.
func (s *Sender) holdsLocked(key string) bool {
	for i := range s.lanes {
		if p := s.lanes[i].parked; (p != nil && (p.Key == key || (p.Old != nil && p.Old.Key == key))) || s.lanes[i].incoming == key {
			return true
		}
	}
	return false
}

// Queued is how many plans wait for a lane (status line).
func (s *Sender) Queued() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.queue) }

// Settle frees every lane whose bound passed at head and says if its tx landed. Call it every block.
// A nonce read error keeps the lane parked (checked again next block): never reuse a nonce on a guess.
func (s *Sender) Settle(ctx context.Context, head uint64) ([]Result, error) {
	s.mu.Lock()
	var due []Parked
	for i := range s.lanes {
		if p := s.lanes[i].parked; p != nil && p.MaxBlock > 0 && head > p.MaxBlock && s.lanes[i].incoming == "" {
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
		s.mu.Lock()
		ln := &s.lanes[p.Lane]
		if n > ln.seen {
			ln.seen = n
		}
		if ln.incoming != "" || ln.parked == nil || ln.parked.Hash != p.Hash {
			s.mu.Unlock() // replaced meanwhile (preemption): the lane's new tx is settled at its own bound
			continue
		}
		if n > p.Nonce {
			delete(s.firstPark, p.Key) // it fired: a later plan of this position starts fresh
			// and a re-priced plan queued behind it must not re-park in this same tick: the receipt (won, or reverted
			// -> O5 cooldown) is booked only after Refill. The scanner hands the position again if it still matters.
			delete(s.queue, p.Key)
		}
		ln.parked = nil
		s.mu.Unlock()
		out = append(out, Result{Parked: p, Included: n > p.Nonce})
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
	c, _ := tx.Cond.(*Cond)
	exp, err := s.expiryFor(c)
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
		byKey[c.Key] = cand{tx: tx, module: module, key: c.Key, prio: agedPriority(c.Priority, heldFor(since, c.Key, s.clock())), built: built(tx), reparked: reparked}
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
		if s.holdsLocked(k) {
			continue // a re-priced plan of a position that is parked right now: it takes over at that lane's bound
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
	// drop: the plan's CALLDATA is dead (contract deadline, position word moved, round passed, Runner refusal), not
	// necessarily the position: its lane age stays (AUDIT 2026-11-24: deleting it here gave a plan that reached its
	// 360 s deadline full priority back at its next re-price; only a fired tx (Settle) or 6 h without a park reset it)
	drop := func(key string) { s.mu.Lock(); delete(s.queue, key); s.mu.Unlock() }
	s.mu.Lock()
	s.pruneParkedLocked()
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
		case errors.Is(err, ErrParked): // parked meanwhile by another path: Send kept this plan if it is the newer one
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
