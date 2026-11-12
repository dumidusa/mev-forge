package dexquote

import (
	"encoding/hex"
	"testing"

	"github.com/holiman/uint256"
)

func mustAddr(s string) Addr {
	a, err := ParseAddr(s)
	if err != nil {
		panic(err)
	}
	return a
}

// Expected calldata = tools/liq_net_stage2.py encode() for the same route and
// amount (R1 used these bytes on chain for study 07).
func TestCalldataMatchesR1(t *testing.T) {
	cfg := map[string]string{
		"univ3_quoter_v2": "0x3d4e44eb1374240ce5f1b871ab261cd16335b76a", "slipstream_quoter": "0x254cf9e1e6e233aa1ac962cb9b05b2cfeaae15b0",
		"slipstream_caps_quoter": "0x3d4c22254f86f64b7ec90ab8f7aec1fbfd271c6c", "slipstream_g3_quoter": "0x514c8b5f54112481e28028f1166bd78501089259",
		"aerodrome_router": "0xcf77a3ba9a5ca399b7c97c74d54e5b1beb874e43", "aerodrome_pool_factory": "0x420dd381b31aef6683db6b902084cb0ffece40da",
	}
	vs, err := BaseVenues(func(n string) string { return cfg[n] })
	if err != nil {
		t.Fatal(err)
	}
	v := map[string]*Venue{}
	for i := range vs {
		v[vs[i].Name] = &vs[i]
	}
	c := mustAddr("0xcb585250f852c6c6bf90434ab21a00f02833a4af")
	u := mustAddr("0x833589fcd6edb6e08f4c7c32d4f71b54bda02913")
	w := mustAddr("0x4200000000000000000000000000000000000006")
	amt := uint256.NewInt(123456789012345678)
	cases := []struct {
		r    Route
		want string
	}{
		{Route{v["univ3"], []Hop{{c, u, 3000}}}, "c6a5026a000000000000000000000000cb585250f852c6c6bf90434ab21a00f02833a4af000000000000000000000000833589fcd6edb6e08f4c7c32d4f71b54bda0291300000000000000000000000000000000000000000000000001b69b4ba630f34e0000000000000000000000000000000000000000000000000000000000000bb80000000000000000000000000000000000000000000000000000000000000000"},
		{Route{v["slip"], []Hop{{c, u, 100}}}, "9e7defe6000000000000000000000000cb585250f852c6c6bf90434ab21a00f02833a4af000000000000000000000000833589fcd6edb6e08f4c7c32d4f71b54bda0291300000000000000000000000000000000000000000000000001b69b4ba630f34e00000000000000000000000000000000000000000000000000000000000000640000000000000000000000000000000000000000000000000000000000000000"},
		{Route{v["aero-v2"], []Hop{{c, u, 0}}}, "5509a1ac00000000000000000000000000000000000000000000000001b69b4ba630f34e00000000000000000000000000000000000000000000000000000000000000400000000000000000000000000000000000000000000000000000000000000001000000000000000000000000cb585250f852c6c6bf90434ab21a00f02833a4af000000000000000000000000833589fcd6edb6e08f4c7c32d4f71b54bda029130000000000000000000000000000000000000000000000000000000000000000000000000000000000000000420dd381b31aef6683db6b902084cb0ffece40da"},
		{Route{v["univ3"], []Hop{{c, w, 3000}, {w, u, 500}}}, "cdca1753000000000000000000000000000000000000000000000000000000000000004000000000000000000000000000000000000000000000000001b69b4ba630f34e0000000000000000000000000000000000000000000000000000000000000042cb585250f852c6c6bf90434ab21a00f02833a4af000bb842000000000000000000000000000000000000060001f4833589fcd6edb6e08f4c7c32d4f71b54bda02913000000000000000000000000000000000000000000000000000000000000"},
		{Route{v["slip-g3"], []Hop{{c, w, 200}, {w, u, 100}}}, "cdca1753000000000000000000000000000000000000000000000000000000000000004000000000000000000000000000000000000000000000000001b69b4ba630f34e0000000000000000000000000000000000000000000000000000000000000042cb585250f852c6c6bf90434ab21a00f02833a4af0000c84200000000000000000000000000000000000006000064833589fcd6edb6e08f4c7c32d4f71b54bda02913000000000000000000000000000000000000000000000000000000000000"},
		{Route{v["aero-v2"], []Hop{{c, w, 1}, {w, u, 0}}}, "5509a1ac00000000000000000000000000000000000000000000000001b69b4ba630f34e00000000000000000000000000000000000000000000000000000000000000400000000000000000000000000000000000000000000000000000000000000002000000000000000000000000cb585250f852c6c6bf90434ab21a00f02833a4af00000000000000000000000042000000000000000000000000000000000000060000000000000000000000000000000000000000000000000000000000000001000000000000000000000000420dd381b31aef6683db6b902084cb0ffece40da0000000000000000000000004200000000000000000000000000000000000006000000000000000000000000833589fcd6edb6e08f4c7c32d4f71b54bda029130000000000000000000000000000000000000000000000000000000000000000000000000000000000000000420dd381b31aef6683db6b902084cb0ffece40da"},
	}
	for _, cs := range cases {
		if got := hex.EncodeToString(cs.r.Calldata(amt)); got != cs.want {
			t.Errorf("%s:\n got %s\nwant %s", cs.r.Key(), got, cs.want)
		}
	}
}

