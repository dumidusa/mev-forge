package chain

import (
	"context"
	"errors"
	"fmt"
	"sync"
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
	// FetchByNumber (optional, 2026-11-07): a gap of several blocks (a slow start-up, a stalled RPC) is filled
	// by number, Parallel requests at a time, then checked hash by hash; any error or mismatch falls back to the
	// parent-hash walk. The first live run on a free RPC was ~780 blocks behind after the snapshot and walked
	// them one by one, backwards: 3,412 calls in 10 min and still not caught up (OBSERVED).
	FetchByNumber func(ctx context.Context, n uint64) (Header, error)
	Parallel      int // 0 = 4
	// FetchRange (optional, 2026-11-07): Base makes 5 blocks/s (200 ms, OBSERVED), so one header per block is
	// already more calls than a free RPC allows. It returns the headers tip+1 .. head-1 built from ONE ranged
	// eth_getLogs (block hash + blockTimestamp of each log), each Parent = the previous one's hash; only the
	// newest link (head.Parent) is a real check. Any error or mismatch falls back to FetchByNumber.
	FetchRange func(ctx context.Context, tip, head Header) ([]Header, error)
	RangeOK    int // gaps filled by FetchRange (for the report)

	byNum   map[uint64]Header
	tip     uint64
	fetched map[string]Header // headers fetched but not linked yet (a failed walk is not repeated from zero)
	// gapNum: gap headers already fetched by number. 2026-11-07 Oracle + dRPC free (-rps 8): ONE throttled call
	// out of ~1,000 made fillGap give up, the walk then failed on the same throttle, and the next head fetched the
	// whole gap again: 5,265 eth_getBlockByNumber in 15 min, 0 blocks followed (OBSERVED). Now each head only
	// fetches what is still missing, so a throttled gap fill always makes progress.
	gapNum map[uint64]Header
}

func NewTracker(keep uint64, fetch func(context.Context, string) (Header, error)) *Tracker {
	return &Tracker{Keep: keep, Fetch: fetch, byNum: map[uint64]Header{}, fetched: map[string]Header{}, gapNum: map[uint64]Header{}}
}

// remember keeps a fetched header for a later walk (bounded: cleared when it grows past Keep).
func (t *Tracker) remember(h Header) {
	if t.fetched == nil || uint64(len(t.fetched)) > t.Keep {
		t.fetched = map[string]Header{}
	}
	t.fetched[h.Hash] = h
}

// fillGap fetches tip+1 .. h.Number-1 by number in parallel and returns them oldest first, only if they form one
// chain from our tip to h (else nil: the caller walks parent hashes, which also handles a reorg).
func (t *Tracker) fillGap(ctx context.Context, h Header) []Header {
	from, to := t.tip+1, h.Number-1
	if h.Number <= t.tip+1 || to-from+1 > t.Keep {
		return nil
	}
	if t.FetchRange != nil {
		if hs, err := t.FetchRange(ctx, t.byNum[t.tip], h); err == nil && linked(t.byNum[t.tip], hs, h, from) {
			t.RangeOK++
			for i := range hs {
				hs[i].SeenAt = h.SeenAt
			}
			return hs
		}
	}
	if t.FetchByNumber == nil {
		return nil
	}
	par := t.Parallel
	if par <= 0 {
		par = 4
	}
	if t.gapNum == nil {
		t.gapNum = map[uint64]Header{}
	}
	for k := range t.gapNum { // bounded: only the current gap is kept
		if k < from || k > to {
			delete(t.gapNum, k)
		}
	}
	n := int(to - from + 1)
	out := make([]Header, n)
	errs := make([]error, n)
	sem := make(chan struct{}, par)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		if g, ok := t.gapNum[from+uint64(i)]; ok {
			out[i] = g
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			out[i], errs[i] = t.FetchByNumber(ctx, from+uint64(i))
		}(i)
	}
	wg.Wait()
	failed := false
	for i := range out { // keep every success, also after a failure: the next head fetches only the rest
		if errs[i] != nil {
			failed = true
			continue
		}
		if out[i].Number == from+uint64(i) {
			t.gapNum[out[i].Number] = out[i]
			t.remember(out[i]) // the hash walk below finds them too
		}
	}
	if failed {
		return nil // the walk fetches only the missing parents by hash; if it fails too, the next head retries
	}
	prev := t.byNum[t.tip]
	for i := range out {
		if out[i].Number != from+uint64(i) || out[i].Parent != prev.Hash {
			t.gapNum = map[uint64]Header{} // a node behind / on another fork, or our tip was reorged: the hash walk decides
			return nil
		}
		out[i].SeenAt = h.SeenAt
		prev = out[i]
	}
	if h.Parent != prev.Hash {
		t.gapNum = map[uint64]Header{}
		return nil
	}
	t.gapNum = map[uint64]Header{}
	return out
}

// linked: hs are from, from+1, … and form one chain from tip to head
func linked(tip Header, hs []Header, head Header, from uint64) bool {
	if uint64(len(hs)) != head.Number-from {
		return false
	}
	prev := tip
	for i, x := range hs {
		if x.Number != from+uint64(i) || x.Parent != prev.Hash || x.Hash == "" {
			return false
		}
		prev = x
	}
	return head.Parent == prev.Hash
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

	if gap := t.fillGap(ctx, h); gap != nil {
		var ch Change
		for _, g := range gap {
			t.put(g)
			ch.Applied = append(ch.Applied, g)
		}
		t.put(h)
		ch.Applied = append(ch.Applied, h)
		t.tip = h.Number
		return ch, nil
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
		p, ok := t.fetched[cur.Parent]
		if !ok {
			var err error
			if p, err = t.Fetch(ctx, cur.Parent); err != nil {
				return Change{}, fmt.Errorf("fetch parent of %d: %w", cur.Number, err)
			}
			t.remember(p)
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
