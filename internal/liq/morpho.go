package liq

import (
	"time"

	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/holiman/uint256"
)

// Margin is the stage-1 slack (W2.4): a position goes to the exact check
// when r >= t * (1 - Margin). ASSUMED 1e-5: float error is ~1e-15, and
// Morpho rounds health by at most 1 loan-token unit per side, which is
// below 1e-5 of any debt >= 2e5 units (0.2 USDC). Smaller (dust) debts can
// be missed by the pre-filter; they carry no bonus worth a tx.
const Margin = 1e-5

// MorphoHit is one position found unhealthy by the exact check.
type MorphoHit struct {
	Key    morpho.PosKey
	Health morpho.Health
	Liq    morpho.Liq // the biggest single liquidation (MaxLiq)
	Price  uint256.Int
	Market morpho.Market // accrued to the block time: what liquidate() would see
	Pos    morpho.Position
}

// ScanStats measures one scan (W2.4: how much work each stage did).
type ScanStats struct {
	Markets   int // markets with debt checked
	NoPrice   int // markets with debt but no usable oracle price (price() reverts / not tracked)
	Survivors int // positions that passed the float pre-filter
	Unhealthy int // positions the exact check found unhealthy
	NoColl    int // unhealthy with 0 collateral: nothing to seize, cannot be liquidated
	MathErr   int // exact math failed (overflow / rounding edge); position skipped
	ExactRate int // markets accrued with the exact IRM rate (the rest: last known rate, ESTIMATED)
	Stage1    time.Duration
	Stage2    time.Duration
}

// PriceFunc gives a market's current oracle price (1e36 scale).
type PriceFunc func(id morpho.ID) (*uint256.Int, bool)

// ScanMorpho checks every market with debt at block time `now`:
// stage 1 = float threshold + index range lookup, stage 2 = exact
// uint256 health check (and the max liquidation) on the survivors.
// Interest since the market's last update: the exact IRM rate for markets
// of a proven AdaptiveCurveIrm (rates, 3c), else the last known borrow rate
// (ESTIMATED: the IRM rate drifts slowly; error ~1e-6 of debt per hour
// since the last market interaction). rates may be nil (estimate only).
func ScanMorpho(s *morpho.State, x *Index, now uint64, price PriceFunc, rates *Rates, hits []MorphoHit) ([]MorphoHit, ScanStats) {
	var st ScanStats
	type todo struct {
		id    morpho.ID
		m     morpho.Market
		src   *morpho.Market // not accrued (stage 2 re-accrues it exactly)
		exact bool
		price *uint256.Int
		users []morpho.Addr
	}
	var work []todo
	t0 := time.Now()
	var buf []morpho.Addr
	for id, m := range s.Markets {
		if m.TotalBorrowShares.IsZero() {
			continue
		}
		st.Markets++
		p, ok := price(id)
		if !ok || p.IsZero() {
			st.NoPrice++
			continue
		}
		a, exact, err := rates.AccrueFast(id, m, now)
		if err != nil {
			st.MathErr++
			continue
		}
		if exact {
			st.ExactRate++
		}
		t := Threshold(&a, p) * (1 - Margin)
		buf = x.Above(id, t, buf[:0])
		if len(buf) == 0 {
			continue
		}
		st.Survivors += len(buf)
		work = append(work, todo{id, a, m, exact, p, append([]morpho.Addr(nil), buf...)})
	}
	t1 := time.Now()
	for _, w := range work {
		if w.exact { // only markets with survivors pay for the big.Int IRM math (~4 us)
			a, _, err := rates.Accrue(w.id, w.src, now)
			if err != nil {
				st.MathErr++
				continue
			}
			w.m = a
		}
		for _, u := range w.users {
			k := morpho.PosKey{Market: w.id, User: u}
			pos := s.Positions[k]
			if pos == nil {
				continue
			}
			h, err := morpho.CheckHealth(pos, &w.m, w.price)
			if err != nil {
				st.MathErr++
				continue
			}
			if h.Healthy {
				continue
			}
			st.Unhealthy++
			if pos.Collateral.IsZero() {
				st.NoColl++
				continue
			}
			l, err := morpho.MaxLiq(pos, &w.m, w.price)
			if err != nil {
				st.MathErr++
				continue
			}
			hits = append(hits, MorphoHit{Key: k, Health: h, Liq: l, Price: *w.price, Market: w.m, Pos: *pos})
		}
	}
	st.Stage1, st.Stage2 = t1.Sub(t0), time.Since(t1)
	return hits, st
}
