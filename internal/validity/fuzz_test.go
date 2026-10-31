package validity

// X13: the exact edge every waiting tx relies on: at the trigger answer X the position IS liquidatable and at
// X+1 (base feed) it is NOT - for any position, not only the hand-made one. Longer run:
//   go test -run '^$' -fuzz FuzzTriggerEdge -fuzztime 60s ./internal/validity

import (
	"testing"

	"github.com/dumidu/mev-sim/internal/oracle"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/holiman/uint256"
)

func FuzzTriggerEdge(f *testing.F) {
	f.Add(uint64(1e18), uint64(3e15), uint64(3500e8), uint8(3))
	f.Add(uint64(5e17), uint64(9e14), uint64(2200e8), uint8(0))
	f.Add(uint64(1e9), uint64(1), uint64(1e8), uint8(6))
	f.Fuzz(func(t *testing.T, coll, shares, answer uint64, lltvIdx uint8) {
		lltvs := []string{"385000000000000000", "625000000000000000", "770000000000000000", "860000000000000000",
			"915000000000000000", "945000000000000000", "965000000000000000"}
		if coll == 0 || shares == 0 || answer == 0 {
			return
		}
		o, p, m := testPosition()
		m.Params.LLTV = *dec(lltvs[int(lltvIdx)%len(lltvs)])
		p.Collateral, p.BorrowShares = *uint256.NewInt(coll), *uint256.NewInt(shares)
		o.Feeds[0] = &oracle.Feed{Answer: *uint256.NewInt(answer)}
		tr, err := FindTrigger(o, 0, p, m)
		if err != nil || tr.AlreadyIn {
			return
		}
		health := func(a *uint256.Int) bool {
			px, ok := PriceAt(o, 0, a)
			if !ok {
				t.Fatalf("no price at %s", a.Dec())
			}
			h, err := morpho.CheckHealth(p, m, &px)
			if err != nil {
				t.Fatalf("health: %v", err)
			}
			return h.Healthy
		}
		if health(&tr.Answer) {
			t.Fatalf("at the trigger X = %s the position must be liquidatable (coll %d, shares %d)", tr.Answer.Dec(), coll, shares)
		}
		up := new(uint256.Int).AddUint64(&tr.Answer, 1)
		if !health(up) {
			t.Fatalf("at X+1 = %s it must be healthy: X is not the edge (coll %d, shares %d)", up.Dec(), coll, shares)
		}
		if !tr.Answer.Lt(uint256.NewInt(answer)) {
			t.Fatalf("not AlreadyIn but X %s >= the current answer %d", tr.Answer.Dec(), answer)
		}
	})
}
