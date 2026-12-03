package main

import (
	"testing"
	"time"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/liq"
	"github.com/dumidu/mev-sim/internal/morphosync"
	"github.com/dumidu/mev-sim/internal/oracle"
	"github.com/dumidu/mev-sim/internal/oraclesync"
	"github.com/dumidu/mev-sim/internal/pricecheck"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/holiman/uint256"
)

func u256(s string) uint256.Int { var x uint256.Int; _ = x.SetFromDecimal(s); return x }

// Hand-set: 10 WETH collateral, 17,000 USDC debt, LLTV 86 %. ETH/USD feed (8 dec), oracle SCALE 1e16
// (= 10^(36 + 6 - 18 - 8)) -> ETH 2,000 gives price 2e27 = 2,000 USDC per WETH: max borrow
// 10 x 2,000 x 0.86 = 17,200 -> healthy. A pending update to 1,900: 10 x 1,900 x 0.86 = 16,340 < 17,000
// -> liquidatable EARLY, before the block is sealed.
func earlyDetector(t *testing.T) (*detector, oracle.Addr, *oracle.Oracle) {
	t.Helper()
	usdc, weth := morpho.Addr{0x0c}, morpho.Addr{0x0e}
	agg := oracle.Addr{0xaa}
	os := oracle.NewState()
	f := &oracle.Feed{Proxy: oracle.Addr{0xf1}, Aggregator: agg, Mode: oracle.FeedEvent, Desc: "ETH / USD", Decimals: 8,
		Answer: u256("200000000000")}
	os.AddFeed(f)
	o := &oracle.Oracle{Addr: oracle.Addr{0x01}, Scale: u256("10000000000000000"), BaseAssets: u256("1"), QuoteAssets: u256("1"),
		Feeds: [4]*oracle.Feed{f, nil, nil, nil}}
	os.AddOracle(o)
	ms := morpho.NewState()
	mk := &morpho.Market{Params: morpho.MarketParams{LoanToken: usdc, CollateralToken: weth, Oracle: morpho.Addr(o.Addr),
		IRM: morpho.Addr{2}, LLTV: u256("860000000000000000")},
		TotalBorrowAssets: u256("17000000000"), TotalBorrowShares: u256("17000000000000000")}
	id := mk.Params.ID()
	ms.Markets[id] = mk
	ms.Positions[morpho.PosKey{Market: id, User: morpho.Addr{0xbb}}] = &morpho.Position{
		BorrowShares: u256("17000000000000000"), Collateral: u256("10000000000000000000")}
	idx := liq.NewIndex()
	idx.Rebuild(ms)
	out, err := newAsyncOut(t.TempDir(), "test", map[string][]string{"hits": {"a"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(out.Close)
	d := &detector{ms: &morphosync.Syncer{S: ms}, osy: &oraclesync.Syncer{S: os, Markets: map[[32]byte]*oracle.Oracle{id: o}},
		idx: idx, rates: &liq.Rates{}, out: out, stuck: map[morpho.PosKey]bool{},
		mTr:      liq.NewTracker[morpho.PosKey, liq.MorphoHit](10),
		verdicts: map[morpho.ID]pricecheck.Verdict{id: {OK: true}},
		meta:     map[oracle.Addr]tokenMeta{oracle.Addr(usdc): {"USDC", 6, true}, oracle.Addr(weth): {"WETH", 18, true}},
		llama:    map[oracle.Addr]pricecheck.Price{oracle.Addr(usdc): {USD: 1}}, minGross: 1}
	d.fb = newEarly("ws://unused", func(string, ...any) {})
	return d, agg, o
}

func pending(agg oracle.Addr, answer string) chain.PendingLog {
	a := u256(answer)
	w := a.Bytes32()
	ts := uint256.NewInt(1_700_000_000).Bytes32()
	return chain.PendingLog{SeenAt: time.Now(), Log: eth.Log{Address: agg.String(),
		Topics: []string{oracle.TopicAnswerUpdated, eth.Hex(w[:]), eth.Hex(make([]byte, 32))}, Data: ts[:]}}
}

func TestEarlyFlagsBeforeTheBlock(t *testing.T) {
	d, agg, o := earlyDetector(t)
	tip := chain.Header{Number: 100, Timestamp: 1_700_000_000}
	price0 := o.Price
	d.onPending(pending(oracle.Addr{0xbb}, "1"), tip) // another chain feed: ignored
	d.onPending(pending(agg, "205000000000"), tip)    // ETH up: nothing becomes liquidatable
	if d.fb.logs != 2 || d.fb.ours != 1 || d.fb.early != 0 {
		t.Fatalf("logs %d ours %d early %d", d.fb.logs, d.fb.ours, d.fb.early)
	}
	d.onPending(pending(agg, "190000000000"), tip) // ETH 2,000 -> 1,900: the position crosses the line
	if d.fb.early != 1 || len(d.fb.seen) != 1 {
		t.Fatalf("early %d seen %d", d.fb.early, len(d.fb.seen))
	}
	d.onPending(pending(agg, "190000000000"), tip) // the same update again (next piece): counted once
	if d.fb.early != 1 {
		t.Fatal("a position is flagged early once")
	}
	if o.Price != price0 || o.Feeds[0].Answer != u256("200000000000") {
		t.Fatal("a preview must not change the oracle state (the sealed block applies it)")
	}
	k := morpho.PosKey{Market: mustID(d), User: morpho.Addr{0xbb}}
	d.confirmEarly(k, time.Now().Add(300*time.Millisecond))
	if d.fb.confirm != 1 || len(d.fb.leads) != 1 || d.fb.leads[0] < 250 {
		t.Fatalf("lead: confirm %d leads %v", d.fb.confirm, d.fb.leads)
	}
}

func mustID(d *detector) morpho.ID {
	for id := range d.ms.S.Markets {
		return id
	}
	return morpho.ID{}
}

func TestEarlySkipsAlreadyLiquidatable(t *testing.T) {
	d, agg, _ := earlyDetector(t)
	k := morpho.PosKey{Market: mustID(d), User: morpho.Addr{0xbb}}
	d.stuck[k] = true // unhealthy before we watched: not a same-block chance
	d.onPending(pending(agg, "190000000000"), chain.Header{Number: 100, Timestamp: 1_700_000_000})
	if d.fb.early != 0 {
		t.Fatal("stuck positions are not early chances")
	}
}

// AUDIT 2026-11-24: a liquidation our price calls healthy before AND after its block was always UNEXPLAINED. Two
// known causes get their own class: the tx wrote the SVR price itself (AUCTION), or the market is priced by a POLLED
// feed (SVR, read once per range batch). Position: healthy at ETH 2,000 (max borrow 17,200 > 17,000 debt).
func TestClassifyAuctionAndPolled(t *testing.T) {
	d, _, o := earlyDetector(t)
	d.classes, d.firstLive = map[string]int{}, 50
	var k morpho.PosKey
	for pk := range d.ms.S.Positions {
		k = pk
	}
	pos := *d.ms.S.Positions[k]
	x := morphoLiq{key: k, pre: &pos, preM: *d.ms.S.Markets[k.Market], prePrice: o.Price, preOK: true, tx: "0x1"}
	b := chain.Header{Number: 100, Timestamp: 1_700_000_000}
	d.classifyMorpho(x, b, true)
	x.auction = true
	d.classifyMorpho(x, b, true)
	x.auction = false
	o.Feeds[0].Mode = oracle.FeedPolled // an SVR feed: polled, no event
	d.classifyMorpho(x, b, true)
	if d.classes[ClsUnexplained] != 1 || d.classes[ClsAuction] != 1 || d.classes[ClsPolled] != 1 {
		t.Fatalf("classes %v, want UNEXPLAINED 1 (event feed) + AUCTION 1 + POLLED 1", d.classes)
	}
}

// -m1-now-validity: only hits of POLLED-priced (SVR) markets become "now" hits; off = none.
func TestSplitNow(t *testing.T) {
	d, _, o := earlyDetector(t)
	var k morpho.PosKey
	for pk := range d.ms.S.Positions {
		k = pk
	}
	hits := []liq.MorphoHit{{Key: k}}
	if now, rest := d.splitNow(hits); len(now) != 0 || len(rest) != 1 {
		t.Fatal("flag off: every hit stays normal")
	}
	d.nowValidity = true
	if now, rest := d.splitNow(hits); len(now) != 0 || len(rest) != 1 {
		t.Fatal("event-feed market (our waiting plans cover it): normal")
	}
	o.Feeds[0].Mode = oracle.FeedPolled // an SVR feed
	if now, rest := d.splitNow(hits); len(now) != 1 || len(rest) != 0 {
		t.Fatal("SVR-priced market: a now hit")
	}
	o.Feeds[0].Mode = oracle.FeedEvent // back to an event feed
	d.nowAll = true                    // -m1-now-all
	if now, rest := d.splitNow(hits); len(now) != 1 || len(rest) != 0 {
		t.Fatal("-m1-now-all: an event-feed market hit is a now hit too")
	}
	d.nowValidity = false
	if now, rest := d.splitNow(hits); len(now) != 0 || len(rest) != 1 {
		t.Fatal("-m1-now-all without -m1-now-validity: off")
	}
}
