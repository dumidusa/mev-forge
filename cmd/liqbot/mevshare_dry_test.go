package main

import (
	"bytes"
	"encoding/csv"
	"encoding/hex"
	"math"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/clmm"
	"github.com/dumidu/mev-sim/internal/dexquote"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/keccak"
	"github.com/dumidu/mev-sim/internal/modules/backrun"
	"github.com/holiman/uint256"
)

func u256d(t *testing.T, s string) *uint256.Int {
	t.Helper()
	v, err := uint256.FromDecimal(s)
	if err != nil {
		t.Fatal(s, err)
	}
	return v
}

func words(vs ...*uint256.Int) []byte {
	var out []byte
	for _, v := range vs {
		b := v.Bytes32()
		out = append(out, b[:]...)
	}
	return out
}

func TestGetPairSelector(t *testing.T) {
	h := keccak.Sum256([]byte("getPair(address,address)"))
	if !bytes.Equal(h[:4], selGetPairV2) || hex.EncodeToString(selGetPairV2) != "e6a43905" {
		t.Fatalf("getPair selector %x", selGetPairV2)
	}
}

// Hand-computed: 0.9 of (GROSS - gas) goes to the builder.
func TestMsNet(t *testing.T) {
	if bid, net := msNet(10, 2, 0.9); math.Abs(bid-7.2) > 1e-9 || math.Abs(net-0.8) > 1e-9 {
		t.Fatal(bid, net)
	}
	if bid, net := msNet(1, 2, 0.9); bid != 0 || net != -1 { // below its gas: no bid, a loss if sent
		t.Fatal(bid, net)
	}
}

// V2 Swap(amount0In, amount1In, amount0Out, amount1Out) -> reserves r + in - out.
// 100,000 USDC in on 2,000,000 USDC / 1,000 X: out = 99,700e6 x 1,000e18 / (2,000,000e6 x 1000 + 99,700e6)
// = 47.482973758155927037 X (by hand, floored) -> (2,100,000e6, 952.517026241844072963e18).
func TestV2SwapToSync(t *testing.T) {
	r0, r1 := u256d(t, "2000000000000"), u256d(t, "1000000000000000000000")
	data := words(u256d(t, "100000000000"), new(uint256.Int), new(uint256.Int), u256d(t, "47482973758155927037"))
	l, err := v2SwapToSync("0xa", data, r0, r1)
	if err != nil || l.Topics[0] != clmm.TopicSyncClassic || l.Address != "0xa" {
		t.Fatal(l, err)
	}
	if g0, g1 := new(uint256.Int).SetBytes32(l.Data[:32]), new(uint256.Int).SetBytes32(l.Data[32:]); g0.Dec() != "2100000000000" ||
		g1.Dec() != "952517026241844072963" {
		t.Fatal(g0, g1)
	}
	big := words(new(uint256.Int), new(uint256.Int), new(uint256.Int), u256d(t, "1000000000000000000001"))
	if _, err := v2SwapToSync("0xa", big, r0, r1); err == nil {
		t.Fatal("an output above the reserve must be refused (hint simulated on another state)")
	}
	if _, err := v2SwapToSync("0xa", data[:96], r0, r1); err == nil {
		t.Fatal("short data")
	}
}

func TestMsHintSwaps(t *testing.T) {
	v3 := "0x" + strings.Repeat("00", 159) + "01"
	e := msEvent{Logs: []msLog{
		{Address: "0xAA", Topics: []string{topicV3Swap}, Data: v3},        // usable
		{Address: "0xBB", Topics: []string{topicV3Swap}, Data: "0x"},      // amounts hidden
		{Address: "0xCC", Topics: []string{topicV2Swap}, Data: "0x01"},    // too short for a V2 Swap: hidden
		{Address: "0xDD", Topics: []string{topicCurveSwap}, Data: "0x01"}, // another DEX
		{Address: "0xEE", Topics: []string{topicTransfer}, Data: "0x01"},  // not a swap
	}}
	use, hidden, other := msHintSwaps(e)
	if len(use) != 1 || use[0].pool != "0xaa" || use[0].kind != "univ3" || len(use[0].data) != 160 || hidden != 2 || other != 1 {
		t.Fatalf("%+v hidden %d other %d", use, hidden, other)
	}
}

