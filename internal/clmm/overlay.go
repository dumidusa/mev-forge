package clmm

// X9 = D4 (sale side): speculative pool state from Flashblocks. The book holds the last SEALED block; the
// pendingLogs stream shows the next block's Swap / Mint / Burn logs ~0.2-0.4 s before it seals. Speculate
// copies only the pools those logs touch and applies them in order: quotes at the PENDING state (in a crash
// the same Flashblock carries the big dumps, so the sealed-state quote is too optimistic). Rollback is free:
// the overlay is a throwaway; the sealed block is applied to the book as usual.
// Limit: a Slipstream pool keeps the SEALED block's fee (a dynamic fee may move inside the pending block,
// seen 7 times in 120 blocks over 25 pools) - an estimate for EARLY plans, which minProfit + slip still guard.

import (
	"sort"

	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/holiman/uint256"
)

// Overlay is the book + the pending logs of the next block (read-only, built per Flashblock).
type Overlay struct {
	book  *Book
	block uint64               // the sealed block it sits on
	spec  map[string]*Snapshot // touched pools at the pending state (nil value = a log did not fit: unusable)
	Logs  int                  // pending logs applied
}

// Speculate builds an overlay from the pending logs of block Block()+1 (any order; applied by log index).
// Logs of other pools are ignored; the book is not changed.
func (b *Book) Speculate(pending []eth.Log) *Overlay {
	logs := append([]eth.Log(nil), pending...)
	sort.SliceStable(logs, func(i, j int) bool { return logs[i].LogIndex < logs[j].LogIndex })
	b.mu.RLock()
	defer b.mu.RUnlock()
	o := &Overlay{book: b, block: b.block, spec: map[string]*Snapshot{}}
	for _, l := range logs {
		a := key(l.Address)
		p := b.pools[a]
		if p == nil || l.Removed {
			continue
		}
		if p.v2 != nil {
			continue // V2 pools are not speculated (the sealed book answers them)
		}
		s, seen := o.spec[a]
		if !seen {
			if p.dirty {
				o.spec[a] = nil
				continue
			}
			s = p.s.Clone()
			o.spec[a] = s
		}
		if s == nil {
			continue
		}
		changed, err := s.Apply(l)
		if err != nil {
			o.spec[a] = nil // the pending log does not fit our copy: no speculative quote for this pool
			continue
		}
		if changed {
			o.Logs++
		}
	}
	for _, s := range o.spec {
		if s != nil {
			s.index()
		}
	}
	return o
}

// Quote prices a swap at the pending state: a touched pool from its speculative copy, any other from the book.
// ErrStale if the book moved on since the overlay was built (a new sealed block: build a new overlay).
func (o *Overlay) Quote(pool string, amountIn *uint256.Int, zeroForOne bool) (Quote, error) {
	if o.book.Block() != o.block {
		return Quote{}, ErrStale
	}
	s, touched := o.spec[key(pool)]
	if !touched {
		q, _, err := o.book.Quote(pool, amountIn, zeroForOne)
		return q, err
	}
	if s == nil {
		return Quote{}, ErrStale
	}
	return s.ExactIn(amountIn, zeroForOne)
}

// Touched: how many pools the pending logs moved (0 = the overlay quotes exactly like the book).
func (o *Overlay) Touched() int { return len(o.spec) }

// Block is the sealed block the overlay sits on.
func (o *Overlay) Block() uint64 { return o.block }
