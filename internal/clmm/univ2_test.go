package clmm

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/keccak"
	"github.com/holiman/uint256"
)

func TestUniV2Topics(t *testing.T) {
	h := keccak.Sum256([]byte("Sync(uint112,uint112)"))
	if TopicSyncUniV2 != "0x"+hex.EncodeToString(h[:]) ||
		TopicSyncUniV2 != "0x1c411e9a96e071241c2f21f7726b17ae89e3cab4c78be50e062b03a9fffbbad1" {
		t.Fatal("Sync(uint112,uint112) topic")
	}
	for sig, sel := range map[string][]byte{"token0()": selToken0, "token1()": selToken1, "getReserves()": selReserves} {
		h := keccak.Sum256([]byte(sig))
		if !bytes.Equal(h[:4], sel) {
			t.Fatalf("%s: %x vs keccak %x", sig, sel, h[:4])
		}
	}
	if hex.EncodeToString(selReserves) != "0902f1ac" { // the selector every V2 tool uses
		t.Fatal("getReserves selector")
	}
}

// Hand-computed (UniswapV2Library.getAmountOut):
//
//	1 WETH -> USDC on 1,000 WETH / 2,000,000 USDC: 997e18 x 2e12 / (1e21 x 1000 + 997e18) = 1,992.013962 USDC
//	570,666 in on (3,993,383 / 9,943,864): 568,954,002 x 9,943,864 / 4,562,337,002 = 1,240,066
//	   (the Aerodrome formula in - in x 30 / 10000 gives 1,240,068 here: the two are NOT interchangeable)
func TestUniV2AmountOut(t *testing.T) {
	for _, c := range []struct {
		r0, r1, in string
		zfo        bool
		want       string
	}{
		{"1000000000000000000000", "2000000000000", "1000000000000000000", true, "1992013962"},
		{"1000000000000000000000", "2000000000000", "5000000000", false, "2486302890046558951"},
		{"3993383", "9943864", "570666", true, "1240066"},
	} {
		p := &V2Pool{Uni: true, FeeBps: 30}
		p.R0.Set(u256(t, c.r0))
		p.R1.Set(u256(t, c.r1))
		got, err := p.AmountOut(u256(t, c.in), c.zfo)
		if err != nil || got.Dec() != c.want {
			t.Fatalf("%v: got %v (%v), want %s", c, got, err, c.want)
		}
	}
	aero := &V2Pool{FeeBps: 30}
	aero.R0.SetUint64(3993383)
	aero.R1.SetUint64(9943864)
	if got, _ := aero.AmountOut(uint256.NewInt(570666), true); got.Uint64() != 1240068 {
		t.Fatalf("aerodrome formula: %v", got)
	}
	p := &V2Pool{Uni: true}
	p.R0.SetUint64(1000)
	p.R1.SetUint64(1000)
	if _, err := p.AmountOut(uint256.NewInt(1), true); err == nil { // 997 x 1000 / 1000997 = 0: the pair reverts
		t.Fatal("zero output must be an error")
	}
}

func TestUniV2ApplySync(t *testing.T) {
	p := &V2Pool{Uni: true}
	data := make([]byte, 64)
	data[31], data[63] = 7, 9
	if ch, err := p.Apply(eth.Log{Topics: []string{TopicSyncV2}, Data: data}); ch || err != nil {
		t.Fatal("an Aerodrome Sync must not move a Uniswap V2 pair")
	}
	if ch, err := p.Apply(eth.Log{Topics: []string{TopicSyncUniV2}, Data: data}); !ch || err != nil || p.R0.Uint64() != 7 || p.R1.Uint64() != 9 {
		t.Fatalf("sync: %v %v %v %v", ch, err, p.R0.Uint64(), p.R1.Uint64())
	}
}

