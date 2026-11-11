package chain

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

var zeroTime time.Time

// fakeChain holds every header ever produced (all forks), by hash.
type fakeChain struct {
	byHash  map[string]Header
	fetches int
}

func newFake() *fakeChain { return &fakeChain{byHash: map[string]Header{}} }

// add makes header n on fork f with the given parent hash.
func (c *fakeChain) add(n uint64, fork, parent string) Header {
	h := Header{Number: n, Hash: fmt.Sprintf("0x%s%d", fork, n), Parent: parent, Timestamp: 1000 + 2*n}
	c.byHash[h.Hash] = h
	return h
}

func (c *fakeChain) fetch(_ context.Context, hash string) (Header, error) {
	c.fetches++
	h, ok := c.byHash[hash]
	if !ok {
		return Header{}, errors.New("not found")
	}
	return h, nil
}

// line builds blocks from..to on fork f on top of parent.
func (c *fakeChain) line(from, to uint64, fork, parent string) []Header {
	var out []Header
	for n := from; n <= to; n++ {
		h := c.add(n, fork, parent)
		out = append(out, h)
		parent = h.Hash
	}
	return out
}

func nums(hs []Header) []uint64 {
	var out []uint64
	for _, h := range hs {
		out = append(out, h.Number)
	}
	return out
}

func eq(a []uint64, b ...uint64) bool { return fmt.Sprint(a) == fmt.Sprint(b) }

func TestExtendAndDuplicate(t *testing.T) {
	c := newFake()
	a := c.line(100, 102, "a", "0xgenesis")
	tr := NewTracker(64, c.fetch)
	ctx := context.Background()
	for _, h := range a {
		ch, err := tr.Add(ctx, h)
		if err != nil || len(ch.Reverted) != 0 || !eq(nums(ch.Applied), h.Number) {
			t.Fatalf("block %d: %+v %v", h.Number, ch, err)
		}
	}
	ch, _ := tr.Add(ctx, a[2]) // same head again (poll after websocket)
	if len(ch.Applied)+len(ch.Reverted) != 0 {
		t.Fatalf("duplicate changed state: %+v", ch)
	}
	if c.fetches != 0 {
		t.Fatalf("fetched %d headers on a straight chain", c.fetches)
	}
}

func TestGapIsFilled(t *testing.T) {
	c := newFake()
	a := c.line(100, 105, "a", "0xgenesis")
	tr := NewTracker(64, c.fetch)
	ctx := context.Background()
	tr.Add(ctx, a[0])
	ch, err := tr.Add(ctx, a[5]) // missed 101..104 (websocket dropped messages)
	if err != nil {
		t.Fatal(err)
	}
	if len(ch.Reverted) != 0 || !eq(nums(ch.Applied), 101, 102, 103, 104, 105) || c.fetches != 4 {
		t.Fatalf("change %+v, fetches %d", ch, c.fetches)
	}
}

func TestReorg(t *testing.T) {
	// 100..103 on fork a, then fork b replaces 102..103 and adds 104:
	//   100 - 101 - 102a - 103a
	//            \- 102b - 103b - 104b
	c := newFake()
	a := c.line(100, 103, "a", "0xgenesis")
	b := c.line(102, 104, "b", a[1].Hash)
	tr := NewTracker(64, c.fetch)
	ctx := context.Background()
	for _, h := range a {
		tr.Add(ctx, h)
	}
	ch, err := tr.Add(ctx, b[2])
	if err != nil {
		t.Fatal(err)
	}
	if !eq(nums(ch.Reverted), 103, 102) || ch.Reverted[0].Hash != a[3].Hash {
		t.Fatalf("reverted %+v", ch.Reverted)
	}
	if !eq(nums(ch.Applied), 102, 103, 104) || ch.Applied[0].Hash != b[0].Hash {
		t.Fatalf("applied %+v", ch.Applied)
	}
	if tr.Tip().Hash != b[2].Hash {
		t.Fatalf("tip %+v", tr.Tip())
	}
}

func TestSameHeightForkIgnoredUntilItWins(t *testing.T) {
	c := newFake()
	a := c.line(100, 102, "a", "0xgenesis")
	b := c.line(102, 103, "b", a[1].Hash)
	tr := NewTracker(64, c.fetch)
	ctx := context.Background()
	for _, h := range a {
		tr.Add(ctx, h)
	}
	if ch, _ := tr.Add(ctx, b[0]); len(ch.Applied)+len(ch.Reverted) != 0 {
		t.Fatalf("same-height fork changed state: %+v", ch)
	}
	ch, err := tr.Add(ctx, b[1])
	if err != nil || !eq(nums(ch.Reverted), 102) || !eq(nums(ch.Applied), 102, 103) {
		t.Fatalf("change %+v err %v", ch, err)
	}
}

