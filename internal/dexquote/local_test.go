package dexquote

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/clmm"
	"github.com/dumidu/mev-sim/internal/keccak"
	"github.com/holiman/uint256"
)

func sel(sig string) []byte { h := keccak.Sum256([]byte(sig)); return h[:4] }

func w256(v *uint256.Int) []byte { b := v.Bytes32(); return b[:] }

func wInt(v int64) []byte {
	var b [32]byte
	if v < 0 {
		for i := range b {
			b[i] = 0xff
		}
	}
	binary.BigEndian.PutUint64(b[24:], uint64(v))
	return b[:]
}

// bookRPC: a factory, pools (same state each: spacing 60, price 1 = tick 0, one position [-600, 600] x 1e18)
// and a quoter that always answers 777 (so a quote that went to RPC is easy to see).
type bookRPC struct {
	fac   Addr
	pools map[int64]Addr // fee param -> pool
	calls int
}

func (f *bookRPC) Call(_ context.Context, _ string, params []any, out any) error {
	f.calls++
	req, _ := hex.DecodeString(strings.TrimPrefix(params[0].(map[string]string)["data"], "0x"))
	b := req[4:]
	arr := u64(b, 0)
	n := u64(b, arr)
	q96 := new(uint256.Int).Lsh(uint256.NewInt(1), 96)
	var answers [][]byte
	for i := 0; i < n; i++ {
		t := arr + 32 + u64(b, arr+32+32*i)
		off := u64(b, t+64)
		l := u64(b, t+off)
		data := b[t+off+32 : t+off+32+l]
		s4, arg := data[:4], data[4:]
		var a []byte
		switch {
		case bytes.Equal(s4, selFactory):
			a = wAddr(f.fac)
		case bytes.Equal(s4, selGetPoolV3):
			a = wAddr(f.pools[int64(u64(arg, 64))])
		case bytes.Equal(s4, sel("slot0()")):
			a = append(append(w256(q96), wInt(0)...), make([]byte, 5*32)...)
		case bytes.Equal(s4, sel("liquidity()")):
			a = wInt(1e18)
		case bytes.Equal(s4, sel("fee()")):
			a = wInt(3000)
		case bytes.Equal(s4, sel("tickSpacing()")):
			a = wInt(60)
		case bytes.Equal(s4, sel("tickBitmap(int16)")):
			a = make([]byte, 32)
			switch int64(binary.BigEndian.Uint64(arg[24:32])) {
			case -1: // compressed -10 = word -1 bit 246
				a[31-246/8] |= 1 << (246 % 8)
			case 0: // compressed 10 = word 0 bit 10
				a[31-10/8] |= 1 << (10 % 8)
			}
		case bytes.Equal(s4, sel("ticks(int24)")):
			net := int64(1e18)
			if int64(binary.BigEndian.Uint64(arg[24:32])) == 600 {
				net = -1e18
			}
			a = append(append(wInt(1e18), wInt(net)...), make([]byte, 6*32)...)
		case bytes.Equal(s4, sel("metadata()")): // a V2 pool: (dec0 1e18, dec1 1e6, r0 1,000e18, r1 2,000,000e6, volatile, t0, t1)
			a = append(append(w256(uint256.NewInt(1e18)), wInt(1e6)...), w256(new(uint256.Int).Mul(uint256.NewInt(1000), uint256.NewInt(1e18)))...)
			a = append(append(append(a, wInt(2_000_000_000_000)...), wInt(0)...), make([]byte, 64)...)
		case bytes.Equal(s4, sel("getFee(address,bool)")):
			a = wInt(30)
		case bytes.Equal(s4, selV3Single), bytes.Equal(s4, selPath):
			a = append(wInt(777), make([]byte, 96)...)
		default:
			a = make([]byte, 32)
		}
		answers = append(answers, a)
	}
	word := func(v int) []byte { var x [32]byte; binary.BigEndian.PutUint64(x[24:], uint64(v)); return x[:] }
	res := append(word(0x20), word(n)...)
	var tails []byte
	for _, a := range answers {
		res = append(res, word(32*n+len(tails))...)
		tails = append(append(append(append(tails, word(1)...), word(0x40)...), word(len(a))...), a...)
	}
	*(out.(*string)) = "0x" + hex.EncodeToString(append(res, tails...))
	return nil
}

