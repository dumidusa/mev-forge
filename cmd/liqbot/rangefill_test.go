package main

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/eth"
)

// a chain of blocks 100..110; hash "0xh<n>", 5 blocks per unix second like Base
func rangeChain() map[uint64]chain.Header {
	hs := map[uint64]chain.Header{}
	for n := uint64(100); n <= 110; n++ {
		hs[n] = chain.Header{Number: n, Hash: fmt.Sprintf("0xh%d", n), Parent: fmt.Sprintf("0xh%d", n-1), Timestamp: 1000 + n/5}
	}
	return hs
}

func rangeLogs(hs map[uint64]chain.Header, skip map[uint64]bool, noTS bool) getLogsRange {
	return func(_ context.Context, from, to uint64) ([]eth.Log, error) {
		var out []eth.Log
		for n := from; n <= to; n++ {
			if skip[n] {
				continue
			}
			ts := hs[n].Timestamp
			if noTS {
				ts = 0
			}
			for i := uint64(2); i > 0; i-- { // out of order on purpose: sorted by log index
				out = append(out, eth.Log{BlockNumber: n, BlockHash: hs[n].Hash, BlockTimestamp: ts, LogIndex: i - 1, Address: "0xa"})
			}
		}
		return out, nil
	}
}

func TestRangeHeaders(t *testing.T) {
	hs := rangeChain()
	byNum := func(_ context.Context, n uint64) (chain.Header, error) { return hs[n], nil }
	b := &blockLogs{WholeBlock: true}
	var st rangeStats
	out, err := b.rangeHeaders(context.Background(), hs[100], hs[110], 4, rangeLogs(hs, nil, false), byNum, &st)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 9 || out[0].Number != 101 || out[8].Number != 109 {
		t.Fatalf("headers %d", len(out))
	}
	for _, h := range out {
		if h != (chain.Header{Number: h.Number, Hash: hs[h.Number].Hash, Parent: hs[h.Number].Parent, Timestamp: hs[h.Number].Timestamp}) {
			t.Fatalf("block %d: %+v want %+v", h.Number, h, hs[h.Number])
		}
	}
	if st.Calls != 3 || st.ByNumber != 0 { // 101..104, 105..108, 109..110
		t.Fatalf("calls %d by number %d", st.Calls, st.ByNumber)
	}
	if l := b.ahead["0xh110"]; len(l) != 2 || l[0].LogIndex != 0 { // the head's logs are kept too, sorted
		t.Fatalf("head logs %v", l)
	}
	tr := chain.NewTracker(64, func(context.Context, string) (chain.Header, error) { return chain.Header{}, errors.New("no walk") })
	tr.FetchRange = func(c context.Context, tip, head chain.Header) ([]chain.Header, error) {
		return b.rangeHeaders(c, tip, head, 4, rangeLogs(hs, nil, false), byNum, &st)
	}
	tr.Add(context.Background(), hs[100])
	ch, err := tr.Add(context.Background(), hs[110])
	if err != nil || len(ch.Applied) != 10 || tr.RangeOK != 1 {
		t.Fatalf("tracker applied %d err %v rangeOK %d", len(ch.Applied), err, tr.RangeOK)
	}
}

// a block with no logs (or a lagging node that lacks it) is never taken as empty: exact header by number,
// its logs are left for the by-hash fetch. No blockTimestamp -> header by number, logs kept.
func TestRangeHeadersGaps(t *testing.T) {
	hs := rangeChain()
	calls := 0
	byNum := func(_ context.Context, n uint64) (chain.Header, error) { calls++; return hs[n], nil }
	b := &blockLogs{WholeBlock: true}
	var st rangeStats
	out, err := b.rangeHeaders(context.Background(), hs[100], hs[106], 10, rangeLogs(hs, map[uint64]bool{103: true}, false), byNum, &st)
	if err != nil || len(out) != 5 || calls != 1 || st.ByNumber != 1 {
		t.Fatalf("out %d err %v by number %d", len(out), err, calls)
	}
	if _, ok := b.ahead["0xh103"]; ok {
		t.Fatal("block 103 had no logs in the answer: must be fetched by hash, not stored as empty")
	}
	b2 := &blockLogs{WholeBlock: true}
	var st2 rangeStats
	out, err = b2.rangeHeaders(context.Background(), hs[100], hs[104], 10, rangeLogs(hs, nil, true), byNum, &st2)
	if err != nil || len(out) != 3 || !st2.NoTimestamp || st2.ByNumber != 3 || len(b2.ahead["0xh102"]) != 2 {
		t.Fatalf("no-timestamp: out %d err %v %+v", len(out), err, st2)
	}
	// a wrong hash for the head-1 link -> the tracker refuses the range (falls back)
	bad := rangeChain()
	bad[109] = chain.Header{Number: 109, Hash: "0xfork109", Parent: "0xh108", Timestamp: 1021}
	b3 := &blockLogs{WholeBlock: true}
	tr := chain.NewTracker(64, func(context.Context, string) (chain.Header, error) { return chain.Header{}, errors.New("walk") })
	tr.FetchRange = func(c context.Context, tip, head chain.Header) ([]chain.Header, error) {
		return b3.rangeHeaders(c, tip, head, 10, rangeLogs(bad, nil, false), byNum, &st)
	}
	tr.Add(context.Background(), hs[100])
	if _, err := tr.Add(context.Background(), hs[110]); err == nil || tr.RangeOK != 0 {
		t.Fatalf("a range that does not link to the head must be refused (err %v)", err)
	}
}

// an answer that is too big / times out: the range is halved and retried
func TestRangeHeadersSplit(t *testing.T) {
	hs := rangeChain()
	byNum := func(_ context.Context, n uint64) (chain.Header, error) { return hs[n], nil }
	inner := rangeLogs(hs, nil, false)
	get := func(c context.Context, from, to uint64) ([]eth.Log, error) {
		if to-from+1 > 3 {
			return nil, errors.New("response too large")
		}
		return inner(c, from, to)
	}
	b := &blockLogs{WholeBlock: true}
	var st rangeStats
	out, err := b.rangeHeaders(context.Background(), hs[100], hs[110], 10, get, byNum, &st)
	if err != nil || len(out) != 9 || st.Split == 0 {
		t.Fatalf("out %d err %v %+v", len(out), err, st)
	}
}

// the working range size is remembered: a provider that allows 3 blocks costs no refused call the next time
func TestRangeChunkLearned(t *testing.T) {
	hs := rangeChain()
	byNum := func(_ context.Context, n uint64) (chain.Header, error) { return hs[n], nil }
	inner := rangeLogs(hs, nil, false)
	refused := 0
	get := func(c context.Context, from, to uint64) ([]eth.Log, error) {
		if to-from+1 > 3 {
			refused++
			return nil, errors.New("-32701")
		}
		return inner(c, from, to)
	}
	var st rangeStats
	b := &blockLogs{WholeBlock: true}
	if _, err := b.rangeHeaders(context.Background(), hs[100], hs[110], 20, get, byNum, &st); err != nil {
		t.Fatal(err)
	}
	first := refused
	if _, err := b.rangeHeaders(context.Background(), hs[100], hs[110], 20, get, byNum, &st); err != nil {
		t.Fatal(err)
	}
	if first == 0 || refused != first || st.Chunk > 3 {
		t.Fatalf("refused %d then %d more, chunk %d", first, refused-first, st.Chunk)
	}
}
