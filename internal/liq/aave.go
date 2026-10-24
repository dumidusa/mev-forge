package liq

import (
	"math"
	"time"

	"github.com/dumidu/mev-sim/internal/protocols/aave"
	"github.com/holiman/uint256"
)

// Aave V3 (W2.3 / W2.4): stage 1 is a float health factor from our state
// (aavesync keeps balances exact); stage 2 is the Pool's own
// getUserAccountData at the same block for the survivors (EXACT by
// definition). Aave's rounding changed between versions (3.3 -> 3.7), so a
// local exact copy must match the deployed version first: before W5.
//
// Reserve configuration bits (ReserveConfiguration.sol): LTV 0-15,
// liquidation threshold 16-31, bonus 32-47, decimals 48-55, liquidation
// protocol fee 152-167. All in bps except decimals.

// AaveMargin: stage 1 keeps users with float HF < 1 + AaveMargin (ASSUMED;
// float + linear-interest error is < 1e-9, eMode users whose category is
// unknown use the lower reserve threshold, which only adds candidates).
const AaveMargin = 1e-3

// EMode is one eMode category's collateral config
// (getEModeCategoryCollateralConfig + getEModeCategoryCollateralBitmap, v3.2+).
type EMode struct {
	LT, LB uint16
	Bitmap uint256.Int // bit i = reserve id i counts as eMode collateral
}

func cfgBits(c *uint256.Int, from, n uint) uint64 {
	var x uint256.Int
	x.Rsh(c, from)
	return x.Uint64() & (1<<n - 1)
}

func ReserveLT(c *uint256.Int) uint16      { return uint16(cfgBits(c, 16, 16)) }
func ReserveLB(c *uint256.Int) uint16      { return uint16(cfgBits(c, 32, 16)) }
func ReserveDecimals(c *uint256.Int) uint8 { return uint8(cfgBits(c, 48, 8)) }
func ReserveLiqFee(c *uint256.Int) uint16  { return uint16(cfgBits(c, 152, 16)) }

const secondsPerYear = 365 * 24 * 3600

// grown is index * (1 + rate * dt / year) (float; Aave: linear for
// supply, compounded for debt - the difference over a few hours is < 1e-9).
func grown(index, rate *uint256.Int, dt uint64) float64 {
	return toFloat(index) / 1e27 * (1 + toFloat(rate)/1e27*float64(dt)/secondsPerYear)
}

// AaveLeg is one asset of a user, valued in base currency (USD, 8 decimals).
type AaveLeg struct {
	Asset aave.Addr
	Value float64 // base currency units
	LT    uint16  // effective threshold (eMode when it applies)
	LB    uint16  // effective bonus
	Fee   uint16  // liquidation protocol fee, bps of the bonus
}

// AaveEst is stage 1 for one user.
type AaveEst struct {
	User       aave.Addr
	HF         float64 // estimated health factor
	Coll, Debt []AaveLeg
}

// EstimateAave computes the float HF of every borrower and returns those
// below 1 + AaveMargin. price(asset) is the AaveOracle price (base units).
func EstimateAave(s *aave.State, now uint64, emodes map[uint8]EMode, price func(aave.Addr) (float64, bool), out []AaveEst) ([]AaveEst, int, time.Duration) {
	t0 := time.Now()
	checked := 0
	for addr, u := range s.Users {
		if !u.Borrowing() {
			continue
		}
		checked++
		e, ok := estimateUser(s, addr, u, now, emodes, price)
		if ok && e.HF < 1+AaveMargin {
			out = append(out, e)
		}
	}
	return out, checked, time.Since(t0)
}

// EstimateAaveUsers is EstimateAave for a given list of users only (C3: the
// accounts touched since the last full pass, when no Aave price moved).
func EstimateAaveUsers(s *aave.State, users map[aave.Addr]bool, now uint64, emodes map[uint8]EMode, price func(aave.Addr) (float64, bool), out []AaveEst) ([]AaveEst, int, time.Duration) {
	t0 := time.Now()
	checked := 0
	for addr := range users {
		u := s.Users[addr]
		if u == nil || !u.Borrowing() {
			continue
		}
		checked++
		e, ok := estimateUser(s, addr, u, now, emodes, price)
		if ok && e.HF < 1+AaveMargin {
			out = append(out, e)
		}
	}
	return out, checked, time.Since(t0)
}

