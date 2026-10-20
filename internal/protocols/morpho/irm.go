package morpho

import (
	"math"
	"math/big"

	"github.com/holiman/uint256"
)

// AdaptiveCurveIrm, exact (morpho-org/morpho-blue-irm
// src/adaptive-curve-irm/AdaptiveCurveIrm.sol + libraries, main, read
// 2026-10-20). Signed WAD math with truncation toward zero, like Solidity
// (big.Int Quo truncates toward zero). Used for:
//   - exact interest between market updates (rate the IRM returns at `now`)
//   - the TIME a position becomes liquidatable through interest alone
//
// The live code proves it first: our rate == the IRM's borrowRateView for
// every market at start (`irm self-test`), per IRM address.
var (
	wadI              = big.NewInt(1e18)
	curveSteepness    = big.NewInt(4e18)
	adjustmentSpeed   = new(big.Int).Quo(new(big.Int).Mul(big.NewInt(50), wadI), big.NewInt(365*24*3600))
	targetUtilization = big.NewInt(9e17)
	initialRateAtTgt  = new(big.Int).Quo(big.NewInt(4e16), big.NewInt(365*24*3600))
	minRateAtTgt      = new(big.Int).Quo(big.NewInt(1e15), big.NewInt(365*24*3600))
	maxRateAtTgt      = new(big.Int).Quo(big.NewInt(2e18), big.NewInt(365*24*3600))
	ln2               = mustBig("693147180559945309")
	lnWei             = mustBig("-41446531673892822312")
	wexpUpperBound    = mustBig("93859467695000404319")
	wexpUpperValue    = mustBig("57716089161558943949701069502944508345128422502756744429568")
)

func mustBig(s string) *big.Int {
	x, ok := new(big.Int).SetString(s, 10)
	if !ok {
		panic(s)
	}
	return x
}

func wMulToZero(x, y *big.Int) *big.Int { return new(big.Int).Quo(new(big.Int).Mul(x, y), wadI) }
func wDivToZero(x, y *big.Int) *big.Int { return new(big.Int).Quo(new(big.Int).Mul(x, wadI), y) }

// wExp is ExpLib.wExp: e^x in WAD, 2nd-order Taylor on r = x - q·ln2.
func wExp(x *big.Int) *big.Int {
	if x.Cmp(lnWei) < 0 {
		return new(big.Int)
	}
	if x.Cmp(wexpUpperBound) >= 0 {
		return new(big.Int).Set(wexpUpperValue)
	}
	adj := new(big.Int).Quo(ln2, big.NewInt(2))
	if x.Sign() < 0 {
		adj.Neg(adj)
	}
	q := new(big.Int).Quo(new(big.Int).Add(x, adj), ln2)
	r := new(big.Int).Sub(x, new(big.Int).Mul(q, ln2))
	rr := new(big.Int).Quo(new(big.Int).Quo(new(big.Int).Mul(r, r), wadI), big.NewInt(2))
	expR := new(big.Int).Add(new(big.Int).Add(wadI, r), rr)
	if q.Sign() >= 0 {
		return expR.Lsh(expR, uint(q.Uint64()))
	}
	return expR.Rsh(expR, uint(new(big.Int).Neg(q).Uint64()))
}

func boundI(x, lo, hi *big.Int) *big.Int {
	z := new(big.Int).Set(x)
	if z.Cmp(hi) > 0 {
		z.Set(hi)
	}
	if z.Cmp(lo) < 0 {
		z.Set(lo)
	}
	return z
}

func curve(rateAtTarget, err *big.Int) *big.Int {
	var coeff *big.Int
	if err.Sign() < 0 {
		coeff = new(big.Int).Sub(wadI, wDivToZero(wadI, curveSteepness))
	} else {
		coeff = new(big.Int).Sub(curveSteepness, wadI)
	}
	return wMulToZero(new(big.Int).Add(wMulToZero(coeff, err), wadI), rateAtTarget)
}

func newRateAtTarget(start, linearAdaptation *big.Int) *big.Int {
	return boundI(wMulToZero(start, wExp(linearAdaptation)), minRateAtTgt, maxRateAtTgt)
}

// AdaptiveRate is AdaptiveCurveIrm._borrowRate(id, market) at block time
// `now`: the per-second rate (WAD) Morpho will apply from market.lastUpdate
// to now, and the new rateAtTarget. rateAtTarget is the IRM's stored value
// for the market (0 = first interaction).
func AdaptiveRate(m *Market, rateAtTarget *big.Int, now uint64) (avg uint256.Int, end *big.Int) {
	util := new(big.Int)
	if !m.TotalSupplyAssets.IsZero() { // wDivDown on uint: both >= 0, so ToZero == Down
		util = wDivToZero(m.TotalBorrowAssets.ToBig(), m.TotalSupplyAssets.ToBig())
	}
	errNorm := new(big.Int).Set(targetUtilization)
	if util.Cmp(targetUtilization) > 0 {
		errNorm.Sub(wadI, targetUtilization)
	}
	errV := wDivToZero(new(big.Int).Sub(util, targetUtilization), errNorm)
	var avgAt *big.Int
	if rateAtTarget.Sign() == 0 {
		avgAt, end = new(big.Int).Set(initialRateAtTgt), new(big.Int).Set(initialRateAtTgt)
	} else {
		speed := wMulToZero(adjustmentSpeed, errV)
		elapsed := big.NewInt(0)
		if now > m.LastUpdate {
			elapsed.SetUint64(now - m.LastUpdate)
		}
		lin := new(big.Int).Mul(speed, elapsed)
		if lin.Sign() == 0 {
			avgAt, end = new(big.Int).Set(rateAtTarget), new(big.Int).Set(rateAtTarget)
		} else {
			end = newRateAtTarget(rateAtTarget, lin)
			mid := newRateAtTarget(rateAtTarget, new(big.Int).Quo(lin, big.NewInt(2)))
			sum := new(big.Int).Add(new(big.Int).Add(rateAtTarget, end), new(big.Int).Mul(big.NewInt(2), mid))
			avgAt = sum.Quo(sum, big.NewInt(4))
		}
	}
	r := curve(avgAt, errV)
	if r.Sign() > 0 {
		avg.SetFromBig(r)
	}
	return avg, end
}

