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
		return []eth.Log{{BlockNumber: to, BlockHash: hs[to].Hash}}, nil // a NEW block (A5-2: `from` is our tip, only compared)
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
	// 3 blocks, not 4 (A5-2): the first call is 100..103, it carries our tip block for the reorg check
	if err != nil || len(out) != 3 || st2.Retried != 1 || st2.Fails != 1 || st2.Split != 0 {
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

// ---- AUDIT A5 (2026-11-11) ---------------------------------------------------------------------------------

// realOnly: every returned header carries the chain's real hash and both logs of its block (no placeholder
// for a block that HAS our logs = no lost log).
func realOnly(t *testing.T, b *blockLogs, hs map[uint64]chain.Header, out []chain.Header) {
	t.Helper()
	for _, h := range out {
		if h.Hash != hs[h.Number].Hash {
			t.Errorf("block %d has our logs on the chain but was applied as %s (logs lost)", h.Number, h.Hash)
		} else if len(b.ahead[h.Hash]) != 2 {
			t.Errorf("block %d: %d logs kept, want 2", h.Number, len(b.ahead[h.Hash]))
		}
	}
}

// A5-1: a catch-up of more than one call. The FIRST call is answered by a node that is behind and cuts the range
// at its own head without an error (it has blocks up to 102 only); the next calls by a node at the head. The
// blocks the first node did not have (103, 104) must never be taken as "none of our logs": they are asked again.
func TestRangeFollowLaggingNodeInAnEarlierCall(t *testing.T) {
	hs := rangeChain()
	for _, have := range []uint64{102, 100} { // behind inside the first call's range / behind all of it
		tr := chain.NewTracker(64, nil)
		tr.Add(context.Background(), hs[100])
		b := &blockLogs{WholeBlock: true}
		var st rangeStats
		calls, n := 0, 0
		behind, synced := rangeNode(hs, have, nil, &calls, 0), rangeNode(hs, 110, nil, &calls, 0)
		get := func(c context.Context, from, to uint64, a []string) ([]eth.Log, error) {
			if n++; n == 1 {
				return behind(c, from, to, a)
			}
			return synced(c, from, to, a)
		}
		var all []chain.Header
		for poll := 0; poll < 3 && tr.Tip().Number < 110; poll++ {
			out, err := follow(t, b, tr, hs[110], get, &st)
			if err != nil {
				t.Fatalf("node behind at %d: poll %d: %v", have, poll, err)
			}
			realOnly(t, b, hs, out)
			all = append(all, out...)
		}
		if len(all) != 10 || tr.Tip().Number != 110 || st.Empty != 0 {
			t.Fatalf("node behind at %d: %d blocks followed, tip %d, %d taken as empty (want 10, 110, 0)", have, len(all), tr.Tip().Number, st.Empty)
		}
	}
}

// A5-1: a whole call (not the last one) that comes back with nothing proves nothing: the node may not have those
// blocks yet. They wait for the next poll; only a second answer that says the same makes them "empty for us"
// (so a provider that takes 1 block per call still gets past a block without our logs).
func TestRangeFollowEmptyCallIsNotProof(t *testing.T) {
	hs := rangeChain()
	tr := chain.NewTracker(64, nil)
	tr.Add(context.Background(), hs[100])
	b := &blockLogs{WholeBlock: true}
	var st rangeStats
	calls, n := 0, 0
	synced := rangeNode(hs, 110, nil, &calls, 0)
	get := func(c context.Context, from, to uint64, a []string) ([]eth.Log, error) {
		if n++; n == 2 { // the 2nd call of the first poll: a node far behind answers [] without an error
			return nil, nil
		}
		return synced(c, from, to, a)
	}
	out, err := follow(t, b, tr, hs[110], get, &st)
	if err != nil {
		t.Fatal(err)
	}
	realOnly(t, b, hs, out)
	if st.Empty != 0 || tr.Tip().Number >= 110 {
		t.Fatalf("first poll: tip %d, %d blocks taken as empty: the unanswered blocks must wait", tr.Tip().Number, st.Empty)
	}
	out, err = follow(t, b, tr, hs[110], get, &st) // next poll: a synced node has them
	if err != nil || tr.Tip().Number != 110 || st.Empty != 0 {
		t.Fatalf("second poll: err %v tip %d empty %d", err, tr.Tip().Number, st.Empty)
	}
	realOnly(t, b, hs, out)

	// really empty for us (104..107 have no log of ours), 1 block per call: the 2nd answer is believed -> progress
	empty := map[uint64]bool{104: true, 105: true, 106: true, 107: true}
	tr2 := chain.NewTracker(64, nil)
	tr2.Add(context.Background(), hs[100])
	b2 := &blockLogs{WholeBlock: true}
	st2 := rangeStats{Chunk: 1}
	for poll := 0; poll < 12 && tr2.Tip().Number < 110; poll++ {
		if _, err := follow(t, b2, tr2, hs[110], rangeNode(hs, 110, empty, &calls, 0), &st2); err != nil {
			t.Fatal(err)
		}
	}
	if tr2.Tip().Number != 110 || st2.Empty != 4 {
		t.Fatalf("1 block per call, 4 really empty blocks: tip %d empty %d (want 110, 4): stuck", tr2.Tip().Number, st2.Empty)
	}
}

// A5-2: OUR tip block was reorged away while the new chain grew by 2+ blocks between two polls. The logs carry no
// parent hash, so only the top two blocks were checked against the head: the new fork was appended to the old tip
// and the dropped block's events stayed in our state. Now the tip block is asked again: its hash must be ours.
func TestRangeFollowReorgAtOurTip(t *testing.T) {
	hs := rangeChain()
	old := hs[100]
	old.Hash = "0xdropped100" // the block we applied; the chain now has 0xh100 at this height
	tr := chain.NewTracker(64, nil)
	tr.Add(context.Background(), old)
	b := &blockLogs{WholeBlock: true}
	var st rangeStats
	calls := 0
	out, err := follow(t, b, tr, hs[110], rangeNode(hs, 110, nil, &calls, 0), &st)
	if !errors.Is(err, errRangeReorg) || tr.Tip().Number != 100 || st.Reorgs != 1 {
		t.Fatalf("a reorg of our tip must be refused: err %v, %d blocks appended, tip %d, reorgs %d", err, len(out), tr.Tip().Number, st.Reorgs)
	}
}

// A5-3: a rate limit that the provider words as a JSON-RPC error (mainnet.base.org: -32011 "request limit
// reached", OBSERVED 2026-11-11) must not halve the range: the eth client's text has "limit" in it.
func TestRangeThrottleIsNotTooBig(t *testing.T) {
	for _, msg := range []string{
		"eth_getLogs: still rate-limited after 0 waits (lower --rps or --workers): rpc error -32011: request limit reached",
		"rpc error -32011: request limit reached",
		"eth_getLogs: still rate-limited after 0 waits (lower --rps or --workers): rpc error -32005: exceeded its compute units per second capacity",
	} {
		if tooBig(errors.New(msg)) {
			t.Errorf("%q: a throttle, not a refused range", msg)
		}
	}
	if !tooBig(errors.New("rpc error -32005: query returned more than 10000 results")) || !tooBig(errors.New("eth_getLogs: decode response: invalid character '<' (http 400)")) {
		t.Error("a refused range must still halve it")
	}
}

// Live census 2026-11-14: "range: 11 blocks refused (rpc error …: block range extends beyond current head block:
// requested N, head N): now 5 per call" (also 9 -> 4, 12 -> 6). The node was a few blocks BEHIND the head we
// polled elsewhere; tooBig matched "range" / "exceed"-like words first and halved the range. A smaller range does
// not make a lagging node faster: every poll then needs 2-3 calls instead of 1 (more of the -rps budget, later
// blocks) until 20 good answers double it back. It is "not yet": ask without the newest blocks, keep the range.
func TestRangeLaggingNodeIsNotARefusedRange(t *testing.T) {
	msg := "rpc error -32602: block range extends beyond current head block: requested 110, head 107"
	if tooBig(errors.New(msg)) {
		t.Errorf("%q: the node is behind, the range is not too big", msg)
	}
	if !notYet(errors.New(msg)) {
		t.Errorf("%q must count as a lagging node", msg)
	}
	hs := rangeChain()
	tr := chain.NewTracker(64, nil)
	tr.Add(context.Background(), hs[100])
	b := &blockLogs{WholeBlock: true}
	var st rangeStats
	calls := 0
	node := rangeNode(hs, 110, nil, &calls, 0)
	get := func(c context.Context, from, to uint64, addrs []string) ([]eth.Log, error) {
		if to > 107 { // this node's head is 107
			calls++
			return nil, errors.New(msg)
		}
		return node(c, from, to, addrs)
	}
	out, err := b.rangeFollow(context.Background(), tr.Tip(), hs[110], 20, nil, get, &st)
	if err != nil || len(out) == 0 {
		t.Fatalf("the blocks the node has must still come: out %d err %v", len(out), err)
	}
	if st.Split != 0 || st.Chunk != 20 || st.Lagging == 0 {
		t.Fatalf("a lagging node must not shrink the range: split %d, chunk %d (want 20), lagging %d", st.Split, st.Chunk, st.Lagging)
	}
}
