package main

import (
	"context"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/dumidu/mev-sim/internal/aavesync"
	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/liq"
	"github.com/dumidu/mev-sim/internal/morphosync"
	"github.com/dumidu/mev-sim/internal/oracle"
	"github.com/dumidu/mev-sim/internal/oraclesync"
	"github.com/dumidu/mev-sim/internal/pricecheck"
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
	// tokens: loan 0x..01 (USDC, 6 dec), collateral 0x..02 (18 dec); DefiLlama agrees with the oracle (3500)
	m.Params.LoanToken[19], m.Params.CollateralToken[19] = 1, 2
	meta := map[oracle.Addr]tokenMeta{oracle.Addr(m.Params.LoanToken): {"USDC", 6, true}, oracle.Addr(m.Params.CollateralToken): {"WETH", 18, true}}
	llama := map[oracle.Addr]pricecheck.Price{oracle.Addr(m.Params.LoanToken): {USD: 1}, oracle.Addr(m.Params.CollateralToken): {USD: 3500}}
	d := &detector{ms: ms, osy: osy, idx: idx, meta: meta, llama: llama, stuck: map[morpho.PosKey]bool{}, aStuck: map[aave.Addr]bool{},
		morphoAddr: morphoA, out: out, logs: logs,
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
	// B1: the same market with DefiLlama at $2000 (oracle says 3500: 75% off) is UNVERIFIED
	d.llama[oracle.Addr(m.Params.CollateralToken)] = pricecheck.Price{USD: 2000}
	d.verdicts = nil
	if v := d.verdict(id, m); v.OK || !strings.Contains(v.Reason, "off") {
		t.Errorf("mock market must be UNVERIFIED: %+v", v)
	}
}

func dec(s string) *uint256.Int {
	x, err := uint256.FromDecimal(s)
	if err != nil {
		panic(err)
	}
	return x
}

// downRPC answers every call with an error (no node): the code must still
// alert, just without the extra data.
type downRPC struct{}

func (downRPC) Call(context.Context, string, []any, any) error { return context.DeadlineExceeded }

func testDetector(t *testing.T) (*detector, *blockLogs, string) {
	s := morpho.NewState()
	logs := &blockLogs{}
	ms := &morphosync.Syncer{S: s, Morpho: morphoA, Logs: func(c context.Context, h string) ([]eth.Log, error) { return logs.of(c, h, morphoA) }}
	osy := &oraclesync.Syncer{S: oracle.NewState(), RPC: downRPC{}, Batch: 50, Markets: map[[32]byte]*oracle.Oracle{},
		Logs: func(context.Context, string) ([]eth.Log, error) { return nil, nil }}
	dir := t.TempDir()
	out, err := newAsyncOut(dir, "test", map[string][]string{"hits": nil, "net": nil, "liquidations": nil, "alerts": nil})
	if err != nil {
		t.Fatal(err)
	}
	return &detector{ms: ms, osy: osy, idx: liq.NewIndex(), meta: map[oracle.Addr]tokenMeta{}, morphoAddr: morphoA, out: out, logs: logs,
		mTr: liq.NewTracker[morpho.PosKey, liq.MorphoHit](300), aTr: liq.NewTracker[aave.Addr, aaveHit](300),
		quiet: true, classes: map[string]int{}}, logs, dir
}

// W2.5: a CreateMarket log -> the market exists in our state, one MARKET
// alert, and one try to price it (the node is down here: "no oracle").
func TestNewMarketAlert(t *testing.T) {
	d, logs, dir := testDetector(t)
	var p morpho.MarketParams
	p.LoanToken[19], p.CollateralToken[19], p.Oracle[19], p.IRM[19] = 1, 2, 3, 4
	p.LLTV = *dec("860000000000000000")
	id := p.ID()
	raw := make([]byte, 0, 160)
	for _, a := range []morpho.Addr{p.LoanToken, p.CollateralToken, p.Oracle, p.IRM} {
		var w [32]byte
		copy(w[12:], a[:])
		raw = append(raw, w[:]...)
	}
	raw = append(raw, word(&p.LLTV)...)
	h := chain.Header{Number: 200, Hash: "0xc200", Timestamp: 5000}
	logs.hash, logs.logs = h.Hash, []eth.Log{{Address: morphoA, Topics: []string{morpho.TopicCreateMarket, eth.Hex(id[:])}, Data: raw}}
	if err := d.applyBlock(context.Background(), h, true); err != nil {
		t.Fatal(err)
	}
	d.out.Close()
	if d.ms.S.Markets[id] == nil || d.newMarkets != 1 || d.alerts != 1 || !d.tried[id] {
		t.Fatalf("market %v newMarkets %d alerts %d tried %v", d.ms.S.Markets[id] != nil, d.newMarkets, d.alerts, d.tried[id])
	}
	b, _ := os.ReadFile(dir + "/detect_test_alerts.csv")
	if !strings.Contains(string(b), "MARKET") || !strings.Contains(string(b), "LLTV 86.0%") || !strings.Contains(string(b), "bonus 4.38%") {
		t.Errorf("alerts.csv:\n%s", b)
	}
}

// W2.7: Aave price-source change, Aave risk-config change, Morpho new LLTV.
func TestRuleAlerts(t *testing.T) {
	d, _, dir := testDetector(t)
	const conf, aor = "0x00000000000000000000000000000000000000cf", "0x00000000000000000000000000000000000000a0"
	d.as = &aavesync.Syncer{Configurator: conf}
	d.aaveOracle = aor
	asset := topicOf([]byte{0x11})
	cfgData := append(append(word(uint256.NewInt(7500)), word(uint256.NewInt(8000))...), word(uint256.NewInt(10750))...)
	all := []eth.Log{
		{Address: aor, Topics: []string{aave.TopicAssetSourceUpdated, asset, topicOf([]byte{0x5c})}},
		{Address: conf, Topics: []string{aave.TopicCollateralConfigChg, asset}, Data: cfgData},
		{Address: conf, Topics: []string{topicOf([]byte{0xee}), asset}}, // other configurator event: no alert
		{Address: morphoA, Topics: []string{morpho.TopicEnableLltv}, Data: word(dec("915000000000000000"))},
	}
	d.rules(context.Background(), all, chain.Header{Number: 300})
	d.out.Close()
	if d.alerts != 3 {
		t.Fatalf("alerts %d, want 3", d.alerts)
	}
	b, _ := os.ReadFile(dir + "/detect_test_alerts.csv")
	for _, want := range []string{"price source", "liquidation threshold 8000, bonus 10750", "new LLTV 91.50%"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("missing %q in alerts.csv:\n%s", want, b)
		}
	}
}

