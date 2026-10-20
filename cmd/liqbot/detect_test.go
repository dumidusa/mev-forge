package main

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/liq"
	"github.com/dumidu/mev-sim/internal/morphosync"
	"github.com/dumidu/mev-sim/internal/oracle"
	"github.com/dumidu/mev-sim/internal/oraclesync"
	"github.com/dumidu/mev-sim/internal/protocols/aave"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/holiman/uint256"
)

// An offline chain of 3 blocks through the real per-block code
// (applyBlock + scan), no RPC: positions from Morpho logs, the price from a
// Chainlink AnswerUpdated log, then real Liquidate logs to classify (W2.6).
//
//	block 100  price 3500: A and B healthy
//	block 101  price 3480: A unhealthy -> NEW flag (B still healthy: less debt)
//	block 102  price 3400 AND Liquidate(A) AND Liquidate(B) in the same block
//	           A -> SEEN (flagged 1 block before); B -> SAME-BLOCK (healthy at 3480, not at 3400)

const (
	morphoA = "0xbbbbbbbbbb9cc5e90e3b3af64bdaf62c37eeffcb"
	aggA    = "0x00000000000000000000000000000000000000a9"
)

func word(x *uint256.Int) []byte { b := x.Bytes32(); return b[:] }

func topicOf(b []byte) string {
	var w [32]byte
	copy(w[32-len(b):], b)
	return eth.Hex(w[:])
}

func answerLog(answer uint64, at uint64) eth.Log {
	return eth.Log{Address: aggA, Topics: []string{oracle.TopicAnswerUpdated, topicOf(word(uint256.NewInt(answer))), topicOf([]byte{1})},
		Data: word(uint256.NewInt(at))}
}

func liquidateLog(id morpho.ID, user morpho.Addr, repaidAssets, repaidShares, seized *uint256.Int) eth.Log {
	var data []byte
	for _, x := range []*uint256.Int{repaidAssets, repaidShares, seized, new(uint256.Int), new(uint256.Int)} {
		data = append(data, word(x)...)
	}
	return eth.Log{Address: morphoA, TxHash: "0xliq", Topics: []string{morpho.TopicLiquidate, eth.Hex(id[:]), topicOf([]byte{0xb0, 0x7}), topicOf(user[:])}, Data: data}
}

