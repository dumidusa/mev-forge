package main

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/eth"
)

// blocks 100..110, hash "0xh<n>", 5 blocks per unix second like Base
func rangeChain() map[uint64]chain.Header {
	hs := map[uint64]chain.Header{}
	for n := uint64(100); n <= 110; n++ {
		hs[n] = chain.Header{Number: n, Hash: fmt.Sprintf("0xh%d", n), Parent: fmt.Sprintf("0xh%d", n-1), Timestamp: 1000 + n/5}
	}
	return hs
}

// a node that has blocks up to `have`; `empty` blocks have none of the asked logs; 2 logs per other block
func rangeNode(hs map[uint64]chain.Header, have uint64, empty map[uint64]bool, calls *int, maxSpan uint64) getLogsRange {
	return func(_ context.Context, from, to uint64, addrs []string) ([]eth.Log, error) {
		*calls++
		if maxSpan > 0 && to-from+1 > maxSpan {
			return nil, errors.New("HTTP 400")
		}
		var out []eth.Log
		for n := from; n <= to && n <= have; n++ {
			if empty[n] {
				continue
			}
			for i := uint64(2); i > 0; i-- { // out of order on purpose: sorted by log index
				out = append(out, eth.Log{BlockNumber: n, BlockHash: hs[n].Hash, BlockTimestamp: hs[n].Timestamp, LogIndex: i - 1, Address: "0xa"})
			}
		}
		return out, nil
	}
}

func follow(t *testing.T, b *blockLogs, tr *chain.Tracker, head chain.Header, get getLogsRange, st *rangeStats) ([]chain.Header, error) {
	t.Helper()
	hs, err := b.rangeFollow(context.Background(), tr.Tip(), head, 4, nil, get, st)
	if err == nil {
		_, err = tr.Extend(hs)
	}
	return hs, err
}

func TestRangeFollow(t *testing.T) {
	hs := rangeChain()
	tr := chain.NewTracker(64, nil)
	tr.Add(context.Background(), hs[100])
	b := &blockLogs{WholeBlock: true}
	var st rangeStats
	calls := 0
	out, err := follow(t, b, tr, hs[110], rangeNode(hs, 110, map[uint64]bool{103: true, 109: true}, &calls, 0), &st)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 10 || tr.Tip().Number != 110 || calls != 3 { // 101..104 105..108 109..110
		t.Fatalf("headers %d tip %d calls %d", len(out), tr.Tip().Number, calls)
	}
	for _, h := range out {
		want := hs[h.Number]
		switch h.Number {
		case 103: // empty for us, in the middle: placeholder, state unchanged
			if h.Hash != placeholderHash(103) || len(b.ahead[h.Hash]) != 0 {
				t.Fatalf("103: %+v", h)
			}
		case 109: // empty, head-1: its REAL hash = head.Parent
			if h.Hash != hs[109].Hash {
				t.Fatalf("109: %s", h.Hash)
			}
		default:
			if h.Hash != want.Hash || h.Timestamp != want.Timestamp {
				t.Fatalf("block %d: %+v want %+v", h.Number, h, want)
			}
			if l := b.ahead[h.Hash]; len(l) != 2 || l[0].LogIndex != 0 {
				t.Fatalf("block %d logs %v", h.Number, l)
			}
		}
	}
	if st.Empty != 2 || st.Blocks != 10 {
		t.Fatalf("%+v", st)
	}
}

// a lagging node (dRPC balances between nodes) has only up to 106: 107..110 wait for the next poll, never "empty"
func TestRangeFollowLaggingNode(t *testing.T) {
	hs := rangeChain()
	tr := chain.NewTracker(64, nil)
	tr.Add(context.Background(), hs[100])
	b := &blockLogs{WholeBlock: true}
	var st rangeStats
	calls := 0
	out, err := follow(t, b, tr, hs[110], rangeNode(hs, 106, nil, &calls, 0), &st)
	if err != nil || len(out) != 6 || tr.Tip().Number != 106 || st.Deferred != 4 {
		t.Fatalf("out %d err %v tip %d %+v", len(out), err, tr.Tip().Number, st)
	}
	out, err = follow(t, b, tr, hs[110], rangeNode(hs, 110, nil, &calls, 0), &st) // next poll: the rest
	if err != nil || len(out) != 4 || tr.Tip().Number != 110 {
		t.Fatalf("second poll: out %d err %v tip %d", len(out), err, tr.Tip().Number)
	}
}

