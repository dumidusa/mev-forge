package eth

import (
	"net/url"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

// Per-provider request counts, shared by every Client (2026-11-16: dRPC's free tier drops on Dec 1; the
// dashboard shows how the load splits). Only a provider LABEL is kept, never the host or path: provider keys
// live in URLs (QuickNode puts it in the host name).
var providerCalls sync.Map // label -> *atomic.Int64

var providerLabels = []struct{ suffix, label string }{
	{"drpc.org", "dRPC"}, {"drpc.live", "dRPC"}, {"alchemy.com", "Alchemy"}, {"quiknode.pro", "QuickNode"},
	{"chainstack.com", "Chainstack"}, {"p2pify.com", "Chainstack"}, {"publicnode.com", "publicnode"},
	{"ankr.com", "Ankr"}, {"infura.io", "Infura"}, {"getblock.io", "GetBlock"}, {"base.org", "Base public"},
	{"llamarpc.com", "LlamaRPC"}, {"1rpc.io", "1RPC"}, {"blastapi.io", "Blast"}, {"blockpi.network", "BlockPI"},
	{"tenderly.co", "Tenderly"}, {"onfinality.io", "OnFinality"}, {"nodies.app", "Nodies"},
}

// ProviderOf maps an RPC URL to a provider label ("other" when unknown, "local" for this machine).
func ProviderOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return "other"
	}
	h := strings.ToLower(u.Hostname())
	if h == "localhost" || h == "127.0.0.1" || h == "::1" {
		return "local"
	}
	for _, p := range providerLabels {
		if h == p.suffix || strings.HasSuffix(h, "."+p.suffix) {
			return p.label
		}
	}
	return "other"
}

func countProvider(raw string) {
	l := ProviderOf(raw)
	v, ok := providerCalls.Load(l)
	if !ok {
		v, _ = providerCalls.LoadOrStore(l, new(atomic.Int64))
	}
	v.(*atomic.Int64).Add(1)
}

// ProviderUse is one provider's HTTP requests since start (all clients).
type ProviderUse struct {
	Name     string `json:"name"`
	Requests int64  `json:"requests"`
}

// ProviderCounts: requests per provider label, biggest first.
func ProviderCounts() []ProviderUse {
	var out []ProviderUse
	providerCalls.Range(func(k, v any) bool {
		out = append(out, ProviderUse{k.(string), v.(*atomic.Int64).Load()})
		return true
	})
	sort.Slice(out, func(i, j int) bool {
		return out[i].Requests > out[j].Requests || out[i].Requests == out[j].Requests && out[i].Name < out[j].Name
	})
	return out
}
