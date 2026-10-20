// Package liq finds liquidatable positions (Week 2: log only, no tx).
//
// Morpho, per market (W2.2 + W2.4):
//
//	unhealthy  <=>  shares * assetsPerShare  >  collateral * price/1e36 * lltv/1e18
//	           <=>  r = shares / collateral  >  t = price * lltv / (1e54 * assetsPerShare)
//
// r moves only when the borrower's own position changes (Borrow, Repay,
// SupplyCollateral, ...). Interest moves assetsPerShare and a price update
// moves price: both only move t, one number per market. So each market
// keeps its positions sorted by r, and a check is a binary search for t plus
// an exact uint256 health check on the few positions above it.
package liq

import (
	"math"
	"math/big"
	"sort"

	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/holiman/uint256"
)

// Index keeps every Morpho borrower sorted by r, per market. One goroutine
// owns it (the same one that owns morpho.State).
type Index struct {
	m map[morpho.ID]*marketIndex
}

type entry struct {
	r    float64
	user morpho.Addr
}

type marketIndex struct {
	list []entry                 // ascending r
	at   map[morpho.Addr]float64 // user -> r stored in list
}

func NewIndex() *Index { return &Index{m: map[morpho.ID]*marketIndex{}} }

// Ratio is r = borrowShares / collateral as float64 (+Inf: debt without
// collateral; 0 debt is not indexed). Float is fine here: it only orders
// positions for the pre-filter; the decision is exact (W2.4).
func Ratio(p *morpho.Position) (float64, bool) {
	if p == nil || p.BorrowShares.IsZero() {
		return 0, false
	}
	if p.Collateral.IsZero() {
		return math.Inf(1), true
	}
	return toFloat(&p.BorrowShares) / toFloat(&p.Collateral), true
}

func toFloat(x *uint256.Int) float64 {
	if x.IsUint64() {
		return float64(x.Uint64())
	}
	f, _ := new(big.Float).SetInt(x.ToBig()).Float64()
	return f
}

// Update re-sorts one position after it changed (p nil or no debt: removed).
func (x *Index) Update(k morpho.PosKey, p *morpho.Position) {
	mi := x.m[k.Market]
	if mi == nil {
		mi = &marketIndex{at: map[morpho.Addr]float64{}}
		x.m[k.Market] = mi
	}
	r, ok := Ratio(p)
	if old, had := mi.at[k.User]; had {
		if ok && old == r {
			return
		}
		mi.remove(old, k.User)
	}
	if ok {
		mi.insert(r, k.User)
	}
}

func (mi *marketIndex) insert(r float64, u morpho.Addr) {
	i := sort.Search(len(mi.list), func(i int) bool { return mi.list[i].r >= r })
	mi.list = append(mi.list, entry{})
	copy(mi.list[i+1:], mi.list[i:])
	mi.list[i] = entry{r, u}
	mi.at[u] = r
}

func (mi *marketIndex) remove(r float64, u morpho.Addr) {
	i := sort.Search(len(mi.list), func(i int) bool { return mi.list[i].r >= r })
	for ; i < len(mi.list) && mi.list[i].r == r; i++ {
		if mi.list[i].user == u {
			mi.list = append(mi.list[:i], mi.list[i+1:]...)
			break
		}
	}
	delete(mi.at, u)
}

// Rebuild drops everything and indexes s again (start, and after a reorg).
func (x *Index) Rebuild(s *morpho.State) {
	x.m = map[morpho.ID]*marketIndex{}
	for k, p := range s.Positions {
		x.Update(k, p)
	}
}

// Above returns the users of a market with r >= t, highest r first.
func (x *Index) Above(id morpho.ID, t float64, out []morpho.Addr) []morpho.Addr {
	mi := x.m[id]
	if mi == nil {
		return out
	}
	i := sort.Search(len(mi.list), func(i int) bool { return mi.list[i].r >= t })
	for j := len(mi.list) - 1; j >= i; j-- {
		out = append(out, mi.list[j].user)
	}
	return out
}

// Len is the number of indexed borrowers (all markets).
func (x *Index) Len() int {
	n := 0
	for _, mi := range x.m {
		n += len(mi.list)
	}
	return n
}

// Threshold is t for a market (accrued totals) at an oracle price:
// t = price * lltv / 1e54 * (totalShares + 1e6) / (totalAssets + 1).
// (+1 and +1e6 are SharesMathLib's virtual assets / shares.)
func Threshold(m *morpho.Market, price *uint256.Int) float64 {
	aps := (toFloat(&m.TotalBorrowAssets) + 1) / (toFloat(&m.TotalBorrowShares) + 1e6)
	return toFloat(price) * toFloat(&m.Params.LLTV) / 1e54 / aps
}
