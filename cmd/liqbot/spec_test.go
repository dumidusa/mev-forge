package main

import (
	"testing"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/clmm"
	"github.com/dumidu/mev-sim/internal/dexquote"
	"github.com/dumidu/mev-sim/internal/eth"
)

// X9 buffer: logs of the next block only, a repeated log once, a removed (dropped Flashblock) log forgotten,
// and the overlay the quoter sees is rebuilt each time on the book's head.
func TestPoolPendingBuffer(t *testing.T) {
	book := &clmm.Book{}
	tip := chain.Header{Number: 10, Hash: "0xh10"}
	book.Start(tip)
	d := &detector{book: book, bq: &dexquote.BookQuoter{Book: book}, spec: map[string]bool{}}
	lg := func(tx string, idx, block uint64, removed bool) chain.PendingLog {
		return chain.PendingLog{Log: eth.Log{Address: "0xpool", TxHash: tx, LogIndex: idx, BlockNumber: block, Removed: removed,
			Topics: []string{clmm.TopicSwap}}}
	}
	d.onPoolPending(lg("0xa", 1, 11, false), tip)
	d.onPoolPending(lg("0xa", 1, 11, false), tip) // repeated by the stream
	d.onPoolPending(lg("0xb", 2, 0, false), tip)  // no block number yet: the pending block
	d.onPoolPending(lg("0xc", 3, 10, false), tip) // an already sealed block: ignored
	d.onPoolPending(lg("0xd", 4, 12, false), tip) // two ahead: the book is behind, ignored
	if len(d.specLogs) != 2 || d.specN != 2 {
		t.Fatalf("buffer %d logs, %d counted", len(d.specLogs), d.specN)
	}
	d.onPoolPending(lg("0xa", 1, 11, true), tip) // that Flashblock was dropped
	if len(d.specLogs) != 1 || d.specLogs[0].TxHash != "0xb" {
		t.Fatalf("removed: %+v", d.specLogs)
	}
	if ov := d.bq.Pending.Load(); ov == nil || ov.Block() != 10 {
		t.Fatal("the overlay sits on the book's head")
	}
}