func handPool() *clmm.Snapshot { // the same pool, built by hand
	s := &clmm.Snapshot{FeePips: 3000, TickSpacing: 60, WordLo: -3, WordHi: 3,
		Net: map[int]clmm.Signed{-600: {Abs: *uint256.NewInt(1e18)}, 600: {Neg: true, Abs: *uint256.NewInt(1e18)}}}
	s.SqrtPriceX96.Lsh(uint256.NewInt(1), 96)
	s.Liquidity.SetUint64(1e18)
	return s
}

func TestBookQuoterLocalFirst(t *testing.T) {
	ctx := context.Background()
	c := mustAddr("0xcb585250f852c6c6bf90434ab21a00f02833a4af") // cbXRP
	w := mustAddr("0x4200000000000000000000000000000000000006")
	u := mustAddr("0x833589fcd6edb6e08f4c7c32d4f71b54bda02913")
	f := &bookRPC{fac: mustAddr("0x33128a8fc17869897dce68ed026d694621f6fdfd"),
		pools: map[int64]Addr{3000: mustAddr("0x00000000000000000000000000000000000bb800"), 500: mustAddr("0x00000000000000000000000000000000000001f4")}}
	mc := "0xca11bde05977b3631167028862be2a173976ca11"
	book := &clmm.Book{RPC: f, Multicall: mc, Span: 3}
	book.Start(chain.Header{Number: 5, Hash: "0xh5"})
	pr := &PoolRouter{RPC: f, Multicall: mc}
	bq := &BookQuoter{Book: book, Pools: pr, Async: func(g func()) { g() }}
	v3 := &Venue{Name: "univ3", Kind: V3, Quoter: "0x3d4e44eb1374240ce5f1b871ab261cd16335b76a"}
	x := &Quoter{RPC: f, Multicall: mc, Local: bq}
	direct := Route{v3, []Hop{{c, w, 3000}}}
	twoHop := Route{v3, []Hop{{c, w, 3000}, {w, u, 500}}}
	amts := []*uint256.Int{uint256.NewInt(1e15), uint256.NewInt(1e16)} // ~0.2 % and ~2 % price moves: inside [-600, 600]

	// 1st time: the first amount finds no pools -> quoter contract (777) for both routes; the pools are looked up
	// and loaded (inline here, a goroutine in the bot), so the second amount is already local
	best, err := x.BestOut(ctx, []Route{direct, twoHop}, amts, "0xh5")
	if err != nil || best[0].Out.Uint64() != 777 || bq.NoPool.Load() != 2 || bq.Local.Load() != 2 ||
		!book.Has(f.pools[3000].String()) || !book.Has(f.pools[500].String()) {
		t.Fatalf("first: %+v %v noPool %d local %d", best, err, bq.NoPool.Load(), bq.Local.Load())
	}
	// 2nd time: local, no RPC. cbXRP > WETH as addresses -> cbXRP is token1: c -> w is oneForZero; w -> u zeroForOne
	calls := f.calls
	best, err = x.BestOut(ctx, []Route{direct, twoHop}, amts, "0xh5")
	if err != nil || f.calls != calls || bq.Local.Load() != 6 {
		t.Fatalf("second: %v calls %d -> %d local %d", err, calls, f.calls, bq.Local.Load())
	}
	h := handPool()
	for i, a := range amts {
		q1, _ := h.ExactIn(a, false)
		q2, _ := h.ExactIn(q1.Out, true)
		want := q1.Out
		if q2.Out.Gt(want) {
			want = q2.Out
		}
		if !best[i].Out.Eq(want) {
			t.Fatalf("amount %s: best %s, hand direct %s two-hop %s", a, best[i].Out, q1.Out, q2.Out)
		}
	}
	// a block the book has not applied -> RPC (never a quote from the wrong block)
	if best, _ = x.BestOut(ctx, []Route{direct}, amts[:1], "0xh9"); best[0].Out.Uint64() != 777 || bq.Stale.Load() != 1 {
		t.Fatalf("unknown block: %+v stale %d", best, bq.Stale.Load())
	}
	// route discovery never uses the book (it would load every candidate pool)
	local := bq.Local.Load()
	if _, _, err := x.run(ctx, []q{{direct, amts[0]}}, "0xh5", false); err != nil || bq.Local.Load() != local {
		t.Fatal("discovery must stay on the quoter contracts")
	}
	// 5e16 pushes the price past the only position: the book refuses (ErrRange), the quoter contract answers
	if _, ok := bq.QuoteRoute(ctx, direct, uint256.NewInt(5e16), "0xh5"); ok {
		t.Fatal("a swap leaving the loaded ticks must go to RPC")
	}
	// Aerodrome V2 (Solidly): its pool is not in the book yet -> RPC this time (the book loads it)
	aero := Route{&Venue{Name: "aero-v2", Kind: Solidly, Quoter: "0xcf77a3ba9a5ca399b7c97c74d54e5b1beb874e43"}, []Hop{{c, w, 0}}}
	if _, ok := bq.QuoteRoute(ctx, aero, amts[0], "0xh5"); ok {
		t.Fatal("an unloaded V2 pool must go to RPC")
	}
	// every RPC miss has its reason (the report line splits "to RPC" by these)
	// (the Aerodrome V2 route is quoted by the book too now: in this fake its pool is not loaded -> noPool)
	if bq.NotCL.Load() != 0 || bq.Range.Load() != 1 || bq.Stale.Load() != 1 || bq.NoPool.Load() != 3 {
		t.Fatalf("reasons: notCL %d range %d stale %d noPool %d", bq.NotCL.Load(), bq.Range.Load(), bq.Stale.Load(), bq.NoPool.Load())
	}
	if sum := bq.NotCL.Load() + bq.Range.Load() + bq.Wait.Load() + bq.NoPool.Load() + bq.Stale.Load() + bq.Moved.Load(); sum != bq.Miss.Load() {
		t.Fatalf("reasons %d must add up to the misses %d", sum, bq.Miss.Load())
	}
}

