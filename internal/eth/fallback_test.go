package eth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func node(status int, body string, hits *atomic.Int64) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
}

func TestFallbackOnThrottle(t *testing.T) {
	var a, b atomic.Int64
	pri := node(429, "", &a)
	defer pri.Close()
	sec := node(200, `{"jsonrpc":"2.0","id":1,"result":"0x10"}`, &b)
	defer sec.Close()
	c := NewClient(pri.URL)
	c.Fallback = []string{sec.URL}
	var out string
	t0 := time.Now()
	if err := c.Call(context.Background(), "eth_blockNumber", nil, &out); err != nil || out != "0x10" {
		t.Fatalf("%v %q", err, out)
	}
	if a.Load() != 1 || b.Load() != 1 || c.Stats.Fallbacks.Load() != 1 || c.Stats.Throttled.Load() != 0 || time.Since(t0) > 500*time.Millisecond {
		t.Fatalf("primary %d secondary %d fallbacks %d throttled %d", a.Load(), b.Load(), c.Stats.Fallbacks.Load(), c.Stats.Throttled.Load())
	}
	// the next call starts at the primary again
	_ = c.Call(context.Background(), "eth_blockNumber", nil, &out)
	if a.Load() != 2 {
		t.Fatal("each call starts at the primary")
	}
}

func TestFallbackOnDownAndRPCErrorStays(t *testing.T) {
	var b, x atomic.Int64
	dead := httptest.NewServer(http.NotFoundHandler())
	url := dead.URL
	dead.Close() // connection refused
	sec := node(200, `{"jsonrpc":"2.0","id":1,"result":"0x1"}`, &b)
	defer sec.Close()
	c := NewClient(url)
	c.Fallback = []string{sec.URL}
	var out string
	if err := c.Call(context.Background(), "eth_chainId", nil, &out); err != nil || out != "0x1" {
		t.Fatalf("a dead primary must fall over: %v", err)
	}
	// a node error (e.g. execution reverted) is an answer, not an outage: no fallback
	rev := node(200, `{"jsonrpc":"2.0","id":1,"error":{"code":3,"message":"execution reverted"}}`, &x)
	defer rev.Close()
	c2 := NewClient(rev.URL)
	c2.Fallback = []string{sec.URL}
	before := b.Load()
	if err := c2.Call(context.Background(), "eth_call", nil, &out); err == nil || b.Load() != before {
		t.Fatalf("revert must be returned as is: %v", err)
	}
}
