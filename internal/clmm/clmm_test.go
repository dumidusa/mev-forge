package clmm

import (
	"errors"
	"math/big"
	"testing"

	"github.com/holiman/uint256"
)

func dec(t *testing.T, s string) *uint256.Int {
	t.Helper()
	v, err := uint256.FromDecimal(s)
	if err != nil {
		t.Fatal(s, err)
	}
	return v
}

// Known vectors of v3-core test/TickMath.spec.ts (min/max tick and their neighbours) and tick 0 = 2^96.
// The same numbers come out of the independent Python port in the X5 notes (scratch ref.py: R(-887271), R(887271)).
func TestSqrtRatioAtTickVectors(t *testing.T) {
	for _, c := range []struct {
		tick int
		want string
	}{
		{MinTick, "4295128739"},
		{MinTick + 1, "4295343490"},
		{0, "79228162514264337593543950336"},
		{MaxTick - 1, "1461373636630004318706518188784493106690254656249"},
		{MaxTick, "1461446703485210103287273052203988822378723970342"},
	} {
		got, err := SqrtRatioAtTick(c.tick)
		if err != nil || got.Dec() != c.want {
			t.Fatalf("tick %d: %v %v, want %s", c.tick, got, err, c.want)
		}
	}
	for _, bad := range []int{MinTick - 1, MaxTick + 1} {
		if _, err := SqrtRatioAtTick(bad); !errors.Is(err, ErrBadInput) {
			t.Fatalf("tick %d must be refused", bad)
		}
	}
}

// Every one of the 20 magic constants is used by some tick below; a wrong constant moves the price by a factor
// 1.0001^(2^k / 2), far outside the tolerance (2 wei + 1e-15 relative: the constants' own truncation).
func TestSqrtRatioAtTickMatchesTheRealSqrt(t *testing.T) {
	q96 := new(big.Float).SetPrec(600).SetMantExp(big.NewFloat(1), 96)
	base := new(big.Float).SetPrec(600)
	base.SetString("1.0001")
	pow := func(n int) *big.Float { // 1.0001^n, square-and-multiply at 600 bits
		r := new(big.Float).SetPrec(600).SetInt64(1)
		b := new(big.Float).SetPrec(600).Set(base)
		neg := n < 0
		if neg {
			n = -n
		}
		for ; n > 0; n >>= 1 {
			if n&1 == 1 {
				r.Mul(r, b)
			}
			b.Mul(b, b)
		}
		if neg {
			r.Quo(new(big.Float).SetPrec(600).SetInt64(1), r)
		}
		return r
	}
	ticks := []int{1, 2, 3, 4, 7, 8, 16, 32, 64, 128, 256, 512, 1024, 2048, 4096, 8192, 16384, 32768, 65536, 131072,
		262144, 524288, 524287, 887272, 50, 60, 200, 2000, 194_000, 376_543}
	for _, a := range ticks {
		for _, tick := range []int{a, -a} {
			if tick < MinTick || tick > MaxTick {
				continue
			}
			got, _ := SqrtRatioAtTick(tick)
			want := new(big.Float).SetPrec(600).Sqrt(pow(tick))
			want.Mul(want, q96)
			g := new(big.Float).SetPrec(600).SetInt(got.ToBig())
			diff := new(big.Float).Sub(g, want)
			diff.Abs(diff)
			tol := new(big.Float).Mul(want, big.NewFloat(1e-15))
			tol.Add(tol, big.NewFloat(2))
			if diff.Cmp(tol) > 0 {
				t.Fatalf("tick %d: %s vs real %s", tick, got.Dec(), want.Text('f', 2))
			}
		}
	}
}

