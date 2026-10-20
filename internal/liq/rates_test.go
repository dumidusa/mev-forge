package liq

import (
	"math/big"
	"testing"

	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/holiman/uint256"
)

// 3c: a position 0.54 USDC from the line (price 3489, see
// protocols/morpho TestLiquidatableAt: unhealthy ~30.7 h later by interest).
// The exact IRM rate finds it 2 days later; the stale rate (0) does not.
func TestScanExactRate(t *testing.T) {
	s, id := testState()
	m := s.Markets[id]
	m.TotalSupplyAssets = *dec("1100000000000") // 91% used
	m.PrevBorrowRate.Clear()                    // no rate known: the estimate adds no interest
	m.Params.IRM[19] = 0xaa
	x := NewIndex()
	x.Rebuild(s)
	price := dec("3489000000000000000000000000")
	pf := func(morpho.ID) (*uint256.Int, bool) { return price, true }
	now := m.LastUpdate + 2*86400
	rt := new(big.Int).Quo(big.NewInt(4e16), big.NewInt(365*24*3600))

	if hits, st := ScanMorpho(s, x, now, pf, nil, nil); len(hits) != 0 || st.ExactRate != 0 {
		t.Fatalf("estimate (rate 0): want no hit, got %d (exact %d)", len(hits), st.ExactRate)
	}
	r := &Rates{Exact: map[morpho.Addr]bool{}, At: map[morpho.ID]*big.Int{id: rt}}
	if hits, _ := ScanMorpho(s, x, now, pf, r, nil); len(hits) != 0 {
		t.Fatalf("IRM not proven: must keep the estimate, got %d hits", len(hits))
	}
	r.Exact[m.Params.IRM] = true
	hits, st := ScanMorpho(s, x, now, pf, r, nil)
	if len(hits) != 1 || st.ExactRate != 1 {
		t.Fatalf("exact: want 1 hit (exact 1), got %d (exact %d)", len(hits), st.ExactRate)
	}
	want, _ := morpho.AccruedExact(m, rt, now)
	if !hits[0].Market.TotalBorrowAssets.Eq(&want.TotalBorrowAssets) {
		t.Errorf("hit market not accrued with the exact rate: %s vs %s", hits[0].Market.TotalBorrowAssets.Dec(), want.TotalBorrowAssets.Dec())
	}
}

func TestProveIRM(t *testing.T) {
	s, id := testState()
	m := s.Markets[id]
	m.TotalSupplyAssets = *dec("1100000000000")
	m.Params.IRM[19] = 0xaa
	var id2 morpho.ID
	id2[0] = 2
	m2 := *m
	m2.TotalBorrowAssets = *dec("500000000000")
	s.Markets[id2] = &m2
	rt := new(big.Int).Quo(big.NewInt(4e16), big.NewInt(365*24*3600))
	now := m.LastUpdate + 3600
	at := map[morpho.ID]*big.Int{id: rt, id2: rt}
	v1, _ := morpho.AdaptiveRate(m, rt, now)
	v2, _ := morpho.AdaptiveRate(&m2, rt, now)
	view := map[morpho.ID]uint256.Int{id: v1, id2: v2}

	ok, rep := ProveIRM(s, at, view, now)
	if !ok[m.Params.IRM] || rep[m.Params.IRM].Markets != 2 {
		t.Fatalf("all match: want proven, got %v %+v", ok, rep)
	}
	var bad uint256.Int
	bad.AddUint64(&v2, 1) // 1 wei/s off: the IRM is not ours
	view[id2] = bad
	ok, rep = ProveIRM(s, at, view, now)
	if ok[m.Params.IRM] || rep[m.Params.IRM].Match != 1 || rep[m.Params.IRM].FirstBad != id2 {
		t.Fatalf("one mismatch: want NOT proven, got %v %+v", ok, rep)
	}
	delete(at, id)
	delete(at, id2)
	if ok, _ := ProveIRM(s, at, view, now); len(ok) != 0 {
		t.Fatalf("no rateAtTarget: nothing can be proven, got %v", ok)
	}
}
