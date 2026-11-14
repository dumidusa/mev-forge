package strategy

import (
	"context"
	"strings"
	"testing"
	"time"
)

// slowFake: Simulate of key "slow" hangs until its context ends (an RPC that never answers); every other key
// answers at once - unless its context is already over.
type slowFake struct{ fake }

func (f *slowFake) Simulate(ctx context.Context, o Opportunity) (Plan, error) {
	if o.Key == "slow" {
		<-ctx.Done()
		return Plan{}, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return Plan{}, err
	}
	return f.fake.Simulate(ctx, o)
}

// Live census 2026-11-14: 1,462 waiting plans died "simulate: quote: context deadline exceeded". detect gave ONE
// 20 s deadline to a whole event (up to 10 waiting plans, priced one after another): when a slow plan used it
// up, every plan behind it failed at once without being tried.
// PlanTimeout gives each plan its own time: the slow one fails alone, the two behind it are priced.
func TestOneSlowPlanDoesNotTakeTheOthersDown(t *testing.T) {
	f := &slowFake{fake{name: "m1", opps: []Opportunity{opp("slow", 900), opp("b", 900), opp("c", 900)},
		plans: map[string]Plan{"b": {NetCents: 800, SizeCents: 1}, "c": {NetCents: 800, SizeCents: 1}}}}
	r := NewRunner(nil, nil, nil)
	r.PlanTimeout = 40 * time.Millisecond
	if err := r.Add(f, lim); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond) // the whole event
	defer cancel()
	t0 := time.Now()
	ds := r.Handle(ctx, Event{})
	if len(ds) != 3 || !strings.Contains(ds[0].Action, "deadline exceeded") {
		t.Fatalf("the slow plan must fail on its own deadline: %+v", ds)
	}
	if ds[1].Action != "dry-run" || ds[2].Action != "dry-run" {
		t.Fatalf("the plans behind a slow one must still be priced: %q, %q", ds[1].Action, ds[2].Action)
	}
	if d := time.Since(t0); d > 300*time.Millisecond {
		t.Fatalf("the slow plan held the event for %s (its own limit is 40 ms)", d.Round(time.Millisecond))
	}
}

// PlanTimeout 0 = the event's context alone (tests, backtest): nothing changes.
func TestNoPlanTimeoutKeepsTheEventContext(t *testing.T) {
	f := &slowFake{fake{name: "m1", opps: []Opportunity{opp("b", 900)}, plans: map[string]Plan{"b": {NetCents: 800, SizeCents: 1}}}}
	r := NewRunner(nil, nil, nil)
	_ = r.Add(f, lim)
	if ds := r.Handle(context.Background(), Event{}); len(ds) != 1 || ds[0].Action != "dry-run" {
		t.Fatalf("%+v", ds)
	}
}
