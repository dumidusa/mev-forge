package aave

import "testing"

func TestRuleTopics(t *testing.T) {
	want := map[string]string{ // pycryptodome keccak, 2026-10-20
		"AssetSourceUpdated":             "0x22c5b7b2d8561d39f7f210b6b326a1aa69f15311163082308ac4877db6339dc1",
		"CollateralConfigurationChanged": "0x637febbda9275aea2e85c0ff690444c8d87eb2e8339bbede9715abcc89cb0995",
		"LiquidationProtocolFeeChanged":  "0xb5b0a963825337808b6e3154de8e98027595a5cad4219bb3a9bc55b192f4b391",
		"ReserveFrozen":                  "0x0c4443d258a350d27dc50c378b2ebf165e6469725f786d21b30cab16823f5587",
		"ReservePaused":                  "0xe188d542a5f11925d3a3af33703cdd30a43cb3e8066a3cf68b1b57f61a5a94b5",
		"LiquidationGracePeriodChanged":  "0xdf4f96448786bcd6fecc9f1fa25f1fbbbee6a5c9e76d635a615ac57bb5983d10",
		"AssetCollateralInEModeChanged":  "0x79409190108b26fcb0e4570f8e240f627bf18fd01a55f751010224d5bd486098",
		"EModeCategoryAdded":             "0x0acf8b4a3cace10779798a89a206a0ae73a71b63acdd3be2801d39c2ef7ab3cb",
	}
	if len(RuleEvents) != len(want) {
		t.Fatalf("%d rule events", len(RuleEvents))
	}
	for topic, name := range RuleEvents {
		if want[name] != topic {
			t.Errorf("%s = %s, want %s", name, topic, want[name])
		}
	}
	if TopicLiquidationCall != "0xe413a321e8681d831f4dbccbca790d2952b56f977908e45be37335533e005286" {
		t.Error("LiquidationCall topic")
	}
}
