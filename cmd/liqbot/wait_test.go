package main

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/chainconf"
	"github.com/dumidu/mev-sim/internal/liq"
	"github.com/dumidu/mev-sim/internal/modules/liquidation"
	"github.com/dumidu/mev-sim/internal/oracle"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/dumidu/mev-sim/internal/strategy"
)

// earlyDetector's position (10 WETH, 17,000 USDC, LLTV 86 %, ETH $2,000) is 1.2 % from liquidation:
// max borrow 17,200 vs 17,000. Hand trigger (EXACT, Morpho rounding): the largest answer with
// floor(floor(0.1 x answer) x 0.86) < 17,000,000,000 is 197,674,418,609 (~$1,976.74).
func TestAnticipate(t *testing.T) {
	d, agg, o := earlyDetector(t)
	d.cfg = &chainconf.Config{Chain: "base"}
	d.mod = &modRunner{ch: make(chan strategy.Event, 8)}
	d.wait = newWaitState(0.02, 20, 10)
	tip := chain.Header{Number: 100, Timestamp: 1_700_000_000}

	d.anticipate(tip)
	if len(d.mod.ch) != 0 {
		t.Fatal("no proven slot yet: no waiting plan")
	}
	d.wait.slotCh <- slotFound{agg: agg, base: 43, round: 7}
	d.anticipate(tip)
	if len(d.mod.ch) != 1 {
		t.Fatalf("want 1 event, got %d", len(d.mod.ch))
	}
	ev := <-d.mod.ch
	a := ev.Payload.(*liquidation.Anticipated)
	if ev.Kind != strategy.OracleUpdate || len(a.Hits) != 1 || len(a.Watches) != 1 || a.Env == nil {
		t.Fatalf("event %+v", ev)
	}
	w := a.Watches[0]
	if w.TxSlotBase != 43 || w.NextRound != 8 || w.Aggregator != agg.String() || w.Trigger.Answer.Uint64() != 197_674_418_609 {
		t.Fatalf("watch %+v trigger %s", w, w.Trigger.Answer.Dec())
	}
	if a.Hits[0].Health.Healthy || a.Hits[0].Liq.SeizedAssets.IsZero() {
		t.Fatal("the virtual hit must be liquidatable at the trigger price")
	}

	d.anticipate(chain.Header{Number: 105, Timestamp: 1_700_000_010})
	if len(d.mod.ch) != 0 {
		t.Fatal("same round, inside the sender's expiry: not handed again")
	}
	d.anticipate(chain.Header{Number: 111, Timestamp: 1_700_000_022})
	if len(d.mod.ch) != 1 {
		t.Fatal("after the expiry a still-near position is handed again")
	}
	<-d.mod.ch

	// stuck (unhealthy when we started) and dust positions never get a plan
	k := a.Hits[0].Key
	d.stuck[k] = true
	d.anticipate(chain.Header{Number: 130, Timestamp: 1_700_000_060})
	if len(d.mod.ch) != 0 || d.wait.skipped["stuck (unhealthy at start)"] == 0 {
		t.Fatalf("stuck: %v", d.wait.skipped)
	}
	delete(d.stuck, k)
	d.wait.minDebtUSD = 20_000 // the 17,000 USDC debt is now "dust"
	d.anticipate(chain.Header{Number: 140, Timestamp: 1_700_000_080})
	if len(d.mod.ch) != 0 || d.wait.skipped["dust"] == 0 {
		t.Fatalf("dust: %v", d.wait.skipped)
	}
	d.wait.minDebtUSD = 20
	if len(d.wait.unique) != 1 {
		t.Fatalf("one position planned, got %d", len(d.wait.unique))
	}

	o.Feeds[0].Mode = oracle.FeedPolled // an SVR feed is polled: its winner writes the price in its own tx
	d.anticipate(chain.Header{Number: 200, Timestamp: 1_700_000_200})
	if len(d.mod.ch) != 0 {
		t.Fatal("polled / SVR feeds get no waiting plan")
	}
}

// A MISSED liquidation too small to ever pay min-gross is MISSED-DUST (run 2026-10-29: Aave cbBTC debt, 5 units
// covered = 0.00000005 BTC). earlyDetector: USDC $1, 6 decimals, min-gross $1; bonus upper bound 10 % of the debt.
func TestDustMiss(t *testing.T) {
	d, _, _ := earlyDetector(t)
	usdc := [20]byte{0x0c}
	if !d.dustMiss(usdc, u256("5000000")) { // $5 x 10 % = $0.50 < $1
		t.Fatal("$5 repaid = dust")
	}
	if d.dustMiss(usdc, u256("20000000")) { // $20 x 10 % = $2 >= $1
		t.Fatal("$20 repaid is a real miss")
	}
	if d.dustMiss([20]byte{0x99}, u256("1")) {
		t.Fatal("unknown token price: never hide a miss")
	}
}

