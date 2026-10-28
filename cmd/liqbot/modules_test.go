package main

import (
	"math"
	"testing"

	"github.com/dumidu/mev-sim/internal/protocols/morpho"
)

func TestM1Limits(t *testing.T) {
	l := m1Limits(1, 50_000, 20, 50, 3)
	if !l.Enabled || l.Live || l.MinNetCents != 100 || l.MaxSizeCents != 5_000_000 || l.MaxGasDayCents != 2_000 ||
		l.MaxLossDayCents != 5_000 || l.MaxRevertsInRow != 3 {
		t.Fatalf("%+v", l) // dollars -> cents, and never live from detect
	}
}

func TestEnvSnap(t *testing.T) {
	a, b, c := morpho.Addr{1}, morpho.Addr{2}, morpho.Addr{3}
	e := &envSnap{tok: map[morpho.Addr]snapTok{a: {usd: 1, dec: 6}, b: {usd: math.NaN(), dec: 18}}, native: 2000}
	if usd, dec, ok := e.Token(a); !ok || usd != 1 || dec != 6 {
		t.Fatal("known token")
	}
	if _, _, ok := e.Token(b); ok {
		t.Fatal("a token without a USD price (NaN) is not usable")
	}
	if _, _, ok := e.Token(c); ok {
		t.Fatal("unknown token")
	}
}

func TestShortAction(t *testing.T) {
	for in, want := range map[string]string{"dry-run": "dry-run", "size 1200¢ above cap 1000¢": "size",
		"build: route: pool encoding not wired yet (W5.1d)": "build", "simulate: quote: rpc": "simulate"} {
		if got := shortAction(in); got != want {
			t.Errorf("%q -> %q want %q", in, got, want)
		}
	}
}
