package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dumidu/mev-sim/internal/eth"
)

// One eth_getLogs per block for both protocols, with the address list read
// at fetch time; a failed try is retried; each protocol gets only its logs.
func TestBlockLogsFetchOnceAndFilter(t *testing.T) {
	var calls, fails atomic.Int64
	var lastAddrs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     uint64           `json:"id"`
			Method string           `json:"method"`
			Params []map[string]any `json:"params"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		calls.Add(1)
		if fails.Add(-1) >= 0 {
			w.WriteHeader(500)
			return
		}
		lastAddrs = nil
		for _, a := range req.Params[0]["address"].([]any) {
			lastAddrs = append(lastAddrs, a.(string))
		}
		hash := req.Params[0]["blockHash"].(string)
		log := func(addr, idx string) string {
			return `{"address":"` + addr + `","topics":[],"data":"0x","blockNumber":"0x1","blockHash":"` + hash +
				`","transactionHash":"0x01","transactionIndex":"0x0","logIndex":"` + idx + `"}`
		}
		w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":[` + log("0xBBBB", "0x2") + "," + log("0xaaaa", "0x1") + "," + log("0xcccc", "0x0") + `]}`))
	}))
	defer srv.Close()
	hot := eth.NewClient(srv.URL)
	hot.MaxRetries = 0 // the retry under test is blockLogs' own
	aaveAddrs := []string{"0xaaaa"}
	b := &blockLogs{hot: hot, logf: func(string, ...any) {}, addrs: []func() []string{
		func() []string { return []string{"0xbbbb"} },
		func() []string { return aaveAddrs },
	}}
	ctx := context.Background()

	fails.Store(1) // first try fails, second works
	m, err := b.of(ctx, "0xb1", "0xbbbb")
	if err != nil || len(m) != 1 || m[0].Address != "0xbbbb" {
		t.Fatalf("morpho logs %v %v", m, err)
	}
	a, err := b.of(ctx, "0xb1", "0xAAAA")
	if err != nil || len(a) != 1 || a[0].Address != "0xaaaa" {
		t.Fatalf("aave logs %v %v", a, err)
	}
	if calls.Load() != 2 { // 1 failed + 1 good, then the cache
		t.Fatalf("%d eth_getLogs calls, want 2", calls.Load())
	}
	aaveAddrs = append(aaveAddrs, "0xcccc") // a new reserve's token
	if a, _ := b.of(ctx, "0xb2", "0xaaaa", "0xcccc"); len(a) != 2 || a[0].Address != "0xcccc" || a[1].Address != "0xaaaa" {
		t.Fatalf("block 2: %v (want log index order)", a)
	}
	if strings.Join(lastAddrs, ",") != "0xbbbb,0xaaaa,0xcccc" {
		t.Fatalf("address filter %v", lastAddrs)
	}

	fails.Store(10)
	if _, err := b.of(ctx, "0xb3", "0xbbbb"); err == nil {
		t.Fatal("4 failed tries must return the error")
	}
}