func TestTooDeep(t *testing.T) {
	c := newFake()
	a := c.line(100, 110, "a", "0xgenesis")
	b := c.line(101, 111, "b", a[0].Hash) // forks at 101, 10 blocks back
	tr := NewTracker(4, c.fetch)          // keep only 4 blocks
	ctx := context.Background()
	for _, h := range a {
		tr.Add(ctx, h)
	}
	if _, err := tr.Add(ctx, b[len(b)-1]); !errors.Is(err, ErrTooDeep) {
		t.Fatalf("err = %v, want ErrTooDeep", err)
	}
}

func TestParseHeader(t *testing.T) {
	h, err := ParseHeader([]byte(`{"number":"0x324a6b4","hash":"0xAB","parentHash":"0xCD","timestamp":"0x6712f0a0","logsBloom":"0x00"}`), zeroTime)
	if err != nil {
		t.Fatal(err)
	}
	// 0x324a6b4 = 52733620, 0x6712f0a0 = 1729294496 (hand-converted)
	if h.Number != 52733620 || h.Timestamp != 1729294496 || h.Hash != "0xab" || h.Parent != "0xcd" {
		t.Fatalf("%+v", h)
	}
	if _, err := ParseHeader([]byte(`{"hash":"0xab"}`), zeroTime); err == nil {
		t.Fatal("expected error for header without number")
	}
}

// byNumber serves the canonical header at each height of the given line (the "node's" view).
func byNumber(line []Header, calls *int, failAt uint64) func(context.Context, uint64) (Header, error) {
	idx := map[uint64]Header{}
	for _, h := range line {
		idx[h.Number] = h
	}
	var mu sync.Mutex // fillGap calls this from Parallel goroutines (AUDIT A6-2: the bare counter was a data race)
	return func(_ context.Context, n uint64) (Header, error) {
		mu.Lock()
		*calls++
		mu.Unlock()
		if n == failAt {
			return Header{}, errors.New("rate limit")
		}
		h, ok := idx[n]
		if !ok {
			return Header{}, errors.New("not found")
		}
		return h, nil
	}
}

// 2026-11-07: a slow start-up left the bot ~780 blocks behind; the gap is now filled by number, in parallel,
// checked hash by hash, with no parent-hash walk.
func TestGapFilledByNumber(t *testing.T) {
	c := newFake()
	a := c.line(100, 150, "a", "0xgenesis")
	tr := NewTracker(64, c.fetch)
	byNum := 0
	tr.FetchByNumber, tr.Parallel = byNumber(a, &byNum, 0), 3
	tr.Add(context.Background(), a[0])
	ch, err := tr.Add(context.Background(), a[50]) // head 150, tip 100: blocks 101..149 missing
	if err != nil {
		t.Fatal(err)
	}
	if len(ch.Applied) != 50 || ch.Applied[0].Number != 101 || ch.Applied[49].Number != 150 || len(ch.Reverted) != 0 {
		t.Fatalf("applied %v reverted %v", nums(ch.Applied), nums(ch.Reverted))
	}
	if byNum != 49 || c.fetches != 0 {
		t.Fatalf("by number %d (want 49), by hash %d (want 0)", byNum, c.fetches)
	}
	if tr.Tip().Number != 150 {
		t.Fatalf("tip %d", tr.Tip().Number)
	}
}

// a failed by-number fetch, or a node on another fork, falls back to the hash walk (which also handles reorgs)
func TestGapFallsBackToHashWalk(t *testing.T) {
	c := newFake()
	a := c.line(100, 110, "a", "0xgenesis")
	tr := NewTracker(64, c.fetch)
	byNum := 0
	tr.FetchByNumber = byNumber(a, &byNum, 105) // block 105 by number fails
	tr.Add(context.Background(), a[0])
	ch, err := tr.Add(context.Background(), a[10])
	if err != nil || len(ch.Applied) != 10 {
		t.Fatalf("applied %v err %v", nums(ch.Applied), err)
	}
	if c.fetches == 0 {
		t.Fatal("expected the hash walk after a by-number failure")
	}

	// reorg: our tip 110a is replaced; the node serves fork b by number, which does not link to 110a
	c2 := newFake()
	base := c2.line(100, 108, "a", "0xgenesis")
	oldTip := c2.line(109, 110, "a", base[8].Hash)
	fork := c2.line(109, 115, "b", base[8].Hash)
	tr2 := NewTracker(64, c2.fetch)
	n2 := 0
	tr2.FetchByNumber = byNumber(append(append([]Header{}, base...), fork...), &n2, 0)
	tr2.Add(context.Background(), base[0])
	for _, h := range base[1:] {
		tr2.Add(context.Background(), h)
	}
	for _, h := range oldTip {
		tr2.Add(context.Background(), h)
	}
	ch2, err := tr2.Add(context.Background(), fork[6]) // head 115b
	if err != nil {
		t.Fatal(err)
	}
	if !eq(nums(ch2.Reverted), 110, 109) || !eq(nums(ch2.Applied), 109, 110, 111, 112, 113, 114, 115) {
		t.Fatalf("reverted %v applied %v", nums(ch2.Reverted), nums(ch2.Applied))
	}
}