// testDry: pair 0 = Y (token0, 6 decimals, $1) / X (token1); two Uniswap V2 pools, each 2,000,000 Y / 1,000 X.
func testDry(t *testing.T) (*msDry, *backrun.Replay) {
	y, _ := dexquote.ParseAddr("0x0000000000000000000000000000000000000001")
	x, _ := dexquote.ParseAddr("0x0000000000000000000000000000000000000002")
	dr := &msDry{gas: 250000, bidShare: 0.9, landBlocks: 3, minNet: 0.10, maxUSD: 50000, minUSD: 0.5, weth: "0xweth",
		listed: map[dexquote.Addr]bool{y: true, x: true}, poolPair: map[string]int{"0xa": 0, "0xb": 0},
		usd: map[string]float64{strings.ToLower(y.String()): 1e-6, "0xweth": 3000e-18}, head: chain.Header{Number: 100, BaseFee: 10e9}}
	dr.pairs = []m3Pair{{name: "Y/X", t0: ckToken{a: y, sym: "Y"}, t1: ckToken{a: x, sym: "X"}, y: ckToken{a: y}, yIs0: true}}
	dr.pools = []m3Pool{{addr: "0xa", label: "univ2 Y/X", v2: true}, {addr: "0xb", label: "sushi Y/X", v2: true}}
	mk := func() *clmm.V2Pool {
		p := &clmm.V2Pool{Classic: true, FeeBps: 30}
		p.R0.Set(u256d(t, "2000000000000"))
		p.R1.Set(u256d(t, "1000000000000000000000"))
		return p
	}
	rp := &backrun.Replay{Pairs: []*backrun.Pair{{Name: "Y/X", YIs0: true, Probe: units(5, 1e-6), Max: units(50000, 1e-6),
		MinGross: units(0.5, 1e-6)}},
		Pools: []*backrun.Pool{{Addr: "0xa", Label: "univ2 Y/X", V2: mk()}, {Addr: "0xb", Label: "sushi Y/X", V2: mk()}}}
	return dr, rp
}

