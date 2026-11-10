package main

import (
	"context"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/dumidu/mev-sim/internal/chain"
)

// feeNode answers the Multicall3 call of getL1FeeUpperBound with `fee` wei and counts the calls; with
// down = true it hangs until the caller's deadline (a throttled free RPC).
type feeNode struct {
	calls int
	fee   uint64
	down  bool
}

func (n *feeNode) Call(ctx context.Context, _ string, _ []any, out any) error {
	n.calls++
	if n.down {
		<-ctx.Done()
		return ctx.Err()
	}
	w := func(x uint64) string {
		return strings.Repeat("0", 48) + hex.EncodeToString([]byte{byte(x >> 56), byte(x >> 48), byte(x >> 40), byte(x >> 32), byte(x >> 24), byte(x >> 16), byte(x >> 8), byte(x)})
	}
	// (bool,bytes)[1]: array offset, length 1, tuple offset, ok, bytes offset, bytes length 32, the fee
	*(out.(*string)) = "0x" + w(0x20) + w(1) + w(0x20) + w(1) + w(0x40) + w(32) + w(n.fee)
	return nil
}

// E5 dry run 2026-11-10: 54 plans died on "gas: L1 fee: context deadline exceeded". One event carries up to 10
// waiting plans of the SAME block, and each asked the GasPriceOracle again: 10 identical calls inside one 20 s
// deadline at -rps 2. The fee of one block is one number: ask once.
//
//	gas = 750,000 x base fee 1e6 wei = 7.5e11 wei, + L1 fee 4e9 wei = 7.54e11
func TestM1GasAsksTheL1FeeOncePerBlock(t *testing.T) {
	n := &feeNode{fee: 4e9}
	g := m1Gas{rpc: n, mc: "0xca11bde05977b3631167028862be2a173976ca11", gasOracle: "0x420000000000000000000000000000000000000f",
		gasUsed: 750_000, txBytes: 600, perLiq: 150_000, perLiqTx: 96, l1: &l1FeeCache{}}
	blk := chain.Header{Number: 100, Hash: "0xaa", BaseFee: 1e6}
	for i := 0; i < 10; i++ {
		got, err := g.CostWei(context.Background(), blk, 1)
		if err != nil || got.Uint64() != 7.5e11+4e9 {
			t.Fatalf("plan %d: cost %v err %v, want 754000000000", i, got, err)
		}
	}
	if n.calls != 1 {
		t.Fatalf("10 plans of one block made %d L1-fee calls, want 1", n.calls)
	}
	// a batch tx is bigger (other calldata size): its own call, once
	g.CostWei(context.Background(), blk, 3)
	g.CostWei(context.Background(), blk, 3)
	// a new block: asked again (the L1 base fee moves)
	n.fee = 5e9
	got, err := g.CostWei(context.Background(), chain.Header{Number: 101, Hash: "0xbb", BaseFee: 1e6}, 1)
	if err != nil || got.Uint64() != 7.5e11+5e9 || n.calls != 3 {
		t.Fatalf("new block: cost %v err %v calls %d, want 755000000000 / 3 calls", got, err, n.calls)
	}
}

// The RPC does not answer: a plan must not burn the event's whole deadline on ~1 % of its gas cost. With a
// fee known from the last 150 blocks (30 s of Base) the call gets 2 s, then that fee is used (ESTIMATED).
// Without one, the error stays (never a made-up fee).
func TestM1GasUsesARecentL1FeeWhenTheRPCHangs(t *testing.T) {
	n := &feeNode{fee: 4e9}
	g := m1Gas{rpc: n, mc: "0xca11bde05977b3631167028862be2a173976ca11", gasOracle: "0x420000000000000000000000000000000000000f",
		gasUsed: 750_000, txBytes: 600, l1: &l1FeeCache{wait: 20_000_000}} // 20 ms in the test
	if _, err := g.CostWei(context.Background(), chain.Header{Number: 100, Hash: "0xaa", BaseFee: 1e6}, 1); err != nil {
		t.Fatal(err)
	}
	n.down = true
	got, err := g.CostWei(context.Background(), chain.Header{Number: 140, Hash: "0xcc", BaseFee: 2e6}, 1)
	if err != nil || got.Uint64() != 750_000*2e6+4e9 {
		t.Fatalf("recent fee not used: cost %v err %v, want 1504000000000", got, err)
	}
	// 151 blocks later the old fee is too old: the error comes back
	ctx, cancel := context.WithTimeout(context.Background(), 50_000_000)
	defer cancel()
	if _, err := g.CostWei(ctx, chain.Header{Number: 252, Hash: "0xdd", BaseFee: 2e6}, 1); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a fee 152 blocks old must not be used: %v", err)
	}
	// and without any known fee: the error, at once
	g2 := m1Gas{rpc: n, mc: g.mc, gasOracle: g.gasOracle, gasUsed: 750_000, txBytes: 600, l1: &l1FeeCache{wait: 20_000_000}}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 50_000_000)
	defer cancel2()
	if _, err := g2.CostWei(ctx2, chain.Header{Number: 300, Hash: "0xee", BaseFee: 1e6}, 1); err == nil {
		t.Fatal("no fee known and no answer: must be an error")
	}
}