// a hash walk that fails half way does not fetch the same parents again on the next head
func TestFailedWalkReusesFetched(t *testing.T) {
	c := newFake()
	a := c.line(100, 120, "a", "0xgenesis")
	broken := a[10].Hash // block 110 cannot be fetched the first time
	tries := 0
	fetch := func(ctx context.Context, hash string) (Header, error) {
		if hash == broken && tries == 0 {
			tries++
			return Header{}, errors.New("timeout")
		}
		return c.fetch(ctx, hash)
	}
	tr := NewTracker(64, fetch)
	tr.Add(context.Background(), a[0])
	if _, err := tr.Add(context.Background(), a[20]); err == nil {
		t.Fatal("first walk should fail at block 110")
	}
	first := c.fetches // 119..111 fetched by hash
	if _, err := tr.Add(context.Background(), a[20]); err != nil {
		t.Fatal(err)
	}
	if again := c.fetches - first; again != 10 { // only 110..101 are new; 119..111 come from the cache
		t.Fatalf("second walk fetched %d by hash, want 10", again)
	}
	if tr.Tip().Number != 120 {
		t.Fatalf("tip %d", tr.Tip().Number)
	}
}

// 2026-11-07 Oracle + dRPC free: under throttling one failed call made the whole gap be fetched again on every
// head (5,265 eth_getBlockByNumber in 15 min, 0 blocks followed). Now each retry fetches only what is missing.
func TestThrottledGapMakesProgress(t *testing.T) {
	c := newFake()
	a := c.line(100, 200, "a", "0xgenesis")
	idx := map[uint64]Header{}
	for _, h := range a {
		idx[h.Number] = h
	}
	calls, round := 0, 0
	byNum := func(_ context.Context, n uint64) (Header, error) {
		calls++
		if round == 0 && n%10 == 3 { // first round: every 10th block is throttled
			return Header{}, errors.New("429")
		}
		return idx[n], nil
	}
	hashDown := true
	fetch := func(ctx context.Context, hash string) (Header, error) {
		if hashDown {
			return Header{}, errors.New("429")
		}
		return c.fetch(ctx, hash)
	}
	tr := NewTracker(4096, fetch)
	tr.FetchByNumber, tr.Parallel = byNum, 1
	tr.Add(context.Background(), a[0])
	if _, err := tr.Add(context.Background(), a[100]); err == nil { // head 200: gap 101..199, 10 throttled, walk throttled
		t.Fatal("first try should fail (throttled)")
	}
	if calls != 99 {
		t.Fatalf("first try %d by-number calls, want 99", calls)
	}
	round, calls = 1, 0
	ch, err := tr.Add(context.Background(), a[100])
	if err != nil {
		t.Fatal(err)
	}
	if calls != 10 {
		t.Fatalf("retry fetched %d by number, want only the 10 missing", calls)
	}
	if len(ch.Applied) != 100 || ch.Applied[0].Number != 101 || tr.Tip().Number != 200 {
		t.Fatalf("applied %d, tip %d", len(ch.Applied), tr.Tip().Number)
	}
}

// a by-number failure plus a working hash walk: the walk fetches only the failed block by hash
func TestWalkUsesGapFetches(t *testing.T) {
	c := newFake()
	a := c.line(100, 150, "a", "0xgenesis")
	tr := NewTracker(64, c.fetch)
	n := 0
	tr.FetchByNumber, tr.Parallel = byNumber(a, &n, 140), 1
	tr.Add(context.Background(), a[0])
	ch, err := tr.Add(context.Background(), a[50])
	if err != nil || len(ch.Applied) != 50 {
		t.Fatalf("applied %v err %v", nums(ch.Applied), err)
	}
	if c.fetches != 1 {
		t.Fatalf("hash walk fetched %d, want 1 (only block 140)", c.fetches)
	}
}
