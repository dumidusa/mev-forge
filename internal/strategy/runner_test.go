package strategy

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// fake is a scripted module: Detect returns opps, Simulate maps a key to a plan or an error.
type fake struct {
	name  string
	opps  []Opportunity
	plans map[string]Plan
	errs  map[string]error
	built int
}

func (f *fake) Name() string                                { return f.name }
func (f *fake) Detect(context.Context, Event) []Opportunity { return f.opps }
func (f *fake) Simulate(_ context.Context, o Opportunity) (Plan, error) {
	if e := f.errs[o.Key]; e != nil {
		return Plan{}, e
	}
	p := f.plans[o.Key]
	p.Opp = o
	return p, nil
}
func (f *fake) Build(_ context.Context, p Plan) (Tx, error) {
	f.built++
	tx := Tx{Deadline: p.Opp.Block + 2, Plan: p}
	if p.Opp.Key != "noaddr" {
		tx.To[19] = 1
	}
	return tx, nil
}

func TestLiveNeedsAContract(t *testing.T) {
	s := &sender{}
	f := &fake{name: "m1", opps: []Opportunity{opp("noaddr", 900)}, plans: map[string]Plan{"noaddr": {NetCents: 800, SizeCents: 1}}}
	r := NewRunner(s, nil, nil)
	l := lim
	l.Live = true
	_ = r.Add(f, l)
	d := r.Handle(context.Background(), Event{})
	if len(d) != 1 || !strings.HasPrefix(d[0].Action, "build: no contract address") || len(s.sent) != 0 {
		t.Fatalf("a live send to the zero address must be refused: %+v", d)
	}
}

type sender struct{ sent []Tx }

func (s *sender) Send(_ context.Context, _ string, tx Tx) error {
	s.sent = append(s.sent, tx)
	return nil
}

func opp(key string, est int64) Opportunity {
	return Opportunity{Key: key, Block: 100, EstNetCents: est}
}

// $5 min profit, $10k size cap, $20 gas/day, $50 loss/day, 3 reverts in a row
var lim = Limits{Enabled: true, MinNetCents: 500, MaxSizeCents: 1_000_000, MaxGasDayCents: 2_000,
	MaxLossDayCents: 5_000, MaxRevertsInRow: 3}

func clock(t *time.Time) func() time.Time { return func() time.Time { return *t } }

func TestZeroLimitsAreSafe(t *testing.T) {
	f := &fake{name: "m1", opps: []Opportunity{opp("a", 1_000)}, plans: map[string]Plan{"a": {NetCents: 1_000}}}
	r := NewRunner(nil, nil, nil)
	if err := r.Add(f, Limits{}); err != nil {
		t.Fatal(err)
	}
	if d := r.Handle(context.Background(), Event{}); len(d) != 0 || f.built != 0 {
		t.Fatalf("a module with zero Limits must not run: %+v", d)
	}
	if err := r.Add(&fake{name: "live"}, Limits{Enabled: true, Live: true}); err == nil {
		t.Fatal("a live module without a sender must be refused")
	}
	if err := r.Add(&fake{name: "m1"}, lim); err == nil {
		t.Fatal("the same name twice must be refused")
	}
}

func TestDecisions(t *testing.T) {
	f := &fake{name: "m1",
		opps: []Opportunity{opp("ok", 900), opp("ok", 900), opp("tiny", 100), opp("simlow", 900), opp("big", 900),
			opp("gas", 900), opp("err", 900)},
		plans: map[string]Plan{
			"ok":     {NetCents: 800, SizeCents: 500_000, GasCostCents: 300},
			"simlow": {NetCents: 400, SizeCents: 1},                      // exact sim below the $5 min
			"big":    {NetCents: 900, SizeCents: 1_000_001},              // 1 cent over the $10k cap
			"gas":    {NetCents: 900, SizeCents: 1, GasCostCents: 2_001}, // alone above the $20/day budget
		},
		errs: map[string]error{"err": errors.New("position healthy")}}
	r := NewRunner(nil, nil, nil)
	_ = r.Add(f, lim) // dry-run (Live false)
	got := map[string]string{}
	for _, d := range r.Handle(context.Background(), Event{}) {
		got[d.Key] = d.Action
	}
	want := map[string]string{"ok": "dry-run", "tiny": "pre-filter", "simlow": "net 400¢ below min 500¢",
		"big": "size 1000001¢ above cap 1000000¢", "gas": "gas budget", "err": "simulate: position healthy"}
	for k, w := range want {
		if !strings.HasPrefix(got[k], w) {
			t.Errorf("%s: got %q want prefix %q", k, got[k], w)
		}
	}
	if len(got) != len(want) {
		t.Errorf("duplicate key must be simulated once: %v", got)
	}
	st := r.Stats()["m1"]
	if st.DryRun != 1 || st.Sent != 0 || f.built != 1 {
		t.Fatalf("only 'ok' is built, and never sent in dry-run: %+v built %d", st, f.built)
	}
}

