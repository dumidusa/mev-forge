package morpho

import (
	"errors"

	"github.com/holiman/uint256"
)

// Liquidation math, copied from morpho-blue src/Morpho.sol liquidate() and
// _isHealthy(), src/libraries/MathLib.sol and ConstantsLib.sol (main branch,
// read 2026-10-20). Every rounding direction is the contract's.
//
//	healthy      collateral * price / 1e36 * lltv / 1e18  >=  borrowShares -> assets (round UP)
//	LIF          min(1.15, 1 / (1 - 0.3 * (1 - lltv)))         e.g. LLTV 86% -> 1.0438
//	repay shares seized = shares -> assets (DOWN) * LIF (DOWN) * 1e36 / price (DOWN)
//	seize assets repaidShares = seized * price / 1e36 (UP) / LIF (UP) -> shares (UP)
var (
	WAD              = uint256.NewInt(1e18)
	OraclePriceScale = new(uint256.Int).Exp(uint256.NewInt(10), uint256.NewInt(36))
	maxLIF           = uint256.NewInt(1_150_000_000_000_000_000) // MAX_LIQUIDATION_INCENTIVE_FACTOR 1.15e18
	cursor           = uint256.NewInt(300_000_000_000_000_000)   // LIQUIDATION_CURSOR 0.3e18
)

// ErrNoPrice: price() is 0 (Morpho would divide by zero and revert).
var ErrNoPrice = errors.New("morpho: oracle price is 0")

func wMulDown(x, y *uint256.Int) (*uint256.Int, error) { return mulDiv(x, y, WAD, false) }
func wDivDown(x, y *uint256.Int) (*uint256.Int, error) { return mulDiv(x, WAD, y, false) }
func wDivUp(x, y *uint256.Int) (*uint256.Int, error)   { return mulDiv(x, WAD, y, true) }

// LIF is the liquidation incentive factor (WAD) of a market's LLTV.
func LIF(lltv *uint256.Int) (*uint256.Int, error) {
	if lltv.Gt(WAD) {
		return nil, errOverflow // Morpho only enables LLTV < 1e18
	}
	oneMinus := new(uint256.Int).Sub(WAD, lltv)
	c, err := wMulDown(cursor, oneMinus)
	if err != nil {
		return nil, err
	}
	f, err := wDivDown(WAD, new(uint256.Int).Sub(WAD, c))
	if err != nil {
		return nil, err
	}
	if f.Gt(maxLIF) {
		return new(uint256.Int).Set(maxLIF), nil
	}
	return f, nil
}

// TaylorCompounded is MathLib.wTaylorCompounded(x, n): e^(x*n) - 1 in WAD,
// three terms.
func TaylorCompounded(x *uint256.Int, n uint64) (*uint256.Int, error) {
	first, of := new(uint256.Int).MulOverflow(x, uint256.NewInt(n))
	if of {
		return nil, errOverflow
	}
	second, err := mulDiv(first, first, new(uint256.Int).Mul(uint256.NewInt(2), WAD), false)
	if err != nil {
		return nil, err
	}
	third, err := mulDiv(second, first, new(uint256.Int).Mul(uint256.NewInt(3), WAD), false)
	if err != nil {
		return nil, err
	}
	return first.Add(first, second).Add(first, third), nil
}

// Accrued returns a copy of m with the borrow interest from m.LastUpdate to
// `now` added (_accrueInterest: interest = totalBorrowAssets.wMulDown(
// rate.wTaylorCompounded(elapsed))). Borrow shares do not change; supply
// side and fee shares are left out (a liquidation does not read them).
// rate is the IRM's per-second borrow rate (WAD); a market without an IRM
// passes 0.
func Accrued(m *Market, rate *uint256.Int, now uint64) (Market, error) {
	out := *m
	if now <= m.LastUpdate || rate.IsZero() {
		return out, nil
	}
	g, err := TaylorCompounded(rate, now-m.LastUpdate)
	if err != nil {
		return out, err
	}
	interest, err := wMulDown(&m.TotalBorrowAssets, g)
	if err != nil {
		return out, err
	}
	out.TotalBorrowAssets.Add(&m.TotalBorrowAssets, interest)
	out.TotalSupplyAssets.Add(&m.TotalSupplyAssets, interest)
	out.LastUpdate = now
	return out, nil
}

// Health is _isHealthy in numbers (loan token units).
type Health struct {
	Borrowed  uint256.Int // borrowShares -> assets, rounded up
	MaxBorrow uint256.Int // collateral * price / 1e36 * lltv, rounded down
	Healthy   bool        // MaxBorrow >= Borrowed (true when there is no debt)
}

// CheckHealth runs Morpho's health check for p in market m (already accrued
// to the block of interest) at oracle price `price` (1e36 scale).
func CheckHealth(p *Position, m *Market, price *uint256.Int) (Health, error) {
	var h Health
	if p.BorrowShares.IsZero() {
		h.Healthy = true
		return h, nil
	}
	b, err := ToAssetsUp(&p.BorrowShares, &m.TotalBorrowAssets, &m.TotalBorrowShares)
	if err != nil {
		return h, err
	}
	v, err := mulDiv(&p.Collateral, price, OraclePriceScale, false)
	if err != nil {
		return h, err
	}
	mb, err := wMulDown(v, &m.Params.LLTV)
	if err != nil {
		return h, err
	}
	h.Borrowed, h.MaxBorrow = *b, *mb
	h.Healthy = !mb.Lt(b)
	return h, nil
}

