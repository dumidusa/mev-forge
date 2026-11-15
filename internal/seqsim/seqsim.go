// Package seqsim is a STAND-IN for the Base sequencer's validity-tx pool, for drills on a local fork
// (`liqbot drill`). It never talks to a real sequencer: it holds signed txs in memory and hands a promoted
// one to the Chain it was given (a local anvil fork, or a fake in tests).
//
//	base_sendRawTransactionValidity(raw, {validity: [...]})
//	   │ refused (JSON-RPC error, the lane is free)        accepted
//	   │   wrong chain · nonce too low / gap                  │
//	   │   balance < gas limit x max fee (the lane rule)      ▼
//	   │   same nonce without +10 % on tip AND max fee     PARKED  (costs nothing)
//	   │   bound passed / more than 60 s ahead                │  after EVERY tx put in the block being built:
//	   │   0 or > 64 predicates · unknown type / op           │  all predicates true?  -> highest tip first,
//	   ▼                                                      ▼  re-check the rest after each one
//	                                                       PROMOTED into the block being built
//	                                                       (or EXPIRED when its block bound passed)
//
// The rules are our reading of docs.base.org + base/base (docs/BASE_ORDERING.md, internal/validity) and of
// the usual pool rules (reth: replacement = +10 % on both fees; balance >= gas limit x max fee). They are
// ASSUMED to match the real sequencer; the real proof stays `liqbot validity-e2e`.
package seqsim

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"sort"
	"strings"
	"sync"

	"github.com/dumidu/mev-sim/internal/validity"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/holiman/uint256"
)

// Head is the latest sealed block and the base fee of the block being built on top of it.
type Head struct {
	Number      uint64
	NextBaseFee *big.Int
}

// Chain is the state the stand-in checks against. Every read sees the txs ALREADY in the block being built
// (anvil: the "pending" tag), because the real builder re-checks parked txs after every committed tx.
type Chain interface {
	Head(ctx context.Context) (Head, error)
	StorageAt(ctx context.Context, addr [20]byte, slot *uint256.Int) (uint256.Int, error)
	Balance(ctx context.Context, addr [20]byte) (*big.Int, error)
	Nonce(ctx context.Context, addr [20]byte) (uint64, error)
	Include(ctx context.Context, raw []byte) error // append a signed tx to the block being built
}

// Refusal is the sequencer's own answer "no" (a JSON-RPC error on the wire).
type Refusal struct {
	Code    int
	Message string
}

func (r *Refusal) Error() string { return r.Message }

func refuse(format string, a ...any) *Refusal {
	return &Refusal{Code: -32000, Message: fmt.Sprintf(format, a...)}
}

// Tx is a decoded signed tx.
type Tx struct {
	Hash     [32]byte
	From     [20]byte
	Nonce    uint64
	GasLimit uint64
	MaxFee   *big.Int
	Tip      *big.Int
	Value    *big.Int
}

// Decode reads a signed raw tx and recovers its sender. A tx signed for another chain is an error.
func Decode(raw []byte, chainID uint64) (Tx, [20]byte, error) {
	var tx types.Transaction
	if err := tx.UnmarshalBinary(raw); err != nil {
		return Tx{}, [20]byte{}, fmt.Errorf("decode: %w", err)
	}
	id := new(big.Int).SetUint64(chainID)
	if tx.ChainId().Cmp(id) != 0 {
		return Tx{}, [20]byte{}, fmt.Errorf("invalid chain id %s (this chain is %d)", tx.ChainId(), chainID)
	}
	from, err := types.Sender(types.LatestSignerForChainID(id), &tx)
	if err != nil {
		return Tx{}, [20]byte{}, fmt.Errorf("signature: %w", err)
	}
	return Tx{Hash: tx.Hash(), From: from, Nonce: tx.Nonce(), GasLimit: tx.Gas(), MaxFee: tx.GasFeeCap(), Tip: tx.GasTipCap(), Value: tx.Value()}, from, nil
}

type pred struct {
	block bool // block_number (else storage)
	addr  [20]byte
	slot  uint256.Int
	mask  *uint256.Int
	op    string
	value uint256.Int
}

// Parked is one waiting tx (a copy, for reports).
type Parked struct {
	Hash   [32]byte
	From   [20]byte
	Nonce  uint64
	Tip    uint64 // wei per gas
	MaxFee uint64
	Gas    uint64
	Bound  uint64 // the lowest "block_number <=" bound (0 = none)
	At     uint64 // the block being built when it was accepted
}

