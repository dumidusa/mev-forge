package strategy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "modules.json")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadModules(t *testing.T) {
	m, err := LoadModules(write(t, `{"m1": {"enabled": true, "min_net_usd": 1, "max_size_usd": 50000,
		"max_gas_day_usd": 20, "max_loss_day_usd": 50, "max_reverts_in_row": 3, "slip_bps": 50}}`))
	if err != nil {
		t.Fatal(err)
	}
	l := m["m1"].Limits() // dollars -> cents, never live by accident
	if !l.Enabled || l.Live || l.MinNetCents != 100 || l.MaxSizeCents != 5_000_000 || l.MaxGasDayCents != 2_000 ||
		l.MaxLossDayCents != 5_000 || l.MaxRevertsInRow != 3 {
		t.Fatalf("%+v", l)
	}
}

func TestLoadModulesRefusesBadConfig(t *testing.T) {
	for name, body := range map[string]string{
		"typo in a field":    `{"m1": {"enabled": true, "max_size_us": 50000}}`,
		"negative":           `{"m1": {"max_loss_day_usd": -1}}`,
		"enabled, no budget": `{"m1": {"enabled": true, "min_net_usd": 1}}`,
		"enabled, min net 0": `{"m1": {"enabled": true, "max_size_usd": 10, "max_gas_day_usd": 1}}`,
		"above the ceiling":  `{"m1": {"max_size_usd": 5000000}}`,
		"slippage 20 %":      `{"m1": {"slip_bps": 2000}}`,
		"bid share 60 %":     `{"m1": {"bid_share_bps": 6000, "bid_cap_gwei": 1}}`,
		"bid without cap":    `{"m1": {"bid_share_bps": 1000}}`,
		"bid floor > cap":    `{"m1": {"bid_floor_gwei": 2, "bid_cap_gwei": 1}}`,
		"live, not enabled":  `{"m1": {"live": true}}`,
		"too many reverts":   `{"m1": {"max_reverts_in_row": 500}}`,
		"not json":           `{"m1": `,
	} {
		if _, err := LoadModules(write(t, body)); err == nil {
			t.Errorf("%s: must be refused", name)
		}
	}
	if _, err := LoadModules(filepath.Join(t.TempDir(), "missing.json")); err == nil {
		t.Error("missing file")
	}
}

func TestKillSurvivesRestart(t *testing.T) {
	now := time.Date(2026, 10, 28, 10, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "data", "state.json")
	l := lim
	l.MaxRevertsInRow = 0
	r := NewRunner(nil, clock(&now), nil)
	r.StatePath = path
	_ = r.Add(&fake{name: "m1"}, l)
	_ = r.Record("m1", Outcome{Reverted: true, NetCents: -40, GasCostCents: 40}) // first revert trips it (limit 0)
	if !r.Stats()["m1"].Killed {
		t.Fatal("not killed")
	}
	// "restart": a new Runner reads the file -> still killed, P&L of today kept
	r2 := NewRunner(nil, clock(&now), nil)
	_ = r2.Add(&fake{name: "m1", opps: []Opportunity{opp("x", 900)}, plans: map[string]Plan{"x": {NetCents: 800, SizeCents: 1}}}, l)
	if err := r2.LoadState(path); err != nil {
		t.Fatal(err)
	}
	st := r2.Stats()["m1"]
	if !st.Killed || !strings.Contains(st.KillReason, "reverts in a row") || st.NetDayCents != -40 || st.GasDayCents != 40 {
		t.Fatalf("after restart: %+v", st)
	}
	if d := r2.Handle(t.Context(), Event{}); len(d) != 0 {
		t.Fatal("a module killed before the restart must not run after it")
	}
	// next day: budgets start fresh, the kill does not
	now = now.Add(24 * time.Hour)
	r3 := NewRunner(nil, clock(&now), nil)
	_ = r3.Add(&fake{name: "m1"}, l)
	_ = r3.LoadState(path)
	if st := r3.Stats()["m1"]; !st.Killed || st.NetDayCents != 0 || st.NetAllCents != -40 {
		t.Fatalf("next day: %+v", st)
	}
	// a manual reset is saved too
	r3.StatePath = path
	_ = r3.Reset("m1")
	r4 := NewRunner(nil, clock(&now), nil)
	_ = r4.Add(&fake{name: "m1"}, l)
	_ = r4.LoadState(path)
	if r4.Stats()["m1"].Killed {
		t.Fatal("the reset must survive a restart as well")
	}
	if err := NewRunner(nil, nil, nil).LoadState(filepath.Join(t.TempDir(), "none.json")); err != nil {
		t.Fatal("a missing state file = a fresh start")
	}
}

func TestRealModulesConfig(t *testing.T) {
	m, err := LoadModules("../../config/base_modules.json")
	if err != nil || m["m1"].BidShareBps != 300 || m["m1"].BidCapGwei != 6 || m["m1"].Live {
		t.Fatalf("config/base_modules.json: %v %+v", err, m["m1"])
	}
}

func TestBidWaitingShareBounds(t *testing.T) {
	c := ModuleConfig{Enabled: true, MinNetUSD: 1, MaxSizeUSD: 1, MaxGasDayUSD: 1, BidShareBps: 300, BidCapGwei: 6, BidWaitingShareBps: 2_000}
	if err := c.Validate("m1"); err != nil {
		t.Fatalf("20 %% for waiting plans is allowed: %v", err)
	}
	c.BidWaitingShareBps = 5_001
	if c.Validate("m1") == nil {
		t.Fatal("above half the NET must be refused")
	}
	c.BidWaitingShareBps, c.BidShareBps, c.BidCapGwei = 1_000, 0, 0
	if c.Validate("m1") == nil {
		t.Fatal("a waiting bid without a cap must be refused")
	}
}

func TestBidLevelsBounds(t *testing.T) {
	c := ModuleConfig{Enabled: true, MinNetUSD: 1, MaxSizeUSD: 1, MaxGasDayUSD: 1, BidShareBps: 300, BidCapGwei: 6,
		BidWaitingLevelsBps: []uint64{100, 300, 600, 1000}}
	if err := c.Validate("m1"); err != nil {
		t.Fatalf("4 levels: %v", err)
	}
	for _, bad := range [][]uint64{{300}, {1, 2, 3, 4, 5, 6, 7, 8, 9}, {100, 5_001}} {
		c.BidWaitingLevelsBps = bad
		if c.Validate("m1") == nil {
			t.Errorf("%v must be refused", bad)
		}
	}
	c.BidWaitingLevelsBps, c.BidCapGwei, c.BidShareBps = []uint64{100, 200}, 0, 0
	if c.Validate("m1") == nil {
		t.Fatal("levels without a cap must be refused")
	}
}
