package dexquote

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/dumidu/mev-sim/internal/keccak"
	"github.com/dumidu/mev-sim/internal/liqtx"
)

func TestRouterSelectors(t *testing.T) {
	for sig, sel := range map[string][]byte{"factory()": selFactory, "getPool(address,address,uint24)": selGetPoolV3,
		"getPool(address,address,int24)": selGetPoolCL, "getPool(address,address,bool)": selGetPoolAero} {
		h := keccak.Sum256([]byte(sig))
		if !bytes.Equal(h[:4], sel) {
			t.Errorf("%s: %x want %x", sig, sel, h[:4])
		}
	}
}

// fakeRPC answers Multicall3 aggregate3 eth_calls: factory() -> fac, getPool(a, b, p) -> pools[p] (0 = none).
type fakeRPC struct {
	fac   Addr
	pools map[int64]Addr
	calls int // eth_calls served
}

func u64(b []byte, at int) int { return int(binary.BigEndian.Uint64(b[at+24 : at+32])) }

func (f *fakeRPC) Call(_ context.Context, _ string, params []any, out any) error {
	f.calls++
	req, _ := hex.DecodeString(strings.TrimPrefix(params[0].(map[string]string)["data"], "0x"))
	b := req[4:] // after the aggregate3 selector
	arr := u64(b, 0)
	n := u64(b, arr)
	var answers [][]byte
	for i := 0; i < n; i++ {
		t := arr + 32 + u64(b, arr+32+32*i)
		off := u64(b, t+64)
		l := u64(b, t+off)
		data := b[t+off+32 : t+off+32+l]
		var w [32]byte
		if bytes.Equal(data[:4], selFactory) {
			copy(w[12:], f.fac[:])
		} else {
			p := f.pools[int64(u64(data[4:], 64))]
			copy(w[12:], p[:])
		}
		answers = append(answers, w[:])
	}
	// encode (bool success, bytes data)[] = offset, n, heads, tails
	word := func(v int) []byte { var x [32]byte; binary.BigEndian.PutUint64(x[24:], uint64(v)); return x[:] }
	res := append(word(0x20), word(n)...)
	var tails []byte
	for _, a := range answers {
		res = append(res, word(32*n+len(tails))...)
		tails = append(append(append(append(tails, word(1)...), word(0x40)...), word(len(a))...), a...)
	}
	res = append(res, tails...)
	*(out.(*string)) = "0x" + hex.EncodeToString(res)
	return nil
}

func TestPoolRouter(t *testing.T) {
	c := mustAddr("0xcb585250f852c6c6bf90434ab21a00f02833a4af") // cbXRP
	w := mustAddr("0x4200000000000000000000000000000000000006")
	u := mustAddr("0x833589fcd6edb6e08f4c7c32d4f71b54bda02913")
	p3000, p500 := mustAddr("0x00000000000000000000000000000000000bb800"), mustAddr("0x00000000000000000000000000000000000001f4")
	f := &fakeRPC{fac: mustAddr("0x33128a8fc17869897dce68ed026d694621f6fdfd"), pools: map[int64]Addr{3000: p3000, 500: p500}}
	r := &PoolRouter{RPC: f, Multicall: "0xca11bde05977b3631167028862be2a173976ca11"}
	v3 := &Venue{Name: "univ3", Kind: V3, Quoter: "0x3d4e44eb1374240ce5f1b871ab261cd16335b76a"}
	route := Route{v3, []Hop{{c, w, 3000}, {w, u, 500}}}
	got, err := r.Encode(context.Background(), route)
	if err != nil {
		t.Fatal(err)
	}
	// 2 hops x 41 bytes: pool | flags 0 (CL / V3) | tokenOut
	want := liqtx.AppendHop(liqtx.AppendHop(nil, [20]byte(p3000), 0, [20]byte(w)), [20]byte(p500), 0, [20]byte(u))
	if !bytes.Equal(got, want) || len(got) != 82 {
		t.Fatalf("got %x\nwant %x", got, want)
	}
	if f.calls != 2 { // factory() once + one getPool multicall for both hops
		t.Fatalf("eth_calls %d want 2", f.calls)
	}
	// reversed direction of the same pools: everything from the cache (pools are keyed by the sorted pair)
	if _, err := r.Encode(context.Background(), Route{v3, []Hop{{u, w, 500}, {w, c, 3000}}}); err != nil || f.calls != 2 {
		t.Fatalf("cache: err %v calls %d", err, f.calls)
	}
	// a quote from a key with no pool must be refused, not sent with a zero address
	if _, err := r.Encode(context.Background(), Route{v3, []Hop{{c, u, 100}}}); err == nil || !strings.Contains(err.Error(), "no pool") {
		t.Fatalf("missing pool: %v", err)
	}
}

func TestEncodeHopsAeroFlag(t *testing.T) {
	c := mustAddr("0xcb585250f852c6c6bf90434ab21a00f02833a4af")
	u := mustAddr("0x833589fcd6edb6e08f4c7c32d4f71b54bda02913")
	pool := mustAddr("0x00000000000000000000000000000000000000aa")
	got := EncodeHops(Route{&Venue{Kind: Solidly}, []Hop{{c, u, 1}}}, []Addr{pool})
	if len(got) != 41 || got[20] != liqtx.FlagAeroV2 || !bytes.Equal(got[:20], pool[:]) || !bytes.Equal(got[21:], u[:]) {
		t.Fatalf("%x", got)
	}
}

func TestGetPoolCallSortsTokens(t *testing.T) {
	a, b := mustAddr("0x00000000000000000000000000000000000000b1"), mustAddr("0x00000000000000000000000000000000000000a1")
	x := getPoolCall(V3, Addr{}, Hop{a, b, 500})
	y := getPoolCall(V3, Addr{}, Hop{b, a, 500})
	if !bytes.Equal(x.Data, y.Data) || !bytes.Equal(x.Data[:4], selGetPoolV3) || x.Data[35] != 0xa1 || len(x.Data) != 100 {
		t.Fatalf("%x", x.Data)
	}
}
