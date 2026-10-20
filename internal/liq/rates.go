package liq

import (
	"math/big"

	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/holiman/uint256"
)

// Rates is the exact AdaptiveCurveIrm state (3c): the IRM's rateAtTarget
// per market, for IRM addresses the self-test proved (ProveIRM). Markets
// of any other IRM (or without a known rateAtTarget) keep the estimate:
// their last known borrow rate (PrevBorrowRate). nil Rates = estimate only.
type Rates struct {
	Exact map[morpho.Addr]bool   // IRM -> proven: AdaptiveRate == borrowRateView for all its markets
	At    map[morpho.ID]*big.Int // rateAtTarget, followed by BorrowRateUpdate events
}

// Accrue adds interest from m.LastUpdate to now, with the exact IRM rate
// when it can (exact = true), else with PrevBorrowRate (ESTIMATED).
func (r *Rates) Accrue(id morpho.ID, m *morpho.Market, now uint64) (a morpho.Market, exact bool, err error) {
	if rt := r.at(id, m); rt != nil {
		a, err = morpho.AccruedExact(m, rt, now)
		return a, true, err
	}
	a, err = morpho.Accrued(m, &m.PrevBorrowRate, now)
	return a, false, err
}

// AccrueFast is Accrue for the stage-1 pre-filter: the exact IRM formula in
// float64 (morpho.AdaptiveRateFloat, a few wei/s off: far inside Margin),
// then the usual uint256 accrual. exact = the market's IRM is proven, so
// stage 2 must re-accrue it with Accrue.
func (r *Rates) AccrueFast(id morpho.ID, m *morpho.Market, now uint64) (a morpho.Market, exact bool, err error) {
	rt := r.at(id, m)
	if rt == nil || now <= m.LastUpdate {
		a, err = morpho.Accrued(m, &m.PrevBorrowRate, now)
		return a, rt != nil, err
	}
	var rate uint256.Int
	rate.SetUint64(uint64(morpho.AdaptiveRateFloat(m, rt.Int64(), now)))
	a, err = morpho.Accrued(m, &rate, now)
	return a, true, err
}

// RateAt is the exact rateAtTarget for a market (nil = not exact).
func (r *Rates) RateAt(id morpho.ID, m *morpho.Market) *big.Int { return r.at(id, m) }

// Proven is the number of proven IRMs.
func (r *Rates) Proven() int {
	if r == nil {
		return 0
	}
	return len(r.Exact)
}

func (r *Rates) at(id morpho.ID, m *morpho.Market) *big.Int {
	if r == nil || m == nil || !r.Exact[m.Params.IRM] {
		return nil
	}
	return r.At[id]
}

// IRMProof is the self-test result of one IRM address.
type IRMProof struct {
	Markets, Match int
	FirstBad       morpho.ID
}

// ProveIRM compares our AdaptiveRate with the IRM's own borrowRateView
// (view, read at the block whose timestamp is now, state s at that block)
// for every market that has both values. An IRM is proven only if it has
// at least one such market and every one matches EXACTLY.
func ProveIRM(s *morpho.State, at map[morpho.ID]*big.Int, view map[morpho.ID]uint256.Int, now uint64) (map[morpho.Addr]bool, map[morpho.Addr]IRMProof) {
	rep := map[morpho.Addr]IRMProof{}
	for id, v := range view {
		m, rt := s.Markets[id], at[id]
		if m == nil || rt == nil {
			continue
		}
		p := rep[m.Params.IRM]
		p.Markets++
		if got, _ := morpho.AdaptiveRate(m, rt, now); got.Eq(&v) {
			p.Match++
		} else if p.Markets-p.Match == 1 {
			p.FirstBad = id
		}
		rep[m.Params.IRM] = p
	}
	ok := map[morpho.Addr]bool{}
	for irm, p := range rep {
		if p.Markets > 0 && p.Match == p.Markets {
			ok[irm] = true
		}
	}
	return ok, rep
}
