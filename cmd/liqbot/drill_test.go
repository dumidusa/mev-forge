package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/holiman/uint256"
)

// the drill may only ever talk to this machine: a real RPC or the real sequencer in any bot-facing slot = refuse.
func TestDrillRefusesAnythingThatIsNotLocal(t *testing.T) {
	ok := []string{"http://127.0.0.1:8545", "http://localhost:9000/x", "http://[::1]:1234"}
	if err := drillLocalOnly(ok...); err != nil {
		t.Fatalf("local URLs refused: %v", err)
	}
	for _, u := range []string{"https://mainnet-sequencer.base.org", "https://mainnet.base.org", "http://10.0.0.5:8545",
		"http://127.0.0.1.evil.example:80", "", "ws://127.0.0.1:1"} {
		if err := drillLocalOnly("http://127.0.0.1:1", u); err == nil {
			t.Fatalf("%q accepted as a drill endpoint", u)
		}
	}
}

// the fork runs under its own chain id: a tx signed in the drill is invalid on the real chain (EIP-155).
func TestDrillChainIDIsNeverARealChain(t *testing.T) {
	if err := drillChainOK(drillChainID, 8453); err != nil {
		t.Fatalf("the default drill chain id refused: %v", err)
	}
	for _, id := range []uint64{8453, 1, 10, 42161, 999, 84532, 0} {
		if err := drillChainOK(id, 8453); err == nil {
			t.Fatalf("chain id %d accepted for a drill", id)
		}
	}
}

// BOT is an immutable = a 32-byte constant in the runtime code. On the fork the drill swaps it for a test address.
func TestPatchImmutableSwapsEveryPaddedCopy(t *testing.T) {
	old := [20]byte{0xb0, 0x7b, 0x07, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17}
	neu := [20]byte{0xaa, 0xbb}
	word := func(a [20]byte) []byte { return append(make([]byte, 12), a[:]...) }
	code := append(append(append([]byte{0x60, 0x80, 0x7f}, word(old)...), 0x33, 0x14, 0x7f), word(old)...)
	code = append(code, 0x00)
	got, n, err := patchImmutable(code, old, neu)
	if err != nil || n != 2 {
		t.Fatalf("n %d err %v, want 2 copies", n, err)
	}
	want := append(append(append([]byte{0x60, 0x80, 0x7f}, word(neu)...), 0x33, 0x14, 0x7f), word(neu)...)
	want = append(want, 0x00)
	if !bytes.Equal(got, want) || len(got) != len(code) {
		t.Fatalf("patched code\n%x\nwant\n%x", got, want)
	}
	if _, _, err := patchImmutable([]byte{1, 2, 3}, old, neu); err == nil {
		t.Fatal("code without the address was 'patched'")
	}
}

// block n of the fork -> its timestamp and the drill clock. Base: 5 blocks per second, whole-second timestamps.
func TestDrillClockFollowsTheForkBlocks(t *testing.T) {
	// fork block 100 at second 5000, the 3rd block of that second (index 2): 101 -> index 3, 102 -> 4, 103 -> next second
	c := drillClock{fork: 100, forkTs: 5000, index: 2, blockMs: 200}
	for n, want := range map[uint64]uint64{100: 5000, 101: 5000, 102: 5000, 103: 5001, 107: 5001, 108: 5002} {
		if got := c.ts(n); got != want {
			t.Fatalf("ts(%d) = %d, want %d", n, got, want)
		}
	}
	c.set(103)
	// block 103 is the first of second 5001: the clock stands at its END (the bot sees a sealed block)
	if got, want := c.now(), time.UnixMilli(5001*1000+199); !got.Equal(want) {
		t.Fatalf("clock at block 103 = %v, want %v", got, want)
	}
	c.set(104)
	if got, want := c.now(), time.UnixMilli(5001*1000+399); !got.Equal(want) {
		t.Fatalf("clock at block 104 = %v, want %v", got, want)
	}
}

// where latestAggregatorRoundId sits in the aggregator's storage: every 4-byte field that holds the round now.
func TestRoundFieldCandidates(t *testing.T) {
	var w uint256.Int
	w.SetFromHex("0x99640000000a00009964000000000000") // the round 0x9964 twice: bits 48..79 and bits 112..143
	got := roundFields(map[uint64]uint256.Int{7: w, 8: *uint256.NewInt(5)}, 0x9964)
	if len(got) != 2 || got[0] != (roundField{slot: 7, shift: 48}) || got[1] != (roundField{slot: 7, shift: 112}) {
		t.Fatalf("candidates %+v, want slot 7 at shifts 48 and 112", got)
	}
	nw := got[0].with(&w, 0x9965)
	if nw.Hex() != "0x99640000000a00009965000000000000" {
		t.Fatalf("round written into the field: %s", nw.Hex())
	}
}

func TestStageTableAndOverallVerdict(t *testing.T) {
	st := []drillStage{
		{ID: "fork", Verdict: "PASS", Detail: "block 5"},
		{ID: "park", Verdict: "PASS", Detail: "2 lanes"},
		{ID: "roll", Verdict: "SKIP", Detail: "not run"},
		{ID: "rivals", Verdict: "INFO", Detail: "lost 3 of 4"},
	}
	if v := drillVerdict(st); v != "PASS" {
		t.Fatalf("verdict %s, want PASS (SKIP and INFO never fail a drill)", v)
	}
	st = append(st, drillStage{ID: "promote", Verdict: "FAIL", Detail: "not promoted"})
	if v := drillVerdict(st); v != "FAIL" {
		t.Fatalf("verdict %s, want FAIL", v)
	}
	tab := stageTable(st)
	for _, want := range []string{"| fork | PASS | block 5 |", "| promote | FAIL | not promoted |", "| stage | verdict | what happened |"} {
		if !strings.Contains(tab, want) {
			t.Fatalf("table misses %q:\n%s", want, tab)
		}
	}
}

// promoted = in the update's block, after the update, status 1. Anything else is a FAIL with the reason.
func TestJudgePromotion(t *testing.T) {
	up := drillTx{Block: 500, Index: 0, Status: 1}
	if why := judgePromotion(up, drillTx{Block: 500, Index: 1, Status: 1, Liquidated: true}); why != "" {
		t.Fatalf("a tx right after the update: %s", why)
	}
	for name, tx := range map[string]drillTx{
		"next block":        {Block: 501, Index: 0, Status: 1, Liquidated: true},
		"before the update": {Block: 500, Index: 0, Status: 1, Liquidated: true},
		"reverted":          {Block: 500, Index: 1, Status: 0, Liquidated: false},
		"no liquidation":    {Block: 500, Index: 1, Status: 1, Liquidated: false},
		"never mined":       {},
	} {
		if tx.Block == 500 && tx.Index == 0 {
			up.Index = 1
		}
		if why := judgePromotion(up, tx); why == "" {
			t.Fatalf("%s judged as promoted", name)
		}
		up.Index = 0
	}
}
