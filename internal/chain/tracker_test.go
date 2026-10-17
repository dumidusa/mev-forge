package chain

import (
	"context"
	"errors"
	"fmt"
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
