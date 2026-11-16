package eth

import "testing"

func TestProviderOfNeverLeaksTheHost(t *testing.T) {
	for raw, want := range map[string]string{
		"https://lb.drpc.live/base/SECRET":                        "dRPC",
		"https://base.drpc.org/":                                  "dRPC",
		"https://base-mainnet.g.alchemy.com/v2/SECRET":            "Alchemy",
		"https://stylish-secret-name.base-mainnet.quiknode.pro/x": "QuickNode",
		"https://base-mainnet.core.chainstack.com/SECRET":         "Chainstack",
		"https://base-rpc.publicnode.com":                         "publicnode",
		"https://mainnet.base.org":                                "Base public",
		"http://127.0.0.1:8545":                                   "local",
		"https://evil-drpc.org.attacker.com":                      "other",
		"not a url":                                               "other",
	} {
		if got := ProviderOf(raw); got != want {
			t.Fatalf("%s: %q, want %q", raw, got, want)
		}
	}
}