func TestLiveSendsAndKillSwitchOnReverts(t *testing.T) {
	now := time.Date(2026, 10, 28, 10, 0, 0, 0, time.UTC)
	alerts := []string{}
	s := &sender{}
	f := &fake{name: "m1", opps: []Opportunity{opp("ok", 900)}, plans: map[string]Plan{"ok": {NetCents: 800, SizeCents: 1}}}
	r := NewRunner(s, clock(&now), func(m, msg string) { alerts = append(alerts, m+": "+msg) })
	l := lim
	l.Live = true
	_ = r.Add(f, l)
	r.Handle(context.Background(), Event{})
	if len(s.sent) != 1 || s.sent[0].Deadline != 102 {
		t.Fatalf("live module must send with a deadline: %+v", s.sent)
	}
	rev := Outcome{Reverted: true, NetCents: -50, GasCostCents: 50}
	for i := 0; i < 3; i++ { // 3 reverts in a row = at the limit, still running
		_ = r.Record("m1", rev)
	}
	if r.Stats()["m1"].Killed {
		t.Fatal("3 reverts = limit, not above it")
	}
	_ = r.Record("m1", Outcome{}) // lost race (not included): does not break the streak
	_ = r.Record("m1", rev)       // 4th revert in a row -> kill
	st := r.Stats()["m1"]
	if !st.Killed || len(alerts) != 1 || !strings.Contains(alerts[0], "4 reverts in a row") {
		t.Fatalf("kill switch: %+v alerts %v", st, alerts)
	}
	if st.NetDayCents != -200 || st.GasDayCents != 200 || st.Lost != 1 {
		t.Fatalf("P&L: 4 reverts x 50¢: %+v", st)
	}
	if d := r.Handle(context.Background(), Event{}); len(d) != 0 || len(s.sent) != 1 {
		t.Fatal("a killed module must not run")
	}
	now = now.Add(24 * time.Hour) // a new day resets budgets, NOT the kill
	if d := r.Handle(context.Background(), Event{}); len(d) != 0 {
		t.Fatal("a kill survives midnight")
	}
	_ = r.Reset("m1")
	if d := r.Handle(context.Background(), Event{}); len(d) != 1 || d[0].Action != "sent" {
		t.Fatalf("after a manual reset the module runs again: %+v", d)
	}
}

func TestKillOnDailyLossAndDayRoll(t *testing.T) {
	now := time.Date(2026, 10, 28, 23, 0, 0, 0, time.UTC)
	r := NewRunner(nil, clock(&now), nil)
	_ = r.Add(&fake{name: "m3"}, lim)
	_ = r.Record("m3", Outcome{Landed: true, NetCents: -3_000, GasCostCents: 1_500}) // -$30
	now = now.Add(2 * time.Hour)                                                     // next UTC day
	_ = r.Record("m3", Outcome{Landed: true, NetCents: -3_000})                      // -$30 again: new day, no kill
	if st := r.Stats()["m3"]; st.Killed || st.NetDayCents != -3_000 || st.GasDayCents != 0 || st.NetAllCents != -6_000 {
		t.Fatalf("day roll: %+v", st)
	}
	_ = r.Record("m3", Outcome{Landed: true, NetCents: -2_001}) // -$50.01 today > $50 limit
	if st := r.Stats()["m3"]; !st.Killed || !strings.Contains(st.KillReason, "loss today 5001¢") {
		t.Fatalf("daily loss kill: %+v", st)
	}
	if err := r.Record("nope", Outcome{}); err != ErrUnknownModule {
		t.Fatal("unknown module")
	}
}