func TestTickAtSqrtRatio(t *testing.T) {
	for _, tick := range []int{MinTick, MinTick + 1, -194_000, -61, -60, -1, 0, 1, 37, 60, 200_001, MaxTick - 1} {
		r, _ := SqrtRatioAtTick(tick)
		if got, _ := TickAtSqrtRatio(r); got != tick {
			t.Fatalf("exact ratio of tick %d -> %d", tick, got)
		}
		if tick > MinTick {
			below := new(uint256.Int).SubUint64(r, 1)
			if got, _ := TickAtSqrtRatio(below); got != tick-1 {
				t.Fatalf("1 wei below tick %d -> %d, want %d", tick, got, tick-1)
			}
		}
	}
	if got, _ := TickAtSqrtRatio(new(uint256.Int).SubUint64(MaxSqrtRatio, 1)); got != MaxTick-1 {
		t.Fatalf("max ratio - 1 -> %d", got)
	}
	for _, bad := range []*uint256.Int{new(uint256.Int).SubUint64(MinSqrtRatio, 1), MaxSqrtRatio} {
		if _, err := TickAtSqrtRatio(bad); !errors.Is(err, ErrBadInput) {
			t.Fatalf("%s must be refused (getTickAtSqrtRatio 'R')", bad.Dec())
		}
	}
}

// v3-core test/SqrtPriceMath.spec.ts "returns 0.1 amount1 for price of 1 to 1.21": L = 1e18, a = 2^96,
// b = encodePriceSqrt(121, 100) = floor(sqrt(1.21 * 2^192)) = 87150978765690771352898345369.
// amount0 = L * 2^96 * (b - a) / b / a = 1e18 * (1 - 1/1.1) = 90909090909090909.09 -> up ...910, down ...909
// amount1 = L * (b - a) / 2^96 = 1e18 * 0.1 = 1e17 (b is floored -> exact 1e17 rounded up, 1e17 - 1 down)
func TestAmountDeltas(t *testing.T) {
	a := new(uint256.Int).Set(q96)
	b := dec(t, "87150978765690771352898345369")
	l := dec(t, "1000000000000000000")
	for _, c := range []struct {
		name string
		f    func(a, b, l *uint256.Int, up bool) (*uint256.Int, error)
		up   bool
		want string
	}{
		{"amount0", Amount0Delta, true, "90909090909090910"}, {"amount0", Amount0Delta, false, "90909090909090909"},
		{"amount1", Amount1Delta, true, "100000000000000000"}, {"amount1", Amount1Delta, false, "99999999999999999"},
	} {
		got, err := c.f(b, a, l, c.up) // order of the two prices does not matter
		if err != nil || got.Dec() != c.want {
			t.Fatalf("%s up=%v: %v %v want %s", c.name, c.up, got, err, c.want)
		}
	}
	if _, err := Amount0Delta(uint256.NewInt(0), b, l, true); !errors.Is(err, ErrMath) {
		t.Fatal("a zero price must fail like the pool's require")
	}
}

func signed(v int64) Signed {
	if v < 0 {
		return Signed{Neg: true, Abs: *uint256.NewInt(uint64(-v))}
	}
	return Signed{Abs: *uint256.NewInt(uint64(v))}
}

// two positions around price 1 (spacing 60, fee 0.3 %): [-600, 600] x 2e18 and [-60, 60] x 1e18 -> active 3e18
func poolAtOne() *Snapshot {
	s := &Snapshot{Tick: 0, FeePips: 3000, TickSpacing: 60, WordLo: -1, WordHi: 0, Net: map[int]Signed{
		-600: signed(2e18), 600: signed(-2e18), -60: signed(1e18), 60: signed(-1e18)}}
	s.SqrtPriceX96.Set(q96)
	s.Liquidity.SetUint64(3e18)
	return s
}

