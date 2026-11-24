package main

import (
	"strings"
	"testing"
	"time"

	"github.com/dumidu/mev-sim/internal/modules/liquidation"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/dumidu/mev-sim/internal/strategy"
	"github.com/dumidu/mev-sim/internal/validity"
)

func TestDailyReport(t *testing.T) {
	st := strategy.Stats{Detected: 120, Simulated: 80, Sent: 55, Landed: 1, Reverted: 0, Lost: 2,
		NetDayCents: 1437, GasDayCents: 412, NetAllCents: -250}
	bals := []walletBal{{"BOT", 0.0060525, 0}, {"LANE1", 0.03559, 0}, {"OWNER", 0.00298, 14.37}, {"LANE2", -1, 0}}
	got := dailyReport("2026-11-12", map[string]int{"UNEXPLAINED": 5, "MISSED": 2, "STUCK": 2},
		map[string]int{"in-time": 1, "in-time-waiting": 3, "waiting-on-lane": 1, "late": 2, "dropped": 7, "no-plan": 40}, st, bals)
	for _, want := range []string{
		"DAILY 2026-11-12 (UTC)",
		"9 liquidations by all bots (MISSED 2 · STUCK 2 · UNEXPLAINED 5)",
		"races: in time 4 (waiting 3, on a lane at the race 1) · late 2 · dropped 7 · no plan 40",
		"sent 55 · landed 1 · reverted 0 · lost 2",
		"NET today $14.37 · gas today $4.12 · NET since start -$2.50",
		"BOT 0.00605 ETH", "OWNER 0.00298 ETH + 14.37 USDC", "LANE2 ?",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "KILLED") {
		t.Fatal("not killed")
	}
	st.Killed, st.KillReason = true, "loss today 1100¢ above limit 1000¢"
	if !strings.Contains(dailyReport("d", nil, nil, st, nil), "⚠ KILLED: loss today") {
		t.Fatal("kill not shown")
	}
}

func TestNextReport(t *testing.T) {
	at := func(s string) time.Time { v, _ := time.Parse(time.RFC3339, s); return v }
	if got := nextReport(at("2026-11-12T10:00:00Z")); !got.Equal(at("2026-11-12T23:55:00Z")) {
		t.Fatal(got)
	}
	if got := nextReport(at("2026-11-12T23:56:00Z")); !got.Equal(at("2026-11-13T23:55:00Z")) {
		t.Fatal(got)
	}
}

func TestLiqCountTakeResets(t *testing.T) {
	var l liqCount
	l.add("MISSED")
	l.add("MISSED")
	if n := l.take(); n["MISSED"] != 2 {
		t.Fatal(n)
	}
	if n := l.take(); len(n) != 0 {
		t.Fatal("not reset", n)
	}
}

// AUDIT 2026-11-24: "on a lane at the race" = a parked tx (or the one a no-answer replacement may have left in the
// pool) covers that position.
func TestOnLane(t *testing.T) {
	a := morpho.PosKey{Market: morpho.ID{1}, User: morpho.Addr{2}}
	b := morpho.PosKey{Market: morpho.ID{1}, User: morpho.Addr{3}}
	lanes := []validity.Parked{{Key: "v:" + liquidation.PosGroup(b)}, {Key: "v:other", Old: &validity.Parked{Key: "v:" + liquidation.PosGroup(a)}}}
	if !onLane(lanes, a) || !onLane(lanes, b) || onLane(lanes[:1], a) || onLane(nil, a) {
		t.Fatal("onLane")
	}
}
