package clmm

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/keccak"
	"github.com/holiman/uint256"
)

func u256(t *testing.T, s string) *uint256.Int { return dec(t, s) }

func v2pool(t *testing.T, r0, r1, d0, d1 string, stable bool, fee uint64) *V2Pool {
	p := &V2Pool{Stable: stable, FeeBps: fee}
	p.R0.Set(u256(t, r0))
	p.R1.Set(u256(t, r1))
	p.Dec0.Set(u256(t, d0))
	p.Dec1.Set(u256(t, d1))
	return p
}

func TestV2Selectors(t *testing.T) {
	for sig, sel := range map[string][]byte{"metadata()": selMetadata, "factory()": selFactory, "getFee(address,bool)": selGetFeeV2} {
		h := keccak.Sum256([]byte(sig))
		if !bytes.Equal(h[:4], sel) {
			t.Fatalf("%s: %x vs keccak %x", sig, sel, h[:4])
		}
	}
	h := keccak.Sum256([]byte("Sync(uint256,uint256)"))
	if TopicSyncV2 != "0x"+hex.EncodeToString(h[:]) {
		t.Fatal("Sync topic")
	}
}

// Volatile, by hand: 1,000 WETH / 2,000,000 USDC, fee 30 bps. 1 WETH in -> 0.997 after the fee;
// out = 0.997e18 x 2e12 / (1000e18 + 0.997e18) = 1,992.013962 USDC (floored). Stable + mixed decimals: from an
// independent Python port of Pool.sol (X5 aero notes), every rounding of _get_y / _k / _f / _d included.
func TestV2AmountOutVectors(t *testing.T) {
	for _, c := range []struct {
		name           string
		r0, r1, d0, d1 string
		stable         bool
		fee            uint64
		in             string
		zeroForOne     bool
		want           string
	}{
		{"volatile WETH->USDC", "1000000000000000000000", "2000000000000", "1000000000000000000", "1000000", false, 30, "1000000000000000000", true, "1992013962"},
		{"volatile USDC->WETH", "1000000000000000000000", "2000000000000", "1000000000000000000", "1000000", false, 30, "5000000000", false, "2486302890046558951"},
		{"stable 6/6 0->1", "5000000000000", "4990000000000", "1000000", "1000000", true, 5, "100000000000", true, "99949513271"},
		{"stable 6/6 1->0", "5000000000000", "4990000000000", "1000000", "1000000", true, 5, "1000000000000", false, "995608413357"},
		{"stable DAI(18)->USDC(6)", "3000000000000000000000000", "3100000000000", "1000000000000000000", "1000000", true, 5, "50000000000000000000000", true, "49975110141"},
		{"stable USDC(6)->DAI(18)", "3000000000000000000000000", "3100000000000", "1000000000000000000", "1000000", true, 5, "50000000000", false, "49973349699729828413522"},
	} {
		p := v2pool(t, c.r0, c.r1, c.d0, c.d1, c.stable, c.fee)
		got, err := p.AmountOut(u256(t, c.in), c.zeroForOne)
		if err != nil || got.Dec() != c.want {
			t.Fatalf("%s: %v %v, want %s", c.name, got, err, c.want)
		}
	}
	if _, err := v2pool(t, "1", "1", "1", "1", false, 30).AmountOut(uint256.NewInt(0), true); !errors.Is(err, ErrBadInput) {
		t.Fatal("zero in")
	}
}

func TestV2ApplySync(t *testing.T) {
	p := v2pool(t, "1", "2", "1", "1", false, 30)
	d := append(word32(777), word32(888)...)
	if ch, err := p.Apply(eth.Log{Topics: []string{TopicSyncV2}, Data: d}); !ch || err != nil || p.R0.Uint64() != 777 || p.R1.Uint64() != 888 {
		t.Fatalf("sync: %v %v %s %s", ch, err, p.R0.Dec(), p.R1.Dec())
	}
	if ch, _ := p.Apply(eth.Log{Topics: []string{TopicSwap}, Data: d}); ch {
		t.Fatal("only Sync changes a V2 pool")
	}
	if _, err := p.Apply(eth.Log{Topics: []string{TopicSyncV2}, Data: d[:40]}); !errors.Is(err, ErrBadLog) {
		t.Fatal("short Sync")
	}
}