// The V2 path end to end: a cached Aerodrome V2 route, its pool in the book (loaded from metadata + getFee), the
// quote = clmm.V2Pool.AmountOut by hand: 1 WETH in, 30 bps fee -> 0.997e18 x 2e12 / (1000e18 + 0.997e18) = 1,992,013,962.
func TestBookQuoterV2(t *testing.T) {
	ctx := context.Background()
	w := mustAddr("0x4200000000000000000000000000000000000006")
	u := mustAddr("0x833589fcd6edb6e08f4c7c32d4f71b54bda02913")
	pool := mustAddr("0x00000000000000000000000000000000000000d2")
	f := &bookRPC{fac: mustAddr("0x420dd381b31aef6683db6b902084cb0ffece40da")}
	mc := "0xca11bde05977b3631167028862be2a173976ca11"
	book := &clmm.Book{RPC: f, Multicall: mc}
	book.Start(chain.Header{Number: 5, Hash: "0xh5"})
	aero := &Venue{Name: "aero-v2", Kind: Solidly, Quoter: "0xcf77a3ba9a5ca399b7c97c74d54e5b1beb874e43"}
	pr := &PoolRouter{RPC: f, Multicall: mc}
	a, b := sorted(w, u)
	pr.pools = map[poolKey]Addr{{aero.Name, a, b, 0}: pool}
	if err := book.AddV2(ctx, pool.String()); err != nil {
		t.Fatal(err)
	}
	bq := &BookQuoter{Book: book, Pools: pr, Async: func(g func()) { g() }}
	r := Route{aero, []Hop{{w, u, 0}}} // WETH (token0: 0x42.. < 0x83..) -> USDC
	out, ok := bq.QuoteRoute(ctx, r, uint256.NewInt(1e18), "0xh5")
	if !ok || out.Uint64() != 1_992_013_962 || bq.Local.Load() != 1 {
		t.Fatalf("v2 quote %v %v (local %d, notCL %d, wait %d)", out, ok, bq.Local.Load(), bq.NotCL.Load(), bq.Wait.Load())
	}
}
