package morpho

import (
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/keccak"
	"github.com/holiman/uint256"
)

type (
	ID   [32]byte // market id = keccak256(abi.encode(MarketParams))
	Addr [20]byte
)

func (a Addr) String() string { return "0x" + hex.EncodeToString(a[:]) }
func (i ID) String() string   { return "0x" + hex.EncodeToString(i[:]) }

type MarketParams struct {
	LoanToken, CollateralToken, Oracle, IRM Addr
	LLTV                                    uint256.Int // 1e18 = 100%
}

// ID is keccak256 of the five 32-byte words (MarketParamsLib.id).
func (p *MarketParams) ID() ID {
	var buf [160]byte
	for i, a := range []Addr{p.LoanToken, p.CollateralToken, p.Oracle, p.IRM} {
		copy(buf[i*32+12:], a[:])
	}
	b := p.LLTV.Bytes32()
	copy(buf[128:], b[:])
	return ID(keccak.Sum256(buf[:]))
}

// Market mirrors Morpho's `market[id]` storage (fee is not needed: the
// AccrueInterest event already reports feeShares).
type Market struct {
	Params                               MarketParams
	TotalSupplyAssets, TotalSupplyShares uint256.Int
	TotalBorrowAssets, TotalBorrowShares uint256.Int
	LastUpdate                           uint64      // block timestamp of the last interest accrual
	PrevBorrowRate                       uint256.Int // per-second rate (WAD) from the last AccrueInterest
}

// Position is the borrower side of `position[id][user]`. Lender supply
// shares are not tracked: a liquidation bot only needs debt and collateral.
type Position struct {
	BorrowShares uint256.Int
	Collateral   uint256.Int // collateral token units (its own decimals)
}

type PosKey struct {
	Market ID
	User   Addr
}

// ErrUnknownMarket / ErrInconsistent tell the caller to re-read that market or
// position from the chain: our copy is missing or wrong.
var (
	ErrUnknownMarket = errors.New("morpho: unknown market")
	ErrInconsistent  = errors.New("morpho: state would go negative")
)

// State holds every market and every non-empty borrower position.
// A position missing from the map is all zero. One goroutine owns it.
type State struct {
	Markets   map[ID]*Market
	Positions map[PosKey]*Position

	journal map[uint64]*undo // block number -> how to undo that block
	cur     *undo
}

type undo struct {
	markets   map[ID]*Market       // nil value = did not exist
	positions map[PosKey]*Position // nil value = was zero
}

func NewState() *State {
	return &State{Markets: map[ID]*Market{}, Positions: map[PosKey]*Position{}, journal: map[uint64]*undo{}}
}

// BeginBlock starts recording changes of block n so Revert(n) can undo them.
func (s *State) BeginBlock(n uint64) {
	s.cur = &undo{markets: map[ID]*Market{}, positions: map[PosKey]*Position{}}
	s.journal[n] = s.cur
}

// Revert undoes block n. Call it for reverted blocks newest first.
func (s *State) Revert(n uint64) {
	u := s.journal[n]
	if u == nil {
		return
	}
	for id, m := range u.markets {
		if m == nil {
			delete(s.Markets, id)
		} else {
			s.Markets[id] = m
		}
	}
	for k, p := range u.positions {
		if p == nil {
			delete(s.Positions, k)
		} else {
			s.Positions[k] = p
		}
	}
	delete(s.journal, n)
}

// Forget drops undo data for blocks older than n (they can no longer reorg).
func (s *State) Forget(n uint64) {
	for b := range s.journal {
		if b < n {
			delete(s.journal, b)
		}
	}
}

// market returns a writable market, saving its old value for undo first.
func (s *State) market(id ID) (*Market, error) {
	m, ok := s.Markets[id]
	if !ok {
		return nil, fmt.Errorf("%w %s", ErrUnknownMarket, id)
	}
	if s.cur != nil {
		if _, saved := s.cur.markets[id]; !saved {
			old := *m
			s.cur.markets[id] = &old
		}
	}
	return m, nil
}

func (s *State) position(k PosKey) *Position {
	p, ok := s.Positions[k]
	if s.cur != nil {
		if _, saved := s.cur.positions[k]; !saved {
			if ok {
				old := *p
				s.cur.positions[k] = &old
			} else {
				s.cur.positions[k] = nil
			}
		}
	}
	if !ok {
		p = &Position{}
		s.Positions[k] = p
	}
	return p
}

