package bid

import (
	"math"
	"testing"
)

// X13: for ANY inputs the tip stays in [floor, cap], an accepted tip costs less than the NET it comes from,
// and more NET never lowers the tip (monotone).
func FuzzTip(f *testing.F) {
	f.Add(int64(10_000), uint64(600_000), 2300.0, uint64(300), uint64(20_000_000), uint64(6_000_000_000))
	f.Add(int64(1), uint64(1), 1e-9, uint64(5000), uint64(0), uint64(1))
	f.Fuzz(func(t *testing.T, net int64, gas uint64, usd float64, share, floor, cap uint64) {
		if cap == 0 || floor > cap || share > 10_000 {
			return // the config check refuses these (strategy.ModuleConfig.Validate)
		}
		r := Rule{ShareBps: share, FloorWei: floor, CapWei: cap}
		tip, cost, ok := r.Tip(net, gas, usd)
		if !ok {
			return
		}
		if tip < floor || tip > cap {
			t.Fatalf("tip %d outside [%d, %d]", tip, floor, cap)
		}
		if cost >= net || cost < 0 {
			t.Fatalf("cost %d must be below the NET %d", cost, net)
		}
		if net < math.MaxInt64/2 {
			if tip2, _, ok2 := r.Tip(net*2, gas, usd); ok2 && tip2 < tip {
				t.Fatalf("more NET gave a lower tip: %d -> %d", tip, tip2)
			}
		}
	})
}