type parked struct {
	Parked
	raw   []byte
	preds []pred
	seq   int // arrival order (ties in the promotion order)
}

// Promoted is a tx the stand-in put into the block being built.
type Promoted struct {
	Parked
	Block uint64 // the block it was put in (head + 1)
	Order int    // 1 = the first promoted tx of that block, ...
}

// Event is one line of the stand-in's journal.
type Event struct {
	Kind  string // accepted · refused · replaced · promoted · expired · dropped
	Hash  [32]byte
	From  [20]byte
	Nonce uint64
	Tip   uint64
	Block uint64 // the block being built at that moment
	Why   string
}

// Sequencer is the stand-in. Safe for concurrent use.
type Sequencer struct {
	Chain      Chain
	ChainID    uint64
	BlockMs    uint64 // block time (0 = 200, Base)
	MaxAheadMs uint64 // a block bound further ahead than this is refused (0 = 60 000, Base)
	BumpPct    uint64 // a replacement must carry this much more tip AND max fee (0 = 10)

	mu       sync.Mutex
	pool     []*parked
	seq      int
	events   []Event
	promoted map[uint64]int // block -> promoted so far
}

func (s *Sequencer) blockMs() uint64 {
	if s.BlockMs == 0 {
		return 200
	}
	return s.BlockMs
}

func (s *Sequencer) maxAhead() uint64 {
	ms := s.MaxAheadMs
	if ms == 0 {
		ms = 60_000
	}
	return ms / s.blockMs()
}

func (s *Sequencer) bump() uint64 {
	if s.BumpPct == 0 {
		return 10
	}
	return s.BumpPct
}

func (s *Sequencer) note(kind string, p Parked, block uint64, why string) {
	s.events = append(s.events, Event{Kind: kind, Hash: p.Hash, From: p.From, Nonce: p.Nonce, Tip: p.Tip, Block: block, Why: why})
}

// Events returns a copy of the journal.
func (s *Sequencer) Events() []Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Event(nil), s.events...)
}

// Count is how many journal lines have this kind.
func (s *Sequencer) Count(kind string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, e := range s.events {
		if e.Kind == kind {
			n++
		}
	}
	return n
}

// Parked returns the waiting txs (arrival order).
func (s *Sequencer) Parked() []Parked {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Parked, len(s.pool))
	for i, p := range s.pool {
		out[i] = p.Parked
	}
	return out
}

// Has reports whether a tx with this hash is waiting.
func (s *Sequencer) Has(hash [32]byte) bool {
	for _, p := range s.Parked() {
		if p.Hash == hash {
			return true
		}
	}
	return false
}

func quantity(h string) (uint256.Int, error) {
	t := strings.TrimLeft(strings.TrimPrefix(strings.TrimPrefix(h, "0x"), "0X"), "0")
	if !strings.HasPrefix(h, "0x") && !strings.HasPrefix(h, "0X") {
		return uint256.Int{}, fmt.Errorf("%q is not 0x hex", h)
	}
	if len(t) > 64 {
		return uint256.Int{}, fmt.Errorf("%q is longer than 32 bytes", h)
	}
	var v uint256.Int
	if t == "" {
		return v, nil
	}
	if err := v.SetFromHex("0x" + t); err != nil {
		return v, fmt.Errorf("%q: %w", h, err)
	}
	return v, nil
}

var ops = map[string]bool{"=": true, "!=": true, "<": true, "<=": true, ">": true, ">=": true}

// Pred is one predicate on the wire ({"type": ..., "params": {...}}): the type the validity sender marshals.
type Pred = validity.Predicate

