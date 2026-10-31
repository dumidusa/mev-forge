package dexquote

// X5 step 3: answer Uniswap V3 / Slipstream routes from a local clmm.Book (wei-exact, results/43-local-dex),
// so a sale quote needs no eth_call. Anything the book cannot answer goes to the quoter contracts as before:
//
//   route ── every hop V3 / CL? ── pools known (PoolRouter cache)? ── book at blockHash (or newer)? ── quote
//               no → RPC              no → RPC (+ book loads it)          no → RPC                  ErrRange → RPC
//
// Multi-hop: hop by hop, the next hop's input = this hop's output (= QuoterV2.quoteExactInput).

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"sync/atomic"

	"github.com/dumidu/mev-sim/internal/clmm"
	"github.com/holiman/uint256"
)

// LocalQuoter prices one route without RPC; ok = false sends it to the quoter contract.
type LocalQuoter interface {
	QuoteRoute(ctx context.Context, r Route, amount *uint256.Int, blockHash string) (out *uint256.Int, ok bool)
}

type BookQuoter struct {
	Book  *clmm.Book
	Pools *PoolRouter
	// AllowNewer: a quote asked at block B may use the book's later head (detect quotes in a worker, a block can
	// land meanwhile; the sale executes later anyway). false = only the exact block (the live check).
	AllowNewer bool
	Async      func(f func()) // runs pool look-ups / loads (default: a goroutine; tests run them inline)
	// Pending (X9): the next block's pending logs over the book (detect -spec-dex). A quote at the book's head
	// uses it when set and current (the tx lands after those pending txs); else the book as before.
	Pending atomic.Pointer[clmm.Overlay]
	Spec    atomic.Int64 // quotes answered from the pending overlay

	Local, Miss, NoPool, Stale atomic.Int64 // answered locally / sent to RPC (all reasons / pool not loaded yet / book not at the block)
	// why the rest went to RPC: not a V3 / CL route (Aerodrome V2 ...) · the swap leaves the loaded ticks or the
	// pool runs dry · the pool is reloading or this block's Slipstream fee is not read yet · the book moved on mid-route
	NotCL, Range, Wait, Moved atomic.Int64
	busy                      sync.Map // route keys + pools already being resolved / loaded
}

func less(a, b Addr) bool { return bytes.Compare(a[:], b[:]) < 0 }

func (x *BookQuoter) miss() (*uint256.Int, bool) { x.Miss.Add(1); return nil, false }

func (x *BookQuoter) async(f func()) {
	if x.Async != nil {
		x.Async(f)
		return
	}
	go f()
}

// QuoteRoute never calls the RPC itself: a route whose pools are not cached / loaded yet is a miss, and its pools
// are looked up and loaded in the background (once), so the next quote of that route is local.
func (x *BookQuoter) QuoteRoute(ctx context.Context, r Route, amount *uint256.Int, blockHash string) (*uint256.Int, bool) {
	if r.Venue == nil || (r.Venue.Kind != V3 && r.Venue.Kind != CL && r.Venue.Kind != Solidly) || len(r.Hops) == 0 ||
		amount == nil || amount.IsZero() {
		x.NotCL.Add(1)
		return x.miss()
	}
	pools, ok := x.Pools.Cached(r)
	if !ok {
		x.NoPool.Add(1)
		x.prepare(r)
		return x.miss()
	}
	head, ok := x.Book.At(blockHash, x.AllowNewer)
	if !ok {
		x.Stale.Add(1)
		return x.miss()
	}
	if r.Venue.Kind == Solidly { // Aerodrome V2: reserves from Sync logs, fee read every block
		return x.quoteV2(r, pools, amount, head)
	}
	if ov := x.Pending.Load(); ov != nil && ov.Block() == head {
		if out, ok := x.quoteOverlay(ov, r, pools, amount); ok {
			x.Spec.Add(1)
			x.Local.Add(1)
			return out, true
		}
	}
	in := amount
	for i, h := range r.Hops {
		pool := pools[i].String()
		q, at, err := x.Book.Quote(pool, in, less(h.In, h.Out)) // token0 = the lower address
		if err == clmm.ErrUnknownPool {
			x.NoPool.Add(1)
			x.prepare(r)
			return x.miss()
		}
		switch {
		case errors.Is(err, clmm.ErrStale):
			x.Wait.Add(1)
			return x.miss()
		case err != nil || q.In == nil || !q.In.Eq(in): // ErrRange, a partial fill, maths refusal
			x.Range.Add(1)
			return x.miss()
		case at != head:
			x.Moved.Add(1)
			return x.miss()
		}
		in = q.Out
	}
	x.Local.Add(1)
	return in, true
}

// prepare looks up the route's pools (one getPool multicall) and loads each into the book, once per route.
// A failed look-up / load is retried at a later miss; "no pool at this key" is final.
func (x *BookQuoter) prepare(r Route) {
	key := "route:" + r.Key() // the key names the venue too
	if _, busy := x.busy.LoadOrStore(key, true); busy {
		return
	}
	x.async(func() {
		ctx := context.Background()
		pools, err := x.Pools.Pools(ctx, r)
		if err != nil {
			if !errors.Is(err, ErrNoPool) {
				x.busy.Delete(key)
			}
			return // this route stays on the quoter contract
		}
		for _, p := range pools {
			if x.Book.Has(p.String()) {
				continue
			}
			if _, busy := x.busy.LoadOrStore(p.String(), true); busy {
				continue
			}
			add := func() error { return x.Book.AddPool(ctx, p.String(), r.Venue.Kind == CL) } // Slipstream fee: every block
			if r.Venue.Kind == Solidly {
				add = func() error { return x.Book.AddV2(ctx, p.String()) }
			}
			if err := add(); err != nil {
				x.busy.Delete(p.String())
				x.busy.Delete(key)
			}
		}
	})
}

func (x *BookQuoter) quoteOverlay(ov *clmm.Overlay, r Route, pools []Addr, amount *uint256.Int) (*uint256.Int, bool) {
	in := amount
	for i, h := range r.Hops {
		q, err := ov.Quote(pools[i].String(), in, less(h.In, h.Out))
		if err != nil || q.In == nil || !q.In.Eq(in) {
			return nil, false
		}
		in = q.Out
	}
	return in, true
}

func (x *BookQuoter) quoteV2(r Route, pools []Addr, amount *uint256.Int, head uint64) (*uint256.Int, bool) {
	in := amount
	for i, h := range r.Hops {
		out, at, err := x.Book.QuoteV2(pools[i].String(), in, less(h.In, h.Out))
		switch {
		case errors.Is(err, clmm.ErrUnknownPool):
			x.NoPool.Add(1)
			x.prepare(r)
			return x.miss()
		case errors.Is(err, clmm.ErrStale):
			x.Wait.Add(1)
			return x.miss()
		case err != nil || out == nil:
			x.Range.Add(1) // the pool would revert (maths / empty side)
			return x.miss()
		case at != head:
			x.Moved.Add(1)
			return x.miss()
		}
		in = out
	}
	x.Local.Add(1)
	return in, true
}
