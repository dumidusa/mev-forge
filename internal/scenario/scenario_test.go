package scenario

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dumidu/mev-sim/internal/engine"
)

const example = "../../examples/synthetic_two_pool.json"

func TestLoadExample(t *testing.T) {
	L, err := Load(example)
	if err != nil {
		t.Fatal(err)
	}
	if L.File.Label != "SYNTHETIC" || len(L.State) != 2 || len(L.Routes) != 2 {
		t.Fatalf("label %q pools %d routes %d", L.File.Label, len(L.State), len(L.Routes))
	}
	if L.Block.ETHUSD != nil {
		t.Fatal("eth_usd is empty in the file: no price must be invented")
	}
	if L.Block.BaseFeeWei.String() != "20000000000" || L.Config.MaxLoanWei.String() != "1000000000000000000000" {
		t.Fatalf("base fee %s max loan %s", L.Block.BaseFeeWei, L.Config.MaxLoanWei)
	}
}

// Regression: the numbers `mevsim evaluate` printed for the example on 2026-12-15 (integer math, so exact).
// Route 0 sells WETH on the cheaper-USDC pool B and buys it back on A: profitable. Route 1 is the reverse.
func TestEvaluateExampleRegression(t *testing.T) {
	L, err := Load(example)
	if err != nil {
		t.Fatal(err)
	}
	r0 := engine.Evaluate(L.State, L.Routes[0], L.Block, L.Config)
	if r0.Sim == nil {
		t.Fatal("route 0: no simulation at L*")
	}
	if got := r0.Sim.AmountIn.String(); got != "22171716260274225988" {
		t.Errorf("route 0 L* = %s", got)
	}
	if got := r0.Sim.AmountOut.String(); got != "22330739371319490545" {
		t.Errorf("route 0 output = %s", got)
	}
	r1 := engine.Evaluate(L.State, L.Routes[1], L.Block, L.Config)
	if r1.Breakdown != nil && r1.Breakdown.NetProfit.Wei != nil && r1.Breakdown.NetProfit.Wei.Sign() > 0 {
		t.Errorf("route 1 (the reverse) must not be profitable, net %s", r1.Breakdown.NetProfit.Wei)
	}
	if len(r0.Unverified) == 0 {
		t.Error("a result must list what it does not model")
	}
}

func TestLoadRejectsBadInput(t *testing.T) {
	raw, err := os.ReadFile(example)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct{ name, from, to, want string }{
		{"unknown field", `"label"`, `"labl"`, "unknown field"},
		{"bad integer", `"base_fee_wei": "20000000000"`, `"base_fee_wei": "2e10"`, "base_fee_wei"},
		{"unimplemented protocol", `"protocol": "sushiswap"`, `"protocol": "curve"`, "NOT IMPLEMENTED"},
		{"unknown flash provider", `"provider": "aave_v3"`, `"provider": "dydx"`, "unknown flash provider"},
		{"bad eth_usd", `"eth_usd": ""`, `"eth_usd": "abc"`, "eth_usd"},
	}
	dir := t.TempDir()
	for _, c := range cases {
		if !strings.Contains(string(raw), c.from) {
			t.Fatalf("%s: fixture text %q not found", c.name, c.from)
		}
		p := filepath.Join(dir, strings.ReplaceAll(c.name, " ", "_")+".json")
		if err := os.WriteFile(p, []byte(strings.Replace(string(raw), c.from, c.to, 1)), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(p); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want it to mention %q", c.name, err, c.want)
		}
	}
	if _, err := Load(filepath.Join(dir, "missing.json")); err == nil {
		t.Error("missing file: want an error")
	}
}
