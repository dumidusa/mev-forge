package chain

import (
	"context"
	"errors"
	"fmt"
)

// ErrTooDeep means the new head does not link to any block we still keep:
// the caller must resync its state from scratch.
var ErrTooDeep = errors.New("reorg deeper than tracked window")

// Change is what one new head did to our view of the chain.
// State built from Reverted blocks must be rolled back (newest first)
// before Applied blocks are processed (oldest first).
type Change struct {
	Reverted []Header // old blocks no longer canonical, newest first
	Applied  []Header // new canonical blocks, oldest first
}

// Tracker keeps the last Keep canonical headers and turns each new head
// into a Change. Not safe for concurrent use: one goroutine owns it.
type Tracker struct {
	Keep  uint64
	Fetch func(ctx context.Context, hash string) (Header, error) // header by hash, used for gaps and reorgs

	byNum map[uint64]Header
	tip   uint64
}

func NewTracker(keep uint64, fetch func(context.Context, string) (Header, error)) *Tracker {
	return &Tracker{Keep: keep, Fetch: fetch, byNum: map[uint64]Header{}}
}

// Tip returns the newest canonical header (zero Header before the first one).
func (t *Tracker) Tip() Header { return t.byNum[t.tip] }

// Add handles a new head. Gaps (missed heads) and reorgs are filled by
// walking parent hashes back until the segment links to a block we keep.
func (t *Tracker) Add(ctx context.Context, h Header) (Change, error) {
	if len(t.byNum) == 0 {
		t.put(h)
		return Change{Applied: []Header{h}}, nil
	}
	if h.Number <= t.tip {
		// Duplicate (same head from websocket and poll) or a lagging source.
		// A real same-height reorg is caught by the next head, whose parent
		// walk finds the fork; acting on a lagging node's view would be worse.
		return Change{}, nil
	}

	seg := []Header{h} // newest first while walking back
	cur := h
	for {
		parent, ok := t.byNum[cur.Number-1]
		if ok && parent.Hash == cur.Parent {
			break // linked
		}
		if cur.Number-1+t.Keep <= t.tip || cur.Number == 0 {
			return Change{}, fmt.Errorf("%w: block %d (%s)", ErrTooDeep, h.Number, h.Hash)
		}
		p, err := t.Fetch(ctx, cur.Parent)
		if err != nil {
			return Change{}, fmt.Errorf("fetch parent of %d: %w", cur.Number, err)
		}
		if p.Number != cur.Number-1 || p.Hash != cur.Parent {
			return Change{}, fmt.Errorf("fetched parent %d %s, want %d %s", p.Number, p.Hash, cur.Number-1, cur.Parent)
		}
		p.SeenAt = h.SeenAt
		seg = append(seg, p)
		cur = p
	}

	var ch Change
	for n := t.tip; n >= cur.Number; n-- { // everything from the fork point up is replaced
		ch.Reverted = append(ch.Reverted, t.byNum[n])
		delete(t.byNum, n)
	}
	for i := len(seg) - 1; i >= 0; i-- {
		t.put(seg[i])
		ch.Applied = append(ch.Applied, seg[i])
	}
	t.tip = h.Number
	return ch, nil
}

func (t *Tracker) put(h Header) {
	t.byNum[h.Number] = h
	if h.Number > t.tip {
		t.tip = h.Number
	}
	if h.Number >= t.Keep {
		delete(t.byNum, h.Number-t.Keep)
	}
}