// LoadUniV2 decodes token0 / token1 / getReserves / factory from one multicall
func TestLoadUniV2(t *testing.T) {
	w := func(b ...byte) []byte { x := make([]byte, 32); copy(x[32-len(b):], b); return x }
	resv := append(append(w(0x01, 0x00), w(0x02)...), w(0x05)...) // r0 = 256, r1 = 2, ts = 5
	rpc := &fakeUni{by: map[string][]byte{hex.EncodeToString(selToken0): w(0xaa), hex.EncodeToString(selToken1): w(0xbb),
		hex.EncodeToString(selReserves): resv, hex.EncodeToString(selFactory): w(0xcc)}}
	p, err := LoadUniV2(context.Background(), rpc, "0x00000000000000000000000000000000000000aa", v2Addr, "latest")
	if err != nil || !p.Uni || p.R0.Uint64() != 256 || p.R1.Uint64() != 2 || p.FeeBps != 30 ||
		p.Token0 != "0x00000000000000000000000000000000000000aa" || p.Factory != "0x00000000000000000000000000000000000000cc" {
		t.Fatalf("%+v %v", p, err)
	}
}

// fakeUni answers a multicall aggregate3 by each call's selector (same wire decoding as fakeV2)
type fakeUni struct{ by map[string][]byte }

func (f *fakeUni) Call(_ context.Context, _ string, params []any, out any) error {
	req, _ := hex.DecodeString(strings.TrimPrefix(params[0].(map[string]string)["data"], "0x"))
	b := req[4:]
	arr := u(b, 0)
	n := u(b, arr)
	var answers [][]byte
	for i := 0; i < n; i++ {
		tup := arr + 32 + u(b, arr+32+32*i)
		off := u(b, tup+64)
		data := b[tup+off+32 : tup+off+32+u(b, tup+off)]
		answers = append(answers, f.by[hex.EncodeToString(data[:4])])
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

// The book follows a Uniswap V2 pair from its Sync(uint112,uint112) logs, quotes it with no fee read (fee in the
// bytecode), and the every-30-blocks fee read leaves it alone (a getFee on the V2 factory would fail -> dirty).
func TestBookUniV2(t *testing.T) {
	ctx := context.Background()
	w := func(v uint64) []byte { x := make([]byte, 32); binary.BigEndian.PutUint64(x[24:], v); return x }
	f := &fakeUni{by: map[string][]byte{hex.EncodeToString(selToken0): w(0xaa), hex.EncodeToString(selToken1): w(0xbb),
		hex.EncodeToString(selReserves): append(append(w(1000), w(1000)...), w(1)...), hex.EncodeToString(selFactory): w(0xcc)}}
	logs := logsByHash{}
	b := &Book{RPC: f, Multicall: "0x00000000000000000000000000000000000000aa", Logs: logs.get}
	b.Start(hdr(29, "h29", "h28"))
	if err := b.AddUniV2(ctx, v2Addr); err != nil {
		t.Fatal(err)
	}
	if v := b.V2Snapshot(v2Addr); v == nil || !v.Uni || v.R0.Uint64() != 1000 {
		t.Fatalf("after load: %+v", v)
	}
	logs["h30"] = []eth.Log{{Address: v2Addr, Topics: []string{TopicSyncUniV2}, Data: append(w(4000), w(250)...)}}
	if err := b.ApplyBlock(ctx, hdr(30, "h30", "h29")); err != nil { // 30 % 30 == 0: the fee-read block
		t.Fatal(err)
	}
	v := b.V2Snapshot(v2Addr)
	if v == nil || v.R0.Uint64() != 4000 || v.R1.Uint64() != 250 || b.StatsNow().Syncs != 1 {
		t.Fatalf("after Sync: %+v stats %+v", v, b.StatsNow())
	}
	// 100 in: 99,700 x 250 / (4,000,000 + 99,700) = 6.08 -> 6
	if out, _, err := b.QuoteV2(v2Addr, uint256.NewInt(100), true); err != nil || out.Uint64() != 6 {
		t.Fatalf("quote %v %v", out, err)
	}
}
