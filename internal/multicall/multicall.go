// Package multicall batches many read-only calls into one eth_call through
// Multicall3 (same address on every EVM chain, see mds1/multicall3).
//
// ABI encoding is done by hand (no reflection), checked against eth_abi in
// multicall_test.go.
package multicall

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/dumidu/mev-sim/internal/eth"
)

// selector of aggregate3((address,bool,bytes)[]) = keccak(...)[:4]
var selAggregate3 = []byte{0x82, 0xad, 0x56, 0xcb}

type Call struct {
	Target string // 0x address
	Data   []byte
}

type Result struct {
	OK   bool
	Data []byte
}

func word(n uint64) []byte {
	w := make([]byte, 32)
	binary.BigEndian.PutUint64(w[24:], n)
	return w
}

func pad32(n int) int { return (n + 31) / 32 * 32 }

// Encode builds calldata for aggregate3 with allowFailure = true on every call.
func Encode(calls []Call) ([]byte, error) {
	out := append([]byte{}, selAggregate3...)
	out = append(out, word(0x20)...)               // offset of the array
	out = append(out, word(uint64(len(calls)))...) // array length
	// heads: offsets of each tuple, relative to the start of the heads
	off := 32 * len(calls)
	var tails []byte
	for _, c := range calls {
		out = append(out, word(uint64(off))...)
		a, err := hex.DecodeString(strings.TrimPrefix(strings.ToLower(c.Target), "0x"))
		if err != nil || len(a) != 20 {
			return nil, fmt.Errorf("multicall: bad target %q", c.Target)
		}
		t := make([]byte, 32)
		copy(t[12:], a)
		t = append(t, word(1)...)    // allowFailure = true
		t = append(t, word(0x60)...) // offset of bytes inside the tuple
		t = append(t, word(uint64(len(c.Data)))...)
		t = append(t, c.Data...)
		t = append(t, make([]byte, pad32(len(c.Data))-len(c.Data))...)
		tails = append(tails, t...)
		off += len(t)
	}
	return append(out, tails...), nil
}

// Decode parses the (bool success, bytes returnData)[] answer.
func Decode(b []byte, n int) ([]Result, error) {
	rd := func(at int) (int, error) {
		if at < 0 || at+32 > len(b) {
			return 0, fmt.Errorf("multicall: answer too short at %d", at)
		}
		for _, x := range b[at : at+24] {
			if x != 0 {
				return 0, fmt.Errorf("multicall: value too large at %d", at)
			}
		}
		v := binary.BigEndian.Uint64(b[at+24 : at+32])
		if v > uint64(len(b)) && at != 0 { // offsets and lengths can never exceed the answer
			return 0, fmt.Errorf("multicall: bad offset/length %d at %d", v, at)
		}
		return int(v), nil
	}
	arr, err := rd(0)
	if err != nil {
		return nil, err
	}
	cnt, err := rd(arr)
	if err != nil {
		return nil, err
	}
	if cnt != n {
		return nil, fmt.Errorf("multicall: %d results, want %d", cnt, n)
	}
	heads := arr + 32
	out := make([]Result, n)
	for i := range out {
		o, err := rd(heads + 32*i)
		if err != nil {
			return nil, err
		}
		t := heads + o
		ok, err := rd(t)
		if err != nil {
			return nil, err
		}
		bo, err := rd(t + 32)
		if err != nil {
			return nil, err
		}
		l, err := rd(t + bo)
		if err != nil {
			return nil, err
		}
		start := t + bo + 32
		if start+l > len(b) {
			return nil, fmt.Errorf("multicall: result %d overruns answer", i)
		}
		out[i] = Result{OK: ok == 1, Data: b[start : start+l]}
	}
	return out, nil
}

// Caller is the eth_call the batch needs (eth.Client satisfies it).
type Caller interface {
	Call(ctx context.Context, method string, params []any, out any) error
}

// Do runs calls in one eth_call at the given block tag ("latest", "0x..",
// or a block hash object). Every call may fail on its own (allowFailure).
func Do(ctx context.Context, rpc Caller, multicall string, calls []Call, block any) ([]Result, error) {
	data, err := Encode(calls)
	if err != nil {
		return nil, err
	}
	var res string
	if err := rpc.Call(ctx, "eth_call", []any{map[string]string{"to": multicall, "data": eth.Hex(data)}, block}, &res); err != nil {
		return nil, err
	}
	raw, err := eth.ParseBytes(res)
	if err != nil {
		return nil, err
	}
	return Decode(raw, len(calls))
}
