package main

import (
	"bytes"
	"encoding/hex"
	"math"
	"testing"

	"github.com/dumidu/mev-sim/internal/clmm"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/keccak"
	"github.com/dumidu/mev-sim/internal/modules/backrun"
	"github.com/holiman/uint256"
)

func TestHyperArbTopicsAndLookups(t *testing.T) {
	if h := keccak.Sum256([]byte("Swap(address,uint256,uint256,uint256,uint256,address)")); topicV2Swap != eth.Hex(h[:]) {
		t.Fatal("V2 Swap topic")
	}
	fee, ts := int64(3000), int64(-60)
	t0, t1 := "0x5555555555555555555555555555555555555555", "0xb88339cb7199b77e23db6e890353e22632ba630f"
	cases := []struct {
		p   haPoolCfg
		sig string
		arg []byte
	}{
		{haPoolCfg{Kind: "v2", Factory: "0xf", Token0: t0, Token1: t1}, "getPair(address,address)", nil},
		{haPoolCfg{Kind: "v3", VerifiedBy: "getPool(fee)", Fee: &fee, Token0: t0, Token1: t1}, "getPool(address,address,uint24)", word32i(3000)},
		{haPoolCfg{Kind: "v3", VerifiedBy: "getPool(tickSpacing)", TickSpacing: &ts, Token0: t0, Token1: t1}, "getPool(address,address,int24)", word32i(-60)},
	}
	for _, c := range cases {
		call, err := haLookup(c.p)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(call.Data[:4], sel4(c.sig)) || len(call.Data) != 4+64+len(c.arg) || !bytes.Equal(call.Data[68:], c.arg) {
			t.Fatalf("%s: %x", c.sig, call.Data)
		}
		if hex.EncodeToString(call.Data[4+12:4+32]) != t0[2:] || hex.EncodeToString(call.Data[36+12:36+32]) != t1[2:] {
			t.Fatalf("%s: token args %x", c.sig, call.Data)
		}
	}
	// -60 as int24 in an ABI word: two's complement, all 0xff in front
	if w := word32i(-60); w[0] != 0xff || w[31] != 0xc4 {
		t.Fatalf("word32i(-60) = %x", w)
	}
	if _, err := haLookup(haPoolCfg{Kind: "v3", VerifiedBy: "getPool(fee)", Token0: t0, Token1: t1}); err == nil {
		t.Fatal("a v3 pool without its fee cannot be looked up")
	}
}

// 260,000 gas x (0.1 + 0.1 gwei) x $62.40 per 1e18 wei = 260,000 x 2e8 x 6.24e-17 = $0.0032448 (hand-computed)
func TestHyperArbGasUSD(t *testing.T) {
	if g := haGasUSD(260_000, 100_000_000, 0.1, 62.40/1e18); math.Abs(g-0.0032448) > 1e-10 {
		t.Fatalf("gas $%v", g)
	}
}

func v2Data(vals ...uint64) []byte {
	var out []byte
	for _, v := range vals {
		w := make([]byte, 32)
		uint256.NewInt(v).WriteToSlice(w)
		out = append(out, w...)
	}
	return out
}

// Pre-swap reserves 100,000 / 200,000; 1,000 token0 in. 30 bps maths: 1,974 out (internal/clmm TestClassicAmountOut).
// Post reserves (Sync) = 101,000 / 198,026.
func TestHyperArbV2FeeCheck(t *testing.T) {
	sync := eth.Log{Topics: []string{clmm.TopicSyncClassic}, Data: v2Data(101_000, 198_026)}
	swap := func(out1 uint64) eth.Log {
		return eth.Log{Topics: []string{topicV2Swap}, Data: v2Data(1000, 0, 0, out1)}
	}
	if got := haV2FeeCheck(swap(1974), sync, 30); got != "exact" {
		t.Fatalf("exact: %s", got)
	}
	syncLess := eth.Log{Topics: sync.Topics, Data: v2Data(101_000, 198_030)} // the caller took 1,970 only
	if got := haV2FeeCheck(swap(1970), syncLess, 30); got != "below" {
		t.Fatalf("below: %s", got)
	}
	syncMore := eth.Log{Topics: sync.Topics, Data: v2Data(101_000, 198_020)} // 1,980 out: only a lower fee allows it
	if got := haV2FeeCheck(swap(1980), syncMore, 30); got != "above" {
		t.Fatalf("above: %s", got)
	}
	// the other direction: 1,000 token1 in, 496 token0 out (hand: TestClassicAmountOut) -> post 99,504 / 201,000
	back := eth.Log{Topics: []string{topicV2Swap}, Data: v2Data(0, 1000, 496, 0)}
	if got := haV2FeeCheck(back, eth.Log{Data: v2Data(99_504, 201_000)}, 30); got != "exact" {
		t.Fatalf("1->0: %s", got)
	}
	if got := haV2FeeCheck(eth.Log{Data: v2Data(5, 5, 1, 1)}, sync, 30); got != "skip" {
		t.Fatalf("two-sided: %s", got)
	}
}

