package clmm

import (
	"errors"
	"testing"

	"github.com/holiman/uint256"
)

// Two identical pools: the greedy split alternates chunks -> exactly half each, and the output is exactly
// 2 x ExactIn(half) (computed again here, not taken from the split) - more than one pool alone.
func TestBestSplitIdenticalPools(t *testing.T) {
	legs := []Leg{{poolAtOne(), true}, {poolAtOne(), true}}
	amt := uint256.NewInt(2e16)
	s, err := BestSplit(legs, amt, 64)
	if err != nil {
		t.Fatal(err)
	}
	half, _ := poolAtOne().ExactIn(uint256.NewInt(1e16), true)
	want := new(uint256.Int).Add(half.Out, half.Out)
	if s.In[0].Uint64() != 1e16 || s.In[1].Uint64() != 1e16 || !s.Out.Eq(want) {
		t.Fatalf("split %v %v out %s want %s", s.In[0], s.In[1], s.Out, want)
	}
	_, single := BestSingle(legs, amt)
	if !s.Out.Gt(single) {
		t.Fatalf("split %s must beat one pool %s", s.Out, single)
	}
}

// A deep pool and a shallow one: most goes to the deep pool, the split never loses to the best single pool,
// and every wei of the input is sold.
func TestBestSplitUneven(t *testing.T) {
	deep, shallow := poolAtOne(), poolAtOne()
	deep.Liquidity.SetUint64(9e18)
	for k, v := range deep.Net {
		v.Abs.Mul(&v.Abs, uint256.NewInt(3))
		deep.Net[k] = v
	}
	legs := []Leg{{shallow, false}, {deep, false}}
	for _, a := range []uint64{1e14, 1e16, 5e16} {
		amt := uint256.NewInt(a)
		s, err := BestSplit(legs, amt, 64)
		if err != nil {
			t.Fatal(err)
		}
		if new(uint256.Int).Add(s.In[0], s.In[1]).Uint64() != a || !s.In[1].Gt(s.In[0]) {
			t.Fatalf("%d: in %v %v", a, s.In[0], s.In[1])
		}
		if _, single := BestSingle(legs, amt); s.Out.Lt(single) {
			t.Fatalf("%d: split %s < single %s", a, s.Out, single)
		}
	}
}

// A pool that cannot take the swap (it leaves the loaded words) is skipped; none at all -> ErrNoLeg.
func TestBestSplitSkipsRefusingPools(t *testing.T) {
	bad := asym(-1, 1) // 9.5e15 zeroForOne needs word -2
	legs := []Leg{{bad, true}, {poolAtOne(), true}}
	s, err := BestSplit(legs, uint256.NewInt(95e14), 32)
	if err != nil || s.Out.IsZero() {
		t.Fatal(err)
	}
	if _, err := BestSplit([]Leg{{asym(-1, 1), true}}, uint256.NewInt(2e16), 8); !errors.Is(err, ErrNoLeg) {
		t.Fatalf("want ErrNoLeg, got %v", err)
	}
	if i, o := BestSingle([]Leg{{asym(-1, 1), true}}, uint256.NewInt(2e16)); i != -1 || o != nil {
		t.Fatal("no single pool either")
	}
}