// the head's parent disagrees with the logs' hash of head-1 = a reorg: refused, nothing applied
func TestRangeFollowReorg(t *testing.T) {
	hs := rangeChain()
	tr := chain.NewTracker(64, nil)
	tr.Add(context.Background(), hs[100])
	b := &blockLogs{WholeBlock: true}
	var st rangeStats
	calls := 0
	head := hs[110]
	head.Parent = "0xfork109"
	if _, err := follow(t, b, tr, head, rangeNode(hs, 110, nil, &calls, 0), &st); !errors.Is(err, errRangeReorg) || tr.Tip().Number != 100 {
		t.Fatalf("err %v tip %d", err, tr.Tip().Number)
	}
	bad := hs[110]
	bad.Hash = "0xother110"
	if _, err := follow(t, b, tr, bad, rangeNode(hs, 110, nil, &calls, 0), &st); !errors.Is(err, errRangeReorg) {
		t.Fatalf("head hash differs from its logs: err %v", err)
	}
}

// HTTP 400 for a too-long range: halved, and the working size is remembered (no refused call next time)
func TestRangeFollowSplitLearned(t *testing.T) {
	hs := rangeChain()
	b := &blockLogs{WholeBlock: true}
	var st rangeStats
	calls := 0
	get := rangeNode(hs, 110, nil, &calls, 3)
	for i := 0; i < 2; i++ {
		out, err := b.rangeFollow(context.Background(), hs[100], hs[110], 20, nil, get, &st)
		if err != nil || len(out) != 10 {
			t.Fatalf("round %d: out %d err %v", i, len(out), err)
		}
	}
	if st.Split == 0 || st.Chunk > 3 {
		t.Fatalf("%+v", st)
	}
	splits := st.Split
	if _, err := b.rangeFollow(context.Background(), hs[100], hs[110], 20, nil, get, &st); err != nil || st.Split != splits {
		t.Fatalf("learned size not reused: %+v", st)
	}
}

// a provider without blockTimestamp: range mode refuses (a guessed timestamp would break Morpho interest)
func TestRangeFollowNoTimestamp(t *testing.T) {
	hs := rangeChain()
	b := &blockLogs{WholeBlock: true}
	var st rangeStats
	get := func(_ context.Context, from, to uint64, _ []string) ([]eth.Log, error) {
		return []eth.Log{{BlockNumber: from, BlockHash: hs[from].Hash}}, nil
	}
	if _, err := b.rangeFollow(context.Background(), hs[100], hs[105], 10, nil, get, &st); err == nil || !st.NoTimestamp {
		t.Fatalf("err %v %+v", err, st)
	}
}

// run 6: 429s and timeouts halved the range down to 1 block per call. Only a refused RANGE halves it now.
func TestRangeTooBig(t *testing.T) {
	for msg, want := range map[string]bool{
		"HTTP 400": true, "query exceeds max block range 1000": true, "query returned more than 10000 results": true,
		"429 Too Many Requests": false, "You reached free plan rate limit": false, "context deadline exceeded": false,
		"i/o timeout": false, "HTTP 502": false,
	} {
		if got := tooBig(errors.New(msg)); got != want {
			t.Errorf("%q: tooBig %v, want %v", msg, got, want)
		}
	}
	hs := rangeChain()
	b := &blockLogs{WholeBlock: true}
	var st rangeStats
	calls := 0
	inner := rangeNode(hs, 110, nil, &calls, 0)
	n := 0
	get := func(c context.Context, from, to uint64, a []string) ([]eth.Log, error) {
		if n++; n == 2 {
			return nil, errors.New("429 Too Many Requests")
		}
		return inner(c, from, to, a)
	}
	out, err := b.rangeFollow(context.Background(), hs[100], hs[110], 4, nil, get, &st)
	if err != nil || len(out) != 10 || st.Split != 0 || st.Chunk != 4 || st.Retried != 1 || st.Fails != 0 {
		t.Fatalf("one 429: retried at once, range size kept, nothing lost: out %d err %v %+v", len(out), err, st)
	}
	// two failures in a row: keep what we have, the rest at the next poll (never a pause)
	var st2 rangeStats
	n = 0
	get2 := func(c context.Context, from, to uint64, a []string) ([]eth.Log, error) {
		if n++; n >= 2 {
			return nil, errors.New("context deadline exceeded")
		}
		return inner(c, from, to, a)
	}
	b2 := &blockLogs{WholeBlock: true}
	out, err = b2.rangeFollow(context.Background(), hs[100], hs[110], 4, nil, get2, &st2)
	if err != nil || len(out) != 4 || st2.Retried != 1 || st2.Fails != 1 || st2.Split != 0 {
		t.Fatalf("two failures: out %d err %v %+v", len(out), err, st2)
	}
}

