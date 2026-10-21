package oraclesync

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/multicall"
	"github.com/dumidu/mev-sim/internal/oracle"
	"github.com/holiman/uint256"
)

// ---- a fake chain behind a fake Multicall3: (block hash, target, calldata) -> answer

type fakeRPC struct {
	state map[string]map[string][]byte // hash -> target|calldata hex -> return data (missing = revert)

}

func key(target string, data []byte) string {
	return strings.ToLower(target) + "|" + hex.EncodeToString(data)
}

func (f *fakeRPC) set(hash string, target oracle.Addr, data []byte, ret ...[]byte) {
	if f.state[hash] == nil {
		f.state[hash] = map[string][]byte{}
	}
	f.state[hash][key(target.String(), data)] = join(ret...)
}

func (f *fakeRPC) copyBlock(from, to string) {
	f.state[to] = map[string][]byte{}
	for k, v := range f.state[from] {
		f.state[to][k] = v
	}
}

func at(b []byte, i int) int { return int(binary.BigEndian.Uint64(b[i+24 : i+32])) }

func (f *fakeRPC) Call(_ context.Context, method string, params []any, out any) error {
	if method != "eth_call" {
		return fmt.Errorf("unexpected %s", method)
	}
	data, _ := hex.DecodeString(params[0].(map[string]string)["data"][2:])
	st, ok := f.state[params[1].(map[string]any)["blockHash"].(string)]
	if !ok {
		return fmt.Errorf("unknown block")
	}
	b := data[4:] // aggregate3 calldata, layout as in multicall.Encode
	arr := at(b, 0)
	n := at(b, arr)
	heads := arr + 32
	var results [][]byte
	var oks []bool
	for i := 0; i < n; i++ {
		t := heads + at(b, heads+32*i)
		target := "0x" + hex.EncodeToString(b[t+12:t+32])
		l := at(b, t+at(b, t+64))
		cd := b[t+at(b, t+64)+32:][:l]
		r, ok := st[key(target, cd)]
		results, oks = append(results, r), append(oks, ok)
	}
	*(out.(*string)) = eth.Hex(encodeResults(oks, results))
	return nil
}

// encodeResults is the ABI of (bool success, bytes returnData)[].
func encodeResults(oks []bool, rs [][]byte) []byte {
	out := join(w(32), w(uint64(len(rs))))
	var tails []byte
	off := 32 * len(rs)
	for i, r := range rs {
		out = append(out, w(uint64(off))...)
		ok := uint64(0)
		if oks[i] {
			ok = 1
		}
		pad := make([]byte, (len(r)+31)/32*32-len(r))
		t := join(w(ok), w(64), w(uint64(len(r))), r, pad)
		tails = append(tails, t...)
		off += len(t)
	}
	return append(out, tails...)
}

func w(n uint64) []byte       { b := make([]byte, 32); binary.BigEndian.PutUint64(b[24:], n); return b }
func wu(x uint256.Int) []byte { b := x.Bytes32(); return b[:] }
func wa(a oracle.Addr) []byte { b := make([]byte, 32); copy(b[12:], a[:]); return b }
func join(p ...[]byte) []byte {
	var o []byte
	for _, x := range p {
		o = append(o, x...)
	}
	return o
}
func u(s string) uint256.Int  { var x uint256.Int; x.SetFromDecimal(s); return x }
func round(ans string) []byte { return join(w(1), wu(u(ans)), w(0), w(1700000000), w(1)) }
func str(s string) []byte {
	return join(w(32), w(uint64(len(s))), []byte(s), make([]byte, 32-len(s)%32))
}
func addrs(as ...oracle.Addr) []byte {
	o := join(w(32), w(uint64(len(as))))
	for _, a := range as {
		o = append(o, wa(a)...)
	}
	return o
}
func uints(xs ...string) []byte {
	o := join(w(32), w(uint64(len(xs))))
	for _, x := range xs {
		o = append(o, wu(u(x))...)
	}
	return o
}

var (
	O1, O2, O3   = oracle.Addr{0x01}, oracle.Addr{0x02}, oracle.Addr{0x03}
	F1, F2       = oracle.Addr{0xf1}, oracle.Addr{0xf2}
	A1, A2       = oracle.Addr{0xa1}, oracle.Addr{0xa2}
	V            = oracle.Addr{0x5a}
	AaveO        = oracle.Addr{0xae}
	X, Y         = oracle.Addr{0x11}, oracle.Addr{0x22}
	sample       = u("1000000000000000000")
	priceAtLoad  = "36000000000000000000000000000000000000" // 1e16 * 1.2e18 * 3000e8 / 1e8
	priceBlock11 = "36663000000000000000000000000000000000" // 1e16 * 1.21e18 * 3030e8 / 1e8
)

