// Package chainconf loads the per-chain bot config (config/<chain>.json).
//
// Addresses live here, never in Go code. Secrets never live here: the config
// only names the env var that holds a key.
package chainconf

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
)

type Contract struct {
	Address string `json:"address"`
	Source  string `json:"source"` // where the address was verified
}

type Config struct {
	Chain       string `json:"chain"`
	ChainID     uint64 `json:"chain_id"`
	BlockTimeMs uint64 `json:"block_time_ms"`
	MaxHeadLagS uint64 `json:"max_head_lag_s"`
	RPC         struct {
		AlchemyNetwork string `json:"alchemy_network"`
		KeyEnv         string `json:"key_env"`
		// Any provider (2026-11-04, Alchemy's free tier ran out): env names holding a full https:// RPC URL and
		// its wss:// URL. Empty = <CHAIN>_RPC_URL / <CHAIN>_WS_URL (e.g. BASE_RPC_URL), so one .env can never
		// point HyperEVM at a Base node. Unset env = Alchemy as before.
		URLEnv   string `json:"url_env,omitempty"`
		WSURLEnv string `json:"ws_url_env,omitempty"`
	} `json:"rpc"`
	HyperSync struct {
		URL      string `json:"url"`
		TokenEnv string `json:"token_env"`
	} `json:"hypersync"`
	Contracts map[string]Contract `json:"contracts"`
	// Features of the chain the bot may use. nil = the Base defaults (both on): every config before chain #2.
	// HyperEVM (2026-11-01): no validity txs (a Base sequencer feature), no Flashblocks.
	Features *Features `json:"features,omitempty"`
	// Notes: what is still unverified on this chain (printed by detect; never used as a value)
	Notes []string `json:"notes,omitempty"`
}

type Features struct {
	Validity    bool `json:"validity"`    // Base validity txs (Cobalt): waiting plans parked in the sequencer
	Flashblocks bool `json:"flashblocks"` // Base Flashblocks pre-confirmations (pendingLogs)
}

// Validity / Flashblocks: may the bot use them on this chain?
func (c *Config) Validity() bool    { return c.Features == nil || c.Features.Validity }
func (c *Config) Flashblocks() bool { return c.Features == nil || c.Features.Flashblocks }

// Required contract names; Load fails if one is missing. Aave V3 is optional (a chain may have only Morpho) but
// all-or-none: AaveGroup.
var Required = []string{"morpho_blue", "multicall3"}

var AaveGroup = []string{"aave_v3_pool", "aave_v3_pool_addresses_provider", "aave_v3_oracle"}

// HasAave: the config names the whole Aave V3 group.
func (c *Config) HasAave() bool {
	for _, n := range AaveGroup {
		if _, ok := c.Contracts[n]; !ok {
			return false
		}
	}
	return true
}

var addrRe = regexp.MustCompile(`^0x[0-9a-fA-F]{40}$`)

func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(b)
}

func Parse(b []byte) (*Config, error) {
	var c Config
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	if err := c.validate(); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	return &c, nil
}

func (c *Config) validate() error {
	switch {
	case c.Chain == "":
		return fmt.Errorf("chain is empty")
	case c.ChainID == 0:
		return fmt.Errorf("chain_id is 0")
	case c.BlockTimeMs == 0:
		return fmt.Errorf("block_time_ms is 0")
	case c.MaxHeadLagS == 0:
		return fmt.Errorf("max_head_lag_s is 0")
	case c.RPC.KeyEnv == "" || c.RPC.AlchemyNetwork == "":
		return fmt.Errorf("rpc.alchemy_network and rpc.key_env are required")
	case c.HyperSync.URL == "" || c.HyperSync.TokenEnv == "":
		return fmt.Errorf("hypersync.url and hypersync.token_env are required")
	}
	for _, name := range Required {
		if _, ok := c.Contracts[name]; !ok {
			return fmt.Errorf("contracts.%s is missing", name)
		}
	}
	n := 0
	for _, name := range AaveGroup {
		if _, ok := c.Contracts[name]; ok {
			n++
		}
	}
	if n != 0 && n != len(AaveGroup) {
		return fmt.Errorf("contracts: Aave V3 needs all of %v (or none)", AaveGroup)
	}
	for name, k := range c.Contracts {
		if !addrRe.MatchString(k.Address) {
			return fmt.Errorf("contracts.%s: bad address %q", name, k.Address)
		}
		if k.Source == "" {
			return fmt.Errorf("contracts.%s: source is empty (say where the address was verified)", name)
		}
	}
	return nil
}

