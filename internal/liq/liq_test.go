package liq

import (
	"math/big"
	"math/rand"
	"testing"
	"time"

	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/holiman/uint256"
)

func dec(s string) *uint256.Int {
	x, err := uint256.FromDecimal(s)
	if err != nil {
		panic(err)
	}
	return x
}

// The same market as protocols/morpho/liquidate_test.go (numbers hand-computed
// in Python there): 1 WETH collateral, ~3000 USDC debt, LLTV 86%.
func testState() (*morpho.State, morpho.ID) {
	s := morpho.NewState()
	var id morpho.ID
	id[0] = 1
	m := &morpho.Market{LastUpdate: 1_000_000}
	m.Params.LLTV = *dec("860000000000000000")
	m.TotalBorrowAssets = *dec("1000000000000")
	m.TotalBorrowShares = *dec("1000000000123456789")
	m.PrevBorrowRate = *uint256.NewInt(1585489599)
	s.Markets[id] = m
	var u morpho.Addr
	u[19] = 1
	s.Positions[morpho.PosKey{Market: id, User: u}] = &morpho.Position{
		Collateral: *dec("1000000000000000000"), BorrowShares: *dec("3000000000000000")}
	return s, id
}

func TestScanFindsHandComputedLiquidation(t *testing.T) {
	s, id := testState()
	x := NewIndex()
	x.Rebuild(s)
	price := dec("3500000000000000000000000000")
	pf := func(morpho.ID) (*uint256.Int, bool) { return price, true }
	hits, st := ScanMorpho(s, x, 1_000_000+3600, pf, nil, nil)
	if len(hits) != 0 || st.Markets != 1 {
		t.Fatalf("healthy at 3500: hits %d stats %+v", len(hits), st)
	}
	price = dec("3480000000000000000000000000")
	hits, st = ScanMorpho(s, x, 1_000_000+3600, pf, nil, nil)
	if len(hits) != 1 || st.Survivors != 1 || st.Unhealthy != 1 {
		t.Fatalf("at 3480: hits %d stats %+v", len(hits), st)
	}
	h := hits[0]
	// same values as TestMaxLiqRepaysAllShares (interest of 1 h accrued inside the scan)
	if h.Key.Market != id || h.Liq.Bonus.Dec() != "131524757" || h.Health.Borrowed.Dec() != "3000017123" {
		t.Errorf("hit %+v", h)
	}
}

// Two-stage (index + exact) must find exactly what a full exact scan finds.
func TestTwoStageEqualsFullScan(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	s := morpho.NewState()
	var ids []morpho.ID
	for i := 0; i < 5; i++ {
		var id morpho.ID
		id[0] = byte(i + 1)
		m := &morpho.Market{LastUpdate: 1000}
		m.Params.LLTV = *uint256.NewInt(uint64(500+rng.Intn(450)) * 1e15)
		m.TotalBorrowAssets = *uint256.NewInt(uint64(1e12 + rng.Int63n(1e13)))
		m.TotalBorrowShares = *new(uint256.Int).Mul(&m.TotalBorrowAssets, uint256.NewInt(uint64(9e5+rng.Intn(2e5))))
		m.PrevBorrowRate = *uint256.NewInt(uint64(rng.Intn(3e9)))
		s.Markets[id] = m
		ids = append(ids, id)
	}
	for i := 0; i < 3000; i++ {
		var u morpho.Addr
		u[0], u[1] = byte(i), byte(i>>8)
		k := morpho.PosKey{Market: ids[rng.Intn(len(ids))], User: u}
		m := s.Markets[k.Market]
		coll := uint64(1e15 + rng.Int63n(9e18)) // 0.001 .. 9 units of an 18-dec token
		// debt around the liquidation point at a reference price of 3000 USDC:
		// assets = coll * 3000e-12 * lltv * (0.7 .. 1.3), shares = assets * shares/asset
		lltv := float64(m.Params.LLTV.Uint64()) / 1e18
		assets := float64(coll) * 3000e-12 * lltv * (0.7 + 0.6*rng.Float64())
		spa := float64(m.TotalBorrowShares.Uint64()) / float64(m.TotalBorrowAssets.Uint64())
		p := &morpho.Position{Collateral: *uint256.NewInt(coll)}
		p.BorrowShares = *uint256.NewInt(uint64(assets * spa))
		if rng.Intn(20) == 0 {
			p.BorrowShares.Clear() // collateral-only
		}
		s.Positions[k] = p
	}
	x := NewIndex()
	x.Rebuild(s)
	for trial := 0; trial < 30; trial++ {
		price := new(uint256.Int).Mul(uint256.NewInt(uint64(2400+rng.Intn(1200))), dec("1000000000000000000000000")) // 2400..3600 USDC per 1e18 unit
		pf := func(morpho.ID) (*uint256.Int, bool) { return price, true }
		now := uint64(1000 + rng.Intn(86400))
		hits, _ := ScanMorpho(s, x, now, pf, nil, nil)
		got := map[morpho.PosKey]bool{}
		for _, h := range hits {
			got[h.Key] = true
		}
		want := map[morpho.PosKey]bool{}
		for k, p := range s.Positions {
			m := s.Markets[k.Market]
			a, _ := morpho.Accrued(m, &m.PrevBorrowRate, now)
			if h, _ := morpho.CheckHealth(p, &a, price); !h.Healthy && !p.Collateral.IsZero() {
				want[k] = true
			}
		}
		if trial == 0 {
			t.Logf("price %s: %d of %d positions unhealthy", price.Dec(), len(want), len(s.Positions))
		}
		if len(got) != len(want) {
			t.Fatalf("trial %d: two-stage %d, full scan %d", trial, len(got), len(want))
		}
		for k := range want {
			if !got[k] {
				t.Fatalf("trial %d: missed %v", trial, k)
			}
		}
	}
}