// O1: ChainlinkOracleV2 = base vault V (sample 1e18) x BASE_FEED_1 F1 (event, aggregator A1)
//
//	/ QUOTE_FEED_1 F2 (no aggregator(): polled), SCALE 1e16
//
// O2: custom (only price()); O3: same getters as O1 but price() says 5 -> polled.
func loadBlock(f *fakeRPC, h string) {
	for _, o := range []oracle.Addr{O1, O3} {
		f.set(h, o, oracle.SelScaleFactor, wu(u("10000000000000000")))
		f.set(h, o, oracle.SelBaseVault, wa(V))
		f.set(h, o, oracle.SelBaseVaultSample, wu(sample))
		f.set(h, o, oracle.SelQuoteVault, wa(oracle.Addr{}))
		f.set(h, o, oracle.SelQuoteVaultSample, w(1))
		f.set(h, o, oracle.SelBaseFeed1, wa(F1))
		f.set(h, o, oracle.SelBaseFeed2, wa(oracle.Addr{}))
		f.set(h, o, oracle.SelQuoteFeed1, wa(F2))
		f.set(h, o, oracle.SelQuoteFeed2, wa(oracle.Addr{}))
	}
	f.set(h, O1, oracle.SelPrice, wu(u(priceAtLoad)))
	f.set(h, O3, oracle.SelPrice, w(5))
	f.set(h, O2, oracle.SelPrice, w(777))
	f.set(h, F1, oracle.SelAggregator, wa(A1))
	f.set(h, F1, oracle.SelLatestRoundData, round("300000000000"))
	f.set(h, F1, oracle.SelDescription, str("ETH / USD"))
	f.set(h, F1, oracle.SelDecimals, w(8))
	f.set(h, F2, oracle.SelLatestRoundData, round("100000000"))
	f.set(h, F2, oracle.SelDescription, str("USDC / USD"))
	f.set(h, F2, oracle.SelDecimals, w(8))
	f.set(h, V, oracle.ConvertToAssetsCall(&sample), wu(u("1200000000000000000")))
	f.set(h, AaveO, oracle.SelBaseCurrencyUnit, w(100000000))
	f.set(h, AaveO, oracle.GetAssetsPricesCall([]oracle.Addr{X, Y}), uints("100000000", "300000000000"))
}

func answerLog(agg oracle.Addr, answer string) eth.Log {
	return eth.Log{Address: agg.String(), Topics: []string{oracle.TopicAnswerUpdated, eth.Hex(wu(u(answer))), eth.Hex(w(9))},
		Data: w(1700000010)}
}