func parsePreds(in []Pred) ([]pred, *Refusal) {
	if len(in) == 0 || len(in) > 64 {
		return nil, &Refusal{Code: -32602, Message: fmt.Sprintf("validity needs 1..64 predicates, got %d", len(in))}
	}
	bad := func(i int, format string, a ...any) *Refusal {
		return &Refusal{Code: -32602, Message: fmt.Sprintf("validity[%d]: %s", i, fmt.Sprintf(format, a...))}
	}
	out := make([]pred, 0, len(in))
	for i, p := range in {
		q := pred{op: p.Params["op"]}
		if !ops[q.op] {
			return nil, bad(i, "unknown op %q", q.op)
		}
		v, err := quantity(p.Params["value"])
		if err != nil {
			return nil, bad(i, "value: %v", err)
		}
		q.value = v
		switch p.Type {
		case "block_number":
			if !v.IsUint64() {
				return nil, bad(i, "block number out of range")
			}
			q.block = true
		case "storage":
			b, err := hex.DecodeString(strings.TrimPrefix(p.Params["address"], "0x"))
			if err != nil || len(b) != 20 {
				return nil, bad(i, "address %q", p.Params["address"])
			}
			copy(q.addr[:], b)
			if q.slot, err = quantity(p.Params["slot"]); err != nil {
				return nil, bad(i, "slot: %v", err)
			}
			if m, ok := p.Params["mask"]; ok {
				mask, err := quantity(m)
				if err != nil {
					return nil, bad(i, "mask: %v", err)
				}
				q.mask = &mask
			}
		default:
			return nil, bad(i, "unknown type %q", p.Type)
		}
		out = append(out, q)
	}
	return out, nil
}

func cmp(a *uint256.Int, op string, b *uint256.Int) bool {
	switch op {
	case "=":
		return a.Eq(b)
	case "!=":
		return !a.Eq(b)
	case "<":
		return a.Lt(b)
	case "<=":
		return !a.Gt(b)
	case ">":
		return a.Gt(b)
	case ">=":
		return !a.Lt(b)
	}
	return false
}

// holds: are all predicates true for a tx placed NOW in block `block`? "" = yes, else the first false one.
func (s *Sequencer) holds(ctx context.Context, ps []pred, block uint64) (string, error) {
	for i, p := range ps {
		if p.block {
			if !cmp(uint256.NewInt(block), p.op, &p.value) {
				return fmt.Sprintf("predicate %d: block %d %s %s is false", i, block, p.op, p.value.Hex()), nil
			}
			continue
		}
		cur, err := s.Chain.StorageAt(ctx, p.addr, &p.slot)
		if err != nil {
			return "", err
		}
		if p.mask != nil {
			cur.And(&cur, p.mask)
		}
		if !cmp(&cur, p.op, &p.value) {
			return fmt.Sprintf("predicate %d: storage %s %s %s is false", i, cur.Hex(), p.op, p.value.Hex()), nil
		}
	}
	return "", nil
}

// Explain says why a waiting tx is not promoted right now ("" = unknown hash).
func (s *Sequencer) Explain(ctx context.Context, hash [32]byte) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	head, err := s.Chain.Head(ctx)
	if err != nil {
		return err.Error()
	}
	for _, p := range s.pool {
		if p.Hash != hash {
			continue
		}
		why, err := s.holds(ctx, p.preds, head.Number+1)
		switch {
		case err != nil:
			return err.Error()
		case why == "":
			return fmt.Sprintf("%x: every predicate holds (nonce / balance / base fee stop it)", hash[:4])
		}
		return fmt.Sprintf("%x: %s", hash[:4], why)
	}
	return ""
}

// bound: the lowest upper block bound of the predicates (0 = none).
func bound(ps []pred) uint64 {
	b := uint64(0)
	for _, p := range ps {
		if !p.block || (p.op != "<=" && p.op != "<" && p.op != "=") {
			continue
		}
		v := p.value.Uint64()
		if p.op == "<" {
			if v == 0 {
				continue
			}
			v--
		}
		if b == 0 || v < b {
			b = v
		}
	}
	return b
}

func u64(v *big.Int) uint64 {
	if !v.IsUint64() {
		return ^uint64(0)
	}
	return v.Uint64()
}