// 2026-11-08 Oracle: dRPC sometimes answers from a node 1-2 blocks behind ("unsupported block number"):
// ask again without the newest blocks; they come with the next poll. Not a failure.
func TestRangeFollowNodeBehind(t *testing.T) {
	hs := rangeChain()
	tr := chain.NewTracker(64, nil)
	tr.Add(context.Background(), hs[100])
	b := &blockLogs{WholeBlock: true}
	var st rangeStats
	calls := 0
	inner := rangeNode(hs, 110, nil, &calls, 0)
	get := func(c context.Context, from, to uint64, a []string) ([]eth.Log, error) {
		if to > 107 { // this node has blocks up to 107 only
			return nil, errors.New("rpc error -32000: unsupported block number")
		}
		return inner(c, from, to, a)
	}
	out, err := b.rangeFollow(context.Background(), tr.Tip(), hs[110], 100, nil, get, &st)
	if err != nil || len(out) != 6 || out[5].Number != 106 || st.Lagging == 0 || st.Fails != 0 {
		t.Fatalf("out %d err %v %+v", len(out), err, st)
	}
	if _, err := tr.Extend(out); err != nil {
		t.Fatal(err)
	}
	if !notYet(errors.New("rpc error -32000: unsupported block number")) || notYet(errors.New("HTTP 400")) {
		t.Fatal("notYet classification")
	}
}

// 2026-11-08: Chainstack free = only the last ~128 blocks, max 1,000 addresses. Recent ranges go there as whole
// blocks (no address list); old ranges (catch-up) and archive refusals go to the main RPC with the address list.
func TestSplitGetter(t *testing.T) {
	var st rangeStats
	type call struct {
		who      string
		from     uint64
		addrsNil bool
	}
	var calls []call
	primaryErr := error(nil)
	primary := func(_ context.Context, from, to uint64, a []string) ([]eth.Log, error) {
		calls = append(calls, call{"primary", from, a == nil})
		return nil, primaryErr
	}
	fallback := func(_ context.Context, from, to uint64, a []string) ([]eth.Log, error) {
		calls = append(calls, call{"fallback", from, a == nil})
		return nil, nil
	}
	head := uint64(10_000)
	get := splitGetter(primary, fallback, true, func() uint64 { return head }, 100, &st)
	addrs := []string{"0xa"}
	get(context.Background(), 9_950, 9_969, addrs) // 50 blocks old: recent -> primary, whole
	get(context.Background(), 4_000, 4_019, addrs) // catch-up: 6,000 blocks old -> fallback, with addresses
	primaryErr = errors.New("rpc error -32000: Archive, Debug and Trace requests are not available on your current plan")
	get(context.Background(), 9_990, 10_000, addrs) // refused as archive -> fallback
	primaryErr = errors.New("eth_getLogs: still rate-limited after 0 waits (lower --rps or --workers): eth_getLogs: http 429")
	get(context.Background(), 9_995, 10_000, addrs) // 2026-11-10 E5: a 429 is rerouted too (was: stuck 21 min)
	primaryErr = errors.New("HTTP 400 bad request")
	if _, err := get(context.Background(), 9_998, 10_000, addrs); err == nil { // other errors are NOT rerouted
		t.Fatal("a 400 must come back as an error (retry rules in rangeFollow)")
	}
	want := []call{{"primary", 9_950, true}, {"fallback", 4_000, false}, {"primary", 9_990, true},
		{"fallback", 9_990, false}, {"primary", 9_995, true}, {"fallback", 9_995, false}, {"primary", 9_998, true}}
	if fmt.Sprint(calls) != fmt.Sprint(want) || st.Fallback != 3 {
		t.Fatalf("calls %v\nwant  %v\nfallback %d", calls, want, st.Fallback)
	}
	if !isArchive(errors.New("Archive, Debug and Trace requests are not available")) || isArchive(errors.New("HTTP 400")) {
		t.Fatal("isArchive")
	}
}