// Addr returns the lowercase address of a contract (eth.Log addresses are lowercase).
func (c *Config) Addr(name string) string { return strings.ToLower(c.Contracts[name].Address) }

// Names returns contract names in a stable order.
func (c *Config) Names() []string {
	out := make([]string, 0, len(c.Contracts))
	for n := range c.Contracts {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// URLEnvName / WSURLEnvName: the env names that hold a provider's own URLs (see RPC.URLEnv).
func (c *Config) URLEnvName() string {
	if c.RPC.URLEnv != "" {
		return c.RPC.URLEnv
	}
	return strings.ToUpper(c.Chain) + "_RPC_URL"
}

func (c *Config) WSURLEnvName() string {
	if c.RPC.WSURLEnv != "" {
		return c.RPC.WSURLEnv
	}
	return strings.ToUpper(c.Chain) + "_WS_URL"
}

// Provider says where RPCURL points: "alchemy" or "custom (<host>)" (never the key or the path).
func (c *Config) Provider() string {
	u := os.Getenv(c.URLEnvName())
	if u == "" {
		return "alchemy"
	}
	return "custom (" + hostOf(u) + ")"
}

func hostOf(u string) string {
	if i := strings.Index(u, "://"); i >= 0 {
		u = u[i+3:]
	}
	if i := strings.IndexAny(u, "/?"); i >= 0 {
		u = u[:i]
	}
	return u
}

// RPCURL: the provider URL from <CHAIN>_RPC_URL when set (any provider), else the Alchemy URL built from the
// key. The result can contain a key: never print it; use Redact on any text that may include it.
func (c *Config) RPCURL() (string, error) {
	if u := os.Getenv(c.URLEnvName()); u != "" {
		if !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") {
			return "", fmt.Errorf("env %s must be an http(s):// URL", c.URLEnvName())
		}
		return u, nil
	}
	key := os.Getenv(c.RPC.KeyEnv)
	if key == "" {
		return "", fmt.Errorf("env %s is not set (or set %s to another provider's URL)", c.RPC.KeyEnv, c.URLEnvName())
	}
	return fmt.Sprintf("https://%s.g.alchemy.com/v2/%s", c.RPC.AlchemyNetwork, key), nil
}

// WSURL: <CHAIN>_WS_URL when set; with a custom RPC URL and no WS URL -> "" (heads come from HTTP polling;
// providers put websockets on other paths, so the https URL is never guessed into a wss one); else Alchemy wss.
func (c *Config) WSURL() (string, error) {
	if u := os.Getenv(c.WSURLEnvName()); u != "" {
		if !strings.HasPrefix(u, "wss://") && !strings.HasPrefix(u, "ws://") {
			return "", fmt.Errorf("env %s must be a ws(s):// URL", c.WSURLEnvName())
		}
		return u, nil
	}
	if os.Getenv(c.URLEnvName()) != "" {
		return "", nil
	}
	u, err := c.RPCURL()
	if err != nil {
		return "", err
	}
	return "wss://" + strings.TrimPrefix(u, "https://"), nil
}

// Redact replaces every secret this config refers to with "***".
func (c *Config) Redact(s string) string {
	for _, env := range []string{c.URLEnvName(), c.WSURLEnvName(), c.RPC.KeyEnv, c.HyperSync.TokenEnv} {
		if v := os.Getenv(env); len(v) >= 4 {
			s = strings.ReplaceAll(s, v, "***")
		}
	}
	return s
}
