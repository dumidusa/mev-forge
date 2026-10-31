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
//   1 validity-only: a normal tx (it can lose gas on a lost race) is refused; a waiting one passes
//   2 a waiting plan takes only its GAS from the gas budget: gas 30¢ + tip $3 = 330¢ total -> counts 30¢
//     (the tip is paid only if it lands, out of its own profit); a normal tx with the same costs counts 330¢ > 200¢
//   3 worst case (it lands and reverts): loss today + gas + tip <= $5. A $6 tip is refused today; after a
//     $10 winning day (NetDayCents +1000) the same plan fits: bids grow with profit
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
