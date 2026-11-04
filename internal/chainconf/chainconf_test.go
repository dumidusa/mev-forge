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

// Chain #2: HyperEVM loads with Morpho + its Aave V3 fork, no validity / Flashblocks; Base keeps the defaults (features absent).
func TestHyperEVMConfig(t *testing.T) {
	h, err := Load("../../config/hyperevm.json")
	if err != nil {
		t.Fatal(err)
	}
	// 2026-11-02: the Aave V3 fork seen in the winning HyperEVM liquidations (pool, provider, oracle) is in the config
	if h.ChainID != 999 || h.Validity() || h.Flashblocks() || !h.HasAave() || len(h.Notes) == 0 {
		t.Fatalf("hyperevm: id %d validity %v flashblocks %v aave %v notes %d", h.ChainID, h.Validity(), h.Flashblocks(), h.HasAave(), len(h.Notes))
	}
	if h.Addr("morpho_blue") != "0x68e37de8d93d3496ae143f2e900490f6280c57cd" {
		t.Fatal(h.Addr("morpho_blue"))
	}
	b, err := Load("../../config/base.json")
	if err != nil || !b.Validity() || !b.Flashblocks() || !b.HasAave() {
		t.Fatalf("base defaults: %v %v %v %v", err, b.Validity(), b.Flashblocks(), b.HasAave())
	}
}

func TestAaveAllOrNone(t *testing.T) {
	cfg := `{"chain":"x","chain_id":1,"block_time_ms":1,"max_head_lag_s":1,"rpc":{"alchemy_network":"a","key_env":"K"},
	"hypersync":{"url":"u","token_env":"T"},"contracts":{
	"morpho_blue":{"address":"0x0000000000000000000000000000000000000001","source":"s"},
	"multicall3":{"address":"0x0000000000000000000000000000000000000002","source":"s"},
	"aave_v3_pool":{"address":"0x0000000000000000000000000000000000000003","source":"s"}}}`
	if _, err := Parse([]byte(cfg)); err == nil || !strings.Contains(err.Error(), "Aave V3 needs all") {
		t.Fatalf("half an Aave group must fail: %v", err)
	}
}

// Any provider (2026-11-04): <CHAIN>_RPC_URL beats Alchemy; HyperEVM reads its OWN env name, so a Base URL in
// the same .env never reaches chain #2; no WS URL with a custom provider = HTTP polling (never a guessed wss).
func TestProviderURLOverride(t *testing.T) {
	base, err := Load("../../config/base.json")
	if err != nil {
		t.Fatal(err)
	}
	hyper, err := Load("../../config/hyperevm.json")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ALCHEMY_KEY", "alchemy-secret")
	if base.Provider() != "alchemy" {
		t.Fatalf("no override -> alchemy, got %s", base.Provider())
	}
	if u, _ := base.WSURL(); u != "wss://base-mainnet.g.alchemy.com/v2/alchemy-secret" {
		t.Fatalf("alchemy ws %s", u)
	}
	t.Setenv("BASE_RPC_URL", "https://base.example-rpc.com/v1/dkey-777")
	if base.URLEnvName() != "BASE_RPC_URL" || hyper.URLEnvName() != "HYPEREVM_RPC_URL" {
		t.Fatalf("env names %s %s", base.URLEnvName(), hyper.URLEnvName())
	}
	if u, err := base.RPCURL(); err != nil || u != "https://base.example-rpc.com/v1/dkey-777" {
		t.Fatalf("override %s %v", u, err)
	}
	if base.Provider() != "custom (base.example-rpc.com)" {
		t.Fatalf("provider %q (must name the host only, never the key)", base.Provider())
	}
	if u, err := base.WSURL(); err != nil || u != "" {
		t.Fatalf("custom http without ws -> \"\" (poll), got %q %v", u, err)
	}
	if u, _ := hyper.RPCURL(); !strings.Contains(u, "hyperliquid-mainnet.g.alchemy.com") {
		t.Fatalf("HyperEVM must not take BASE_RPC_URL: %s", u)
	}
	t.Setenv("BASE_WS_URL", "wss://base.example-rpc.com/ws/dkey-777")
	if u, _ := base.WSURL(); u != "wss://base.example-rpc.com/ws/dkey-777" {
		t.Fatalf("ws override %s", u)
	}
	if msg := base.Redact("dial wss://base.example-rpc.com/ws/dkey-777 and https://base.example-rpc.com/v1/dkey-777"); strings.Contains(msg, "dkey-777") {
		t.Fatalf("custom URL key leaked: %s", msg)
	}
	t.Setenv("BASE_RPC_URL", "base.example-rpc.com/no-scheme")
	if _, err := base.RPCURL(); err == nil {
		t.Fatal("a URL without http(s):// must be refused")
	}
	t.Setenv("BASE_RPC_URL", "")
	t.Setenv("BASE_WS_URL", "https://wrong-scheme")
	if _, err := base.WSURL(); err == nil {
		t.Fatal("a ws URL without ws(s):// must be refused")
	}
}