// 3c: BorrowRateUpdate from a PROVEN IRM moves rateAtTarget; the same event
// from any other address is ignored; a failed re-proof demotes the IRM.
func TestFollowIRM(t *testing.T) {
	d, _, _ := testDetector(t)
	var irm, other morpho.Addr
	irm[19], other[19] = 0xaa, 0xbb
	var id morpho.ID
	id[0] = 7
	d.rates = &liq.Rates{Exact: map[morpho.Addr]bool{irm: true}, At: map[morpho.ID]*big.Int{id: big.NewInt(100)}}
	ev := func(from morpho.Addr, rt uint64) eth.Log {
		return eth.Log{Address: from.String(), Topics: []string{morpho.TopicBorrowRateUpdate, eth.Hex(id[:])},
			Data: append(word(uint256.NewInt(5)), word(uint256.NewInt(rt))...)}
	}
	d.followIRM([]eth.Log{ev(other, 999)})
	if d.rates.At[id].Int64() != 100 {
		t.Fatalf("event from an unproven IRM changed the rate: %s", d.rates.At[id])
	}
	d.followIRM([]eth.Log{ev(irm, 1268391679)})
	if d.rates.At[id].Int64() != 1268391679 {
		t.Fatalf("rateAtTarget %s, want 1268391679", d.rates.At[id])
	}
	d.applyIRMProof(rateRefresh{block: 5, proof: map[morpho.Addr]liq.IRMProof{irm: {Markets: 3, Match: 2, FirstBad: id}}})
	d.out.Close()
	if d.rates.Exact[irm] || d.irmDemoted != 1 || d.alerts != 1 {
		t.Fatalf("mismatch must demote the IRM: exact %v demoted %d alerts %d", d.rates.Exact[irm], d.irmDemoted, d.alerts)
	}
}

// detect 2026-10-20: the network was down for minutes and detect QUIT after 4 failed log
// fetches. Now a block whose logs cannot be fetched is reported as errNoLogs with nothing
// applied, so the main loop keeps it and retries on the next head.
func TestApplyBlocksNetworkDown(t *testing.T) {
	d, logs, _ := testDetector(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer srv.Close()
	hot := eth.NewClient(srv.URL)
	hot.MaxRetries = 0
	logs.hot, logs.logf = hot, func(string, ...any) {}
	logs.addrs = []func() []string{func() []string { return []string{morphoA} }}
	logs.hash, logs.logs = "0xb100", nil // block 100 already fetched (empty)
	n, err := d.applyBlocks(context.Background(), []chain.Header{{Number: 100, Hash: "0xb100"}, {Number: 101, Hash: "0xb101"}, {Number: 102, Hash: "0xb102"}}, false)
	if n != 1 || !errors.Is(err, errNoLogs) {
		t.Fatalf("applied %d, err %v: want 1 applied and errNoLogs for block 101", n, err)
	}
	if d.ms.S.Markets == nil || len(d.ms.S.Markets) != 0 {
		t.Fatalf("nothing of the failed block may be applied")
	}
}

// W6.1 bid audit: winner's priority fee per gas = effectiveGasPrice - base fee; our tip "wins" when >= it.
func TestPriorityPerGasAndBidAudit(t *testing.T) {
	// 0.012 gwei paid, 0.004 gwei base -> 0.008 gwei = 8,000,000 wei per gas
	if p, ok := priorityPerGas("0xb71b00", "0x3d0900"); !ok || p != 8_000_000 {
		t.Fatalf("prio %d %v", p, ok)
	}
	for _, c := range [][2]string{{"", "0x1"}, {"0x1", ""}, {"0x1", "0x2"}, {"zz", "0x1"}} {
		if _, ok := priorityPerGas(c[0], c[1]); ok {
			t.Errorf("%v must be unknown", c)
		}
	}
	bids := []raceBid{{tx: "0xa", ourTip: 20_000_000}, {tx: "0xb", ourTip: 5_000_000}, {tx: "0xc", ourTip: 8_000_000},
		{tx: "0xd", ourTip: 1}} // 0xd: winner fee unknown -> not counted
	prio := map[string]uint64{"0xa": 10_000_000, "0xb": 6_000_000, "0xc": 8_000_000}
	known, beat, w50, w90, o50 := bidAudit(bids, prio)
	// beat: a (20 > 10) and c (8 = 8, a tie counts as at least the winner's); b loses (5 < 6)
	if known != 3 || beat != 2 || w50 != 8_000_000 || w90 != 10_000_000 || o50 != 8_000_000 {
		t.Fatalf("audit known %d beat %d w50 %d w90 %d o50 %d", known, beat, w50, w90, o50)
	}
	if k, _, _, _, _ := bidAudit(bids, nil); k != 0 {
		t.Fatal("no winner fees: nothing known")
	}
}
