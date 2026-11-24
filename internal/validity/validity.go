// Package validity builds Base "validity transactions" for liquidations
// (R5 / risk 1: the same-block race).
//
// Base (Cobalt hard fork, Mainnet 2026-09-30) accepts a signed tx plus
// predicates on raw storage via base_sendRawTransactionValidity. The tx is
// parked for free while a predicate is false; after EVERY committed tx the
// builder re-checks parked txs whose watched slot changed, and promotes a
// matching one back at its priority position - in the same Flashblock.
// (docs.base.org specifications/build-transaction/*, base/base
// crates/builder/core/src/flashblocks/context.rs, read 2026-10-20.)
//
// For a Morpho liquidation the predicates are:
//
//	1+2  Chainlink aggregator: s_transmissions[r+1].answer (low 192 bits) > 0 and <= X
//	     -> "the NEXT price update makes this position liquidatable"
//	3    Morpho: position[id][user] borrowShares|collateral word == its value now
//	     -> a rival liquidated (or the borrower acted) first: never included, no gas
//	4    block_number <= now + ~58 s (Base rejects bounds further than 60 s)
//
// Every slot formula here is checked live by `liqbot validity-check`
// (eth_getStorageAt == the contract's own view) before anything uses it.
package validity

import (
	"encoding/json"
	"fmt"

	"github.com/dumidu/mev-sim/internal/keccak"
	"github.com/dumidu/mev-sim/internal/oracle"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/holiman/uint256"
)

// MorphoPositionSlot is the slot holding borrowShares (low 128 bits) and
// collateral (high 128 bits) of position[id][user]:
// keccak256(abi.encode(user, keccak256(abi.encode(id, 2)))) + 1
// (MorphoStorageLib.positionBorrowSharesAndCollateralSlot, POSITION_SLOT = 2).
func MorphoPositionSlot(id morpho.ID, user morpho.Addr) uint256.Int {
	var b [64]byte
	copy(b[:32], id[:])
	b[63] = 2
	inner := keccak.Sum256(b[:])
	var c [64]byte
	copy(c[12:32], user[:])
	copy(c[32:], inner[:])
	h := keccak.Sum256(c[:])
	var s uint256.Int
	s.SetBytes32(h[:])
	return *s.AddUint64(&s, 1)
}

// MorphoPositionWord is the value of MorphoPositionSlot for a position.
func MorphoPositionWord(p *morpho.Position) uint256.Int {
	var w uint256.Int
	w.Lsh(&p.Collateral, 128)
	return *w.Or(&w, &p.BorrowShares)
}

// TransmissionSlot is s_transmissions[round] of a Chainlink OCR2Aggregator:
// keccak256(abi.encode(uint32 round, uint256 base)). base is the mapping's
// slot number, found and proven on chain by `liqbot validity-check`
// (it depends on the deployed contract's inheritance).
func TransmissionSlot(base uint64, round uint32) uint256.Int {
	var b [64]byte
	r := uint256.NewInt(uint64(round)).Bytes32()
	copy(b[:32], r[:])
	s := uint256.NewInt(base).Bytes32()
	copy(b[32:], s[:])
	h := keccak.Sum256(b[:])
	var out uint256.Int
	out.SetBytes32(h[:])
	return out
}

// AnswerMask selects Transmission.answer (int192, the low 192 bits of the word).
var AnswerMask = func() uint256.Int {
	var m uint256.Int
	m.Lsh(uint256.NewInt(1), 192)
	return *m.SubUint64(&m, 1)
}()

// AnswerOf reads the answer from a transmission word (ok = false if negative).
func AnswerOf(word *uint256.Int) (uint256.Int, bool) {
	var a uint256.Int
	a.And(word, &AnswerMask)
	return a, !a.IsZero() && a[2]>>63 == 0 // bit 191 = sign of int192
}

// Trigger is the feed answer at which a position becomes liquidatable,
// every other oracle input held at its current value.
type Trigger struct {
	Feed      int         // 0,1 = BASE_FEED_1/2 (price falls -> liquidatable), 2,3 = QUOTE_FEED_1/2 (rises)
	Answer    uint256.Int // X: base feed: liquidatable iff answer <= X; quote feed: iff answer >= X
	Below     bool        // true for base feeds (answer <= X)
	AlreadyIn bool        // unhealthy already at the current answer: liquidate now, no predicate needed
}