func TestModulesAreIndependent(t *testing.T) {
	a := &fake{name: "a", opps: []Opportunity{opp("x", 900)}, plans: map[string]Plan{"x": {NetCents: 800, SizeCents: 1}}}
	b := &fake{name: "b", opps: []Opportunity{opp("y", 900)}, plans: map[string]Plan{"y": {NetCents: 800, SizeCents: 1}}}
	l := lim
	l.MaxRevertsInRow = 0
	r2 := NewRunner(nil, nil, nil)
	_ = r2.Add(a, l)
	_ = r2.Add(b, lim)
	_ = r2.Record("a", Outcome{Reverted: true}) // a killed at its first revert
	d := r2.Handle(context.Background(), Event{})
	if len(d) != 1 || d[0].Module != "b" {
		t.Fatalf("killing one module must not stop another: %+v", d)
	}
}

// O5: a reverted position is skipped for the cooldown (doubling per revert), a landed tx clears it,
// a lost validity tx does not cool, and the other positions keep going.
func TestCooldownAfterRevert(t *testing.T) {
	now := time.Date(2026, 10, 31, 10, 0, 0, 0, time.UTC)
	s := &sender{}
	f := &fake{name: "m1", opps: []Opportunity{
		{Key: "a", Block: 100, EstNetCents: 900, Groups: []string{"mkt:u1"}},
		{Key: "b", Block: 100, EstNetCents: 900, Groups: []string{"mkt:u2"}},
		{Key: "k", Block: 100, EstNetCents: 900}}, // no Groups: the Key is the group
		plans: map[string]Plan{"a": {NetCents: 800, SizeCents: 1}, "b": {NetCents: 800, SizeCents: 1}, "k": {NetCents: 800, SizeCents: 1}}}
	r := NewRunner(s, clock(&now), nil)
	l := lim
	l.Live, l.MaxRevertsInRow, l.MaxLossDayCents, l.CooldownAfterRevert = true, 50, 1_000_000, 10*time.Minute
	_ = r.Add(f, l)
	acts := func() map[string]string {
		got := map[string]string{}
		for _, d := range r.Handle(context.Background(), Event{}) {
			got[d.Key] = d.Action
		}
		return got
	}
	revert := func(g ...string) {
		if err := r.Record("m1", Outcome{Reverted: true, NetCents: -10, GasCostCents: 10, Groups: g}); err != nil {
			t.Fatal(err)
		}
	}
	if a := acts(); a["a"] != "sent" || a["b"] != "sent" || a["k"] != "sent" {
		t.Fatalf("all sent at first: %v", a)
	}
	revert("mkt:u1", "k")
	a := acts()
	if a["a"] != "cooldown: mkt:u1 reverted, retry in 10m0s" || a["b"] != "sent" || !strings.HasPrefix(a["k"], "cooldown: k ") {
		t.Fatalf("u1 and k cool for 10 min, u2 goes on: %v", a)
	}
	if st := r.Stats()["m1"]; st.Cooling != 2 {
		t.Fatalf("2 positions cooling: %+v", st)
	}
	built := f.built
	now = now.Add(10*time.Minute + time.Second)
	if a := acts(); a["a"] != "sent" || f.built != built+3 {
		t.Fatalf("after 10 min u1 is tried again: %v", a)
	}
	revert("mkt:u1") // 2nd revert in a row of u1: 20 min
	now = now.Add(19 * time.Minute)
	if a := acts(); !strings.HasPrefix(a["a"], "cooldown: mkt:u1 reverted, retry in 1m0s") {
		t.Fatalf("2nd revert doubles to 20 min: %v", a)
	}
	now = now.Add(time.Minute + time.Second)
	if a := acts(); a["a"] != "sent" {
		t.Fatalf("after 20 min u1 is free: %v", a)
	}
	_ = r.Record("m1", Outcome{Landed: true, NetCents: 500, Groups: []string{"mkt:u1"}}) // a win clears the streak
	revert("mkt:u1")
	if left, ok := r.Cooling("m1", "mkt:u1"); !ok || left != 10*time.Minute {
		t.Fatalf("after a landed tx the next revert starts at 10 min again: %v %v", left, ok)
	}
	_ = r.Record("m1", Outcome{Groups: []string{"mkt:u2"}}) // lost race (not included): no cooldown
	if _, ok := r.Cooling("m1", "mkt:u2"); ok {
		t.Fatal("a lost validity tx must not cool its position")
	}
	for i := 0; i < 30; i++ {
		revert("mkt:u9")
	}
	if left, _ := r.Cooling("m1", "mkt:u9"); left != maxCooldown {
		t.Fatalf("doubling is capped at %s, got %s", maxCooldown, left)
	}
	if _, ok := r.Cooling("other", "mkt:u1"); ok {
		t.Fatal("cooldowns are per module")
	}
}