// Submit is base_sendRawTransactionValidity. A nil Refusal = accepted (parked, or put in the block being built
// at once when its predicates already hold).
func (s *Sequencer) Submit(ctx context.Context, raw []byte, in []Pred) ([32]byte, *Refusal) {
	ps, ref := parsePreds(in)
	if ref != nil {
		return [32]byte{}, ref
	}
	tx, from, err := Decode(raw, s.ChainID)
	if err != nil {
		return [32]byte{}, refuse("%v", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	head, err := s.Chain.Head(ctx)
	if err != nil {
		return [32]byte{}, &Refusal{Code: -32603, Message: "stand-in: head: " + err.Error()}
	}
	building := head.Number + 1
	me := Parked{Hash: tx.Hash, From: from, Nonce: tx.Nonce, Tip: u64(tx.Tip), MaxFee: u64(tx.MaxFee), Gas: tx.GasLimit, Bound: bound(ps), At: building}
	no := func(format string, a ...any) ([32]byte, *Refusal) {
		r := refuse(format, a...)
		s.note("refused", me, building, r.Message)
		return [32]byte{}, r
	}
	for _, p := range s.pool {
		if p.Hash == tx.Hash {
			return no("already known")
		}
	}
	if tx.Tip.Cmp(tx.MaxFee) > 0 {
		return no("max priority fee per gas higher than max fee per gas")
	}
	if tx.GasLimit < 21_000 {
		return no("intrinsic gas too low")
	}
	if b := me.Bound; b > 0 {
		if b < building {
			return no("validity: block bound %d already passed (the block being built is %d)", b, building)
		}
		if b > head.Number+s.maxAhead() {
			return no("validity: block bound %d is more than %d s ahead of block %d", b, s.maxAhead()*s.blockMs()/1000, head.Number)
		}
	}
	nonce, err := s.Chain.Nonce(ctx, from)
	if err != nil {
		return [32]byte{}, &Refusal{Code: -32603, Message: "stand-in: nonce: " + err.Error()}
	}
	if tx.Nonce < nonce {
		return no("nonce too low: next nonce %d, tx nonce %d", nonce, tx.Nonce)
	}
	if tx.Nonce > nonce {
		return no("nonce too high: next nonce %d, tx nonce %d (a waiting tx behind a gap can never be included)", nonce, tx.Nonce)
	}
	bal, err := s.Chain.Balance(ctx, from)
	if err != nil {
		return [32]byte{}, &Refusal{Code: -32603, Message: "stand-in: balance: " + err.Error()}
	}
	need := new(big.Int).Mul(new(big.Int).SetUint64(tx.GasLimit), tx.MaxFee)
	need.Add(need, tx.Value)
	if bal.Cmp(need) < 0 {
		return no("insufficient funds for gas * price + value: have %s want %s", bal, need)
	}
	old := -1
	for i, p := range s.pool {
		if p.From == from && p.Nonce == tx.Nonce {
			old = i
		}
	}
	if old >= 0 { // the pool's replacement rule: both fees at least BumpPct higher
		o := s.pool[old]
		floor := func(v uint64) *big.Int {
			f := new(big.Int).Mul(new(big.Int).SetUint64(v), new(big.Int).SetUint64(100+s.bump()))
			return f.Add(f, big.NewInt(99)).Div(f, big.NewInt(100)) // rounded up
		}
		if tx.Tip.Cmp(floor(o.Tip)) < 0 || tx.MaxFee.Cmp(floor(o.MaxFee)) < 0 {
			return no("replacement transaction underpriced: tip %s max fee %s, need >= %s and >= %s (+%d %% on the waiting tx)",
				tx.Tip, tx.MaxFee, floor(o.Tip), floor(o.MaxFee), s.bump())
		}
		s.note("replaced", o.Parked, building, fmt.Sprintf("by %x", tx.Hash[:6]))
		s.pool = append(s.pool[:old], s.pool[old+1:]...)
	}
	s.seq++
	s.pool = append(s.pool, &parked{Parked: me, raw: append([]byte(nil), raw...), preds: ps, seq: s.seq})
	s.note("accepted", me, building, "")
	s.promote(ctx) // predicates already true = a normal pending tx: into the block being built
	return tx.Hash, nil
}

// Promote re-checks every waiting tx against the state AFTER the txs already in the block being built. Call it
// after each tx the block builder commits (the price update). Highest tip first; after each promoted tx the
// rest is checked again (a liquidation changes the position word the others pin).
func (s *Sequencer) Promote(ctx context.Context) ([]Promoted, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.promote(ctx)
}

func (s *Sequencer) promote(ctx context.Context) ([]Promoted, error) {
	head, err := s.Chain.Head(ctx)
	if err != nil {
		return nil, err
	}
	building := head.Number + 1
	var out []Promoted
	for {
		order := make([]*parked, len(s.pool))
		copy(order, s.pool)
		sort.SliceStable(order, func(i, j int) bool {
			a, b := effTip(order[i], head.NextBaseFee), effTip(order[j], head.NextBaseFee)
			if a != b {
				return a > b
			}
			return order[i].seq < order[j].seq
		})
		var pick *parked
		for _, p := range order {
			if head.NextBaseFee != nil && new(big.Int).SetUint64(p.MaxFee).Cmp(head.NextBaseFee) < 0 {
				continue // cannot pay this block's base fee: waits
			}
			why, err := s.holds(ctx, p.preds, building)
			if err != nil {
				return out, err
			}
			if why != "" {
				continue
			}
			nonce, err := s.Chain.Nonce(ctx, p.From)
			if err != nil {
				return out, err
			}
			if nonce != p.Nonce {
				continue // Sealed drops it when the nonce is used
			}
			bal, err := s.Chain.Balance(ctx, p.From)
			if err != nil {
				return out, err
			}
			if bal.Cmp(new(big.Int).Mul(new(big.Int).SetUint64(p.Gas), new(big.Int).SetUint64(p.MaxFee))) < 0 {
				continue
			}
			pick = p
			break
		}
		if pick == nil {
			return out, nil
		}
		s.remove(pick)
		if err := s.Chain.Include(ctx, pick.raw); err != nil {
			s.note("dropped", pick.Parked, building, "the chain refused it: "+err.Error())
			continue
		}
		if s.promoted == nil {
			s.promoted = map[uint64]int{}
		}
		s.promoted[building]++
		s.note("promoted", pick.Parked, building, "")
		out = append(out, Promoted{Parked: pick.Parked, Block: building, Order: s.promoted[building]})
	}
}

// effTip: what the builder earns per gas at this base fee = min(tip, max fee - base fee).
func effTip(p *parked, baseFee *big.Int) uint64 {
	if baseFee == nil || !baseFee.IsUint64() || p.MaxFee < baseFee.Uint64() {
		return p.Tip
	}
	return min(p.Tip, p.MaxFee-baseFee.Uint64())
}

func (s *Sequencer) remove(p *parked) {
	for i, q := range s.pool {
		if q == p {
			s.pool = append(s.pool[:i], s.pool[i+1:]...)
			return
		}
	}
}

// Sealed: a block was sealed. Waiting txs whose bound is below the next block expire; a tx whose nonce was
// used meanwhile is dropped.
func (s *Sequencer) Sealed(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	head, err := s.Chain.Head(ctx)
	if err != nil {
		return err
	}
	building := head.Number + 1
	keep := s.pool[:0]
	for _, p := range s.pool {
		if p.Bound > 0 && p.Bound < building {
			s.note("expired", p.Parked, building, fmt.Sprintf("block bound %d passed", p.Bound))
			continue
		}
		if n, err := s.Chain.Nonce(ctx, p.From); err == nil && n > p.Nonce {
			s.note("dropped", p.Parked, building, fmt.Sprintf("nonce %d was used", p.Nonce))
			continue
		}
		keep = append(keep, p)
	}
	s.pool = keep
	return nil
}

// ---- JSON-RPC (what eth.Client / the validity sender speak) ----

type rpcReq struct {
	ID     json.RawMessage   `json:"id"`
	Method string            `json:"method"`
	Params []json.RawMessage `json:"params"`
}

func (s *Sequencer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	var q rpcReq
	w.Header().Set("Content-Type", "application/json")
	fail := func(code int, msg string) {
		json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": q.ID, "error": map[string]any{"code": code, "message": msg}})
	}
	if err := json.Unmarshal(body, &q); err != nil {
		fail(-32700, "parse error")
		return
	}
	ok := func(v any) { json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": q.ID, "result": v}) }
	rawOf := func() ([]byte, bool) {
		var h string
		if len(q.Params) < 1 || json.Unmarshal(q.Params[0], &h) != nil {
			return nil, false
		}
		b, err := hex.DecodeString(strings.TrimPrefix(h, "0x"))
		return b, err == nil && len(b) > 0
	}
	switch q.Method {
	case "eth_chainId":
		ok(fmt.Sprintf("0x%x", s.ChainID))
	case "base_sendRawTransactionValidity":
		raw, good := rawOf()
		var opt struct {
			Validity []Pred `json:"validity"`
		}
		if !good || len(q.Params) < 2 || json.Unmarshal(q.Params[1], &opt) != nil {
			fail(-32602, "invalid params: want [rawTx, {validity: [...]}]")
			return
		}
		h, ref := s.Submit(r.Context(), raw, opt.Validity)
		if ref != nil {
			fail(ref.Code, ref.Message)
			return
		}
		ok("0x" + hex.EncodeToString(h[:]))
	default:
		// a sequencer endpoint serves no reads; a normal eth_sendRawTransaction is not part of the validity drill
		fail(-32601, "the method "+q.Method+" does not exist/is not available (sequencer stand-in: validity txs only)")
	}
}