// W6.1 shadow races: a real liquidation is matched with what M1 decided about that position before it.
func TestRaces(t *testing.T) {
	d, _, _ := earlyDetector(t)
	d.mod = &modRunner{}
	id := mustID(d)
	k := func(b byte) morpho.PosKey { return morpho.PosKey{Market: id, User: morpho.Addr{b}} }
	d.mod.races = map[morpho.PosKey]planSeen{
		k(1): {firstSend: 90, last: "dry-run"},                // would have sent 10 blocks before
		k(2): {firstSend: 90, waiting: true, last: "dry-run"}, // waiting (validity) plan
		k(3): {firstSend: 100, last: "dry-run"},               // first decision in the liquidation's block
		k(4): {last: "size 9000000¢ above cap 5000000¢"},      // seen, never would have sent
	}
	b := chain.Header{Number: 100}
	for i := byte(1); i <= 5; i++ {
		d.race(k(i), b, "0xtx", ClsSeen, 12.5)
	}
	d.race(k(1), b, "0xtx", ClsEarly, -1) // before our first live block: not counted
	want := map[string]int{"in-time": 1, "in-time-waiting": 1, "late": 1, "dropped": 1, "no-plan": 1}
	for r, n := range want {
		if d.raceN[r] != n {
			t.Fatalf("%s = %d, want %d (%v)", r, d.raceN[r], n, d.raceN)
		}
	}
	if !strings.Contains(d.raceLine(), "5 real Morpho liquidations · in-time 2 (waiting plan 1, on a lane at the race 0) · late 1 · dropped 1 · no-plan 1") {
		t.Fatal(d.raceLine())
	}
}

// Winners batch: a tx with 4 Morpho Liquidate logs and 1.2M gas = 300k gas per liquidation (not 1.2M).
func TestGasPerLiq(t *testing.T) {
	type lg = struct {
		Address string   `json:"address"`
		Topics  []string `json:"topics"`
	}
	m := "0xbbbbbbbbbb9cc5e90e3b3af64bdaf62c37eeffcb"
	liq := lg{Address: m, Topics: []string{morpho.TopicLiquidate}}
	other := lg{Address: "0x" + strings.Repeat("11", 20), Topics: []string{morpho.TopicLiquidate}} // not Morpho
	logs := []lg{liq, liq, liq, liq, other, {Address: m, Topics: []string{"0xdead"}}}
	if g := gasPerLiq(1_200_000, m, logs); g != 300_000 {
		t.Fatalf("per liquidation %d, want 300,000", g)
	}
	if g := gasPerLiq(500_000, m, logs[4:]); g != 0 {
		t.Fatal("no Morpho Liquidate log = not a sample")
	}
}

// O2: a base feed liquidates when the price falls; Binance already fell 0.3 % -> a 0.5 % gap is really 0.2 %.
func TestEffGapAndSymbols(t *testing.T) {
	if g := effGap(0.005, -0.003); math.Abs(g-0.002) > 1e-15 {
		t.Fatalf("eff %v", g)
	}
	if effGap(0.005, 0.002) != 0.007 || effGap(0.001, -0.004) != 0 || effGap(0.005, 0) != 0.005 {
		t.Fatal("rise widens, overshoot = 0, no move = gap")
	}
	s := oracle.NewState()
	for i, desc := range []string{"XRP / USD", "cbBTC / USD", "cbETH / ETH", "XRP / USD"} {
		var a oracle.Addr
		a[0] = byte(i + 1)
		f := &oracle.Feed{Aggregator: a, Desc: desc, Mode: oracle.FeedEvent}
		s.ByAgg[a] = append(s.ByAgg[a], f)
	}
	polled := &oracle.Feed{Desc: "SOL / USD", Mode: oracle.FeedPolled}
	s.ByAgg[oracle.Addr{9}] = []*oracle.Feed{polled}
	if got := strings.Join(cexSymbols(s), ","); got != "BTCUSDT,XRPUSDT" {
		t.Fatalf("symbols %s (event feeds only, unique, sorted)", got)
	}
}

// handOnce: earlyDetector with a proven slot, one waiting plan handed at block 100 (re-price every 1500 blocks).
func handOnce(t *testing.T) (*detector, morpho.PosKey) {
	t.Helper()
	d, agg, _ := earlyDetector(t)
	d.cfg = &chainconf.Config{Chain: "base"}
	d.mod = &modRunner{ch: make(chan strategy.Event, 8)}
	d.wait = newWaitState(0.02, 20, 1500)
	d.wait.slotCh <- slotFound{agg: agg, base: 43, round: 7}
	d.anticipate(chain.Header{Number: 100, Timestamp: 1_700_000_000})
	if len(d.mod.ch) != 1 {
		t.Fatalf("setup: want 1 event, got %d", len(d.mod.ch))
	}
	ev := <-d.mod.ch
	return d, ev.Payload.(*liquidation.Anticipated).Hits[0].Key
}