func (s *State) dropIfEmpty(k PosKey) {
	if p := s.Positions[k]; p != nil && p.BorrowShares.IsZero() && p.Collateral.IsZero() {
		delete(s.Positions, k)
	}
}

// Apply updates the state with one Morpho log. blockTime is the timestamp of
// the log's block. Logs must be applied in chain order.
// The rules copy morpho-blue src/Morpho.sol (read 2026-10-17).
func (s *State) Apply(l eth.Log, blockTime uint64) error {
	if len(l.Topics) == 0 {
		return nil
	}
	t0 := strings.ToLower(l.Topics[0])
	if t0 == TopicCreateMarket {
		return s.createMarket(l, blockTime)
	}
	name, ok := topicName[t0]
	if !ok {
		return nil // not a state-changing event (FlashLoan, SetAuthorization, ...)
	}
	if len(l.Topics) < 2 {
		return fmt.Errorf("%s: missing id topic", name)
	}
	id, err := word32(l.Topics[1])
	if err != nil {
		return err
	}
	w, err := words(l.Data, dataWords[name])
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	m, err := s.market(ID(id))
	if err != nil {
		return err
	}
	if name != "SupplyCollateral" { // every other action calls _accrueInterest first
		m.LastUpdate = blockTime
	}

	switch name {
	case "AccrueInterest": // (prevBorrowRate, interest, feeShares)
		m.PrevBorrowRate = *w[0]
		m.TotalBorrowAssets.Add(&m.TotalBorrowAssets, w[1])
		m.TotalSupplyAssets.Add(&m.TotalSupplyAssets, w[1])
		m.TotalSupplyShares.Add(&m.TotalSupplyShares, w[2])
		return nil
	case "Supply": // (assets, shares)
		m.TotalSupplyAssets.Add(&m.TotalSupplyAssets, w[0])
		m.TotalSupplyShares.Add(&m.TotalSupplyShares, w[1])
		return nil
	case "Withdraw": // (caller, assets, shares)
		return firstErr(sub(&m.TotalSupplyAssets, w[1]), sub(&m.TotalSupplyShares, w[2]))
	}

	user, err := topicAddr(l.Topics, userTopic[name])
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	k := PosKey{ID(id), user}
	p := s.position(k)
	defer s.dropIfEmpty(k)

	switch name {
	case "Borrow": // (caller, assets, shares)
		p.BorrowShares.Add(&p.BorrowShares, w[2])
		m.TotalBorrowShares.Add(&m.TotalBorrowShares, w[2])
		m.TotalBorrowAssets.Add(&m.TotalBorrowAssets, w[1])
		return nil
	case "Repay": // (assets, shares)
		zeroFloorSub(&m.TotalBorrowAssets, w[0])
		return firstErr(sub(&p.BorrowShares, w[1]), sub(&m.TotalBorrowShares, w[1]))
	case "SupplyCollateral": // (assets)
		p.Collateral.Add(&p.Collateral, w[0])
		return nil
	case "WithdrawCollateral": // (caller, assets)
		return sub(&p.Collateral, w[1])
	case "Liquidate": // (repaidAssets, repaidShares, seizedAssets, badDebtAssets, badDebtShares)
		err := firstErr(sub(&p.BorrowShares, w[1]), sub(&m.TotalBorrowShares, w[1]))
		zeroFloorSub(&m.TotalBorrowAssets, w[0])
		err = firstErr(err, sub(&p.Collateral, w[2]))
		if !w[4].IsZero() || !w[3].IsZero() { // bad debt: lenders absorb the rest of the debt
			err = firstErr(err, sub(&m.TotalBorrowAssets, w[3]), sub(&m.TotalSupplyAssets, w[3]),
				sub(&m.TotalBorrowShares, w[4]), sub(&p.BorrowShares, w[4]))
		}
		return err
	}
	return nil
}

