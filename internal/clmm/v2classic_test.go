package clmm

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"math/big"
	"math/rand"
	"strings"
	"testing"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/keccak"
	"github.com/holiman/uint256"
)

func TestClassicSelectors(t *testing.T) {
	for sig, sel := range map[string][]byte{"token0()": selToken0, "token1()": selToken1, "getReserves()": selGetReserves} {
		h := keccak.Sum256([]byte(sig))
		if !bytes.Equal(h[:4], sel) {
			t.Fatalf("%s: %x vs keccak %x", sig, sel, h[:4])
		}
	}
	h := keccak.Sum256([]byte("Sync(uint112,uint112)"))
	// 0x1c411e9a…: the topic the HyperSwap V2 pairs emit (OBSERVED, results/72 discovery logs)
	if TopicSyncClassic != "0x"+hex.EncodeToString(h[:]) || !strings.HasPrefix(TopicSyncClassic, "0x1c411e9a") {
		t.Fatal("classic Sync topic")
	}
}

func classic(r0, r1 uint64, fee uint64) *V2Pool {
	p := &V2Pool{Classic: true, FeeBps: fee}
	p.R0.SetUint64(r0)
	p.R1.SetUint64(r1)
	return p
}

// Hand-computed: in 1,000, reserves 100,000 / 200,000, fee 30 bps.
// Uniswap: 1,000·997·200,000 / (100,000·1,000 + 997,000) = 199,400,000,000 / 100,997,000 = 1,974.31 -> 1,974.
func TestClassicAmountOut(t *testing.T) {
	p := classic(100_000, 200_000, 30)
	if out, err := p.AmountOut(uint256.NewInt(1000), true); err != nil || out.Uint64() != 1974 {
		t.Fatalf("0->1: %v %v", out, err)
	}
	// other way: 1,000·9,970·100,000 / (200,000·10,000 + 9,970,000) = 997,000,000,000 / 2,009,970,000 = 496.03 -> 496
	if out, err := p.AmountOut(uint256.NewInt(1000), false); err != nil || out.Uint64() != 496 {
		t.Fatalf("1->0: %v %v", out, err)
	}
	if _, err := classic(0, 5, 30).AmountOut(uint256.NewInt(1), true); !errors.Is(err, ErrBadInput) {
		t.Fatal("empty reserve")
	}
	if _, err := p.AmountOut(uint256.NewInt(0), true); !errors.Is(err, ErrBadInput) {
		t.Fatal("zero in")
	}
	// in 1,001: classic = 1,001·997·200,000 / (100,000·1,000 + 998,997) = 199,599,400,000 / 100,998,997 = 1,976.28 -> 1,976
	if out, _ := p.AmountOut(uint256.NewInt(1001), true); out.Uint64() != 1976 {
		t.Fatalf("classic 1,001: %v", out)
	}
	// Aerodrome volatile floors the fee first: 1,001 - floor(3.003) = 998 in, 998·200,000 / 100,998 = 1,976.27 -> 1,976
	aero := &V2Pool{FeeBps: 30}
	aero.R0.SetUint64(100_000)
	aero.R1.SetUint64(200_000)
	if out, _ := aero.AmountOut(uint256.NewInt(1001), true); out.Uint64() != 1976 { // 998·200,000 / 100,998 = 1,976.27
		t.Fatalf("aero 1,001: %v", out)
	}
}

// The classic formula equals Uniswap's 997/1000 version (big.Int reference) for random sizes and reserves.
func TestClassicMatchesUniswapFormula(t *testing.T) {
	r := rand.New(rand.NewSource(7))
	for i := 0; i < 2000; i++ {
		r0 := new(big.Int).Rand(r, new(big.Int).Lsh(big.NewInt(1), 100))
		r1 := new(big.Int).Rand(r, new(big.Int).Lsh(big.NewInt(1), 100))
		in := new(big.Int).Rand(r, new(big.Int).Lsh(big.NewInt(1), 90))
		if r0.Sign() == 0 || r1.Sign() == 0 || in.Sign() == 0 {
			continue
		}
		withFee := new(big.Int).Mul(in, big.NewInt(997))
		want := new(big.Int).Div(new(big.Int).Mul(withFee, r1), new(big.Int).Add(new(big.Int).Mul(r0, big.NewInt(1000)), withFee))
		p := &V2Pool{Classic: true, FeeBps: 30}
		p.R0.SetFromBig(r0)
		p.R1.SetFromBig(r1)
		got, err := p.AmountOut(uint256.MustFromBig(in), true)
		if err != nil || got.ToBig().Cmp(want) != 0 {
			t.Fatalf("case %d: got %v (%v), want %s", i, got, err, want)
		}
	}
}

func TestClassicApply(t *testing.T) {
	p := classic(1, 2, 30)
	d := append(word32(777), word32(888)...)
	if ch, err := p.Apply(eth.Log{Topics: []string{TopicSyncClassic}, Data: d}); !ch || err != nil || p.R0.Uint64() != 777 || p.R1.Uint64() != 888 {
		t.Fatalf("classic sync: %v %v", ch, err)
	}
	if ch, _ := p.Apply(eth.Log{Topics: []string{TopicSyncV2}, Data: d}); ch {
		t.Fatal("a classic pair ignores the Aerodrome Sync topic")
	}
	aero := &V2Pool{}
	if ch, _ := aero.Apply(eth.Log{Topics: []string{TopicSyncClassic}, Data: d}); ch {
		t.Fatal("an Aerodrome pool ignores the classic Sync topic")
	}
}