func TestDecode(t *testing.T) {
	v3 := Route{&Venue{Kind: V3}, []Hop{{}}}
	w := func(n uint64) []byte { x := uint256.NewInt(n).Bytes32(); return x[:] }
	if o, ok := v3.Decode(append(w(777), w(1)...)); !ok || o.Uint64() != 777 {
		t.Error("v3: first word is amountOut")
	}
	sol := Route{&Venue{Kind: Solidly}, []Hop{{}, {}}}
	b := append(append(append(append(w(0x20), w(3)...), w(1000)...), w(500)...), w(250)...)
	if o, ok := sol.Decode(b); !ok || o.Uint64() != 250 {
		t.Error("solidly: last amount is the output")
	}
	if _, ok := v3.Decode(nil); ok {
		t.Error("empty answer")
	}
}

// W6.7: QuoterV2 (Uniswap V3) and Slipstream's QuoterV2 return (amountOut, sqrtPriceX96After, initializedTicksCrossed,
// gasEstimate) for a single hop and (amountOut, uint160[] offset, uint32[] offset, gasEstimate) for a path: the
// gas estimate is head word 3 in both. Aerodrome V2's getAmountsOut has none (0 = unknown).
func TestDecodeGas(t *testing.T) {
	w := func(n uint64) []byte { x := uint256.NewInt(n).Bytes32(); return x[:] }
	single := Route{&Venue{Kind: CL}, []Hop{{}}}
	if g := single.DecodeGas(append(append(append(w(777), w(1<<60)...), w(3)...), w(98_765)...)); g != 98_765 {
		t.Fatalf("single hop gas %d, want 98765", g)
	}
	path := Route{&Venue{Kind: V3}, []Hop{{}, {}}}
	b := append(append(append(append(w(777), w(0x80)...), w(0xe0)...), w(151_000)...), w(2)...) // head + array tails
	b = append(append(append(append(b, w(1)...), w(2)...), w(2)...), w(1)...)
	if g := path.DecodeGas(append(b, w(4)...)); g != 151_000 {
		t.Fatalf("path gas %d, want 151000", g)
	}
	sol := Route{&Venue{Kind: Solidly}, []Hop{{}}}
	if g := sol.DecodeGas(append(append(append(w(0x20), w(2)...), w(1000)...), w(500)...)); g != 0 {
		t.Fatalf("solidly has no gas estimate, got %d", g)
	}
	if g := single.DecodeGas(w(777)); g != 0 {
		t.Fatal("short answer: unknown")
	}
	if g := single.DecodeGas(append(append(append(w(777), w(1)...), w(3)...), w(9_000_000)...)); g != 0 {
		t.Fatal("an estimate above any block's swap gas is not trusted")
	}
}
