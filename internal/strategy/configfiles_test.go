package strategy

import "testing"

// every modules file in config/ must load and pass the checks (2026-11-09: W6 + its dry-run twin)
func TestRepoModuleConfigsLoad(t *testing.T) {
	for _, p := range []string{"../../config/base_modules.json", "../../config/base_modules_w6.json", "../../config/base_modules_w6dry.json", "../../config/base_modules_w6_cap50.json"} {
		m, err := LoadModules(p)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		t.Logf("%s: m1 live=%v floor=%.2f cap=%.2f gas/day=%v", p, m["m1"].Live, m["m1"].BidFloorGwei, m["m1"].BidCapGwei, m["m1"].MaxGasDayUSD)
	}
}
