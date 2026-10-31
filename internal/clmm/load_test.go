package clmm

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/dumidu/mev-sim/internal/keccak"
	"github.com/holiman/uint256"
)

func TestSelectorsAreKeccak(t *testing.T) {
	for sig, sel := range map[string][]byte{
		"slot0()": selSlot0, "liquidity()": selLiquidity, "fee()": selFee, "tickSpacing()": selTickSpacing,
		"tickBitmap(int16)": selTickBitmap, "ticks(int24)": selTicks,
	} {
		h := keccak.Sum256([]byte(sig))
		if !bytes.Equal(h[:4], sel) {
			t.Fatalf("%s: %x, keccak says %x", sig, sel, h[:4])
		}
	}
}

func TestWords(t *testing.T) {
	if hex.EncodeToString(word32(-1)) != strings.Repeat("ff", 32) || word32(300)[30] != 1 || word32(300)[31] != 44 {
		t.Fatal("int as an ABI word")
	}
	for _, v := range []int{-887272, -1, 0, 1, 887272} {
		if got, err := smallInt(word32(v)); err != nil || got != v {
			t.Fatalf("%d -> %d %v", v, got, err)
		}
	}
	s := signedWord(word32(-5))
	if !s.Neg || s.Abs.Uint64() != 5 {
		t.Fatalf("int128 -5: %+v", s)
	}
}

// fakePool answers the multicall like a pool (one eth_call per multicall), and records the block of every call.
type fakePool struct {
	slot0, liq, fee, ts []byte
	bitmap              map[int][]byte // word -> 32 bytes
	net, grossOf        map[int]int64
	blocks              []any
}

// gross of the hand pool: positions [-300, 300] x 5e17, [-20, 90] x 4e17, [-20, 300] x 1e17
func (f *fakePool) gross(t int) int64 {
	if g, ok := f.grossOf[t]; ok {
		return g
	}
	return map[int]int64{-300: 5e17, -20: 5e17, 90: 4e17, 300: 6e17}[t]
}

func u(b []byte, at int) int { return int(binary.BigEndian.Uint64(b[at+24 : at+32])) }

func (f *fakePool) Call(_ context.Context, _ string, params []any, out any) error {
	f.blocks = append(f.blocks, params[1])
	req, _ := hex.DecodeString(strings.TrimPrefix(params[0].(map[string]string)["data"], "0x"))
	b := req[4:]
	arr := u(b, 0)
	n := u(b, arr)
	var answers [][]byte
	for i := 0; i < n; i++ {
		tup := arr + 32 + u(b, arr+32+32*i)
		off := u(b, tup+64)
		l := u(b, tup+off)
		data := b[tup+off+32 : tup+off+32+l]
		arg := 0
		if len(data) >= 36 {
			arg, _ = smallInt(data[4:36])
		}
		switch {
		case bytes.Equal(data[:4], selSlot0):
			answers = append(answers, f.slot0)
		case bytes.Equal(data[:4], selLiquidity):
			answers = append(answers, f.liq)
		case bytes.Equal(data[:4], selFee):
			answers = append(answers, f.fee)
		case bytes.Equal(data[:4], selTickSpacing):
			answers = append(answers, f.ts)
		case bytes.Equal(data[:4], selTickBitmap):
			w, ok := f.bitmap[arg]
			if !ok {
				w = make([]byte, 32)
			}
			answers = append(answers, w)
		case bytes.Equal(data[:4], selTicks):
			answers = append(answers, append(append(word32(int(f.gross(arg))), word32(int(f.net[arg]))...), make([]byte, 6*32)...))
		}
	}
	word := func(v int) []byte { var x [32]byte; binary.BigEndian.PutUint64(x[24:], uint64(v)); return x[:] }
	res := append(word(0x20), word(n)...)
	var tails []byte
	for _, a := range answers {
		res = append(res, word(32*n+len(tails))...)
		pad := make([]byte, (32-len(a)%32)%32)
		tails = append(append(append(append(append(tails, word(1)...), word(0x40)...), word(len(a))...), a...), pad...)
	}
	*(out.(*string)) = "0x" + hex.EncodeToString(append(res, tails...))
	return nil
}