func (s *State) createMarket(l eth.Log, blockTime uint64) error {
	if len(l.Topics) < 2 {
		return fmt.Errorf("CreateMarket: missing id topic")
	}
	id, err := word32(l.Topics[1])
	if err != nil {
		return err
	}
	w, err := words(l.Data, 5)
	if err != nil {
		return fmt.Errorf("CreateMarket: %w", err)
	}
	var p MarketParams
	for i, a := range []*Addr{&p.LoanToken, &p.CollateralToken, &p.Oracle, &p.IRM} {
		b := w[i].Bytes32()
		copy(a[:], b[12:])
	}
	p.LLTV = *w[4]
	if p.ID() != ID(id) {
		return fmt.Errorf("CreateMarket: id %s does not match params (%s)", ID(id), p.ID())
	}
	if _, exists := s.Markets[ID(id)]; exists {
		return nil // already loaded from a snapshot
	}
	if s.cur != nil {
		s.cur.markets[ID(id)] = nil
	}
	s.Markets[ID(id)] = &Market{Params: p, LastUpdate: blockTime}
	return nil
}

// BorrowAssets is what the position owes at the market's last update,
// rounded up like Morpho does in its health check (toAssetsUp).
func (s *State) BorrowAssets(k PosKey) (*uint256.Int, error) {
	m, ok := s.Markets[k.Market]
	if !ok {
		return nil, ErrUnknownMarket
	}
	p, ok := s.Positions[k]
	if !ok {
		return new(uint256.Int), nil
	}
	return ToAssetsUp(&p.BorrowShares, &m.TotalBorrowAssets, &m.TotalBorrowShares)
}

// ---- decoding helpers -------------------------------------------------------

var topicName = map[string]string{}

// Number of 32-byte data words per event (non-indexed fields only).
var dataWords = map[string]int{
	"Supply": 2, "Withdraw": 3, "Borrow": 3, "Repay": 2, "SupplyCollateral": 1,
	"WithdrawCollateral": 2, "Liquidate": 5, "AccrueInterest": 3,
}

func init() {
	for name, t := range Events {
		if name != "CreateMarket" {
			topicName[t] = name
		}
	}
}

func words(data []byte, n int) ([]*uint256.Int, error) {
	if len(data) < 32*n {
		return nil, fmt.Errorf("data has %d bytes, want %d", len(data), 32*n)
	}
	out := make([]*uint256.Int, n)
	for i := range out {
		out[i] = new(uint256.Int).SetBytes32(data[32*i : 32*i+32])
	}
	return out, nil
}

func word32(topic string) ([32]byte, error) {
	var out [32]byte
	b, err := hex.DecodeString(strings.TrimPrefix(strings.ToLower(topic), "0x"))
	if err != nil || len(b) != 32 {
		return out, fmt.Errorf("bad topic %q", topic)
	}
	copy(out[:], b)
	return out, nil
}

func topicAddr(topics []string, i int) (Addr, error) {
	var a Addr
	if i == 0 || i >= len(topics) {
		return a, fmt.Errorf("missing topic %d", i)
	}
	w, err := word32(topics[i])
	if err != nil {
		return a, err
	}
	copy(a[:], w[12:])
	return a, nil
}

func sub(x, y *uint256.Int) error {
	if x.Lt(y) {
		return ErrInconsistent
	}
	x.Sub(x, y)
	return nil
}

// zeroFloorSub is UtilsLib.zeroFloorSub: x - y, or 0 if y > x.
func zeroFloorSub(x, y *uint256.Int) {
	if x.Lt(y) {
		x.Clear()
	} else {
		x.Sub(x, y)
	}
}

func firstErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

// userTopic is the topic index holding the position owner, per event.
var userTopic = map[string]int{
	"Borrow": 2, "Repay": 3, "SupplyCollateral": 3, "WithdrawCollateral": 2, "Liquidate": 3,
}

// PositionTopics is every topic0 that changes a borrower position. A restart from the position cache scans
// exactly these (morphosync.Resume).
func PositionTopics() []string {
	out := make([]string, 0, len(userTopic))
	for name := range userTopic {
		out = append(out, Events[name])
	}
	sort.Strings(out)
	return out
}

// LogKey says which market (and position, if any) a Morpho log touches.
// ok is false for logs that do not change state.
func LogKey(l eth.Log) (id ID, k PosKey, hasPos, ok bool) {
	if len(l.Topics) < 2 {
		return
	}
	t0 := strings.ToLower(l.Topics[0])
	name, known := topicName[t0]
	if !known && t0 != TopicCreateMarket {
		return
	}
	w, err := word32(l.Topics[1])
	if err != nil {
		return
	}
	id, ok = ID(w), true
	if i, has := userTopic[name]; has {
		if a, err := topicAddr(l.Topics, i); err == nil {
			k, hasPos = PosKey{id, a}, true
		}
	}
	return
}