// Liq is one liquidation call and what it moves (loan / collateral units).
type Liq struct {
	SeizedAssets uint256.Int // collateral taken
	RepaidShares uint256.Int
	RepaidAssets uint256.Int // loan tokens the liquidator pays (toAssetsUp)
	SeizedValue  uint256.Int // SeizedAssets at the oracle price, loan units (rounded down)
	Bonus        uint256.Int // SeizedValue - RepaidAssets: GROSS profit in loan units (0 if negative)
	BySeize      bool        // called with seizedAssets (collateral-limited); else with repaidShares
	BadDebt      bool        // all collateral taken: the rest of the debt becomes bad debt
}

// LiqForSeize is liquidate(seizedAssets = seized, repaidShares = 0).
// It fails where Morpho would revert (repaid shares above the debt).
func LiqForSeize(p *Position, m *Market, price, lif, seized *uint256.Int) (Liq, error) {
	var l Liq
	if price.IsZero() {
		return l, ErrNoPrice
	}
	q, err := mulDiv(seized, price, OraclePriceScale, true)
	if err != nil {
		return l, err
	}
	d, err := wDivUp(q, lif)
	if err != nil {
		return l, err
	}
	rs, err := ToSharesUp(d, &m.TotalBorrowAssets, &m.TotalBorrowShares)
	if err != nil {
		return l, err
	}
	if rs.Gt(&p.BorrowShares) || seized.Gt(&p.Collateral) {
		return l, ErrInconsistent // borrowShares -= repaidShares would underflow
	}
	l.SeizedAssets, l.RepaidShares, l.BySeize = *seized, *rs, true
	return l, finish(&l, p, m, price)
}

// LiqForShares is liquidate(seizedAssets = 0, repaidShares = shares).
func LiqForShares(p *Position, m *Market, price, lif, shares *uint256.Int) (Liq, error) {
	var l Liq
	if price.IsZero() {
		return l, ErrNoPrice
	}
	a, err := ToAssetsDown(shares, &m.TotalBorrowAssets, &m.TotalBorrowShares)
	if err != nil {
		return l, err
	}
	a, err = wMulDown(a, lif)
	if err != nil {
		return l, err
	}
	s, err := mulDiv(a, OraclePriceScale, price, false)
	if err != nil {
		return l, err
	}
	if shares.Gt(&p.BorrowShares) || s.Gt(&p.Collateral) {
		return l, ErrInconsistent
	}
	l.SeizedAssets, l.RepaidShares = *s, *shares
	return l, finish(&l, p, m, price)
}

func finish(l *Liq, p *Position, m *Market, price *uint256.Int) error {
	ra, err := ToAssetsUp(&l.RepaidShares, &m.TotalBorrowAssets, &m.TotalBorrowShares)
	if err != nil {
		return err
	}
	v, err := mulDiv(&l.SeizedAssets, price, OraclePriceScale, false)
	if err != nil {
		return err
	}
	l.RepaidAssets, l.SeizedValue = *ra, *v
	if v.Gt(ra) {
		l.Bonus.Sub(v, ra)
	}
	l.BadDebt = l.SeizedAssets.Eq(&p.Collateral)
	return nil
}

// MaxLiq is the biggest single liquidation of p: repay ALL its shares, or,
// when the collateral does not cover that (bonus included), seize ALL the
// collateral. Morpho has no close factor: 100% is allowed once unhealthy.
func MaxLiq(p *Position, m *Market, price *uint256.Int) (Liq, error) {
	lif, err := LIF(&m.Params.LLTV)
	if err != nil {
		return Liq{}, err
	}
	if l, err := LiqForShares(p, m, price, lif, &p.BorrowShares); err == nil {
		return l, nil
	} else if !errors.Is(err, ErrInconsistent) {
		return l, err
	}
	// collateral-limited. Rounding up can ask for 1 share more than the
	// position has; then seize a little less (at most a few tries).
	seized := new(uint256.Int).Set(&p.Collateral)
	for try := 0; try < 4 && !seized.IsZero(); try++ {
		l, err := LiqForSeize(p, m, price, lif, seized)
		if !errors.Is(err, ErrInconsistent) {
			return l, err
		}
		seized.SubUint64(seized, 1)
	}
	return Liq{}, ErrInconsistent
}

// LiqPart is a liquidation of about `bps`/10000 of MaxLiq, sized by the
// collateral it seizes (a smaller sale can keep more of the bonus on a
// thin DEX: the R1 "best size").
func LiqPart(p *Position, m *Market, price *uint256.Int, full *Liq, bps uint64) (Liq, error) {
	if bps >= 10_000 {
		return *full, nil
	}
	lif, err := LIF(&m.Params.LLTV)
	if err != nil {
		return Liq{}, err
	}
	s, err := mulDiv(&full.SeizedAssets, uint256.NewInt(bps), uint256.NewInt(10_000), false)
	if err != nil {
		return Liq{}, err
	}
	if s.IsZero() {
		return Liq{}, ErrInconsistent
	}
	return LiqForSeize(p, m, price, lif, s)
}