func setBits(bitsSet ...int) []byte {
	w := make([]byte, 32)
	for _, b := range bitsSet {
		w[31-b/8] |= 1 << (b % 8)
	}
	return w
}

// The asym pool of clmm_test.go served by a fake RPC: Load must rebuild the same snapshot (so the same quote),
// read only the words of the span around tick 37, and pin every call to one block.
func TestLoadRebuildsThePool(t *testing.T) {
	want := asym(-1, 1)
	slot0 := append(append(word32(0), word32(37)...), make([]byte, 5*32)...)
	sp := want.SqrtPriceX96.Bytes32()
	copy(slot0[:32], sp[:])
	f := &fakePool{slot0: slot0, liq: word32(1e18), fee: word32(500), ts: word32(1),
		// word -2 bit 212 = tick -300 (-512 + 212); word -1 bit 236 = -20; word 0 bit 90; word 1 bit 44 = 300
		bitmap: map[int][]byte{-2: setBits(212), -1: setBits(236), 0: setBits(90), 1: setBits(44)},
		net:    map[int]int64{-300: 5e17, -20: 5e17, 90: -4e17, 300: -6e17}}
	s, err := Load(context.Background(), f, "0x00000000000000000000000000000000000000aa", "0x00000000000000000000000000000000000000bb", "0x10", 1)
	if err != nil {
		t.Fatal(err)
	}
	if s.WordLo != -1 || s.WordHi != 1 || s.Tick != 37 || s.FeePips != 500 || s.TickSpacing != 1 || len(s.Net) != 3 {
		t.Fatalf("span 1 = words -1..1 (tick -300 is in word -2, not read): %+v", s)
	}
	if n20, n90 := s.Net[-20], s.Net[90]; n20.Abs.Uint64() != 5e17 || !n90.Neg || n90.Abs.Uint64() != 4e17 {
		t.Fatalf("liquidityNet: %+v", s.Net)
	}
	for _, b := range f.blocks {
		if b != "0x10" {
			t.Fatalf("every call must use the same block: %v", f.blocks)
		}
	}
	q, err := s.ExactIn(uint256.NewInt(8e15), false)
	if err != nil || q.Out.Dec() != "7884915514390090" {
		t.Fatalf("same quote as the hand pool: %+v %v", q, err)
	}
	if _, err := s.ExactIn(uint256.NewInt(95e14), true); err == nil {
		t.Fatal("word -2 was not read: the swap to -284 must refuse")
	}
	s2, err := Load(context.Background(), f, "0x00000000000000000000000000000000000000aa", "0x00000000000000000000000000000000000000bb", "0x10", 2)
	if err != nil || len(s2.Net) != 4 {
		t.Fatalf("span 2 reads word -2 too: %v %v", s2, err)
	}
	if q, err := s2.ExactIn(uint256.NewInt(95e14), true); err != nil || q.Out.Dec() != "9397457504506544" {
		t.Fatalf("%+v %v", q, err)
	}
}

func TestLoadRefusesBrokenPools(t *testing.T) {
	f := &fakePool{slot0: make([]byte, 7*32), liq: word32(1), fee: word32(500), ts: word32(10)}
	if _, err := Load(context.Background(), f, "0x00000000000000000000000000000000000000aa", "0x00000000000000000000000000000000000000bb", "latest", 1); err == nil {
		t.Fatal("price 0 = not initialized")
	}
	f.slot0 = append(word32(1<<40), word32(0)...)
	f.ts = word32(0)
	if _, err := Load(context.Background(), f, "0x00000000000000000000000000000000000000aa", "0x00000000000000000000000000000000000000bb", "latest", 1); err == nil {
		t.Fatal("tick spacing 0")
	}
	if _, err := Load(context.Background(), f, "0xaa", "0xbb", "latest", 65); err == nil {
		t.Fatal("span too big")
	}
}