func TestDetectorSeenAndSameBlock(t *testing.T) {
	ctx := context.Background()
	// market: as in liquidate_test.go (USDC 6 dec loan, 18-dec collateral, LLTV 86%)
	s := morpho.NewState()
	var id morpho.ID
	id[0] = 7
	m := &morpho.Market{LastUpdate: 1000}
	m.Params.LLTV = *dec("860000000000000000")
	m.Params.Oracle[19] = 0x0c
	m.TotalBorrowAssets = *dec("1000000000000")
	m.TotalBorrowShares = *dec("1000000000123456789")
	s.Markets[id] = m
	var ua, ub morpho.Addr
	ua[19], ub[19] = 0xa, 0xb
	ka, kb := morpho.PosKey{Market: id, User: ua}, morpho.PosKey{Market: id, User: ub}
	s.Positions[ka] = &morpho.Position{Collateral: *dec("1000000000000000000"), BorrowShares: *dec("3000000000000000")} // ~3000 USDC: unhealthy below ~3488
	s.Positions[kb] = &morpho.Position{Collateral: *dec("1000000000000000000"), BorrowShares: *dec("2960000000000000")} // ~2960 USDC: unhealthy below ~3442

	logs := &blockLogs{}
	ms := &morphosync.Syncer{S: s, Morpho: morphoA, Logs: func(c context.Context, h string) ([]eth.Log, error) { return logs.of(c, h, morphoA) }}
	// oracle: price = 1e16 * answer(8 dec) -> 3500e8 -> 3500e24 (1e36 scale)
	os0 := oracle.NewState()
	agg, _ := oracle.ParseAddr(aggA)
	feed := &oracle.Feed{Proxy: oracle.Addr{0xfe}, Aggregator: agg, Mode: oracle.FeedEvent, Decimals: 8, Answer: *uint256.NewInt(3500e8)}
	os0.AddFeed(feed)
	o := &oracle.Oracle{Addr: oracle.Addr(m.Params.Oracle), Kind: oracle.KindChainlinkV2, Scale: *uint256.NewInt(1e16),
		BaseAssets: *uint256.NewInt(1), QuoteAssets: *uint256.NewInt(1), Markets: 1}
	o.Feeds[0] = feed
	os0.AddOracle(o)
	osy := &oraclesync.Syncer{S: os0, Markets: map[[32]byte]*oracle.Oracle{id: o},
		Logs: func(c context.Context, h string) ([]eth.Log, error) { return logs.of(c, h, aggA) }}

	dir := t.TempDir()
	out, err := newAsyncOut(dir, "test", map[string][]string{"hits": nil, "net": nil, "liquidations": nil, "alerts": nil})
	if err != nil {
		t.Fatal(err)
	}
	idx := liq.NewIndex()
	idx.Rebuild(s)
	d := &detector{ms: ms, osy: osy, idx: idx, meta: map[oracle.Addr]tokenMeta{}, morphoAddr: morphoA, out: out, logs: logs,
		mTr: liq.NewTracker[morpho.PosKey, liq.MorphoHit](300), aTr: liq.NewTracker[aave.Addr, aaveHit](300),
		quiet: true, classes: map[string]int{}, firstLive: 100}

	block := func(n uint64, ls ...eth.Log) chain.Header {
		h := chain.Header{Number: n, Hash: "0xb" + strings.Repeat("0", 61) + string(rune('0'+n-100)), Timestamp: 1000 + 2*(n-100)}
		logs.hash, logs.logs = h.Hash, ls
		return h
	}
	step := func(h chain.Header) {
		if err := d.applyBlock(ctx, h, true); err != nil {
			t.Fatalf("block %d: %v", h.Number, err)
		}
		d.scan(ctx, h, time.Now(), true)
	}

	step(block(100))
	if len(d.mTr.Live) != 0 {
		t.Fatal("block 100: nothing is liquidatable at 3500")
	}
	step(block(101, answerLog(3480e8, 1002)))
	if d.mTr.Live[ka] == nil || d.mTr.Live[kb] != nil || d.mTr.Live[ka].FirstBlock != 101 {
		t.Fatalf("block 101: want only A flagged, live %v", d.mTr.Live)
	}
	// block 102: price update first, then both liquidations (full shares; seized amounts as Morpho would compute)
	full := func(k morpho.PosKey, price string) morpho.Liq {
		a, _ := morpho.Accrued(m, &m.PrevBorrowRate, 1004)
		l, err := morpho.MaxLiq(s.Positions[k], &a, dec(price))
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	la, lb := full(ka, "3400000000000000000000000000"), full(kb, "3400000000000000000000000000")
	step(block(102, answerLog(3400e8, 1004),
		liquidateLog(id, ua, &la.RepaidAssets, &la.RepaidShares, &la.SeizedAssets),
		liquidateLog(id, ub, &lb.RepaidAssets, &lb.RepaidShares, &lb.SeizedAssets)))
	out.Close()
	if d.classes[ClsSeen] != 1 || d.classes[ClsSameBlock] != 1 || d.classes[ClsMissed]+d.classes[ClsUnexplained] != 0 {
		t.Fatalf("classes %v, want SEEN 1 + SAME-BLOCK 1", d.classes)
	}
	if p := s.Positions[ka]; p != nil && !p.BorrowShares.IsZero() {
		t.Error("A must have no debt left after its Liquidate log")
	}
	if len(d.mTr.Live) != 0 {
		t.Errorf("after both liquidations nothing is live: %v", d.mTr.Live)
	}
	b, _ := os.ReadFile(dir + "/detect_test_liquidations.csv")
	if !strings.Contains(string(b), ClsSeen) || !strings.Contains(string(b), ClsSameBlock) {
		t.Errorf("liquidations.csv:\n%s", b)
	}
}

func dec(s string) *uint256.Int {
	x, err := uint256.FromDecimal(s)
	if err != nil {
		panic(err)
	}
	return x
}