// The hint: 100,000 Y -> X on pool A. A is left with 2,100,000 Y / 952.517 X (X dear there), so the backrun buys X
// on B and sells it on A. Independent Python brute force (exact V2 integer maths, every input in a +-200,000 unit
// window around the ternary top): best input 45,844.574951 Y, profit 2,144.431969 Y; the top is flat (2,144.431968
// for inputs 100,000 units lower), so the search may return any input on the plateau.
// $: GROSS $2,144.431969 · gas 250,000 x 10 gwei x $3,000 = $7.50 · bid 0.9 x 2,136.931969 = $1,923.2387721 ·
// NET $213.6931969.
func TestEvaluateHintV2(t *testing.T) {
	dr, rp := testDry(t)
	data := words(u256d(t, "100000000000"), new(uint256.Int), new(uint256.Int), u256d(t, "47482973758155927037"))
	h := msHint{recv: time.Now(), ev: msEvent{Hash: "0xhint"}}
	rows, mismatch := dr.evaluateOn(rp, h, []hintSwap{{kind: "univ2", pool: "0xa", topic: topicV2Swap, data: data}})
	if mismatch || len(rows) != 1 {
		t.Fatalf("rows %d mismatch %v", len(rows), mismatch)
	}
	r := rows[0]
	p := r.profit.Uint64()
	if r.buy != "sushi Y/X" || r.sell != "univ2 Y/X" || p < 2144431967 || p > 2144431969 {
		t.Fatalf("buy %s sell %s in %s profit %d", r.buy, r.sell, r.in.Dec(), p)
	}
	// the profit is the pools' exact answer at the returned input (V2 maths by hand)
	out := func(i, rin, rout *big.Int) *big.Int {
		w := new(big.Int).Mul(i, big.NewInt(997))
		return new(big.Int).Div(new(big.Int).Mul(w, rout), new(big.Int).Add(new(big.Int).Mul(rin, big.NewInt(1000)), w))
	}
	b := func(s string) *big.Int { v, _ := new(big.Int).SetString(s, 10); return v }
	mid := out(r.in.ToBig(), b("2000000000000"), b("1000000000000000000000"))
	back := out(mid, b("952517026241844072963"), b("2100000000000"))
	if new(big.Int).Sub(back, r.in.ToBig()).Uint64() != p {
		t.Fatalf("profit %d != exact cycle %s", p, new(big.Int).Sub(back, r.in.ToBig()))
	}
	if math.Abs(r.gasUSD-7.5) > 1e-9 || math.Abs(r.grossUSD-float64(p)/1e6) > 1e-9 || !r.send || r.unverified {
		t.Fatalf("gas %.6f gross %.6f send %v", r.gasUSD, r.grossUSD, r.send)
	}
	wantBid := 0.9 * (float64(p)/1e6 - 7.5)
	if math.Abs(r.bidUSD-wantBid) > 1e-6 || math.Abs(r.netUSD-(float64(p)/1e6-7.5-wantBid)) > 1e-6 || math.Abs(r.netUSD-213.693) > 0.001 {
		t.Fatalf("bid %.6f net %.6f", r.bidUSD, r.netUSD)
	}
	if r.matchPool != "0xa" || !bytes.Equal(r.matchData, data) || r.head != 100 {
		t.Fatal("landing match fields")
	}
}

// A V2 hint simulated on another state (output above our reserve) is not applied: no gap, flagged.
func TestEvaluateHintV2OffState(t *testing.T) {
	dr, rp := testDry(t)
	data := words(new(uint256.Int), u256d(t, "1"), u256d(t, "2000000000001"), new(uint256.Int))
	rows, mismatch := dr.evaluateOn(rp, msHint{ev: msEvent{Hash: "0xh"}}, []hintSwap{{kind: "univ2", pool: "0xa", topic: topicV2Swap, data: data}})
	if !mismatch || len(rows) != 0 {
		t.Fatal(rows, mismatch)
	}
}