// AdaptiveRateFloat is AdaptiveRate in float64 with the SAME formula
// (2nd-order Taylor wExp, not math.Exp): within 1e-9 + a few wei/s (integer
// truncations), for the stage-1 pre-filter only. rateAtTarget fits int64
// (MAX_RATE_AT_TARGET = 2e18 / year ~ 6.3e10).
func AdaptiveRateFloat(m *Market, rateAtTarget int64, now uint64) float64 {
	const target = 0.9
	util := 0.0
	if !m.TotalSupplyAssets.IsZero() {
		util = m.TotalBorrowAssets.Float64() / m.TotalSupplyAssets.Float64()
	}
	norm := target
	if util > target {
		norm = 1 - target
	}
	e := (util - target) / norm
	rt := float64(rateAtTarget)
	avg := rt
	if rateAtTarget == 0 {
		avg = 4e16 / (365 * 24 * 3600)
	} else if now > m.LastUpdate {
		lin := 50.0 / (365 * 24 * 3600) * e * float64(now-m.LastUpdate)
		if lin != 0 {
			end, mid := newRateAtTargetF(rt, lin), newRateAtTargetF(rt, lin/2)
			avg = (rt + end + 2*mid) / 4
		}
	}
	coeff := 4.0 - 1
	if e < 0 {
		coeff = 1 - 1/4.0
	}
	if r := (coeff*e + 1) * avg; r > 0 {
		return r
	}
	return 0
}

func newRateAtTargetF(start, lin float64) float64 {
	const minR, maxR = 1e15 / (365 * 24 * 3600), 2e18 / (365 * 24 * 3600)
	return math.Min(maxR, math.Max(minR, start*wExpF(lin)))
}

func wExpF(x float64) float64 {
	const ln2f = 0.693147180559945309
	if x < -41.446531673892822312 {
		return 0
	}
	if x >= 93.859467695000404319 {
		x = 93.859467695000404319
	}
	q := math.Trunc((x + math.Copysign(ln2f/2, x)) / ln2f)
	r := x - q*ln2f
	return math.Ldexp(1+r+r*r/2, int(q))
}

// AccruedExact is Accrued with the exact AdaptiveCurveIrm rate for `now`.
func AccruedExact(m *Market, rateAtTarget *big.Int, now uint64) (Market, error) {
	if now <= m.LastUpdate {
		return *m, nil
	}
	r, _ := AdaptiveRate(m, rateAtTarget, now)
	return Accrued(m, &r, now)
}

// LiquidatableAt finds the first second t in (now, now+maxWait] at which p
// becomes unhealthy at a FIXED oracle price, by interest alone (debt only
// grows with t, so it is a binary search). ok = false if not within maxWait.
func LiquidatableAt(p *Position, m *Market, rateAtTarget *big.Int, price *uint256.Int, now, maxWait uint64) (uint64, bool) {
	unhealthy := func(t uint64) bool {
		a, err := AccruedExact(m, rateAtTarget, t)
		if err != nil {
			return false
		}
		h, err := CheckHealth(p, &a, price)
		return err == nil && !h.Healthy
	}
	if unhealthy(now) {
		return now, true
	}
	if !unhealthy(now + maxWait) {
		return 0, false
	}
	lo, hi := now, now+maxWait // lo healthy, hi unhealthy
	for hi-lo > 1 {
		mid := lo + (hi-lo)/2
		if unhealthy(mid) {
			hi = mid
		} else {
			lo = mid
		}
	}
	return hi, true
}

// IRM views / events (AdaptiveCurveIrm.sol). Selector + topic pinned in
// irm_test.go (pycryptodome).
const (
	SigRateAtTarget     = "rateAtTarget(bytes32)"
	SigBorrowRateUpdate = "BorrowRateUpdate(bytes32,uint256,uint256)" // (id indexed, avgBorrowRate, rateAtTarget)
)

var (
	SelectorRateAtTarget  = selector(SigRateAtTarget)
	TopicBorrowRateUpdate = topic(SigBorrowRateUpdate)
)

func RateAtTargetCall(id ID) []byte {
	return append(append([]byte{}, SelectorRateAtTarget...), id[:]...)
}

// ParseRateAtTarget reads an int256 answer.
func ParseRateAtTarget(b []byte) (*big.Int, bool) {
	if len(b) < 32 {
		return nil, false
	}
	x := new(big.Int).SetBytes(b[:32])
	if b[0]&0x80 != 0 { // two's complement (never negative in practice: bounded >= MIN_RATE_AT_TARGET)
		x.Sub(x, new(big.Int).Lsh(big.NewInt(1), 256))
	}
	return x, true
}

// ParseBorrowRateUpdate reads (id, new rateAtTarget) from the IRM event.
func ParseBorrowRateUpdate(topics []string, data []byte) (ID, *big.Int, bool) {
	var id ID
	if len(topics) < 2 || len(data) < 64 {
		return id, nil, false
	}
	w, err := word32(topics[1])
	if err != nil {
		return id, nil, false
	}
	r, ok := ParseRateAtTarget(data[32:64])
	return ID(w), r, ok
}
