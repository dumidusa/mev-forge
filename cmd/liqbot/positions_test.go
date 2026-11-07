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
	// X5: the book asks which addresses block 2's logs were fetched for; one added later is not covered
	aaveAddrs = append(aaveAddrs, "0xdddd")
	if set := b.fetchedFor("0xb2"); !set["0xcccc"] || set["0xdddd"] || b.fetchedFor("0xb1") != nil {
		t.Fatalf("fetched-for set %v", set)
	}

	fails.Store(10)
	if _, err := b.of(ctx, "0xb3", "0xbbbb"); err == nil {
		t.Fatal("4 failed tries must return the error")
	}
}

// Catch-up (detect 2026-10-20 fell 19 s behind): N blocks are fetched in
// parallel by hash, each used once from the cache; a block whose prefetch
// failed is fetched again by of().
func TestBlockLogsPrefetch(t *testing.T) {
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Params []map[string]any `json:"params"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		calls.Add(1)
		hash := req.Params[0]["blockHash"].(string)
		if hash == "0xbad" && calls.Load() <= 3 {
			w.WriteHeader(500)
			return
		}
		w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":[{"address":"0xbbbb","topics":[],"data":"0x","blockNumber":"0x1","blockHash":"` + hash +
			`","transactionHash":"0x01","transactionIndex":"0x0","logIndex":"0x0"}]}`))
	}))
	defer srv.Close()
	hot := eth.NewClient(srv.URL)
	hot.MaxRetries = 0
	b := &blockLogs{hot: hot, logf: func(string, ...any) {}, addrs: []func() []string{func() []string { return []string{"0xbbbb"} }}}
	ctx := context.Background()
	b.prefetch(ctx, []string{"0xb1", "0xb2", "0xbad"})
	if calls.Load() != 3 || len(b.ahead) != 2 {
		t.Fatalf("prefetch: %d calls, %d cached (want 3, 2)", calls.Load(), len(b.ahead))
	}
	for _, h := range []string{"0xb1", "0xb2"} {
		if l, err := b.of(ctx, h, "0xbbbb"); err != nil || len(l) != 1 || l[0].BlockHash != h {
			t.Fatalf("%s: %v %v", h, l, err)
		}
	}
	if calls.Load() != 3 {
		t.Fatalf("cached blocks must not be fetched again: %d calls", calls.Load())
	}
	if l, err := b.of(ctx, "0xbad", "0xbbbb"); err != nil || len(l) != 1 || calls.Load() != 4 {
		t.Fatalf("failed prefetch must be fetched again: %v %v calls %d", l, err, calls.Load())
	}
}

// 2026-11-07: WholeBlock asks for the block's logs WITHOUT an address list and filters locally (dRPC free timed
// out on the ~1,100-address filter but answered the whole block in 91 ms). Same result for the caller.
func TestBlockLogsWholeBlock(t *testing.T) {
	var sawAddr atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Params []map[string]any `json:"params"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		if _, ok := req.Params[0]["address"]; ok {
			sawAddr.Store(true)
		}
		hash := req.Params[0]["blockHash"].(string)
		log := func(addr, idx string) string {
			return `{"address":"` + addr + `","topics":[],"data":"0x","blockNumber":"0x1","blockHash":"` + hash +
				`","transactionHash":"0x01","transactionIndex":"0x0","logIndex":"` + idx + `"}`
		}
		w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":[` + log("0xbbbb", "0x0") + "," + log("0x9999", "0x1") + "," + log("0xaaaa", "0x2") + `]}`))
	}))
	defer srv.Close()
	hot := eth.NewClient(srv.URL)
	hot.MaxRetries = 0
	b := &blockLogs{hot: hot, logf: func(string, ...any) {}, WholeBlock: true,
		addrs: []func() []string{func() []string { return []string{"0xbbbb", "0xaaaa"} }}}
	ctx := context.Background()
	m, err := b.of(ctx, "0xb1", "0xbbbb")
	if err != nil || len(m) != 1 || m[0].Address != "0xbbbb" {
		t.Fatalf("morpho logs %v %v", m, err)
	}
	if a, _ := b.of(ctx, "0xb1", "0xaaaa"); len(a) != 1 || a[0].Address != "0xaaaa" {
		t.Fatalf("aave logs %v", a)
	}
	if sawAddr.Load() {
		t.Fatal("WholeBlock must not send an address filter")
	}
	if set := b.fetchedFor("0xb1"); !set["0xbbbb"] || !set["0xaaaa"] {
		t.Fatalf("covered set %v", set)
	}
	b.prefetch(ctx, []string{"0xb2", "0xb3"})
	if sawAddr.Load() || len(b.ahead) != 2 {
		t.Fatalf("prefetch: address sent %v, cached %d", sawAddr.Load(), len(b.ahead))
	}
}
