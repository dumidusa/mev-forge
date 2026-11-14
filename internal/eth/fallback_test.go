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
	// 2026-11-14: a throttled primary is benched 2 s (the next calls skip it), then it is the primary again
	_ = c.Call(context.Background(), "eth_blockNumber", nil, &out)
	if a.Load() != 1 {
		t.Fatal("a primary that just answered 429 is skipped while benched")
	}
	c.bench.Store(pri.URL, time.Now().Add(-time.Second)) // the bench ran out
	_ = c.Call(context.Background(), "eth_blockNumber", nil, &out)
	if a.Load() != 2 {
		t.Fatal("after the bench each call starts at the primary again")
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

// X14: a node that lags (has not got the block yet / pruned state / internal error) moves the call to the next
// endpoint; a revert, a bad param or a nonce error stays an answer (it would fail the same way anywhere).
func TestFallbackOnNodeLag(t *testing.T) {
	var a, b atomic.Int64
	sec := node(200, `{"jsonrpc":"2.0","id":1,"result":"0x2a"}`, &b)
	defer sec.Close()
	for _, msg := range []string{
		`{"code":-32000,"message":"header not found"}`,
		`{"code":-32000,"message":"missing trie node 1234abcd (path ) state 0x1234 is not available"}`,
		`{"code":-32603,"message":"Internal error"}`,
		`{"code":-32000,"message":"unknown block"}`,
	} {
		pri := node(200, `{"jsonrpc":"2.0","id":1,"error":`+msg+`}`, &a)
		c := NewClient(pri.URL)
		c.Fallback = []string{sec.URL}
		var out string
		if err := c.Call(context.Background(), "eth_call", nil, &out); err != nil || out != "0x2a" || c.Stats.Fallbacks.Load() != 1 {
			t.Fatalf("%s: must fall over: %v %q", msg, err, out)
		}
		pri.Close()
	}
	for _, msg := range []string{
		`{"code":-32000,"message":"execution reverted"}`,
		`{"code":-32603,"message":"execution reverted: LowProfit"}`, // some nodes send reverts as -32603
		`{"code":-32602,"message":"invalid argument 0: hex string has odd length"}`,
		`{"code":-32000,"message":"nonce too low"}`,
		`{"code":-32000,"message":"already known"}`,
	} {
		pri := node(200, `{"jsonrpc":"2.0","id":1,"error":`+msg+`}`, &a)
		c := NewClient(pri.URL)
		c.Fallback = []string{sec.URL}
		before := b.Load()
		var out string
		if err := c.Call(context.Background(), "eth_call", nil, &out); err == nil || b.Load() != before {
			t.Fatalf("%s: must be returned as is (err %v)", msg, err)
		}
		pri.Close()
	}
	// no fallback configured: the lag error comes back (nothing to move to)
	pri := node(200, `{"jsonrpc":"2.0","id":1,"error":{"code":-32000,"message":"header not found"}}`, &a)
	defer pri.Close()
	var out string
	if err := NewClient(pri.URL).Call(context.Background(), "eth_call", nil, &out); err == nil || !IsNodeLag(err) {
		t.Fatalf("want the node-lag error, got %v", err)
	}
}

func slowNode(d time.Duration, body string, hits *atomic.Int64) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		select {
		case <-time.After(d):
		case <-r.Context().Done():
			return
		}
		_, _ = w.Write([]byte(body))
	}))
}

// X8: a read the primary does not answer within HedgeAfter also goes to the fallback; the first answer wins.
func TestHedgedRead(t *testing.T) {
	var a, b atomic.Int64
	pri := slowNode(400*time.Millisecond, `{"jsonrpc":"2.0","id":1,"result":"0x1"}`, &a)
	defer pri.Close()
	sec := node(200, `{"jsonrpc":"2.0","id":1,"result":"0x2"}`, &b)
	defer sec.Close()
	c := NewClient(pri.URL)
	c.Fallback, c.HedgeAfter = []string{sec.URL}, 50*time.Millisecond
	var out string
	t0 := time.Now()
	if err := c.Call(context.Background(), "eth_call", nil, &out); err != nil || out != "0x2" || time.Since(t0) > 300*time.Millisecond {
		t.Fatalf("hedge must win: %v %q %v", err, out, time.Since(t0))
	}
	if c.Stats.Hedged.Load() != 1 || c.Stats.HedgeWins.Load() != 1 {
		t.Fatalf("stats %d %d", c.Stats.Hedged.Load(), c.Stats.HedgeWins.Load())
	}
	// a send is never hedged: the slow primary answers, the fallback is not asked
	before := b.Load()
	if err := c.Call(context.Background(), "eth_sendRawTransaction", nil, &out); err != nil || out != "0x1" || b.Load() != before {
		t.Fatalf("send: %v %q, fallback hits %d", err, out, b.Load()-before)
	}
	// a fast primary: no hedge at all
	var f atomic.Int64
	fast := node(200, `{"jsonrpc":"2.0","id":1,"result":"0x3"}`, &f)
	defer fast.Close()
	c2 := NewClient(fast.URL)
	c2.Fallback, c2.HedgeAfter = []string{sec.URL}, 200*time.Millisecond
	before = b.Load()
	if err := c2.Call(context.Background(), "eth_call", nil, &out); err != nil || out != "0x3" || c2.Stats.Hedged.Load() != 0 || b.Load() != before {
		t.Fatalf("fast primary: %v %q hedged %d", err, out, c2.Stats.Hedged.Load())
	}
	// both fail: the error comes back (no hang)
	var x, y atomic.Int64
	bad1 := node(200, `{"jsonrpc":"2.0","id":1,"error":{"code":3,"message":"execution reverted"}}`, &x)
	defer bad1.Close()
	bad2 := slowNode(100*time.Millisecond, `{"jsonrpc":"2.0","id":1,"error":{"code":3,"message":"execution reverted"}}`, &y)
	defer bad2.Close()
	c3 := NewClient(bad2.URL)
	c3.Fallback, c3.HedgeAfter = []string{bad1.URL}, 20*time.Millisecond
	if err := c3.Call(context.Background(), "eth_call", nil, &out); err == nil {
		t.Fatal("both reverted: want the error")
	}
}
