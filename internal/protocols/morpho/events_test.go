package morpho

import (
	"encoding/hex"
	"testing"
)

// Expected topic0 values were computed with a second, independent Keccak-256
// (pycryptodome) from the same signatures. Liquidate also equals the topic
// used by tools/liq_stage1.py and tools/base_morpho_deep.py, which matched
// real Base logs (OBSERVED).
func TestTopics(t *testing.T) {
	want := map[string]string{
		"CreateMarket":       "0xac4b2400f169220b0c0afdde7a0b32e775ba727ea1cb30b35f935cdaab8683ac",
		"Supply":             "0xedf8870433c83823eb071d3df1caa8d008f12f6440918c20d75a3602cda30fe0",
		"Withdraw":           "0xa56fc0ad5702ec05ce63666221f796fb62437c32db1aa1aa075fc6484cf58fbf",
		"Borrow":             "0x570954540bed6b1304a87dfe815a5eda4a648f7097a16240dcd85c9b5fd42a43",
		"Repay":              "0x52acb05cebbd3cd39715469f22afbf5a17496295ef3bc9bb5944056c63ccaa09",
		"SupplyCollateral":   "0xa3b9472a1399e17e123f3c2e6586c23e504184d504de59cdaa2b375e880c6184",
		"WithdrawCollateral": "0xe80ebd7cc9223d7382aab2e0d1d6155c65651f83d53c8b9b06901d167e321142",
		"Liquidate":          "0xa4946ede45d0c6f06a0f5ce92c9ad3b4751452d2fe0e25010783bcab57a67e41",
		"AccrueInterest":     "0x9d9bd501d0657d7dfe415f779a620a62b78bc508ddc0891fbbd8b7ac0f8fce87",
	}
	if len(Events) != len(want) {
		t.Fatalf("Events has %d entries, test expects %d", len(Events), len(want))
	}
	for name, w := range want {
		if got := Events[name]; got != w {
			t.Errorf("%s: got %s want %s", name, got, w)
		}
	}
}

// Selectors computed with pycryptodome; idToMarketParams also equals the
// value in tools/liq_stage1.py (OBSERVED working on chain).
func TestSelectors(t *testing.T) {
	for _, c := range []struct {
		got  []byte
		want string
	}{
		{SelectorPosition, "93c52062"},
		{SelectorMarket, "5c60e39a"},
		{SelectorIdToMarketParams, "2c3c9157"},
		{SelectorBorrowRateView, "8c00bf6b"}, // pycryptodome, 2026-10-20
	} {
		if hex.EncodeToString(c.got) != c.want {
			t.Errorf("got %x want %s", c.got, c.want)
		}
	}
}

func TestOwnerTopics(t *testing.T) { // pycryptodome, 2026-10-20
	if TopicEnableLltv != "0x297b80e7a896fad470c630f6575072d609bde997260ff3db851939405ec29139" ||
		TopicEnableIrm != "0x590e04cdebeccba40f566186b9746ad295a4cd358ea4fefaaea6ce79630d96c0" ||
		TopicLiquidate != "0xa4946ede45d0c6f06a0f5ce92c9ad3b4751452d2fe0e25010783bcab57a67e41" {
		t.Error("owner / Liquidate topics")
	}
}
