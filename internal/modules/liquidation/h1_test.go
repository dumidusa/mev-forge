package liquidation

import (
	"context"
	"testing"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/liq"
	"github.com/dumidu/mev-sim/internal/liqtx"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/dumidu/mev-sim/internal/strategy"
)

// H1 (wave night 2026-11-09, block 54,922,939, OBSERVED): one scan found 135 NEW unhealthy cbXRP/USDC
// positions. Detect kept the first 32 (liqtx.MaxBatch) and dropped the other 103 with the comment "found again
// next block" - but the scanner hands over a position only ONCE, when it becomes unhealthy. Those positions
// never got a plan: 116 real liquidations ($12.9k GROSS, all bots) were "SEEN, no-plan".
// 70 borrowers of one market = 3 candidates (32 + 32 + 6), every borrower in exactly one, unique keys.
func TestDetectKeepsEveryHitAboveTheBatchSize(t *testing.T) {
	h := hit(t)
	b := &Batch{Block: chain.Header{Number: 100, Hash: "0xb", Timestamp: 1_000}}
	for i := 0; i < 70; i++ {
		x := h
		x.Key.User = morpho.Addr{0xee, byte(i)}
		b.Hits = append(b.Hits, x)
	}
	m := New(Config{MinGrossUSD: 1}, env{}, quoter{}, gas{}, nil)
	opps := m.Detect(context.Background(), strategy.Event{Chain: "base", Payload: b})
	seen := map[morpho.Addr]int{}
	keys := map[string]bool{}
	var sizes []int
	for _, o := range opps {
		c := o.Payload.(*cand)
		if len(c.hits) > liqtx.MaxBatch {
			t.Fatalf("a candidate with %d borrowers: the contract takes at most %d", len(c.hits), liqtx.MaxBatch)
		}
		if keys[o.Key] {
			t.Fatalf("two candidates share the key %s: the Runner would drop the second", o.Key)
		}
		keys[o.Key] = true
		if len(o.Groups) != len(c.hits) {
			t.Fatalf("groups %d for %d borrowers", len(o.Groups), len(c.hits))
		}
		sizes = append(sizes, len(c.hits))
		for i := range c.hits {
			seen[c.hits[i].Key.User]++
		}
	}
	if len(seen) != 70 {
		t.Fatalf("%d of 70 borrowers got a candidate (sizes %v)", len(seen), sizes)
	}
	for u, n := range seen {
		if n != 1 {
			t.Fatalf("borrower %x is in %d candidates", u, n)
		}
	}
	if len(sizes) != 3 || sizes[0] != 32 || sizes[1] != 32 || sizes[2] != 6 {
		t.Fatalf("candidate sizes %v, want [32 32 6]", sizes)
	}
	var _ liq.MorphoHit = h
}