func estimateUser(s *aave.State, addr aave.Addr, u *aave.User, now uint64, emodes map[uint8]EMode, price func(aave.Addr) (float64, bool)) (AaveEst, bool) {
	e := AaveEst{User: addr}
	em, hasEM := emodes[u.EMode]
	var weighted, debt float64
	for _, b := range u.Coll {
		r := s.ReserveByID(b.ID)
		if r == nil {
			continue
		}
		p, ok := price(r.Asset)
		if !ok {
			return e, false
		}
		dt := uint64(0)
		if now > r.LastUpdate {
			dt = now - r.LastUpdate
		}
		v := toFloat(&b.Scaled) * grown(&r.LiquidityIndex, &r.LiquidityRate, dt) * p / math.Pow10(int(ReserveDecimals(&r.Config)))
		leg := AaveLeg{Asset: r.Asset, Value: v, LT: ReserveLT(&r.Config), LB: ReserveLB(&r.Config), Fee: ReserveLiqFee(&r.Config)}
		if u.EMode != 0 && hasEM && bitSet(&em.Bitmap, b.ID) {
			leg.LT, leg.LB = em.LT, em.LB
		}
		weighted += v * float64(leg.LT) / 1e4
		e.Coll = append(e.Coll, leg)
	}
	for _, b := range u.Debt {
		r := s.ReserveByID(b.ID)
		if r == nil {
			continue
		}
		p, ok := price(r.Asset)
		if !ok {
			return e, false
		}
		dt := uint64(0)
		if now > r.LastUpdate {
			dt = now - r.LastUpdate
		}
		v := toFloat(&b.Scaled) * grown(&r.VariableBorrowIndex, &r.VariableBorrowRate, dt) * p / math.Pow10(int(ReserveDecimals(&r.Config)))
		debt += v
		e.Debt = append(e.Debt, AaveLeg{Asset: r.Asset, Value: v})
	}
	if debt <= 0 {
		return e, false
	}
	e.HF = weighted / debt
	return e, true
}

func bitSet(x *uint256.Int, i uint16) bool { return i < 256 && x[i/64]>>(i%64)&1 == 1 }

// Aave liquidation constants (LiquidationLogic.sol, aave-v3-origin main,
// read 2026-10-20): 50% close factor while HF > 0.95 and both legs are
// worth >= 2000 USD; otherwise 100%.
const (
	closeFactorHF      = 0.95
	minBaseCloseFactor = 2000e8
)

// AaveBest is the best single liquidationCall for a user (ESTIMATED: float
// values, our choice of the pair; the real call needs the exact amounts).
type AaveBest struct {
	Coll, Debt  aave.Addr
	DebtToCover float64 // base currency units (USD 8 dec)
	BonusUSD    float64 // GROSS bonus kept by the liquidator, USD (protocol fee removed)
}

// BestAave picks the (collateral, debt) pair with the highest gross bonus.
// hf is the exact health factor (1e18 = 1.0) from getUserAccountData.
func BestAave(e *AaveEst, hf float64, baseUnit float64) AaveBest {
	var best AaveBest
	for _, c := range e.Coll {
		if c.LB <= 1e4 || c.Value <= 0 {
			continue
		}
		lb := float64(c.LB) / 1e4
		for _, d := range e.Debt {
			cf := 1.0
			if hf > closeFactorHF && c.Value >= minBaseCloseFactor && d.Value >= minBaseCloseFactor {
				cf = 0.5
			}
			cover := math.Min(d.Value*cf, c.Value/lb)
			bonus := cover * (lb - 1) * (1 - float64(c.Fee)/1e4) / baseUnit
			if bonus > best.BonusUSD {
				best = AaveBest{Coll: c.Asset, Debt: d.Asset, DebtToCover: cover, BonusUSD: bonus}
			}
		}
	}
	return best
}
