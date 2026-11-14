package main

import (
	"context"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dumidu/mev-sim/internal/keccak"
)

func TestAllowanceSelector(t *testing.T) {
	h := keccak.Sum256([]byte("allowance(address,address)"))
	if hex.EncodeToString(h[:4]) != hex.EncodeToString(selAllowance) {
		t.Fatalf("allowance: %x vs keccak %x", selAllowance, h[:4])
	}
}

// allowNode answers allowance(owner, spender) per token (hex word) and counts the calls.
type allowNode struct {
	t       *testing.T
	owner   [20]byte
	spender [20]byte
	word    map[[20]byte]string // token -> 32-byte hex answer ("" = RPC error)
	calls   int
}

func (n *allowNode) Call(_ context.Context, method string, params []any, out any) error {
	n.calls++
	if method != "eth_call" {
		return errors.New("unexpected " + method)
	}
	p := params[0].(map[string]string)
	data, _ := hex.DecodeString(strings.TrimPrefix(p["data"], "0x"))
	if len(data) != 68 || hex.EncodeToString(data[:4]) != hex.EncodeToString(selAllowance) ||
		[20]byte(data[16:36]) != n.owner || [20]byte(data[48:68]) != n.spender {
		n.t.Fatalf("bad allowance call %x", data)
	}
	tok := mustAddr(p["to"])
	w := n.word[tok]
	if w == "" {
		return errors.New("rpc down")
	}
	*out.(*string) = "0x" + w
	return nil
}

// AUDIT A1-1 (hand numbers): USDC has the max allowance (W6_DAY1 step 4) -> OK, read once. EURC was never
// approved (allowance 0) -> NOT ok, re-read only after the retry time. A node error = not ok (fail closed).
func TestLoanGate(t *testing.T) {
	liqC, mor := [20]byte{0x11}, [20]byte{0xbb}
	usdc, eurc, down := [20]byte{0x0c}, [20]byte{0x0e}, [20]byte{0x0d}
	n := &allowNode{t: t, owner: liqC, spender: mor, word: map[[20]byte]string{
		usdc: strings.Repeat("f", 64), eurc: strings.Repeat("0", 64)}}
	now := time.Unix(1_000, 0)
	g := &loanGate{rpc: n, liquidator: liqC, morpho: mor, retry: time.Minute, now: func() time.Time { return now }}
	ctx := context.Background()
	if !g.OK(ctx, usdc) || !g.OK(ctx, usdc) || n.calls != 1 {
		t.Fatalf("max allowance: want ok from one read, calls %d", n.calls)
	}
	if g.OK(ctx, eurc) || g.OK(ctx, eurc) || n.calls != 2 {
		t.Fatalf("allowance 0: want not ok from one read, calls %d", n.calls)
	}
	n.word[eurc] = strings.Repeat("f", 64) // the OWNER approves it later
	now = now.Add(59 * time.Second)
	if g.OK(ctx, eurc) || n.calls != 2 {
		t.Fatal("before the retry time the cached answer stays")
	}
	now = now.Add(2 * time.Second)
	if !g.OK(ctx, eurc) || n.calls != 3 {
		t.Fatal("after the retry time the new allowance is seen")
	}
	if g.OK(ctx, down) {
		t.Fatal("a node error must be not ok (fail closed)")
	}
	// ... but it is not cached: once the node answers (max allowance), the very next plan sees ok
	before := n.calls
	n.word[down] = strings.Repeat("f", 64)
	if !g.OK(ctx, down) || n.calls != before+1 {
		t.Fatalf("an RPC error must not be cached for the retry time (calls %d -> %d)", before, n.calls)
	}
	// a small allowance (1,000 USDC, 1e9 units) is not enough for "any size": treated as not approved
	small := [20]byte{0x0f}
	n.word[small] = strings.Repeat("0", 56) + "3b9aca00"
	if g.OK(ctx, small) {
		t.Fatal("a small allowance must be not ok")
	}
}

// 2026-11-14 live: an RPC error (402 / timeout) made 23 WETH-loan plans say "loan token not approved" although WETH
// IS approved. Check tells the two apart; OK stays fail-closed.
func TestLoanGateCheckSaysWhy(t *testing.T) {
	liqC, mor := [20]byte{0x11}, [20]byte{0xbb}
	weth, down := [20]byte{0x42}, [20]byte{0x0d}
	n := &allowNode{t: t, owner: liqC, spender: mor, word: map[[20]byte]string{weth: strings.Repeat("f", 64)}}
	g := &loanGate{rpc: n, liquidator: liqC, morpho: mor}
	if ok, err := g.Check(context.Background(), weth); !ok || err != nil {
		t.Fatalf("approved: %v %v", ok, err)
	}
	if ok, err := g.Check(context.Background(), down); ok || err == nil {
		t.Fatalf("an RPC error must come back as an error, not as 'not approved': %v %v", ok, err)
	}
}

// Live census 2026-11-14: 7 x "simulate: loan token not approved for Morpho on the Liquidator". The gate answered
// the same "not ok" for "allowance is 0" (the OWNER must approve: $0 lost by skipping) and for "the RPC did not
// answer in 3 s" (an approved USDC / WETH market: a plan lost) - the log could not tell them apart.
// Check returns the read error; an unreadable allowance is still never "ok".
func TestLoanGateTellsUnreadableFromNotApproved(t *testing.T) {
	liqC, mor := [20]byte{0x11}, [20]byte{0xbb}
	eurc, down := [20]byte{0x0e}, [20]byte{0x0d}
	n := &allowNode{t: t, owner: liqC, spender: mor, word: map[[20]byte]string{eurc: strings.Repeat("0", 64)}}
	g := &loanGate{rpc: n, liquidator: liqC, morpho: mor}
	ctx := context.Background()
	if ok, err := g.Check(ctx, eurc); ok || err != nil {
		t.Fatalf("allowance 0 = a clear answer: not approved, no error (got %v, %v)", ok, err)
	}
	if ok, err := g.Check(ctx, down); ok || err == nil {
		t.Fatalf("an unreadable allowance must come back as an error, never ok (got %v, %v)", ok, err)
	}
}