// FindTrigger searches X with Morpho's exact health check and the oracle's
// exact price formula (binary search, monotone: a lower base-feed answer
// never makes a position healthier). m must be accrued to the time the tx
// is built (more interest later only lowers health: X can only rise, so a
// stale X is safe - it can miss, never pay for a revert).
func FindTrigger(o *oracle.Oracle, feed int, p *morpho.Position, m *morpho.Market) (Trigger, error) {
	t := Trigger{Feed: feed, Below: feed < 2}
	if o.Kind != oracle.KindChainlinkV2 || feed < 0 || feed > 3 || o.Feeds[feed] == nil {
		return t, fmt.Errorf("oracle %s has no feed %d in the ChainlinkV2 formula", o.Addr, feed)
	}
	cur := o.Feeds[feed].Answer
	unhealthy := func(a *uint256.Int) (bool, error) {
		price, ok := PriceAt(o, feed, a)
		if !ok {
			return false, nil // price() would revert: no liquidation possible at this answer
		}
		h, err := morpho.CheckHealth(p, m, &price)
		return !h.Healthy, err
	}
	now, err := unhealthy(&cur)
	if err != nil {
		return t, err
	}
	if now {
		t.Answer, t.AlreadyIn = cur, true
		return t, nil
	}
	if t.Below { // largest a in [1, cur) that is unhealthy
		lo, hi := uint256.NewInt(1), new(uint256.Int).Set(&cur) // invariant: hi healthy
		if u, err := unhealthy(lo); err != nil || !u {
			return t, fmt.Errorf("position stays healthy even at answer 1")
		}
		for new(uint256.Int).Sub(hi, lo).GtUint64(1) {
			mid := new(uint256.Int).Add(lo, hi)
			mid.Rsh(mid, 1)
			u, err := unhealthy(mid)
			if err != nil {
				return t, err
			}
			if u {
				lo = mid
			} else {
				hi = mid
			}
		}
		t.Answer = *lo
		return t, nil
	}
	// quote feed: smallest a > cur that is unhealthy (search up to 2^190)
	lo, hi := new(uint256.Int).Set(&cur), new(uint256.Int).Lsh(uint256.NewInt(1), 190) // invariant: lo healthy
	if u, err := unhealthy(hi); err != nil || !u {
		return t, fmt.Errorf("position stays healthy for any quote answer")
	}
	for new(uint256.Int).Sub(hi, lo).GtUint64(1) {
		mid := new(uint256.Int).Add(lo, hi)
		mid.Rsh(mid, 1)
		u, err := unhealthy(mid)
		if err != nil {
			return t, err
		}
		if u {
			hi = mid
		} else {
			lo = mid
		}
	}
	t.Answer = *hi
	return t, nil
}

// PriceAt is the oracle's exact price() if feed `feed` answered `a` (the oracle is not changed).
func PriceAt(o *oracle.Oracle, feed int, a *uint256.Int) (uint256.Int, bool) {
	if feed < 0 || feed > 3 || o.Feeds[feed] == nil {
		return uint256.Int{}, false
	}
	c := *o
	f := *o.Feeds[feed]
	f.Answer = *a
	c.Feeds[feed] = &f
	return c.Compute()
}

// Predicate is one entry of the "validity" array (docs: Validity Transaction RPC).
type Predicate struct {
	Type   string            `json:"type"`
	Params map[string]string `json:"params"`
	// Await (W6.6, never sent): this "=" is the event the tx WAITS for (an SVR round written), not a fact that
	// must hold now. The Sender's re-park check reads it: below the value = still waiting, at or above = over.
	Await bool `json:"-"`
}

func hexOf(x *uint256.Int) string { return x.Hex() } // 0x-prefixed, no leading zeros (docs examples: "0x8")

func Storage(addr string, slot, mask *uint256.Int, op string, value *uint256.Int) Predicate {
	p := map[string]string{"address": addr, "slot": hexOf(slot), "op": op, "value": hexOf(value)}
	if mask != nil {
		p["mask"] = hexOf(mask)
	}
	return Predicate{Type: "storage", Params: p}
}

func BlockNumber(op string, n uint64) Predicate {
	return Predicate{Type: "block_number", Params: map[string]string{"op": op, "value": hexOf(uint256.NewInt(n))}}
}

// LiquidationPlan is the predicate set for one pre-signed liquidation.
type LiquidationPlan struct {
	Aggregator string // contract that stores the answer (not the proxy)
	NextRound  uint32 // latest aggregator round + 1
	TxSlotBase uint64 // s_transmissions mapping slot (proven by validity-check)
	Trigger    Trigger
	Morpho     string
	Market     morpho.ID
	User       morpho.Addr
	Position   morpho.Position // as it is now
	MaxBlock   uint64          // expiry bound (<= 60 s ahead)
}

// Predicates builds the 4 predicates of the plan (package doc).
func (l *LiquidationPlan) Predicates() []Predicate {
	return append(l.Watch(), BlockNumber("<=", l.MaxBlock))
}

