package main

import (
	"testing"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/chainconf"
	"github.com/dumidu/mev-sim/internal/modules/liquidation"
	"github.com/dumidu/mev-sim/internal/oracle"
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