// fakeV2: a V2 pool (metadata, factory) + its factory (getFee) behind one multicall endpoint
type fakeV2 struct {
	r0, r1 uint64
	fee    uint64
}

const v2Addr, v2Factory = "0x00000000000000000000000000000000000000dd", "0x00000000000000000000000000000000000000fa"

func (f *fakeV2) Call(_ context.Context, _ string, params []any, out any) error {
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
		switch {
		case bytes.Equal(data[:4], selMetadata): // (dec0, dec1, r0, r1, stable, t0, t1)
			a := append(append(word32(1e18), word32(1e6)...), word32(int(f.r0))...)
			a = append(append(append(a, word32(int(f.r1))...), word32(0)...), word32(0xaa)...)
			answers = append(answers, append(a, word32(0xbb)...))
		case bytes.Equal(data[:4], selFactory):
			w := make([]byte, 32)
			fb, _ := hex.DecodeString(strings.TrimPrefix(v2Factory, "0x"))
			copy(w[12:], fb)
			answers = append(answers, w)
		case bytes.Equal(data[:4], selGetFeeV2):
			answers = append(answers, word32(int(f.fee)))
		default:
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

// The book keeps a V2 pool exact from its Sync logs, re-reads its fee every block (quotes wait for it), reloads it
// on a bad log, and Drift compares reserves + fee with a fresh load.
func TestBookV2(t *testing.T) {
	ctx := context.Background()
	f := &fakeV2{r0: 1e18, r1: 2e9, fee: 30}
	logs := logsByHash{}
	b := &Book{RPC: f, Multicall: "0x00000000000000000000000000000000000000aa", Logs: logs.get}
	var jobs []func()
	b.Async = func(j func()) { jobs = append(jobs, j) }
	b.Start(hdr(10, "h10", "h9"))
	if err := b.AddV2(ctx, v2Addr); err != nil {
		t.Fatal(err)
	}
	out, at, err := b.QuoteV2(v2Addr, uint256.NewInt(1e15), true)
	// 1e15 - 30 bps = 997e12; out = 997e12 x 2e9 / (1e18 + 997e12) = 1,992,013 (floored)
	if err != nil || at != 10 || out.Uint64() != 1_992_013 {
		t.Fatalf("quote: %v %d %v", out, at, err)
	}
	if _, _, err := b.Quote(v2Addr, uint256.NewInt(1), true); !errors.Is(err, ErrNotV2CL) {
		t.Fatal("a V2 pool has no CL quote")
	}
	// block 11: a swap moved the reserves (Sync), the factory fee went to 25
	f.r0, f.r1, f.fee = 2e18, 1e9, 25
	logs["h11"] = []eth.Log{{Address: v2Addr, Topics: []string{TopicSyncV2}, Data: append(word32(2e18), word32(1e9)...)}}
	if err := b.ApplyBlock(ctx, hdr(11, "h11", "h10")); err != nil || len(jobs) != 1 {
		t.Fatalf("apply: %v, %d jobs (the per-block fee read)", err, len(jobs))
	}
	if _, _, err := b.QuoteV2(v2Addr, uint256.NewInt(1e15), true); !errors.Is(err, ErrStale) {
		t.Fatal("this block's fee is not read yet")
	}
	jobs[0]()
	jobs = nil
	v := b.V2Snapshot(v2Addr)
	if v == nil || v.R0.Uint64() != 2e18 || v.R1.Uint64() != 1e9 || v.FeeBps != 25 || b.StatsNow().Syncs != 1 {
		t.Fatalf("after block 11: %+v %+v", v, b.StatsNow())
	}
	if d, n, err := b.Drift(ctx); err != nil || n != 1 || len(d) != 0 {
		t.Fatalf("drift: %v %d %v", d, n, err)
	}
	// a broken Sync -> reloaded from the chain
	logs["h12"] = []eth.Log{{Address: v2Addr, Topics: []string{TopicSyncV2}, Data: word32(5)}}
	if err := b.ApplyBlock(ctx, hdr(12, "h12", "h11")); err != nil {
		t.Fatal(err)
	}
	for _, j := range jobs {
		j()
	}
	if b.StatsNow().ReloadBad != 1 || b.V2Snapshot(v2Addr) == nil {
		t.Fatalf("bad sync -> reload: %+v", b.StatsNow())
	}
}