// Hand numbers from the independent Python port (X5 scratch ref.py swap(), big ints, same rounding rules).
func TestSwapAcrossTicks(t *testing.T) {
	for _, c := range []struct {
		amt              uint64
		zeroForOne       bool
		out, sqrt, liq   string
		tick, crossedTks int
	}{
		// inside [-60, 60]: one range, 3e18 liquidity
		{1e15, true, "996668773744192", "79201841102404638452031725127", "3000000000000000000", -7, 0},
		{1e15, false, "996668773744192", "79254492673606578108404204775", "3000000000000000000", 6, 0},
		// crosses -60 / +60: the inner position leaves, 2e18 left
		{2e16, true, "19788796998914763", "78562905736585838128187175699", "2000000000000000000", -169, 1},
		{2e16, false, "19788796998914763", "79899052568564899197290716285", "2000000000000000000", 168, 1},
	} {
		s := poolAtOne()
		q, err := s.ExactIn(uint256.NewInt(c.amt), c.zeroForOne)
		if err != nil {
			t.Fatal(err)
		}
		if q.Out.Dec() != c.out || q.SqrtAfter.Dec() != c.sqrt || q.LiqAfter.Dec() != c.liq || q.TickAfter != c.tick ||
			q.Crossed != c.crossedTks || q.In.Uint64() != c.amt {
			t.Fatalf("%d z=%v: out %s sqrt %s liq %s tick %d crossed %d in %s", c.amt, c.zeroForOne, q.Out.Dec(),
				q.SqrtAfter.Dec(), q.LiqAfter.Dec(), q.TickAfter, q.Crossed, q.In.Dec())
		}
		if s.Liquidity.Uint64() != 3e18 || !s.SqrtPriceX96.Eq(q96) {
			t.Fatal("ExactIn must not change the snapshot")
		}
	}
}

// One range, nothing initialized: the textbook formula. less fee = 1e15 * 0.997 = 997e12;
// next = ceil(L*2^96*2^96 / (L*2^96 + 997e12*2^96)) = 79149250711305166342700278159; out = floor(L*(2^96 - next)/2^96).
// The first step is a zero step (tick 0 = word start of word 0), the pool does the same.
func TestSwapOneRange(t *testing.T) {
	s := &Snapshot{FeePips: 3000, TickSpacing: 60, WordLo: -1, WordHi: 0, Net: map[int]Signed{}}
	s.SqrtPriceX96.Set(q96)
	s.Liquidity.SetUint64(1e18)
	q, err := s.ExactIn(uint256.NewInt(1e15), true)
	if err != nil || q.Out.Dec() != "996006981039903" || q.SqrtAfter.Dec() != "79149250711305166342700278159" || q.TickAfter != -20 {
		t.Fatalf("%+v %v", q, err)
	}
}

// Spacing 1, price inside tick 37 (not on a tick), ticks in 3 bitmap words; positions [-300, 300] x 5e17,
// [-20, 90] x 4e17, [-20, 300] x 1e17 -> active 1e18. Crossing the word boundary (-256 | -257, 255 | 256)
// is where a port that does not stop at every word edge loses a wei.
func asym(lo, hi int) *Snapshot {
	s := &Snapshot{Tick: 37, FeePips: 500, TickSpacing: 1, WordLo: lo, WordHi: hi, Net: map[int]Signed{
		-300: signed(5e17), -20: signed(5e17), 90: signed(-4e17), 300: signed(-6e17)}}
	r, _ := SqrtRatioAtTick(37)
	s.SqrtPriceX96.AddUint64(r, 12345) // 79374862936068961357023610185
	s.Liquidity.SetUint64(1e18)
	return s
}

func TestSwapAcrossBitmapWords(t *testing.T) {
	for _, c := range []struct {
		amt        uint64
		zeroForOne bool
		out, sqrt  string
		tick       int
	}{
		{1e15, true, "1002201259516145", "79295460371808015739190291921", 16},
		{1e15, false, "994816386079640", "79454051484501968562448357363", 56},
		{8e15, true, "7935844419818138", "78343263219560460633658610878", -225},
		{95e14, true, "9397457504506544", "78111661381547123988458352139", -284}, // ends in word -2
		{8e15, false, "7884915514390090", "80290302386010715999999263757", 266},  // ends in word 1
	} {
		q, err := asym(-2, 1).ExactIn(uint256.NewInt(c.amt), c.zeroForOne)
		if err != nil || q.Out.Dec() != c.out || q.SqrtAfter.Dec() != c.sqrt || q.TickAfter != c.tick {
			t.Fatalf("%d z=%v: %+v %v", c.amt, c.zeroForOne, q, err)
		}
	}
}

