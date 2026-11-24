// Package strategy is the plug-in layer of the bot core (W5.0b).
//
// Every money module (M1 liquidations, M3 Base arb, M4 ETH rate arb, ...) implements Strategy:
//
//	Detect   cheap pre-filter on an event (float maths allowed) -> candidate Opportunities
//	Simulate exact check (integer maths, the protocol's rounding) -> a Plan with the NET profit
//	Build    calldata + gas for the Plan -> a Tx the core can sign and send
//
// The Runner owns the safety rules, so a module cannot skip them: every module is OFF and in
// dry-run by default, and has its own size cap, daily gas / loss caps, kill switch and P&L.
// Money is int64 US cents everywhere in this package (no float for amounts, guidelines §2).
package strategy

import (
	"context"
	"time"
)

// EventKind says what woke the core up.
type EventKind uint8

const (
	NewBlock     EventKind = iota + 1 // a sealed block
	Flashblock                        // a Base Flashblock (pre-confirmation, ~200 ms)
	OracleUpdate                      // a price feed changed (AnswerUpdated / pull update)
	PendingSwap                       // a swap seen before inclusion (backrun trigger)
)

func (k EventKind) String() string {
	switch k {
	case NewBlock:
		return "block"
	case Flashblock:
		return "flashblock"
	case OracleUpdate:
		return "oracle"
	case PendingSwap:
		return "swap"
	}
	return "unknown"
}

// Event is one trigger. Payload carries chain-specific data (logs, the update's tx, ...).
type Event struct {
	Chain   string
	Kind    EventKind
	Block   uint64
	Seen    time.Time // when the core received it (stage timestamps start here)
	Payload any
}

// Opportunity is a Detect candidate. Key must be stable for the same chance (e.g. market+borrower),
// so the Runner does not simulate the same thing twice in one event.
type Opportunity struct {
	Module      string
	Chain       string
	Key         string
	Block       uint64
	EstNetCents int64 // pre-filter estimate (ESTIMATED); Simulate gives the exact number
	Payload     any

	// Waiting: this chance can only become a validity (waiting) tx. Under Limits.ValidityOnly every other one is
	// refused BEFORE Simulate (AUDIT 2026-11-24: it was refused after it, so each normal hit of a crash spent DEX
	// quotes + an L1 fee read on the module's urgent RPC client, in front of the waiting plans that can still win).
	Waiting bool

	// Groups are the positions this chance touches (O5 cooldown unit, e.g. "market:borrower" for each
	// borrower of a batch). Empty = the Key alone. A group that reverted recently is skipped by the Runner.
	Groups []string
}

// Plan is a simulated, sized chance: the exact NET profit and the exposure the caps are checked on.
type Plan struct {
	Opp          Opportunity
	NetCents     int64  // after collateral sale / swap, flash fee, gas and bid (EXACT at the sim state)
	SizeCents    int64  // value at risk in the tx (repaid debt / traded notional)
	GasCostCents int64  // gas + L1 data fee we pay if it lands (incl. TipCents)
	TipCents     int64  // the bid part of GasCostCents (priority fee x gas)
	GasUnits     uint64 // the L2 gas GasCostCents is priced for (0 = unknown: the worst case is the whole cost)
	// Waiting = a validity tx: parked in the sequencer, it lands only when its trigger fires; a lost race never
	// lands and costs $0, and a win pays gas + tip out of its own profit (the contract's minProfit floor)
	Waiting bool
	Payload any
}

// Tx is what the core signs and sends. Calldata is hand-encoded by the module (no reflection ABI).
type Tx struct {
	To             [20]byte
	Data           []byte
	GasLimit       uint64
	MaxPriorityWei uint64 // priority fee per gas (the bid on Base / validity txs)
	Deadline       uint64 // block or timestamp after which the contract must revert
	Plan           Plan
	Cond           any // sender-specific inclusion conditions (validity.Cond); nil = a normal tx
}

// Strategy is one money module.
type Strategy interface {
	Name() string
	Detect(ctx context.Context, ev Event) []Opportunity
	Simulate(ctx context.Context, o Opportunity) (Plan, error)
	Build(ctx context.Context, p Plan) (Tx, error)
}

// Sender hands a Tx to the chain (normal tx, validity tx, bundle ...). Only called when a module is
// live (DryRun = false); the result comes back later through Runner.Record.
type Sender interface {
	Send(ctx context.Context, module string, tx Tx) error
}