func TestCooldownConfig(t *testing.T) {
	c := ModuleConfig{Enabled: true, MinNetUSD: 1, MaxSizeUSD: 1, MaxGasDayUSD: 1}
	if l := c.Limits(); l.CooldownAfterRevert != 600*time.Second {
		t.Fatalf("omitted = 600 s (always on): %v", l.CooldownAfterRevert)
	}
	c.CooldownSec = 30
	if l := c.Limits(); l.CooldownAfterRevert != 30*time.Second || c.Validate("m1") != nil {
		t.Fatalf("30 s: %v %v", l.CooldownAfterRevert, c.Validate("m1"))
	}
	for _, v := range []int64{-1, 86_401} {
		c.CooldownSec = v
		if c.Validate("m1") == nil {
			t.Errorf("cooldown %d must be refused", v)
		}
	}
}

// W6-safe (small budget, ~$30): the three rules, numbers by hand. Limits: gas $2/day, loss $5/day.
//
//	1 validity-only: a normal tx (it can lose gas on a lost race) is refused; a waiting one passes
//	2 a waiting plan takes only its GAS from the gas budget: gas 30¢ + tip $3 = 330¢ total -> counts 30¢
//	  (the tip is paid only if it lands, out of its own profit); a normal tx with the same costs counts 330¢ > 200¢
//	3 worst case (it lands and reverts): loss today + gas + tip <= $5. A $6 tip is refused today; after a
//	  $10 winning day (NetDayCents +1000) the same plan fits: bids grow with profit
func TestW6SafeBudgetRules(t *testing.T) {
	lim := Limits{Enabled: true, MinNetCents: 100, MaxSizeCents: 200_000, MaxGasDayCents: 200, MaxLossDayCents: 500,
		MaxRevertsInRow: 3, ValidityOnly: true}
	r := NewRunner(nil, nil, nil)
	m := &module{lim: lim}
	wait := Plan{NetCents: 5_000, SizeCents: 100_000, GasCostCents: 330, TipCents: 300, Waiting: true}
	normal := wait
	normal.Waiting = false
	if why := r.check(m, normal); why == "" || why[:13] != "validity-only" {
		t.Fatalf("rule 1: a normal tx must be refused, got %q", why)
	}
	if why := r.check(m, wait); why != "" {
		t.Fatalf("rule 2: a waiting plan counts only 30¢ gas: %q", why)
	}
	m.lim.ValidityOnly = false
	if why := r.check(m, normal); why == "" {
		t.Fatal("rule 2: a normal tx counts gas + tip = 330¢ > 200¢")
	}
	big := wait
	big.GasCostCents, big.TipCents = 630, 600
	if why := r.check(m, big); why == "" {
		t.Fatal("rule 3: 0 + 630¢ worst case > 500¢")
	}
	m.st.NetDayCents = 1_000 // a $10 winning day
	if why := r.check(m, big); why != "" {
		t.Fatalf("rule 3: after a winning day the bid fits: %q", why)
	}
	m.st.NetDayCents = -300 // a $3 losing day: only 200¢ of room left
	if why := r.check(m, wait); why == "" {
		t.Fatal("rule 3: 300¢ lost + 330¢ worst case > 500¢")
	}
}

