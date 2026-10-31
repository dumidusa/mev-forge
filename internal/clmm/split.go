package clmm

// X10 = D9: split one sale across several pools of the same pair. Greedy water-filling: the amount is cut into
// n chunks, each chunk goes to the pool whose output grows most for it (pools are concave: the price worsens with
// size, so greedy on equal chunks is within one chunk of the optimum). The returned outputs are EXACT
// (ExactIn of each pool's total), not a sum of chunk estimates.

import (
	"errors"

	"github.com/holiman/uint256"
)

// Leg is one pool of a split, with its swap direction.
type Leg struct {
	Pool       *Snapshot
	ZeroForOne bool
}

// Split is the result: In[i] sold on leg i, Out = exact total.
type Split struct {
	In  []*uint256.Int
	Out *uint256.Int
}

var ErrNoLeg = errors.New("clmm: no pool can take the swap")

func legOut(l Leg, in *uint256.Int) *uint256.Int { // nil = the pool refuses (outside loaded ticks / partial fill)
	if in.IsZero() {
		return new(uint256.Int)
	}
	q, err := l.Pool.ExactIn(in, l.ZeroForOne)
	if err != nil || !q.In.Eq(in) {
		return nil
	}
	return q.Out
}

// BestSplit sells amount over legs in n chunks (n <= 0 = 64).
func BestSplit(legs []Leg, amount *uint256.Int, n int) (Split, error) {
	if n <= 0 {
		n = 64
	}
	in := make([]*uint256.Int, len(legs))
	out := make([]*uint256.Int, len(legs))
	for i := range legs {
		in[i], out[i] = new(uint256.Int), new(uint256.Int)
	}
	chunk := new(uint256.Int).Div(amount, uint256.NewInt(uint64(n)))
	left := new(uint256.Int).Set(amount)
	for left.Sign() > 0 {
		c := chunk
		if c.IsZero() || c.Gt(left) || n == 1 {
			c = left
		}
		n--
		best, bestGain := -1, (*uint256.Int)(nil)
		var bestOut *uint256.Int
		for i, l := range legs {
			o := legOut(l, new(uint256.Int).Add(in[i], c))
			if o == nil || o.Lt(out[i]) {
				continue
			}
			g := new(uint256.Int).Sub(o, out[i])
			if bestGain == nil || g.Gt(bestGain) {
				best, bestGain, bestOut = i, g, o
			}
		}
		if best < 0 {
			return Split{}, ErrNoLeg
		}
		in[best].Add(in[best], c)
		out[best] = bestOut
		left.Sub(left, c)
	}
	total := new(uint256.Int)
	for i, l := range legs { // exact final outputs
		o := legOut(l, in[i])
		if o == nil {
			return Split{}, ErrNoLeg
		}
		total.Add(total, o)
	}
	return Split{In: in, Out: total}, nil
}

// BestSingle is the best one-pool sale (index, output); -1 if none can take it.
func BestSingle(legs []Leg, amount *uint256.Int) (int, *uint256.Int) {
	best, bo := -1, (*uint256.Int)(nil)
	for i, l := range legs {
		if o := legOut(l, amount); o != nil && (bo == nil || o.Gt(bo)) {
			best, bo = i, o
		}
	}
	return best, bo
}
