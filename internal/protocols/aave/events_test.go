package aave

import (
	"testing"

	"github.com/dumidu/mev-sim/internal/eth"
)

// Expected values were computed with a second, independent Keccak-256
// (pycryptodome). LiquidationCall and getPriceOracle also equal the values in
// tools/liq_stage1.py, which matched real chain data (OBSERVED).
func TestTopics(t *testing.T) {
	want := map[string]string{
		"Supply":                          "0x2b627736bca15cd5381dcf80b0bf11fd197d01a037c52b927a881a10fb73ba61",
		"Withdraw":                        "0x3115d1449a7b732c986cba18244e897a450f61e1bb8d589cd2e69e6c8924f9f7",
		"Borrow":                          "0xb3d084820fb1a9decffb176436bd02558d15fac9b0ddfed8c465bc7359d7dce0",
		"Repay":                           "0xa534c8dbe71f871f9f3530e97a74601fea17b426cae02e1c5aee42c96c784051",
		"LiquidationCall":                 "0xe413a321e8681d831f4dbccbca790d2952b56f977908e45be37335533e005286",
		"ReserveDataUpdated":              "0x804c9b842b2748a22bb64b345453a3de7ca54a6ca45ce00d415894979e22897a",
		"ReserveUsedAsCollateralEnabled":  "0x00058a56ea94653cdf4f152d227ace22d4c00ad99e2a43f58cb7d9e3feb295f2",
		"ReserveUsedAsCollateralDisabled": "0x44c58d81365b66dd4b1a7f36c25aa97b8c71c361ee4937adc1a00000227db5dd",
		"UserEModeSet":                    "0xd728da875fc88944cbf17638bcbe4af0eedaef63becd1d1c57cc097eb4608d84",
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

func TestSelectors(t *testing.T) {
	for _, c := range []struct {
		name string
		got  []byte
		want string
	}{
		{"getPool()", SelectorGetPool, "0x026b1d5f"},
		{"getPriceOracle()", SelectorGetPriceOracle, "0xfca513a8"},
	} {
		if g := eth.Hex(c.got); g != c.want {
			t.Errorf("%s: got %s want %s", c.name, g, c.want)
		}
	}
}
