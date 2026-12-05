package main

// Tests from the W6 day-1 dress rehearsal on a local fork (2026-11-11). Each one failed before its fix.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/dumidu/mev-sim/internal/monitor"
	"github.com/dumidu/mev-sim/internal/signer"
	"github.com/dumidu/mev-sim/internal/strategy"
)

// Rehearsal: the validity e2e (W6_DAY1 step 5) spends a little BOT gas, the wallet then holds 0.00499995 ETH and
// the gate said "has 0.00500 ETH < 0.00500 gas minimum". The message must show the real gap.
func TestGasGateMessageShowsTheGap(t *testing.T) {
	bot, lane := key(t, anvil0), key(t, anvil1)
	c := &fakeChain{code: "0x6080", bot: bot.Address(), allowed: map[[20]byte]bool{lane.Address(): true},
		wei: map[[20]byte]string{bot.Address(): "0x11c36d93a50c00", lane.Address(): "0x2386f26fc10000"}} // 0.00499995 ETH (EXACT: 4999950000000000 wei)
	g := liveGate{confirm: "base", chain: "base", cfg: w6(), contract: [20]byte{0xcc}, bot: bot, lanes: []*signer.Signer{lane}, minGasETH: 0.005}
	bad := checkLive(context.Background(), c, g)
	if len(bad) != 1 {
		t.Fatalf("want exactly the gas gate, got %v", bad)
	}
	if !strings.Contains(bad[0], "0.00499995 ETH") || !strings.Contains(bad[0], "0.00000005 ETH short") {
		t.Fatalf("the message hides the gap: %q", bad[0])
	}
}

// Rehearsal: detect printed "following live" and then applied NO block for 5 minutes (the range call never
// proved a block); NO_BLOCK stayed silent because it only armed after the first applied block. A live bot that
// is blind from the start must alert too.
func TestNoBlockAlertsWhenTheFirstBlockNeverComes(t *testing.T) {
	var lines []string
	m := newMon("", func(s string) { lines = append(lines, s) })
	wd := &monitor.Watchdog{N: m.n, Rules: m.rules(nil, nil, 0)}
	wd.Tick()
	if len(lines) != 0 {
		t.Fatalf("before following starts (snapshot, discovery) nothing may alert: %v", lines)
	}
	m.following(time.Now().Add(-time.Minute)) // following began a minute ago, no block applied since
	wd.Tick()
	if len(lines) != 1 || !strings.Contains(lines[0], "NO_BLOCK") || !strings.Contains(lines[0], "since following started") {
		t.Fatalf("blind from the start must raise NO_BLOCK: %v", lines)
	}
	m.applied(1, 1)
	wd.Tick()
	if !strings.Contains(lines[len(lines)-1], "NO_BLOCK RESOLVED") {
		t.Fatalf("the first block resolves it: %v", lines)
	}
}

// Rehearsal: docs/W6_DAY1.md step 7 says "check the printed modules line: validity_only, revert_gas 200k,
// bid floor 15.5 gwei", but the line showed none of them.
func TestModulesLineShowsWhatDay1Checks(t *testing.T) {
	c, src, err := m1Config("../../config/base_modules_w6.json", nil, strategy.ModuleConfig{}, true)
	if err != nil {
		t.Fatal(err)
	}
	line := m1ModulesLine(true, c, c.BidShareBps, c.BidWaitingShareBps, src)
	for _, want := range []string{"LIVE", "validity-only true", "max size $2000", "gas/day $40", "loss/day $10", "2 reverts",
		"revert gas 550000", "slip 150 bps", "floor 6.50", "cap 8.00 gwei", "waiting plans 4000 bps"} {
		if !strings.Contains(line, want) {
			t.Errorf("modules line lacks %q:\n%s", want, line)
		}
	}
}