func TestLoadFollowDriftRepairRevert(t *testing.T) {
	ctx := context.Background()
	f := &fakeRPC{state: map[string]map[string][]byte{}}
	loadBlock(f, "0xa")
	// block 11 (0xb): ETH 3000 -> 3030 by event; vault 1.2 -> 1.21; O2 777 -> 778; Aave Y 3030
	f.copyBlock("0xa", "0xb")
	f.set("0xb", V, oracle.ConvertToAssetsCall(&sample), wu(u("1210000000000000000")))
	f.set("0xb", O2, oracle.SelPrice, w(778))
	f.set("0xb", O1, oracle.SelPrice, wu(u(priceBlock11)))
	f.set("0xb", F1, oracle.SelLatestRoundData, round("303000000000"))
	f.set("0xb", AaveO, oracle.GetAssetsPricesCall([]oracle.Addr{X, Y}), uints("100000000", "303000000000"))
	logs := map[string][]eth.Log{"0xb": {answerLog(A1, "303000000000"), answerLog(A2, "1")}}

	y := &Syncer{S: oracle.NewState(), RPC: f, Hot: f, Multicall: "0x00000000000000000000000000000000000000mc",
		Batch: 5, Parallel: 2, AaveOracle: AaveO.String(), AaveAssets: []oracle.Addr{X, Y},
		Logs: func(_ context.Context, h string) ([]eth.Log, error) { return logs[h], nil }}
	y.Multicall = "0x000000000000000000000000000000000000ca11"
	m1, m2, m3, m0 := [32]byte{1}, [32]byte{2}, [32]byte{3}, [32]byte{4}
	rep, err := y.Load(ctx, []MarketRef{{m1, O1}, {m2, O2}, {m3, O3}, {m0, oracle.Addr{}}}, "0xa")
	if err != nil {
		t.Fatal(err)
	}
	if rep.Oracles != 3 || rep.ChainlinkV2 != 1 || rep.WithVault != 1 || rep.Polled != 2 || rep.NotFormula != 1 ||
		rep.EventFeeds != 1 || rep.PolledFeeds != 1 {
		t.Fatalf("report %+v", rep)
	}
	o1, o2, o3 := y.S.Oracles[O1], y.S.Oracles[O2], y.S.Oracles[O3]
	if o1.Price.Dec() != priceAtLoad || o2.Price.Uint64() != 777 || o3.Price.Uint64() != 5 || y.Markets[m1] != o1 || y.Markets[m0] != nil {
		t.Fatalf("load prices %s %s %s", o1.Price.Dec(), o2.Price.Dec(), o3.Price.Dec())
	}
	if y.AaveUnit.Uint64() != 100000000 || y.S.Aave[Y].Uint64() != 300000000000 {
		t.Fatal("aave load")
	}
	// per block: F2 latestRoundData, O1 vault, O2 price, O3 price, Aave = 5 calls; followed: A1 only
	if n := y.PollSize(); n != 5 || len(y.S.Aggregators()) != 1 {
		t.Fatalf("poll size %d, aggregators %v", n, y.S.Aggregators())
	}

	res, err := y.ApplyBlock(ctx, chain.Header{Number: 11, Hash: "0xb"})
	if err != nil || res.PollErr != nil {
		t.Fatal(err, res.PollErr)
	}
	if len(res.Updates) != 1 || res.Updates[0].Feed.Desc != "ETH / USD" || res.AaveChanged != 1 {
		t.Fatalf("updates %+v aave %d", res.Updates, res.AaveChanged)
	}
	if o1.Price.Dec() != priceBlock11 || o2.Price.Uint64() != 778 || len(res.Changed) != 2 {
		t.Fatalf("block 11: o1 %s o2 %s changed %d", o1.Price.Dec(), o2.Price.Dec(), len(res.Changed))
	}

	// drift at 0xb: everything equals the chain
	dr, err := y.PrepareDrift("0xb").Run(ctx)
	if err != nil || len(dr.Bad)+len(dr.Moved)+len(dr.AaveBad) != 0 {
		t.Fatalf("drift at 0xb: %v %+v", err, dr)
	}

	// drift against a chain where O1 says something else and F1 moved to A2
	f.copyBlock("0xb", "0xc")
	f.set("0xc", O1, oracle.SelPrice, w(1))
	f.set("0xc", F1, oracle.SelAggregator, wa(A2))
	dr, err = y.PrepareDrift("0xc").Run(ctx)
	if err != nil || len(dr.Bad) != 1 || len(dr.Moved) != 1 || len(dr.AaveBad) != 0 {
		t.Fatalf("drift at 0xc: %v %+v", err, dr)
	}
	y.Repair(dr)
	if o1.Kind != oracle.KindPolled || len(y.S.Aggregators()) != 0 || y.Stats.Demoted != 2 {
		t.Fatalf("repair: kind %s aggregators %v demoted %d", o1.Kind, y.S.Aggregators(), y.Stats.Demoted)
	}
	if n := y.PollSize(); n != 6 { // + F1 latestRoundData + O1 price()
		t.Fatalf("poll size after repair %d", n)
	}

	// reorg of block 11: back to the load values
	y.Revert([]chain.Header{{Number: 11, Hash: "0xb"}})
	if o2.Price.Uint64() != 777 || y.S.Aave[Y].Uint64() != 300000000000 || y.S.Feeds[F1].Answer.Dec() != "300000000000" {
		t.Fatalf("after revert: o2 %s aave %s F1 %s", o2.Price.Dec(), y.S.Aave[Y].Dec(), y.S.Feeds[F1].Answer.Dec())
	}

	// a failed poll keeps old values, and the next drift skips polled oracles
	delete(f.state, "0xd") // unknown block -> eth_call error
	logs["0xd"] = nil
	res, err = y.ApplyBlock(ctx, chain.Header{Number: 12, Hash: "0xd"})
	if err != nil || res.PollErr == nil || y.Stats.PollFailed != 1 {
		t.Fatalf("failed poll: %v %v", err, res.PollErr)
	}

	// catch-up: SkipPoll applies logs only (no eth_call at that block, so an
	// unknown block cannot fail), polled values stay, and staleness is kept
	logs["0xe"] = nil
	y.SkipPoll = true
	before := o2.Price.Uint64()
	res, err = y.ApplyBlock(ctx, chain.Header{Number: 13, Hash: "0xe"})
	y.SkipPoll = false
	if err != nil || res.PollErr != nil || y.Stats.PollSkipped != 1 || y.Stats.PollFailed != 1 || o2.Price.Uint64() != before || !y.pollStale {
		t.Fatalf("skip poll: %v %v skipped %d failed %d o2 %d stale %v", err, res.PollErr, y.Stats.PollSkipped, y.Stats.PollFailed, o2.Price.Uint64(), y.pollStale)
	}
}

