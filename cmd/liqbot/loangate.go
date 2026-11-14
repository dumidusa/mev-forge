package main

// AUDIT A1-1 (docs/AUDIT_2026-11.md): the Liquidator never approves inside a tx (gas); Morpho pulls the
// repaid loan token / the flash loan from an allowance the OWNER sets ONCE per loan token (approveSpender,
// docs/W6_DAY1.md step 4: USDC + WETH). A market with any other loan token would revert at the end of our tx
// (transferFrom), with the whole gas paid. loanGate reads allowance(liquidator, morpho) once per loan token
// and M1 drops the markets that are not approved. It runs in the module goroutine (Simulate), never in the scanner.

import (
	"context"
	"sync"
	"time"

	"github.com/dumidu/mev-sim/internal/sender"
)

// selAllowance = keccak256("allowance(address,address)")[:4] (checked in loangate_test.go).
var selAllowance = []byte{0xdd, 0x62, 0xed, 0x3e}

type loanGate struct {
	rpc        sender.RPC
	liquidator [20]byte
	morpho     [20]byte
	retry      time.Duration    // a "not approved" answer is read again after this (0 = 5 min)
	now        func() time.Time // tests

	mu   sync.Mutex
	seen map[[20]byte]loanSeen
}

type loanSeen struct {
	ok bool
	at time.Time
}

// OK: allowance(liquidator -> morpho) of `loan` is "unlimited" (>= 2^128: the one-time max approval, minus
// whatever was ever pulled). Smaller, zero or unreadable = not ok (fail closed: a skipped market costs $0).
// An ok answer is cached for the run; a not-ok answer is re-read after `retry` (the OWNER may approve later).
func (g *loanGate) OK(ctx context.Context, loan [20]byte) bool {
	ok, _ := g.Check(ctx, loan)
	return ok
}

// Check is OK plus WHY it is not ok: err != nil = the allowance could not be read (RPC), nil = a clear answer.
// Census 2026-11-14: both printed "loan token not approved" (7 x): a lost plan on an approved market looked the
// same as a market the OWNER never approved.
func (g *loanGate) Check(ctx context.Context, loan [20]byte) (bool, error) {
	now := time.Now
	if g.now != nil {
		now = g.now
	}
	retry := g.retry
	if retry == 0 {
		retry = 5 * time.Minute
	}
	g.mu.Lock()
	s, hit := g.seen[loan]
	g.mu.Unlock()
	if hit && (s.ok || now().Sub(s.at) < retry) {
		return s.ok, nil
	}
	data := make([]byte, 4+64)
	copy(data, selAllowance)
	copy(data[16:36], g.liquidator[:])
	copy(data[48:68], g.morpho[:])
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	out, err := ethCall(cctx, g.rpc, loan, data)
	cancel()
	if err != nil {
		// fail closed for THIS plan, but do not cache: one RPC hiccup must not switch off the approved
		// USDC / WETH markets for `retry` (review 2026-11-10); the next plan reads it again
		return false, err
	}
	ok := false
	if len(out) == 32 {
		for _, b := range out[:16] { // any bit at or above 2^128
			if b != 0 {
				ok = true
				break
			}
		}
	}
	g.mu.Lock()
	if g.seen == nil {
		g.seen = map[[20]byte]loanSeen{}
	}
	g.seen[loan] = loanSeen{ok: ok, at: now()}
	g.mu.Unlock()
	return ok, nil
}
