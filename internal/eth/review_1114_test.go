package eth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// Review 2026-11-14 (402 skip x bench x throttle wait). A pool member whose free quota is gone is benched = tried
// LAST. When the main RPC answers 429 (a burst), the call moved on to that dry member, got 402 and FAILED at once.
// Without the dry member in the list the same call waits BaseThrottleWait (100 ms on the hot / M1 clients) and
// retries the main RPC. A dry endpoint must not turn "busy for a moment" into a lost decision.
func TestDryPoolMemberDoesNotFailACallTheBusyMainCanStillServe(t *testing.T) {
	var a, b atomic.Int64
	main := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if a.Add(1) == 1 { // busy once, fine afterwards
			w.WriteHeader(429)
			return
		}
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":"0x7"}`))
	}))
	defer main.Close()
	dry := node(402, "Out of credits", &b)
	defer dry.Close()
	cl := NewClient(main.URL)
	cl.Pool, cl.PoolOverflow = []string{dry.URL}, true
	cl.BaseThrottleWait, cl.MaxThrottleWait = time.Millisecond, 5*time.Millisecond
	var out string
	if err := cl.Call(context.Background(), "eth_blockNumber", nil, &out); err != nil || out != "0x7" {
		t.Fatalf("main 429 once + a dry pool member: %v %q (want a short wait, then the main RPC answers)", err, out)
	}
	if a.Load() != 2 || b.Load() != 1 || cl.Stats.Throttled.Load() != 1 {
		t.Fatalf("main %d dry %d throttled %d, want 2 / 1 / 1", a.Load(), b.Load(), cl.Stats.Throttled.Load())
	}

	// the same for a main RPC that failed once (HTTP 502): one backoff, then it answers
	var h, k atomic.Int64
	flaky := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if h.Add(1) == 1 {
			w.WriteHeader(502)
			return
		}
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":"0x8"}`))
	}))
	defer flaky.Close()
	dry0 := node(402, "Out of credits", &k)
	defer dry0.Close()
	cl0 := NewClient(flaky.URL)
	cl0.Pool, cl0.PoolOverflow = []string{dry0.URL}, true
	if err := cl0.Call(context.Background(), "eth_blockNumber", nil, &out); err != nil || out != "0x8" || h.Load() != 2 {
		t.Fatalf("main 502 once + a dry pool member: %v %q (main asked %d times)", err, out, h.Load())
	}

	// every endpoint dry: still an error at once (nothing to wait for), not 20 throttle rounds
	var c, d atomic.Int64
	dry1, dry2 := node(402, "Out of credits", &c), node(403, "forbidden", &d)
	defer dry1.Close()
	defer dry2.Close()
	cl2 := NewClient(dry1.URL)
	cl2.Pool, cl2.PoolOverflow = []string{dry2.URL}, true
	if err := cl2.Call(context.Background(), "eth_blockNumber", nil, &out); err == nil || c.Load() != 1 || d.Load() != 1 || cl2.Stats.Throttled.Load() != 0 {
		t.Fatalf("all dry: err %v, asked %d / %d, throttled %d (want an error after one try each)", err, c.Load(), d.Load(), cl2.Stats.Throttled.Load())
	}

	// main keeps answering 429 and the pool stays dry: bounded by MaxThrottleRetries, never a loop
	var e, g atomic.Int64
	busy, dry3 := node(429, "", &e), node(402, "Out of credits", &g)
	defer busy.Close()
	defer dry3.Close()
	cl3 := NewClient(busy.URL)
	cl3.Pool, cl3.PoolOverflow = []string{dry3.URL}, true
	cl3.BaseThrottleWait, cl3.MaxThrottleWait, cl3.MaxThrottleRetries = time.Millisecond, 2*time.Millisecond, 3
	if err := cl3.Call(context.Background(), "eth_blockNumber", nil, &out); err == nil || cl3.Stats.Throttled.Load() != 3 {
		t.Fatalf("always busy + dry: err %v after %d waits (want an error after 3)", err, cl3.Stats.Throttled.Load())
	}
}

// 2026-11-16 live: publicnode in a round-robin pool refused an older block ("keyless requests are served for the most
// recent 100 blocks only") and the start-up gate failed. Such an answer is the endpoint's limit: next endpoint.
func TestKeylessHistoryLimitMovesToTheNextEndpoint(t *testing.T) {
	keyless := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"error":{"code":-32002,"message":"keyless requests are served for the most recent 100 blocks only; block 58296159 is older than that; use an API key for older blocks"}}`))
	}))
	defer keyless.Close()
	full := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":"0x1"}`))
	}))
	defer full.Close()
	c := NewClient(keyless.URL)
	c.Pool = []string{full.URL}
	var out string
	if err := c.Call(context.Background(), "eth_getBlockByNumber", []any{"0x377d75f", false}, &out); err != nil || out != "0x1" {
		t.Fatalf("got %q, %v: want the other endpoint's answer", out, err)
	}
}