// The real Morpho markets give 4 feed getters + 2 vaults per oracle; make
// sure several oracles sharing one feed all reprice from one log.
func TestSharedFeedRepricesAll(t *testing.T) {
	s := oracle.NewState()
	f := &oracle.Feed{Proxy: F1, Aggregator: A1, Mode: oracle.FeedEvent, Answer: u("100")}
	s.AddFeed(f)
	var os []*oracle.Oracle
	for i := byte(1); i <= 3; i++ {
		o := &oracle.Oracle{Addr: oracle.Addr{i}, Scale: u(fmt.Sprint(i)), BaseAssets: u("1"), QuoteAssets: u("1"),
			Feeds: [4]*oracle.Feed{f, nil, nil, nil}}
		s.AddOracle(o)
		os = append(os, o)
	}
	s.BeginBlock(1)
	if _, err := s.ApplyLog(answerLog(A1, "200")); err != nil {
		t.Fatal(err)
	}
	if ch := s.EndBlock(1); len(ch) != 3 {
		t.Fatalf("%d repriced, want 3", len(ch))
	}
	for i, o := range os {
		if o.Price.Uint64() != uint64(200*(i+1)) {
			t.Fatalf("oracle %d price %s", i, o.Price.Dec())
		}
	}
}

var _ multicall.Caller = (*fakeRPC)(nil)

// Chainlink SVR (detect 2026-10-21): the auction winner's tx moves the price with only
// SecondaryRoundIdUpdated (no AnswerUpdated). The feed must be re-read at that block and its
// oracles repriced: ETH 3000 -> 3060 => O1 = 1e16 x 1.2e18 x 3060e8 / 1e8 = 3.672e37 (by hand).
func TestSVRSecondaryUpdateReprices(t *testing.T) {
	ctx := context.Background()
	f := &fakeRPC{state: map[string]map[string][]byte{}}
	loadBlock(f, "0xa")
	f.copyBlock("0xa", "0xc")
	f.set("0xc", F1, oracle.SelLatestRoundData, round("306000000000"))
	svr := eth.Log{Address: A1.String(), Topics: []string{oracle.TopicSecondaryRoundIdUpdated, eth.Hex(w(7))}}
	logs := map[string][]eth.Log{"0xc": {svr}}
	y := &Syncer{S: oracle.NewState(), RPC: f, Hot: f, Multicall: "0x000000000000000000000000000000000000ca11",
		Batch: 5, Parallel: 2, Logs: func(_ context.Context, h string) ([]eth.Log, error) { return logs[h], nil }}
	m1 := [32]byte{1}
	if _, err := y.Load(ctx, []MarketRef{{m1, O1}}, "0xa"); err != nil {
		t.Fatal(err)
	}
	res, err := y.ApplyBlock(ctx, chain.Header{Number: 12, Hash: "0xc"})
	if err != nil {
		t.Fatal(err)
	}
	if got := y.S.Oracles[O1].Price.Dec(); got != "36720000000000000000000000000000000000" {
		t.Fatalf("O1 after SVR update: %s", got)
	}
	if len(res.Updates) != 1 || res.Updates[0].New.Dec() != "306000000000" || y.Stats.SVRUpdates != 1 {
		t.Fatalf("updates %+v svr %d", res.Updates, y.Stats.SVRUpdates)
	}
}

