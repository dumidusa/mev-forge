package bid

import "testing"

// ETH $4,000: 1 cent = 2.5e12 wei. 600k gas.
func TestTip(t *testing.T) {
	r := Rule{ShareBps: 1000, FloorWei: 2_000_000, CapWei: 1_000_000_000}
	// NET $86 -> 10 % = 860 cents = 2.15e15 wei / 600k gas = 3,583,333,333 wei (3.58 gwei) -> cap 1 gwei
	tip, cost, ok := r.Tip(8_600, 600_000, 4_000)
	if !ok || tip != 1_000_000_000 || cost != 240 { // 1 gwei x 600k = 6e14 wei = $2.40
		t.Fatalf("capped: tip %d cost %d ok %v", tip, cost, ok)
	}
	// NET $5 -> 50 cents = 1.25e14 wei / 600k = 208,333,333 wei (0.208 gwei), under the cap
	tip, cost, ok = r.Tip(500, 600_000, 4_000)
	if !ok || tip != 208_333_333 || cost != 50 {
		t.Fatalf("share: tip %d cost %d", tip, cost)
	}
	// NET 1 cent -> share 0.1 cent -> below the floor -> floor 0.002 gwei x 600k = 1.2e12 wei = 0.48 cent -> 1 cent (ceil) >= NET
	if _, _, ok = r.Tip(1, 600_000, 4_000); ok {
		t.Fatal("a plan that cannot pay the floor must be skipped")
	}
	// NET 2 cents: floor costs 1 cent < 2 -> ok
	if tip, cost, ok = r.Tip(2, 600_000, 4_000); !ok || tip != 2_000_000 || cost != 1 {
		t.Fatalf("floor: tip %d cost %d ok %v", tip, cost, ok)
	}
	// half the gas -> double the tip per gas for the same $ (gas efficiency wins the per-gas auction)
	t1, _, _ := r.Tip(500, 600_000, 4_000)
	t2, _, _ := r.Tip(500, 300_000, 4_000)
	if t2 != 2*t1+1 && t2 != 2*t1 {
		t.Fatalf("per gas: %d vs %d", t1, t2)
	}
	for _, c := range []struct {
		net int64
		gas uint64
		usd float64
	}{{0, 600_000, 4_000}, {-5, 600_000, 4_000}, {500, 0, 4_000}, {500, 600_000, 0}} {
		if _, _, ok := r.Tip(c.net, c.gas, c.usd); ok {
			t.Errorf("%+v must be refused", c)
		}
	}
}
