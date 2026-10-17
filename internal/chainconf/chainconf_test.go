package chainconf

import (
	"os"
	"strings"
	"testing"
)

func TestLoadRepoConfig(t *testing.T) {
	c, err := Load("../../config/base.json")
	if err != nil {
		t.Fatal(err)
	}
	if c.ChainID != 8453 {
		t.Errorf("chain_id = %d, want 8453 (Base)", c.ChainID)
	}
	if got := c.Addr("morpho_blue"); got != "0xbbbbbbbbbb9cc5e90e3b3af64bdaf62c37eeffcb" {
		t.Errorf("morpho_blue = %s", got)
	}
}

func TestRejectsBadConfig(t *testing.T) {
	good, err := os.ReadFile("../../config/base.json")
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"short address": strings.Replace(string(good), "0xA238Dd80C259a72e81d7e4664a9801593F98d1c5", "0xA238Dd80", 1),
		"unknown field": strings.Replace(string(good), `"chain": "base",`, `"chain": "base", "rpc_url": "x",`, 1),
		"no source":     strings.Replace(string(good), `"source": "bgd-labs/aave-address-book src/AaveV3Base.sol POOL"`, `"source": ""`, 1),
		"missing pool":  strings.Replace(string(good), `"aave_v3_pool":`, `"aave_v3_pool_x":`, 1),
	}
	for name, body := range cases {
		if body == string(good) {
			t.Fatalf("%s: replacement did not apply", name)
		}
		if _, err := Parse([]byte(body)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestRedact(t *testing.T) {
	t.Setenv("ALCHEMY_KEY", "secret-key-123")
	t.Setenv("ENVIO_API_TOKEN", "tok-456")
	c, err := Load("../../config/base.json")
	if err != nil {
		t.Fatal(err)
	}
	u, err := c.RPCURL()
	if err != nil {
		t.Fatal(err)
	}
	msg := c.Redact(`Post "` + u + `": dial tcp: timeout (token tok-456)`)
	if strings.Contains(msg, "secret-key-123") || strings.Contains(msg, "tok-456") {
		t.Fatalf("secret leaked: %s", msg)
	}
}
