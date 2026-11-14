package bid

import "testing"

const gw = uint64(1e9)

// W6.6 step 4: P(win at our tip) = share of OBSERVED winners of the same GROSS size bucket whose priority fee per gas
// was below our tip (a tie counts half: the order of equal fees is unknown). Hand numbers, bucket $25-100:
// winners 10 20 30 40 50 gwei -> tip 35: 3/5 = 0.6 · tip 30: (2 + 0.5)/5 = 0.5 · tip 60: 1 · tip 5: 0.
func TestWinModel(t *testing.T) {
	var m WinModel
	for _, p := range []uint64{10, 20, 30, 40, 50} {
		m.Add(60, p*gw)
	}
	for _, c := range []struct {
		tip  uint64
		want float64
	}{{35 * gw, 0.6}, {30 * gw, 0.5}, {60 * gw, 1}, {5 * gw, 0}} {
		if p, ok := m.P(60, c.tip); !ok || p != c.want {
			t.Errorf("P(60, %d gwei) = %v %v, want %v", c.tip/gw, p, ok, c.want)
		}
	}
	// $30 is in the same bucket ($25-100); $200 is in $100-500, which has no data -> no answer (fallback)
	if p, ok := m.P(30, 35*gw); !ok || p != 0.6 {
		t.Fatalf("same bucket: %v %v", p, ok)
	}
	if _, ok := m.P(200, 35*gw); ok {
		t.Fatal("an empty bucket gives no answer: the caller keeps its old ranking")
	}
	// fewer than MinWinRows (5) rows in a bucket: no answer
	var few WinModel
	for _, p := range []uint64{1, 2, 3, 4} {
		few.Add(1_000, p*gw)
	}
	if _, ok := few.P(1_000, 10*gw); ok {
		t.Fatal("4 rows are not enough")
	}
	few.Add(1_000, 900*gw)
	if p, ok := few.P(1_000, 10*gw); !ok || p != 0.8 {
		t.Fatalf("5 rows: 4 below 10 gwei = 0.8, got %v %v", p, ok)
	}
	if m.N() != 5 || few.N() != 5 {
		t.Fatalf("N %d %d", m.N(), few.N())
	}
	// bucket edges: [0,5) [5,25) [25,100) [100,500) [500,inf)
	for _, c := range []struct {
		usd float64
		b   int
	}{{0, 0}, {4.99, 0}, {5, 1}, {25, 2}, {99.9, 2}, {100, 3}, {500, 4}, {1e9, 4}, {-1, 0}} {
		if b := winBucket(c.usd); b != c.b {
			t.Errorf("bucket(%v) = %d, want %d", c.usd, b, c.b)
		}
	}
	var none *WinModel
	if _, ok := none.P(60, gw); ok {
		t.Fatal("nil model: no answer")
	}
}
