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

// RPCURL builds the Alchemy URL from the key in env. The result contains the
// key: never print it; use Redact on any text that may include it.
func (c *Config) RPCURL() (string, error) {
	key := os.Getenv(c.RPC.KeyEnv)
	if key == "" {
		return "", fmt.Errorf("env %s is not set", c.RPC.KeyEnv)
	}
	return fmt.Sprintf("https://%s.g.alchemy.com/v2/%s", c.RPC.AlchemyNetwork, key), nil
}

// WSURL is the websocket form of RPCURL (same key, same rules).
func (c *Config) WSURL() (string, error) {
	u, err := c.RPCURL()
	if err != nil {
		return "", err
	}
	return "wss://" + strings.TrimPrefix(u, "https://"), nil
}

// Redact replaces every secret this config refers to with "***".
func (c *Config) Redact(s string) string {
	for _, env := range []string{c.RPC.KeyEnv, c.HyperSync.TokenEnv} {
		if v := os.Getenv(env); len(v) >= 4 {
			s = strings.ReplaceAll(s, v, "***")
		}
	}
	return s
}
