package main

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/dumidu/mev-sim/internal/strategy"
)

func TestM1Config(t *testing.T) {
	dir := t.TempDir()
	file := func(body string) string {
		p := filepath.Join(dir, fmt.Sprintf("m%d.json", len(body)))
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	flags := strategy.ModuleConfig{Enabled: true, MinNetUSD: 1, MaxSizeUSD: 50_000, MaxGasDayUSD: 20, MaxLossDayUSD: 50,
		MaxReverts: 3, SlipBps: 50, GasPerExtraLiq: 150_000}
	good := file(`{"m1": {"enabled": true, "min_net_usd": 2, "max_size_usd": 10000, "max_gas_day_usd": 5,
		"max_loss_day_usd": 25, "max_reverts_in_row": 2, "slip_bps": 30, "gas_per_extra_liq": 120000}}`)

	c, src, err := m1Config(good, map[string]bool{}, flags, false)
	if err != nil || src != good || c.MaxSizeUSD != 10_000 || c.SlipBps != 30 {
		t.Fatalf("file: %+v %s %v", c, src, err)
	}
	l := c.Limits() // dollars -> cents, never live
	if !l.Enabled || l.Live || l.MinNetCents != 200 || l.MaxSizeCents != 1_000_000 {
		t.Fatalf("limits %+v", l)
	}
	c, src, err = m1Config(good, map[string]bool{"m1-max-size-usd": true}, flags, false) // an explicit flag wins
	if err != nil || c.MaxSizeUSD != 50_000 || c.MinNetUSD != 2 || !strings.Contains(src, "-m1-max-size-usd") {
		t.Fatalf("override: %+v %s %v", c, src, err)
	}
	if c, src, err = m1Config(filepath.Join(dir, "missing.json"), nil, flags, false); err != nil || src != "flags" || c.MaxSizeUSD != 50_000 {
		t.Fatalf("no file = flags: %+v %s %v", c, src, err)
	}
	for name, body := range map[string]string{
		"disabled": `{"m1": {"enabled": false}}`,
		"live":     `{"m1": {"enabled": true, "live": true, "min_net_usd": 1, "max_size_usd": 1, "max_gas_day_usd": 1}}`,
		"broken":   `{"m1": {"enabled": tru`,
		"typo":     `{"m1": {"enabled": true, "max_sise_usd": 1}}`,
	} {
		if _, _, err := m1Config(file(body), nil, flags, false); err == nil {
			t.Errorf("%s config must stop detect", name)
		}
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