// Watch is predicates 1-3 (the Sender adds the block bound itself).
func (l *LiquidationPlan) Watch() []Predicate {
	ts := TransmissionSlot(l.TxSlotBase, l.NextRound)
	op := "<="
	if !l.Trigger.Below {
		op = ">="
	}
	ps := MorphoPositionSlot(l.Market, l.User)
	pw := MorphoPositionWord(&l.Position)
	return []Predicate{
		Storage(l.Aggregator, &ts, &AnswerMask, ">", new(uint256.Int)),
		Storage(l.Aggregator, &ts, &AnswerMask, op, &l.Trigger.Answer),
		Storage(l.Morpho, &ps, nil, "=", &pw),
	}
}

// PositionPredicate (2026-11-24): the Morpho position word of (market, user) still equals pos. The only predicate of
// a "now" plan: a rival that takes (or the borrower who repays) the position first makes it false -> never included.
func PositionPredicate(morphoAddr string, market morpho.ID, user morpho.Addr, pos *morpho.Position) Predicate {
	ps := MorphoPositionSlot(market, user)
	pw := MorphoPositionWord(pos)
	return Storage(morphoAddr, &ps, nil, "=", &pw)
}

// ---- W6.6: SVR same-block leftovers (results/57-svr-public part a, results/60-svr-slot) ----
//
// An SVR DualAggregator stores the primary round r (the new price) with its public transmit; Morpho's oracle
// reads the SECONDARY proxy, which keeps answering the old round until the OEV auction winner's tx sets
// latestSecondaryRoundId = r (and liquidates inside that tx). A leftover plan waits for exactly that write:
//
//	1  aggregator slot 13 (s_hotVars) bits 80..111 == r     (latestSecondaryRoundId; PASS on 10 aggregators, OBSERVED)
//	2  Morpho position word == its value now               (the auction winner did not take this one)
//	3  block_number <= bound                                (the Sender adds it)
//
// The price is round r's answer, already known when we park: an exact round id, no price-crossing math.

const (
	SVRHotVarsSlot    = 13 // s_hotVars of the DualAggregator (results/60-svr-slot)
	SVRSecondaryShift = 80 // latestSecondaryRoundId = bits 80..111 (uint32)
)

// SecondaryRoundMask selects latestSecondaryRoundId in the s_hotVars word.
var SecondaryRoundMask = func() uint256.Int {
	var m uint256.Int
	m.Lsh(uint256.NewInt(0xffffffff), SVRSecondaryShift)
	return m
}()

// SecondaryRoundValue is the masked s_hotVars value once latestSecondaryRoundId = r.
func SecondaryRoundValue(r uint32) uint256.Int {
	var v uint256.Int
	v.Lsh(uint256.NewInt(uint64(r)), SVRSecondaryShift)
	return v
}

// SecondaryRoundOf reads latestSecondaryRoundId from an s_hotVars word.
func SecondaryRoundOf(word *uint256.Int) uint32 {
	var v uint256.Int
	v.And(word, &SecondaryRoundMask)
	v.Rsh(&v, SVRSecondaryShift)
	return uint32(v.Uint64())
}

// SVRLeftoverPlan is the predicate set of one SVR leftover liquidation (block bound: the Sender).
type SVRLeftoverPlan struct {
	Aggregator string // the DualAggregator (allowlist: proven by tools/svr_slot_check.py)
	Round      uint32 // the primary round whose secondary write the tx waits for
	Morpho     string
	Market     morpho.ID
	User       morpho.Addr
	Position   morpho.Position // as it is now
}

// Watch is predicates 1-2 of the block comment above.
func (l *SVRLeftoverPlan) Watch() []Predicate {
	slot := uint256.NewInt(SVRHotVarsSlot)
	v := SecondaryRoundValue(l.Round)
	round := Storage(l.Aggregator, slot, &SecondaryRoundMask, "=", &v)
	round.Await = true
	ps := MorphoPositionSlot(l.Market, l.User)
	pw := MorphoPositionWord(&l.Position)
	return []Predicate{round, Storage(l.Morpho, &ps, nil, "=", &pw)}
}

// Request is the JSON-RPC body of base_sendRawTransactionValidity
// (signed raw tx + {"validity": [...]}). Building it sends nothing.
func Request(id int, rawTx []byte, preds []Predicate) ([]byte, error) {
	if len(preds) == 0 || len(preds) > 64 {
		return nil, fmt.Errorf("validity needs 1..64 predicates (base/base DEFAULT_MAX_VALIDITY_PREDICATES), got %d", len(preds))
	}
	return json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": id, "method": "base_sendRawTransactionValidity",
		"params": []any{fmt.Sprintf("0x%x", rawTx), map[string]any{"validity": preds}},
	})
}