// SVR feed answer changes WITHOUT any event (secondary -> primary after a delay): once the feed is
// polled, the next block's poll reprices it. ETH 3000 -> 3015, no logs: O1 = 3.6e37 x 1.005 = 3.618e37.
func TestPollFeedsOfFollowsSilentChange(t *testing.T) {
	ctx := context.Background()
	f := &fakeRPC{state: map[string]map[string][]byte{}}
	loadBlock(f, "0xa")
	f.copyBlock("0xa", "0xd")
	f.set("0xd", F1, oracle.SelLatestRoundData, round("301500000000"))
	y := &Syncer{S: oracle.NewState(), RPC: f, Hot: f, Multicall: "0x000000000000000000000000000000000000ca11",
		Batch: 5, Parallel: 2, Logs: func(context.Context, string) ([]eth.Log, error) { return nil, nil }}
	if _, err := y.Load(ctx, []MarketRef{{[32]byte{1}, O1}}, "0xa"); err != nil {
		t.Fatal(err)
	}
	before := y.PollSize()
	if n := y.PollFeedsOf(A1); n != 1 || len(y.S.Aggregators()) != 0 || y.PollSize() != before+1 || y.Stats.SVRPolled != 1 {
		t.Fatalf("switched %d, aggregators %v, poll %d -> %d", n, y.S.Aggregators(), before, y.PollSize())
	}
	if _, err := y.ApplyBlock(ctx, chain.Header{Number: 13, Hash: "0xd"}); err != nil {
		t.Fatal(err)
	}
	if got := y.S.Oracles[O1].Price.Dec(); got != "36180000000000000000000000000000000000" {
		t.Fatalf("O1 after a silent SVR change: %s", got)
	}
}

// C4 hot/cold poll: only O2 is hot. At block 16 (not a multiple of 15) O1's vault and its polled
// quote feed are NOT re-read (O1 keeps its price, is marked cold for the drift check); O2 is.
// At block 30 everything is re-read.
func TestPollHotCold(t *testing.T) {
	ctx := context.Background()
	f := &fakeRPC{state: map[string]map[string][]byte{}}
	loadBlock(f, "0xa")
	for _, h := range []string{"0x10", "0x1e"} {
		f.copyBlock("0xa", h)
		f.set(h, V, oracle.ConvertToAssetsCall(&sample), wu(u("1210000000000000000")))
		f.set(h, O2, oracle.SelPrice, w(778))
	}
	y := &Syncer{S: oracle.NewState(), RPC: f, Hot: f, Multicall: "0x000000000000000000000000000000000000ca11",
		Batch: 5, Parallel: 2, Logs: func(context.Context, string) ([]eth.Log, error) { return nil, nil },
		HotOracle: func(a oracle.Addr) bool { return a == O2 }, ColdEvery: 15}
	if _, err := y.Load(ctx, []MarketRef{{[32]byte{1}, O1}, {[32]byte{2}, O2}}, "0xa"); err != nil {
		t.Fatal(err)
	}
	o1, o2 := y.S.Oracles[O1], y.S.Oracles[O2]
	// staggered per oracle: O1 = 0x01.. is due when (block + 0x01 + 0x00) % 15 == 0 -> block 29
	due := uint64(29)
	if _, err := y.ApplyBlock(ctx, chain.Header{Number: due + 1, Hash: "0x10"}); err != nil {
		t.Fatal(err)
	}
	if o2.Price.Uint64() != 778 || o1.Price.Dec() != priceAtLoad || !y.coldSkip[O1] || y.coldSkip[O2] || y.Stats.PollColdSkipped == 0 {
		t.Fatalf("not due: o1 %s o2 %s cold %v skipped %d", o1.Price.Dec(), o2.Price.Dec(), y.coldSkip, y.Stats.PollColdSkipped)
	}
	if j := y.PrepareDrift("0x10"); !j.cold[indexOf(j.oracles, o1)] {
		t.Fatal("drift must not compare a cold oracle that was not re-read")
	}
	if _, err := y.ApplyBlock(ctx, chain.Header{Number: due, Hash: "0x1e"}); err != nil {
		t.Fatal(err)
	}
	// vault 1.2 -> 1.21: O1 = 1e16 x 1.21e18 x 3000e8 / 1e8 = 3.63e37
	if o1.Price.Dec() != "36300000000000000000000000000000000000" || len(y.coldSkip) != 0 {
		t.Fatalf("due: o1 %s cold %v", o1.Price.Dec(), y.coldSkip)
	}
}

func indexOf(os []*oracle.Oracle, o *oracle.Oracle) int {
	for i, x := range os {
		if x == o {
			return i
		}
	}
	return -1
}