func TestHyperArbTracker(t *testing.T) {
	var tr haTracker
	a := haObs{key: "a", net: 1}
	b := haObs{key: "b", net: 2}
	if op, cl := tr.step(10, []haObs{a}); len(op) != 1 || len(cl) != 0 {
		t.Fatalf("poll 1: %d opened %d closed", len(op), len(cl))
	}
	a2 := a
	a2.net = 3
	if op, cl := tr.step(14, []haObs{a2, b}); len(op) != 1 || op[0].key != "b" || len(cl) != 0 {
		t.Fatal("poll 2: b opens, a stays")
	}
	op, cl := tr.step(18, []haObs{b})
	if len(op) != 0 || len(cl) != 1 || cl[0].key != "a" || cl[0].first != 10 || cl[0].last != 14 || cl[0].closedAt != 18 ||
		cl[0].polls != 2 || cl[0].maxNet != 3 || cl[0].net != 1 {
		t.Fatalf("poll 3: a closes: %+v", cl)
	}
	if len(tr.open) != 1 || tr.open["b"].polls != 2 || len(tr.done) != 1 {
		t.Fatalf("state: %+v %+v", tr.open, tr.done)
	}
}

func classicPool(r0, r1 uint64) *clmm.V2Pool {
	p := &clmm.V2Pool{Classic: true, FeeBps: 30}
	p.R0.SetUint64(r0)
	p.R1.SetUint64(r1)
	return p
}

// Two V2 pairs of one pair, X 10 % dearer in the second: Y -> X on the cheap pool, X -> Y on the dear one.
// backrun.Best must find (within 2 units, its documented tolerance) what a brute force over every size finds.
func TestHyperArbLegsDirection(t *testing.T) {
	for _, yIs0 := range []bool{true, false} {
		cheap, dear := classicPool(10_000, 10_000), classicPool(11_000, 10_000) // token0 = Y: X dearer in "dear"
		if !yIs0 {
			cheap, dear = classicPool(10_000, 10_000), classicPool(10_000, 11_000) // token1 = Y
		}
		buy, sell := haLegs(nil, nil, cheap, dear, yIs0)
		if !haProbeOK(buy, sell, uint256.NewInt(100)) { // 100 Y -> 98 X -> 106 Y (hand, yIs0)
			t.Fatalf("yIs0=%v: the probe sees no gap", yIs0)
		}
		bestBrute := uint64(0)
		for x := uint64(1); x <= 2000; x++ {
			m, err1 := buy(uint256.NewInt(x))
			if err1 != nil || m.IsZero() {
				continue
			}
			o, err2 := sell(m)
			if err2 == nil && o.Uint64() > x && o.Uint64()-x > bestBrute {
				bestBrute = o.Uint64() - x
			}
		}
		r := backrun.Best(buy, sell, uint256.NewInt(2000))
		if bestBrute == 0 || r.Profit.Uint64()+2 < bestBrute || r.Profit.Uint64() > bestBrute {
			t.Fatalf("yIs0=%v: Best %s vs brute %d", yIs0, r.Profit.Dec(), bestBrute)
		}
		// the wrong way round loses: no probe gap, Best finds nothing
		rb, rs := haLegs(nil, nil, dear, cheap, yIs0)
		if haProbeOK(rb, rs, uint256.NewInt(100)) || !backrun.Best(rb, rs, uint256.NewInt(2000)).Profit.IsZero() {
			t.Fatalf("yIs0=%v: reversed cycle should lose", yIs0)
		}
	}
}