// Landing: the hint's swap log at tx 5 of the block, tx 6 swaps on the pair's other pool = a rival's backrun.
// Its priority fee: (12 - 10 gwei) x 150,000 gas = 0.0003 ETH x $3,000 = $0.90.
func TestLandAndBackrun(t *testing.T) {
	dr, _ := testDry(t)
	var sb bytes.Buffer
	dr.csv = csv.NewWriter(&sb)
	data := []byte{1, 2, 3}
	dr.pending = []*msRow{
		{hash: "0xh1", head: 100, pool: "0xa", pairIdx: 0, matchPool: "0xa", matchTopic: topicV2Swap, matchData: data, in: new(uint256.Int), profit: new(uint256.Int), landTx: -1, realUSD: -1},
		{hash: "0xh2", head: 98, pool: "0xa", pairIdx: 0, matchPool: "0xa", matchTopic: topicV2Swap, matchData: []byte{9}, in: new(uint256.Int), profit: new(uint256.Int), landTx: -1, realUSD: -1},
		{hash: "0xh3", head: 100, pool: "0xa", pairIdx: 0, matchPool: "0xa", matchTopic: topicV2Swap, matchData: []byte{8}, in: new(uint256.Int), profit: new(uint256.Int), landTx: -1, realUSD: -1},
	}
	rs := []eth.Receipt{
		{TxIndex: 5, Logs: []eth.Log{{Address: "0xa", Topics: []string{topicV2Swap}, Data: data}}},
		{TxIndex: 6, From: "0xbot", To: "0xexec", GasUsed: 150000, EffectiveGasPrice: big.NewInt(12e9),
			Logs: []eth.Log{{Address: "0xb", Topics: []string{topicV2Swap}, Data: []byte{7}}}},
	}
	real := map[[2]int64]*backrun.Opp{{5, 0}: {Profit: uint256.NewInt(3_000_000)}} // the real gap at tx 5: $3
	dr.land(chain.Header{Number: 101, BaseFee: 10e9}, rs, real)
	if len(dr.done) != 2 || len(dr.pending) != 1 || dr.pending[0].hash != "0xh3" {
		t.Fatalf("done %d pending %d", len(dr.done), len(dr.pending))
	}
	r := dr.done[0]
	if !r.landed || r.landTx != 5 || r.landBlock != 101 || !r.backrun || r.backTo != "0xexec" || r.backFrom != "0xbot" ||
		math.Abs(r.backPrioUSD-0.9) > 1e-9 || math.Abs(r.realUSD-3) > 1e-9 {
		t.Fatalf("%+v", r)
	}
	if dr.done[1].hash != "0xh2" || dr.done[1].landed { // head 98 + 3 blocks <= 101: given up, not landed
		t.Fatalf("%+v", dr.done[1])
	}
	if lines := strings.Count(sb.String(), "\n"); lines != 2 {
		t.Fatalf("csv lines %d", lines)
	}
}

// Selftest hints: per pair, only the block's first tx that touches it, and only when that touch is a pure swap.
func TestSelftestHints(t *testing.T) {
	pp := map[string]int{"0xa": 0, "0xb": 0, "0xc": 1}
	rs := []eth.Receipt{
		{TxHash: "0xt0", Logs: []eth.Log{{Address: "0xa", Topics: []string{topicV3Swap}, Data: []byte{1}}}},                                                            // pair 0 first: hint
		{TxHash: "0xt1", Logs: []eth.Log{{Address: "0xb", Topics: []string{topicV2Swap}, Data: []byte{2}}, {Address: "0xb", Topics: []string{clmm.TopicSyncClassic}}}}, // pair 0 again: no
		{TxHash: "0xt2", Logs: []eth.Log{{Address: "0xc", Topics: []string{clmm.TopicMint}}}},                                                                          // pair 1 first is a Mint: no
		{TxHash: "0xt3", Logs: []eth.Log{{Address: "0xc", Topics: []string{topicV3Swap}, Data: []byte{3}}}},                                                            // pair 1 seen: no
		{TxHash: "0xt4", Logs: []eth.Log{{Address: "0xz", Topics: []string{topicV3Swap}, Data: []byte{4}}}},                                                            // not watched
	}
	hs := msSelftestHints(rs, pp)
	if len(hs) != 1 || hs[0].ev.Hash != "0xt0" || len(hs[0].ev.Logs) != 1 || hs[0].ev.Logs[0].Data != "0x01" {
		t.Fatalf("%+v", hs)
	}
}

// pre-hint gap: two identical pools have none; with pool A already in the post-swap state (= a stale book that
// missed a block) the "pre" gap equals the hand-computed 2,144.431969 Y backrun -> the hint did not make it
func TestPreGap(t *testing.T) {
	_, rp := testDry(t)
	if g := msPreGap(rp)[0]; g == nil || !g.IsZero() {
		t.Fatalf("identical pools: %v", g)
	}
	rp.Pools[0].V2.R0.Set(u256d(t, "2100000000000"))
	rp.Pools[0].V2.R1.Set(u256d(t, "952517026241844072963"))
	if g := msPreGap(rp)[0].Uint64(); g < 2144431967 || g > 2144431969 {
		t.Fatalf("stale gap %d", g)
	}
}
