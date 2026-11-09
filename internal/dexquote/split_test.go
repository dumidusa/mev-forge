package dexquote

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/dumidu/mev-sim/internal/multicall"
)

// capRPC refuses a multicall with more than max calls like dRPC free did on the Oracle dry run
// (2026-11-09: "rpc error -32003: out of gas" for 40 quotes per call); smaller ones answer n empty successes.
type capRPC struct {
	max   int
	sizes []int
}

func (c *capRPC) Call(_ context.Context, _ string, params []any, out any) error {
	data, _ := hex.DecodeString(strings.TrimPrefix(params[0].(map[string]string)["data"], "0x"))
	n := int(binary.BigEndian.Uint64(data[4+32+24 : 4+64])) // aggregate3: selector | offset | length
	c.sizes = append(c.sizes, n)
	if n > c.max {
		return errors.New("rpc error -32003: out of gas: gas required exceeds allowance")
	}
	w := func(v int) []byte { b := make([]byte, 32); binary.BigEndian.PutUint64(b[24:], uint64(v)); return b }
	var b []byte
	b = append(b, w(32)...)
	b = append(b, w(n)...)
	for i := 0; i < n; i++ { // offsets of the tuples, each 3 words (success, data offset, data length 0)
		b = append(b, w(32*n+96*i)...)
	}
	for i := 0; i < n; i++ {
		b = append(b, w(1)...)
		b = append(b, w(64)...)
		b = append(b, w(0)...)
	}
	*out.(*string) = "0x" + hex.EncodeToString(b)
	return nil
}

// 40 calls, provider cap 12 (hand-computed): 40 refused -> 20 refused -> 10 ok, 10 ok -> 20 refused -> 10, 10.
// Every result comes back, in order. The next batch starts at the learned 10 (no refusal again).
func TestSplitOnOutOfGas(t *testing.T) {
	rpc := &capRPC{max: 12}
	x := &Quoter{RPC: rpc, Multicall: "0xca11bde05977b3631167028862be2a173976ca11"}
	calls := make([]multicall.Call, 40)
	for i := range calls {
		calls[i] = multicall.Call{Target: "0x0000000000000000000000000000000000000001", Data: []byte{byte(i)}}
	}
	res, err := x.doSplit(context.Background(), calls, "latest")
	if err != nil || len(res) != 40 {
		t.Fatalf("got %d results, err %v", len(res), err)
	}
	want := []int{40, 20, 10, 10, 20, 10, 10}
	if len(rpc.sizes) != len(want) {
		t.Fatalf("batch sizes %v, want %v", rpc.sizes, want)
	}
	for i := range want {
		if rpc.sizes[i] != want[i] {
			t.Fatalf("batch sizes %v, want %v", rpc.sizes, want)
		}
	}
	if x.learned.Load() != 10 {
		t.Fatalf("learned %d, want 10", x.learned.Load())
	}
	// a real revert / other error is NOT split (it would only multiply failing calls)
	if outOfGas(errors.New("execution reverted")) || !outOfGas(errors.New("rpc error -32003: out of gas")) {
		t.Fatal("outOfGas classification")
	}
}