// 2026-11-09 revert_gas: a LOST race reverts early (Morpho: the position is already liquidated), so it burns
// ~revert_gas, not the plan's whole gas. Numbers by hand, W6 limits (loss $10/day):
//
//	plan: 600,000 gas, gas + tip 2,200¢ (15.5 gwei floor ~ $22)        old rule: 2,200¢ > 1,000¢ -> refused
//	revert_gas 200,000: worst = ceil(2,200 x 200,000 / 600,000) = 734¢ (733.33 rounded UP) -> passes
//	after a $3 losing day: 300 + 734 = 1,034¢ > 1,000¢ -> refused again (the cap still holds)
//	revert_gas above the plan's gas, or unknown units -> the whole 2,200¢ (never less safe than before)
func TestWorstCaseRevertGas(t *testing.T) {
	p := Plan{NetCents: 5_000, SizeCents: 100_000, GasCostCents: 2_200, TipCents: 2_150, GasUnits: 600_000, Waiting: true}
	for _, c := range []struct {
		revert uint64
		units  uint64
		want   int64
	}{{0, 600_000, 2_200}, {200_000, 600_000, 734}, {600_000, 600_000, 2_200}, {900_000, 600_000, 2_200},
		{200_000, 0, 2_200}, {300_000, 600_000, 1_100}} {
		q := p
		q.GasUnits = c.units
		if got := worstCase(q, c.revert); got != c.want {
			t.Errorf("worstCase(revert %d, units %d) = %d, want %d", c.revert, c.units, got, c.want)
		}
	}
	lim := Limits{Enabled: true, MinNetCents: 100, MaxSizeCents: 200_000, MaxGasDayCents: 4_000, MaxLossDayCents: 1_000,
		MaxRevertsInRow: 2, ValidityOnly: true}
	r := NewRunner(nil, nil, nil)
	m := &module{lim: lim}
	if why := r.check(m, p); why == "" {
		t.Fatal("old rule: 2,200¢ worst case > 1,000¢ must be refused")
	}
	m.lim.RevertGas = 200_000
	if why := r.check(m, p); why != "" {
		t.Fatalf("revert_gas 200k: 734¢ fits under 1,000¢: %q", why)
	}
	m.st.NetDayCents = -300
	if why := r.check(m, p); why == "" {
		t.Fatal("300¢ lost + 734¢ > 1,000¢ must be refused")
	}
}

func TestRevertGasValidate(t *testing.T) {
	base := ModuleConfig{Enabled: true, MinNetUSD: 1, MaxSizeUSD: 2000, MaxGasDayUSD: 40, MaxLossDayUSD: 10}
	for _, c := range []struct {
		g  uint64
		ok bool
	}{{0, true}, {49_999, false}, {50_000, true}, {200_000, true}, {5_000_001, false}} {
		cfg := base
		cfg.RevertGas = c.g
		if err := cfg.Validate("m1"); (err == nil) != c.ok {
			t.Errorf("revert_gas %d: err %v, want ok=%v", c.g, err, c.ok)
		}
	}
	if base.Limits().RevertGas != 0 {
		t.Fatal("omitted = 0 = the whole gas")
	}
	base.RevertGas = 200_000
	if base.Limits().RevertGas != 200_000 {
		t.Fatal("Limits must carry revert_gas")
	}
}