// fakeClassic: one Uniswap V2 pair behind Multicall3; records the block parameter of every call.
type fakeClassic struct {
	r0, r1 uint64
	blocks []any
	feeAsk int // getFee / fee() calls (a classic pair must never get one)
}

const clAddr = "0x00000000000000000000000000000000000000cc"

func (f *fakeClassic) Call(_ context.Context, _ string, params []any, out any) error {
	f.blocks = append(f.blocks, params[1])
	req, _ := hex.DecodeString(strings.TrimPrefix(params[0].(map[string]string)["data"], "0x"))
	b := req[4:]
	arr := u(b, 0)
	n := u(b, arr)
	addrWord := func(a string) []byte {
		w := make([]byte, 32)
		x, _ := hex.DecodeString(strings.TrimPrefix(a, "0x"))
		copy(w[32-len(x):], x)
		return w
	}
	var answers [][]byte
	for i := 0; i < n; i++ {
		tup := arr + 32 + u(b, arr+32+32*i)
		off := u(b, tup+64)
		l := u(b, tup+off)
		data := b[tup+off+32 : tup+off+32+l]
		switch {
		case bytes.Equal(data[:4], selToken0):
			answers = append(answers, addrWord("0x00000000000000000000000000000000000000a0"))
		case bytes.Equal(data[:4], selToken1):
			answers = append(answers, addrWord("0x00000000000000000000000000000000000000a1"))
		case bytes.Equal(data[:4], selGetReserves):
			answers = append(answers, append(append(word32(int(f.r0)), word32(int(f.r1))...), word32(1)...))
		case bytes.Equal(data[:4], selFactory):
			answers = append(answers, addrWord(v2Factory))
		default:
			f.feeAsk++
			answers = append(answers, make([]byte, 32))
		}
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

// The book keeps a classic pair exact from Sync(uint112,uint112), never reads its fee (not even on the every-30-blocks
// fee round), reloads it with the classic loader, and BlockRef puts the block NUMBER into every eth_call.
func TestBookClassicV2WithBlockRef(t *testing.T) {
	ctx := context.Background()
	f := &fakeClassic{r0: 100_000, r1: 200_000}
	b := &Book{RPC: f, Multicall: "0x00000000000000000000000000000000000000aa",
		BlockRef: func(h chain.Header) any { return eth.Qty(h.Number) }}
	b.Start(hdr(29, "h29", "h28"))
	if err := b.AddV2Classic(ctx, clAddr, 30); err != nil {
		t.Fatal(err)
	}
	if got := f.blocks[len(f.blocks)-1]; got != eth.Qty(29) {
		t.Fatalf("load block param %v, want the number 29", got)
	}
	out, at, err := b.QuoteV2(clAddr, uint256.NewInt(1000), true)
	if err != nil || at != 29 || out.Uint64() != 1974 {
		t.Fatalf("quote: %v %d %v", out, at, err)
	}
	// block 30 (a fee round: 30 % 30 == 0) with a classic Sync
	logs := []eth.Log{{Address: clAddr, Topics: []string{TopicSyncClassic}, Data: append(word32(150_000), word32(133_334)...)}}
	if err := b.ApplyLogs(ctx, hdr(30, "h30", "h29"), logs, []string{clAddr}); err != nil {
		t.Fatal(err)
	}
	v := b.V2Snapshot(clAddr)
	if v == nil || v.R0.Uint64() != 150_000 || v.R1.Uint64() != 133_334 || !v.Classic || b.StatsNow().Syncs != 1 {
		t.Fatalf("after block 30: %+v %+v", v, b.StatsNow())
	}
	if f.feeAsk != 0 {
		t.Fatalf("a classic pair's fee was read %d times", f.feeAsk)
	}
	f.r0, f.r1 = 150_000, 133_334
	if d, n, err := b.Drift(ctx); err != nil || n != 1 || len(d) != 0 {
		t.Fatalf("drift: %v %d %v", d, n, err)
	}
	// a broken Sync -> reloaded with the classic loader at block 31 (by number), still classic, same fee
	f.r0, f.r1 = 7, 9
	bad := []eth.Log{{Address: clAddr, Topics: []string{TopicSyncClassic}, Data: word32(5)}}
	if err := b.ApplyLogs(ctx, hdr(31, "h31", "h30"), bad, []string{clAddr}); err != nil {
		t.Fatal(err)
	}
	v = b.V2Snapshot(clAddr)
	if v == nil || !v.Classic || v.FeeBps != 30 || v.R0.Uint64() != 7 || b.StatsNow().ReloadBad != 1 {
		t.Fatalf("reload: %+v %+v", v, b.StatsNow())
	}
	if got := f.blocks[len(f.blocks)-1]; got != eth.Qty(31) {
		t.Fatalf("reload block param %v", got)
	}
}
