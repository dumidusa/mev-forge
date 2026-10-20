package morpho

import (
	"fmt"

	"github.com/dumidu/mev-sim/internal/keccak"
	"github.com/holiman/uint256"
)

// Morpho view functions (public mappings in Morpho.sol), used to read exact
// state at one block for the snapshot and the drift check.
const (
	SigPosition         = "position(bytes32,address)" // (supplyShares, borrowShares, collateral)
	SigMarket           = "market(bytes32)"           // (totalSupplyAssets, totalSupplyShares, totalBorrowAssets, totalBorrowShares, lastUpdate, fee)
	SigIdToMarketParams = "idToMarketParams(bytes32)" // (loanToken, collateralToken, oracle, irm, lltv)

	// IIrm (morpho-blue src/interfaces/IIrm.sol): the per-second borrow rate
	// (WAD) the IRM would apply from market.lastUpdate to now. View only.
	SigBorrowRateView = "borrowRateView((address,address,address,address,uint256),(uint128,uint128,uint128,uint128,uint128,uint128))"
)

var (
	SelectorPosition         = selector(SigPosition)
	SelectorMarket           = selector(SigMarket)
	SelectorIdToMarketParams = selector(SigIdToMarketParams)
	SelectorBorrowRateView   = selector(SigBorrowRateView)
)

func selector(sig string) []byte { h := keccak.Sum256([]byte(sig)); return h[:4] }

func PositionCall(k PosKey) []byte {
	out := append([]byte{}, SelectorPosition...)
	out = append(out, k.Market[:]...)
	out = append(out, make([]byte, 12)...)
	return append(out, k.User[:]...)
}

func MarketCall(id ID) []byte { return append(append([]byte{}, SelectorMarket...), id[:]...) }

func ParamsCall(id ID) []byte {
	return append(append([]byte{}, SelectorIdToMarketParams...), id[:]...)
}

// BorrowRateViewCall is IIrm(irm).borrowRateView(params, market). Both
// structs are static tuples, so they are 5 + 6 words in place. fee is sent
// as 0: we do not track it, and AdaptiveCurveIrm does not read it.
func BorrowRateViewCall(m *Market) []byte {
	out := append([]byte{}, SelectorBorrowRateView...)
	for _, a := range []Addr{m.Params.LoanToken, m.Params.CollateralToken, m.Params.Oracle, m.Params.IRM} {
		out = append(out, make([]byte, 12)...)
		out = append(out, a[:]...)
	}
	lltv := m.Params.LLTV.Bytes32()
	out = append(out, lltv[:]...)
	last := uint256.NewInt(m.LastUpdate)
	for _, v := range []*uint256.Int{&m.TotalSupplyAssets, &m.TotalSupplyShares, &m.TotalBorrowAssets, &m.TotalBorrowShares, last, new(uint256.Int)} {
		w := v.Bytes32()
		out = append(out, w[:]...)
	}
	return out
}

// ParsePosition decodes position(id, user); supply shares are ignored.
func ParsePosition(b []byte) (Position, error) {
	w, err := words(b, 3)
	if err != nil {
		return Position{}, fmt.Errorf("position: %w", err)
	}
	return Position{BorrowShares: *w[1], Collateral: *w[2]}, nil
}

// ParseMarketTotals decodes market(id) into m (params are left as they are).
func ParseMarketTotals(b []byte, m *Market) error {
	w, err := words(b, 6)
	if err != nil {
		return fmt.Errorf("market: %w", err)
	}
	m.TotalSupplyAssets, m.TotalSupplyShares = *w[0], *w[1]
	m.TotalBorrowAssets, m.TotalBorrowShares = *w[2], *w[3]
	if !w[4].IsUint64() {
		return fmt.Errorf("market: lastUpdate too large")
	}
	m.LastUpdate = w[4].Uint64()
	return nil
}

func ParseParams(b []byte) (MarketParams, error) {
	w, err := words(b, 5)
	if err != nil {
		return MarketParams{}, fmt.Errorf("idToMarketParams: %w", err)
	}
	var p MarketParams
	for i, a := range []*Addr{&p.LoanToken, &p.CollateralToken, &p.Oracle, &p.IRM} {
		x := w[i].Bytes32()
		copy(a[:], x[12:])
	}
	p.LLTV = *w[4]
	return p, nil
}

// SetMarketTotals / SetPosition overwrite our copy with values read from the
// chain (repair after ErrInconsistent). Both are recorded for reorg undo.
func (s *State) SetMarketTotals(id ID, totals Market) error {
	m, err := s.market(id)
	if err != nil {
		return err
	}
	params, rate := m.Params, m.PrevBorrowRate
	*m = totals
	m.Params, m.PrevBorrowRate = params, rate
	return nil
}

// AddMarket inserts a market read from the chain (journaled as new).
func (s *State) AddMarket(id ID, m Market) {
	if s.cur != nil {
		if _, saved := s.cur.markets[id]; !saved {
			if old, ok := s.Markets[id]; ok {
				c := *old
				s.cur.markets[id] = &c
			} else {
				s.cur.markets[id] = nil
			}
		}
	}
	s.Markets[id] = &m
}

func (s *State) SetPosition(k PosKey, p Position) {
	*s.position(k) = p
	s.dropIfEmpty(k)
}