// Past -300 the pool has no liquidity: the price runs to the next word starts. With only words -2..1 loaded the
// swap must refuse (ErrRange), never guess. With every word loaded it runs to the price limit like the pool:
// a partial fill (In < asked), and the Python port gives the same numbers.
func TestSwapLeavesLoadedWords(t *testing.T) {
	if _, err := asym(-2, 1).ExactIn(uint256.NewInt(2e16), true); !errors.Is(err, ErrRange) {
		t.Fatalf("want ErrRange, got %v", err)
	}
	if _, err := asym(-1, 1).ExactIn(uint256.NewInt(95e14), true); !errors.Is(err, ErrRange) {
		t.Fatalf("word -2 not loaded: want ErrRange, got %v", err)
	}
	q, err := asym(MinTick>>8, MaxTick>>8).ExactIn(uint256.NewInt(2e16), true)
	if err != nil || q.Out.Dec() != "9795005556600611" || q.In.Dec() != "9909528972375901" || q.SqrtAfter.Dec() != "4295128740" ||
		q.TickAfter != MinTick || !q.LiqAfter.IsZero() || q.Crossed != 2 {
		t.Fatalf("%+v %v", q, err)
	}
	q, err = asym(MinTick>>8, MaxTick>>8).ExactIn(uint256.NewInt(2e16), false)
	if err != nil || q.Out.Dec() != "8880061963498632" || q.In.Dec() != "9024240160562074" || q.TickAfter != MaxTick-1 {
		t.Fatalf("%+v %v", q, err)
	}
}

func TestSwapRefusesBadInput(t *testing.T) {
	s := poolAtOne()
	for _, a := range []*uint256.Int{nil, uint256.NewInt(0)} {
		if _, err := s.ExactIn(a, true); !errors.Is(err, ErrBadInput) {
			t.Fatal("zero / nil amount")
		}
	}
	s.FeePips = 1_000_000
	if _, err := s.ExactIn(uint256.NewInt(1), true); !errors.Is(err, ErrBadInput) {
		t.Fatal("fee 100 %")
	}
}

// the bitmap rule (v3-core TickBitmap.nextInitializedTickWithinOneWord), including negative ticks that are not a
// multiple of the spacing (compressed rounds toward minus infinity)
func TestNextInitialized(t *testing.T) {
	s := &Snapshot{TickSpacing: 60, WordLo: -2, WordHi: 1, Net: map[int]Signed{-60: {}, 60: {}, -15360: {}, 15300: {}}}
	for _, c := range []struct {
		tick int
		lte  bool
		next int
		init bool
	}{
		{0, true, 0, false},           // word 0 starts at compressed 0: the word edge, not initialized
		{-1, true, -60, true},         // compressed -1 (not 0)
		{-61, true, -15360, true},     // compressed -2 -> word -1 holds -256 (= -15360)
		{-15361, true, -30720, false}, // word -2 start
		{0, false, 60, true},
		{60, false, 15300, true},     // compressed 255 = last bit of word 0
		{15300, false, 30660, false}, // word 1 end = compressed 511
		{-30, false, 60, true},       // compressed -1 (rounds down), the search starts at compressed 0
	} {
		next, init, err := s.nextInitialized(c.tick, c.lte)
		if err != nil || next != c.next || init != c.init {
			t.Fatalf("tick %d lte=%v: %d %v %v, want %d %v", c.tick, c.lte, next, init, err, c.next, c.init)
		}
	}
	if _, _, err := s.nextInitialized(-30721, true); !errors.Is(err, ErrRange) {
		t.Fatal("word -3 is not loaded")
	}
}
