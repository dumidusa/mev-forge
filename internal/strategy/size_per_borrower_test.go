package strategy

import (
	"context"
	"strings"
	"testing"
)

// W6.6b flag 2 (results/65): the size cap per BORROWER of a batch. $2,000 cap, a batch of 3 x $1,999.80.
//
//	flag OFF (default)   the tx total $5,999.40 is checked           -> refused "size ... above cap"
//	flag ON              the biggest borrower $1,999.80 is checked   -> goes on; every other cap unchanged:
//	                     a borrower above the cap, a tx above max_tx_gas_usd, a plan without the mark (a normal
//	                     tx: its SizeCents is the exposure) are refused exactly as before
func TestSizeCapPerBorrower(t *testing.T) {
	base := Limits{Enabled: true, MinNetCents: 100, MaxSizeCents: 200_000, MaxGasDayCents: 4_000, MaxLossDayCents: 1_000, MaxTxGasCents: 3_000,
		RevertGas: 200_000} // W6: a lost race burns 200k gas: 2,263 x 200,000 / 471,413 = 960 cents <= the $10 loss cap
	plans := map[string]Plan{
		"batch":  {NetCents: 15_000, SizeCents: 599_940, MaxBorrowerCents: 199_980, GasCostCents: 2_263, GasUnits: 471_413, Waiting: true},
		"bigone": {NetCents: 15_000, SizeCents: 600_000, MaxBorrowerCents: 200_001, GasCostCents: 2_263, GasUnits: 471_413, Waiting: true},
		"single": {NetCents: 15_000, SizeCents: 599_940, GasCostCents: 2_263, GasUnits: 471_413, Waiting: true},
		"gas":    {NetCents: 15_000, SizeCents: 599_940, MaxBorrowerCents: 199_980, GasCostCents: 3_001, GasUnits: 621_413, Waiting: true},
		"huge":   {NetCents: 15_000, SizeCents: 200_000*32 + 1, MaxBorrowerCents: 199_980, GasCostCents: 2_263, GasUnits: 471_413, Waiting: true},
	}
	run := func(l Limits) map[string]string {
		f := &fake{name: "m1", plans: plans}
		for k := range plans {
			f.opps = append(f.opps, opp(k, 900))
		}
		r := NewRunner(nil, nil, nil)
		if err := r.Add(f, l); err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, d := range r.Handle(context.Background(), Event{}) {
			got[d.Key] = d.Action
		}
		return got
	}
	off := run(base)
	for k := range plans {
		if !strings.Contains(off[k], "above cap") {
			t.Fatalf("flag OFF: %s must be refused on the tx total, got %q", k, off[k])
		}
	}
	on := base
	on.SizePerBorrower = true
	got := run(on)
	if got["batch"] != "dry-run" {
		t.Fatalf("flag ON: the batch of 3 x $1,999.80 must pass, got %q", got["batch"])
	}
	if !strings.Contains(got["bigone"], "above cap") || !strings.Contains(got["single"], "above cap") || !strings.Contains(got["huge"], "above cap") {
		t.Fatalf("flag ON: a borrower above the cap / an unmarked plan / a total above 32 borrowers stay refused: %v", got)
	}
	if !strings.Contains(got["gas"], "tx gas cap") {
		t.Fatalf("flag ON: max_tx_gas_usd stays: %q", got["gas"])
	}
}