func TestIndexUpdateMoves(t *testing.T) {
	s, id := testState()
	x := NewIndex()
	x.Rebuild(s)
	var k morpho.PosKey
	for kk := range s.Positions {
		k = kk
	}
	if got := x.Above(id, 0, nil); len(got) != 1 {
		t.Fatalf("above 0: %d", len(got))
	}
	p := s.Positions[k]
	p.BorrowShares.Clear() // repaid in full
	x.Update(k, p)
	if x.Len() != 0 {
		t.Fatal("repaid position must leave the index")
	}
	p.BorrowShares = *dec("10")
	p.Collateral.Clear()
	x.Update(k, p) // debt without collateral: r = +Inf, always on top
	if got := x.Above(id, 1e300, nil); len(got) != 1 {
		t.Fatal("no-collateral debt must be above any t")
	}
}

func TestTracker(t *testing.T) {
	tr := NewTracker[string, int](10)
	t0 := time.Now()
	o, c := tr.Update(100, t0, []string{"a", "b"}, []int{1, 2})
	if len(o) != 2 || len(c) != 0 {
		t.Fatal("block 100")
	}
	o, c = tr.Update(101, t0, []string{"b"}, []int{3})
	if len(o) != 0 || len(c) != 1 || c[0].Key != "a" || tr.Live["b"].Hit != 3 || tr.Live["b"].FirstBlock != 100 {
		t.Fatal("block 101")
	}
	if f := tr.Find("a"); f == nil || !f.Gone || f.GoneBlock != 101 {
		t.Fatal("gone flag must be findable")
	}
	tr.Update(120, t0, nil, nil)
	if tr.Find("a") != nil {
		t.Fatal("gone flag must expire after Keep blocks")
	}
}

// BenchmarkScan: 300 markets, 60k borrowers, a calm block (few near the
// threshold) - the per-block cost of the Morpho check.
func BenchmarkScan(b *testing.B)      { benchScan(b, false) }
func BenchmarkScanExact(b *testing.B) { benchScan(b, true) } // every market on a proven IRM (3c)

func benchScan(b *testing.B, exact bool) {
	rng := rand.New(rand.NewSource(1))
	rates := &Rates{Exact: map[morpho.Addr]bool{}, At: map[morpho.ID]*big.Int{}}
	s := morpho.NewState()
	for i := 0; i < 300; i++ {
		var id morpho.ID
		id[0], id[1] = byte(i), byte(i>>8)
		m := &morpho.Market{LastUpdate: 1000}
		m.Params.LLTV = *uint256.NewInt(860 * 1e15)
		m.TotalBorrowAssets = *uint256.NewInt(1e13)
		m.TotalBorrowShares = *uint256.NewInt(1e19)
		m.PrevBorrowRate = *uint256.NewInt(1585489599)
		m.TotalSupplyAssets = *uint256.NewInt(11e12)
		if exact {
			m.Params.IRM[19] = 0xaa
			rates.Exact[m.Params.IRM], rates.At[id] = true, big.NewInt(1268391679)
		}
		s.Markets[id] = m
		for j := 0; j < 200; j++ {
			var u morpho.Addr
			u[0], u[1], u[2] = byte(j), byte(i), byte(i>>8)
			coll := uint64(1e17 + rng.Int63n(9e18))
			assets := float64(coll) * 3000e-12 * 0.86 * (0.3 + 0.69*rng.Float64()) // all healthy at 3000
			s.Positions[morpho.PosKey{Market: id, User: u}] = &morpho.Position{
				Collateral: *uint256.NewInt(coll), BorrowShares: *uint256.NewInt(uint64(assets * 1e6))}
		}
	}
	x := NewIndex()
	x.Rebuild(s)
	price := dec("3000000000000000000000000000")
	pf := func(morpho.ID) (*uint256.Int, bool) { return price, true }
	var hits []MorphoHit
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		hits, _ = ScanMorpho(s, x, 2000, pf, rates, hits[:0])
	}
}

// Same formula as R1 net_usd: (out - repaid)/10^dec * px - gas.
// 100%: (9500 - 9000) USDC - $0.5 = 499.5; 50%: (4900 - 4500) - 0.5 = 399.5 -> 100% wins.
// Thin pool: 100% sells for 8800 -> -200.5; 50% (4800) -> +299.5 wins.
func TestPickNet(t *testing.T) {
	u := func(n uint64) *uint256.Int { return uint256.NewInt(n * 1e6) }
	sizes := []NetSize{{Bps: 10000, Repaid: *u(9000), Out: u(9500)}, {Bps: 5000, Repaid: *u(4500), Out: u(4900)}, {Bps: 2500, Repaid: *u(2250)}}
	if b := PickNet(sizes, 6, 1, 0.5); b != 0 || sizes[0].NetUSD != 499.5 || sizes[1].NetUSD != 399.5 {
		t.Fatalf("best %d %+v", b, sizes)
	}
	sizes[0].Out, sizes[1].Out = u(8800), u(4800)
	if b := PickNet(sizes, 6, 1, 0.5); b != 1 || sizes[0].NetUSD != -200.5 || sizes[1].NetUSD != 299.5 {
		t.Fatalf("thin pool: best %d %+v", b, sizes)
	}
	if b := PickNet(sizes[2:], 6, 1, 0.5); b != -1 {
		t.Fatal("no quote -> -1")
	}
}
