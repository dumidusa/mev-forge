package preliq

import "math/big"

// Integer math copied from Morpho Blue (MathLib, SharesMathLib) and
// PreLiquidation.sol, so results match the contract to the wei.

var (
	WAD              = big.NewInt(1e18)
	OraclePriceScale = new(big.Int).Exp(big.NewInt(10), big.NewInt(36), nil)
	virtualShares    = big.NewInt(1e6)
	virtualAssets    = big.NewInt(1)
	one              = big.NewInt(1)
)

func mulDivDown(x, y, d *big.Int) *big.Int {
	if d.Sign() == 0 {
		return new(big.Int)
	}
	r := new(big.Int).Mul(x, y)
	return r.Quo(r, d)
}

func mulDivUp(x, y, d *big.Int) *big.Int {
	if d.Sign() == 0 {
		return new(big.Int)
	}
	r := new(big.Int).Mul(x, y)
	r.Add(r, d)
	r.Sub(r, one)
	return r.Quo(r, d)
}

func wMulDown(x, y *big.Int) *big.Int { return mulDivDown(x, y, WAD) }
func wDivDown(x, y *big.Int) *big.Int { return mulDivDown(x, WAD, y) }
func wDivUp(x, y *big.Int) *big.Int   { return mulDivUp(x, WAD, y) }

func plus(a, b *big.Int) *big.Int { return new(big.Int).Add(a, b) }

func toAssetsUp(shares, totalAssets, totalShares *big.Int) *big.Int {
	return mulDivUp(shares, plus(totalAssets, virtualAssets), plus(totalShares, virtualShares))
}
func toAssetsDown(shares, totalAssets, totalShares *big.Int) *big.Int {
	return mulDivDown(shares, plus(totalAssets, virtualAssets), plus(totalShares, virtualShares))
}
func toSharesUp(assets, totalAssets, totalShares *big.Int) *big.Int {
	return mulDivUp(assets, plus(totalShares, virtualShares), plus(totalAssets, virtualAssets))
}

// Zone is where a position sits relative to the pre-liquidation window.
type Zone int

const (
	ZoneNoDebt       Zone = iota
	ZoneHealthy           // LTV <= preLltv
	ZonePreLiq            // preLltv < LTV <= LLTV  -> pre-liquidatable NOW
	ZoneLiquidatable      // LTV > LLTV -> normal Morpho liquidation, pre-liq reverts
)

func (z Zone) String() string {
	return [...]string{"no-debt", "healthy", "PRE-LIQ", "liquidatable"}[z]
}

// Params are a PreLiquidation contract's immutables (all WAD-scaled).
type Params struct {
	PreLltv, PreLCF1, PreLCF2, PreLIF1, PreLIF2 *big.Int
	Oracle                                      string
}

type MarketState struct {
	TotalBorrowAssets, TotalBorrowShares *big.Int
}

type Position struct {
	BorrowShares, Collateral *big.Int
}

// Quote is the largest pre-liquidation possible on one position right now.
type Quote struct {
	Zone            Zone
	Borrowed        *big.Int // loan-token units (rounded up, like the contract)
	CollateralValue *big.Int // collateral quoted in loan-token units
	LTV             *big.Int // WAD; nil when there is no collateral value
	PreLIF, PreLCF  *big.Int // WAD; only in ZonePreLiq
	RepaidShares    *big.Int
	RepaidAssets    *big.Int // loan token you pay
	SeizedAssets    *big.Int // collateral you get
	Bonus           *big.Int // seized value - repaid, loan-token units (gross, before gas/swap)
}

// QuoteMax mirrors PreLiquidation.preLiquidate with the biggest legal
// repaidShares. Market totals are taken as given: the contract accrues
// interest first, so on a stale market `Borrowed` is slightly understated.
func QuoteMax(p Params, lltv *big.Int, m MarketState, pos Position, price *big.Int) Quote {
	q := Quote{}
	if pos.BorrowShares.Sign() == 0 {
		q.Zone = ZoneNoDebt
		return q
	}
	q.CollateralValue = mulDivDown(pos.Collateral, price, OraclePriceScale)
	q.Borrowed = toAssetsUp(pos.BorrowShares, m.TotalBorrowAssets, m.TotalBorrowShares)
	if q.CollateralValue.Sign() == 0 {
		q.Zone = ZoneLiquidatable
		return q
	}
	q.LTV = wDivUp(q.Borrowed, q.CollateralValue)
	if q.Borrowed.Cmp(wMulDown(q.CollateralValue, lltv)) > 0 {
		q.Zone = ZoneLiquidatable
		return q
	}
	if q.Borrowed.Cmp(wMulDown(q.CollateralValue, p.PreLltv)) <= 0 {
		q.Zone = ZoneHealthy
		return q
	}
	q.Zone = ZonePreLiq

	ltv := q.LTV
	if ltv.Cmp(lltv) > 0 { // rounding edge: wDivUp can exceed lltv by 1 wei
		ltv = lltv
	}
	quotient := wDivDown(new(big.Int).Sub(ltv, p.PreLltv), new(big.Int).Sub(lltv, p.PreLltv))
	q.PreLIF = plus(wMulDown(quotient, new(big.Int).Sub(p.PreLIF2, p.PreLIF1)), p.PreLIF1)
	q.PreLCF = plus(wMulDown(quotient, new(big.Int).Sub(p.PreLCF2, p.PreLCF1)), p.PreLCF1)

	shares := wMulDown(pos.BorrowShares, q.PreLCF)
	if shares.Cmp(pos.BorrowShares) > 0 {
		shares = new(big.Int).Set(pos.BorrowShares)
	}
	seized := mulDivDown(wMulDown(toAssetsDown(shares, m.TotalBorrowAssets, m.TotalBorrowShares), q.PreLIF), OraclePriceScale, price)
	if seized.Cmp(pos.Collateral) > 0 { // can't seize more than exists: use seizedAssets mode
		seized = new(big.Int).Set(pos.Collateral)
		quoted := mulDivUp(seized, price, OraclePriceScale)
		shares = toSharesUp(wDivUp(quoted, q.PreLIF), m.TotalBorrowAssets, m.TotalBorrowShares)
	}
	q.RepaidShares = shares
	q.SeizedAssets = seized
	q.RepaidAssets = toAssetsUp(shares, m.TotalBorrowAssets, m.TotalBorrowShares)
	q.Bonus = new(big.Int).Sub(mulDivDown(seized, price, OraclePriceScale), q.RepaidAssets)
	return q
}

// EventBonus is the gross bonus of a past pre-liquidation, valued with the
// oracle price: seized * price / 1e36 - repaid  (loan-token units).
func EventBonus(seized, repaid, price *big.Int) *big.Int {
	return new(big.Int).Sub(mulDivDown(seized, price, OraclePriceScale), repaid)
}