// AUDIT A3-1: the validity sender re-parks expired plans and parks queued ones by itself (Refill), long
// after the Runner's check. Allowed is the Runner's answer at THAT moment: a killed module, a used-up
// loss budget or a cooling position must stop them too.
func TestAllowedRechecksAQueuedPlan(t *testing.T) {
	now := time.Date(2026, 11, 11, 10, 0, 0, 0, time.UTC)
	r := NewRunner(&sender{}, func() time.Time { return now }, nil)
	l := Limits{Enabled: true, Live: true, MinNetCents: 100, MaxSizeCents: 200_000, MaxGasDayCents: 4_000,
		MaxLossDayCents: 1_000, MaxRevertsInRow: 2, RevertGas: 200_000, CooldownAfterRevert: 10 * time.Minute}
	_ = r.Add(&fake{name: "m1"}, l)
	// hand numbers: gas + tip $22.00 for 600k gas -> a lost race (200k) = $7.34
	p := Plan{Opp: Opportunity{Key: "mkt:u1", Groups: []string{"mkt:u1"}}, NetCents: 5_000, SizeCents: 100_000,
		GasCostCents: 2_200, TipCents: 2_100, GasUnits: 600_000, Waiting: true}
	if why := r.MayResend("m1", p); why != "" {
		t.Fatalf("fresh day: allowed, got %q", why)
	}
	if why := r.MayResend("nope", p); why == "" {
		t.Fatal("unknown module must not be allowed")
	}
	// another position reverts at the END of its tx: the full $13.00 is gone (more than the $10 cap) -> kill
	_ = r.Record("m1", Outcome{Reverted: true, NetCents: -1_300, GasCostCents: 1_300, Groups: []string{"mkt:u9"}})
	if why := r.MayResend("m1", p); !strings.HasPrefix(why, "killed") {
		t.Fatalf("after the kill switch a queued plan must be refused, got %q", why)
	}
	_ = r.Reset("m1")
	now = now.Add(24 * time.Hour) // new day: budgets are back
	if why := r.MayResend("m1", p); why != "" {
		t.Fatalf("new day after a reset: %q", why)
	}
	// its own position reverted (small loss, no kill): cooling -> refused
	_ = r.Record("m1", Outcome{Reverted: true, NetCents: -100, GasCostCents: 100, Groups: []string{"mkt:u1"}})
	if why := r.MayResend("m1", p); !strings.HasPrefix(why, "cooldown") {
		t.Fatalf("a cooling position must be refused, got %q", why)
	}
	// loss budget: $3.00 lost today + $7.34 > $10
	now = now.Add(time.Hour)
	_ = r.Record("m1", Outcome{Landed: true, NetCents: -200, GasCostCents: 10, Groups: []string{"mkt:u1"}})
	if why := r.MayResend("m1", p); !strings.HasPrefix(why, "worst case") {
		t.Fatalf("no room left under the loss cap, got %q", why)
	}
}

// AUDIT A3 follow-up (2026-11-10), hand numbers:
//
//	tx gas cap $25: a single liquidation at the floor (gas + tip $22.00) passes; a batch of 5 ($45.00) is refused
//	  even on a fresh day (a revert at the END burns all of it, revert_gas does not apply)
//	a WIN's tip is paid from its profit: win with gas $22.00 of which tip $21.50 -> gas budget +50¢, not +2,200¢;
//	  a revert still counts its whole gas ($7.00)
func TestTxGasCapAndWinTip(t *testing.T) {
	r := NewRunner(nil, nil, nil)
	m := &module{lim: Limits{Enabled: true, MinNetCents: 100, MaxSizeCents: 200_000, MaxGasDayCents: 4_000,
		MaxLossDayCents: 1_000, MaxRevertsInRow: 2, RevertGas: 200_000, MaxTxGasCents: 2_500}}
	single := Plan{NetCents: 5_000, SizeCents: 100_000, GasCostCents: 2_200, TipCents: 2_150, GasUnits: 600_000, Waiting: true}
	batch := Plan{NetCents: 20_000, SizeCents: 150_000, GasCostCents: 4_500, TipCents: 4_400, GasUnits: 1_200_000, Waiting: true}
	if why := r.check(m, single); why != "" {
		t.Fatalf("single at the floor must pass: %q", why)
	}
	if why := r.check(m, batch); !strings.HasPrefix(why, "tx gas cap") {
		t.Fatalf("batch of 5 must hit the tx gas cap, got %q", why)
	}
	now := time.Date(2026, 11, 11, 10, 0, 0, 0, time.UTC)
	r2 := NewRunner(&sender{}, func() time.Time { return now }, nil)
	_ = r2.Add(&fake{name: "m1"}, m.lim)
	_ = r2.Record("m1", Outcome{Landed: true, NetCents: 3_000, GasCostCents: 2_200, TipCents: 2_150, Groups: []string{"a"}})
	if g := r2.Stats()["m1"].GasDayCents; g != 50 {
		t.Fatalf("a win counts only its gas: want 50¢, got %d", g)
	}
	_ = r2.Record("m1", Outcome{Reverted: true, NetCents: -700, GasCostCents: 700, TipCents: 680, Groups: []string{"b"}})
	if g := r2.Stats()["m1"].GasDayCents; g != 750 {
		t.Fatalf("a revert counts its whole gas: want 750¢, got %d", g)
	}
}