// Live census 2026-11-14: 1,480 waiting plans failed on an RPC timeout ("simulate: quote: / gas: L1 fee: context
// deadline exceeded"). The scanner had already marked each position "handed" and did not hand it again for
// 1500 blocks (5 min) unless a new oracle round came: that position had NO waiting tx while the price moved.
// A plan M1 could not price is handed again after a short pause (every / 30 = 50 blocks = 10 s on Base; not at
// once: 2026-10-29 showed that re-pricing every scan drives the RPC into 429s).
func TestAnticipateHandsAFailedPlanAgainSoon(t *testing.T) {
	d, k := handOnce(t)
	d.anticipate(chain.Header{Number: 160, Timestamp: 1_700_000_012})
	if len(d.mod.ch) != 0 {
		t.Fatal("same round, priced fine: not handed again before 1500 blocks")
	}
	d.wait.retry([]morpho.PosKey{k}) // M1: the quote timed out, no plan exists
	d.anticipate(chain.Header{Number: 161, Timestamp: 1_700_000_012})
	d.anticipate(chain.Header{Number: 210, Timestamp: 1_700_000_022})
	if len(d.mod.ch) != 0 {
		t.Fatal("inside the 50-block pause: not handed yet (no retry storm)")
	}
	d.anticipate(chain.Header{Number: 211, Timestamp: 1_700_000_022})
	if len(d.mod.ch) != 1 {
		t.Fatalf("after the pause the failed plan must be handed again, got %d events", len(d.mod.ch))
	}
	<-d.mod.ch
	d.anticipate(chain.Header{Number: 300, Timestamp: 1_700_000_040})
	if len(d.mod.ch) != 0 {
		t.Fatal("handed once after the failure, then the normal 1500-block rule again")
	}
}

// Live census 2026-11-14: "validity: v:… not parked: position changed". The parked tx carries "position word ==
// the value at pricing time"; after the borrower (or a partial liquidation) changes the position that tx can
// never fire, but the scanner kept the position as "handed" for 1500 blocks or until the next round - and the
// next round is exactly the update that liquidates it. A changed position is handed again at the next scan.
func TestAnticipateHandsAChangedPositionAgain(t *testing.T) {
	d, k := handOnce(t)
	d.anticipate(chain.Header{Number: 105, Timestamp: 1_700_000_001})
	if len(d.mod.ch) != 0 {
		t.Fatal("unchanged position: not handed again")
	}
	d.ms.S.Positions[k].Collateral = u256("10010000000000000000") // +0.01 WETH: still 1.3 % from liquidation
	d.anticipate(chain.Header{Number: 106, Timestamp: 1_700_000_001})
	if len(d.mod.ch) != 1 {
		t.Fatalf("a changed position needs a new plan now (the parked one is dead), got %d events", len(d.mod.ch))
	}
}

// AUDIT 2026-11-24: a position unhealthy at start ("stuck") that later RECOVERS must get waiting plans again when it
// comes back near liquidation. Before: d.stuck was never cleared, so it was skipped for the whole run (5 days in A1).
func TestStuckEndsWhenThePositionRecovers(t *testing.T) {
	d, agg, _ := earlyDetector(t)
	d.cfg = &chainconf.Config{Chain: "base"}
	d.mod = &modRunner{ch: make(chan strategy.Event, 8)}
	d.wait = newWaitState(0.02, 20, 10)
	d.wait.slotCh <- slotFound{agg: agg, base: 43, round: 7}
	var k morpho.PosKey
	for pk := range d.ms.S.Positions {
		k = pk
	}
	tr := liq.NewTracker[morpho.PosKey, liq.MorphoHit](100)
	tr.Update(50, time.Now(), []morpho.PosKey{k}, []liq.MorphoHit{{Key: k}}) // the first scan: unhealthy -> stuck
	d.stuck[k] = true
	d.anticipate(chain.Header{Number: 100, Timestamp: 1_700_000_000})
	if len(d.mod.ch) != 0 {
		t.Fatal("while stuck: no plan")
	}
	_, closed := tr.Update(60, time.Now(), nil, nil) // healthy again (repaid / price up): the flag closes
	d.unstick(closed)
	if d.stuck[k] {
		t.Fatal("a closed flag must end 'stuck'")
	}
	d.anticipate(chain.Header{Number: 101, Timestamp: 1_700_000_002})
	if len(d.mod.ch) != 1 {
		t.Fatalf("the recovered position is near again (1.2 %%): it must get a waiting plan, skipped %v", d.wait.skipped)
	}
}