// AUDIT A4-1: MayResend is the Runner's answer for a plan that is sent AGAIN without a new Handle (the
// validity sender re-parks old calldata). It must refuse exactly what Handle would refuse now.
func TestMayResend(t *testing.T) {
	lim := Limits{Enabled: true, Live: true, MinNetCents: 100, MaxSizeCents: 200_000, MaxGasDayCents: 4_000,
		MaxLossDayCents: 1_000, MaxRevertsInRow: 2, RevertGas: 200_000, CooldownAfterRevert: 10 * time.Minute}
	r := NewRunner(&sender{}, nil, nil)
	if err := r.Add(&fake{name: "m1"}, lim); err != nil {
		t.Fatal(err)
	}
	p := Plan{Opp: Opportunity{Module: "m1", Key: "mkt:u1"}, NetCents: 5_000, SizeCents: 100_000, GasCostCents: 2_400,
		TipCents: 2_300, GasUnits: 600_000, Waiting: true}
	if why := r.MayResend("m1", p); why != "" {
		t.Fatalf("a healthy module may re-park: %q", why)
	}
	if r.MayResend("nope", p) == "" {
		t.Fatal("unknown module")
	}
	// another position reverted with the whole gas: -$24 > the $10 loss limit -> kill switch
	if err := r.Record("m1", Outcome{Reverted: true, NetCents: -2_400, GasCostCents: 2_400, Groups: []string{"mkt:u9"}}); err != nil {
		t.Fatal(err)
	}
	if why := r.MayResend("m1", p); !strings.Contains(why, "killed") {
		t.Fatalf("after the kill switch nothing may be parked again: %q", why)
	}
	// a person resets the kill: the day's loss still blocks the plan (worst case above the limit)
	_ = r.Reset("m1")
	if why := r.MayResend("m1", p); !strings.Contains(why, "worst case") {
		t.Fatalf("day loss limit: %q", why)
	}
	// cooldown: the plan's own position reverted
	r2 := NewRunner(&sender{}, nil, nil)
	lim.MaxLossDayCents = 100_000
	_ = r2.Add(&fake{name: "m1"}, lim)
	_ = r2.Record("m1", Outcome{Reverted: true, NetCents: -100, GasCostCents: 100, Groups: []string{"mkt:u1"}})
	if why := r2.MayResend("m1", p); !strings.Contains(why, "cooldown") {
		t.Fatalf("cooldown: %q", why)
	}
	// a dry-run module never re-parks
	r3 := NewRunner(nil, nil, nil)
	lim.Live = false
	_ = r3.Add(&fake{name: "m1"}, lim)
	if r3.MayResend("m1", p) == "" {
		t.Fatal("not live")
	}
}

// AUDIT 2026-11-24: under validity-only a normal hit is refused BEFORE Simulate (no quotes, no L1 fee read); a
// waiting chance is still simulated, and the post-Simulate rule stays for a plan that is not waiting after all.
type countSim struct {
	fake
	sims int
}

func (c *countSim) Simulate(ctx context.Context, o Opportunity) (Plan, error) {
	c.sims++
	return c.fake.Simulate(ctx, o)
}

func TestValidityOnlyRefusesNormalHitsBeforeSimulate(t *testing.T) {
	normal, wait, liar := opp("normal", 900), opp("wait", 900), opp("liar", 900)
	wait.Waiting, liar.Waiting = true, true
	f := &countSim{fake: fake{name: "m1", opps: []Opportunity{normal, wait, liar}, plans: map[string]Plan{
		"normal": {NetCents: 800, SizeCents: 1}, "wait": {NetCents: 800, SizeCents: 1, Waiting: true}, "liar": {NetCents: 800, SizeCents: 1}}}}
	l := lim
	l.ValidityOnly = true
	r := NewRunner(nil, nil, nil)
	if err := r.Add(f, l); err != nil {
		t.Fatal(err)
	}
	ds := r.Handle(context.Background(), Event{})
	got := map[string]string{}
	for _, d := range ds {
		got[d.Key] = d.Action
	}
	if f.sims != 2 || got["normal"] != validityOnlyWhy || got["wait"] != "dry-run" || got["liar"] != validityOnlyWhy {
		t.Fatalf("simulated %d (want 2: wait + liar), decisions %v", f.sims, got)
	}
}
