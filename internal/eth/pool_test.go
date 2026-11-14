package eth

import (
	"context"
	"sync/atomic"
	"testing"
)

// 2026-11-13 live: 25 % of M1 decisions timed out in a liquidation burst on ONE free provider at -rps 2. A pool
// spreads the calls round-robin, so N providers give N x the requests per second; a throttled one moves on at once.
func TestPoolSpreadsCallsRoundRobin(t *testing.T) {
	ok := `{"jsonrpc":"2.0","id":1,"result":"0x1"}`
	var a, b, c atomic.Int64
	sa, sb, sc := node(200, ok, &a), node(200, ok, &b), node(200, ok, &c)
	defer sa.Close()
	defer sb.Close()
	defer sc.Close()
	cl := NewClient(sa.URL)
	cl.Pool = []string{sb.URL, sc.URL}
	var out string
	for i := 0; i < 9; i++ {
		if err := cl.Call(context.Background(), "eth_blockNumber", nil, &out); err != nil {
			t.Fatal(err)
		}
	}
	if a.Load() != 3 || b.Load() != 3 || c.Load() != 3 {
		t.Fatalf("9 calls over 3 providers: %d / %d / %d, want 3 each", a.Load(), b.Load(), c.Load())
	}
	if cl.Stats.Fallbacks.Load() != 0 {
		t.Fatal("round-robin is not a fallback")
	}
}

func TestPoolThrottledMemberMovesOn(t *testing.T) {
	ok := `{"jsonrpc":"2.0","id":1,"result":"0x2"}`
	var a, b atomic.Int64
	busy, good := node(429, "", &a), node(200, ok, &b)
	defer busy.Close()
	defer good.Close()
	cl := NewClient(busy.URL)
	cl.Pool = []string{good.URL}
	var out string
	for i := 0; i < 4; i++ {
		if err := cl.Call(context.Background(), "eth_blockNumber", nil, &out); err != nil || out != "0x2" {
			t.Fatalf("call %d: %v %q", i, err, out)
		}
	}
	if b.Load() != 4 || cl.Stats.Throttled.Load() != 0 {
		t.Fatalf("every call must end on the good member without a shared pause: good %d throttled %d", b.Load(), cl.Stats.Throttled.Load())
	}
}

func TestSiblingKeepsThePool(t *testing.T) {
	cl := NewClient("http://a.invalid")
	cl.Pool = []string{"http://b.invalid"}
	if s := cl.Sibling(); len(s.Pool) != 1 || s.Pool[0] != "http://b.invalid" {
		t.Fatalf("sibling pool %v", s.Pool)
	}
}

// 2026-11-14 live: a pool member out of free quota answered HTTP 402 with a text body ("Out of ..."); the client
// failed the call ("decode response: invalid character 'O'") instead of moving on: 14 in-time races lost.
func TestPoolSkipsAMemberThatAnswers402OrNonJSON(t *testing.T) {
	ok := `{"jsonrpc":"2.0","id":1,"result":"0x3"}`
	var a, b, c atomic.Int64
	paid, html, good := node(402, "Out of credits", &a), node(200, "<html>oops</html>", &b), node(200, ok, &c)
	defer paid.Close()
	defer html.Close()
	defer good.Close()
	cl := NewClient(paid.URL)
	cl.Pool = []string{html.URL, good.URL}
	var out string
	for i := 0; i < 6; i++ {
		if err := cl.Call(context.Background(), "eth_blockNumber", nil, &out); err != nil || out != "0x3" {
			t.Fatalf("call %d: %v %q", i, err, out)
		}
	}
	if c.Load() != 6 {
		t.Fatalf("every call must end on the good member: %d", c.Load())
	}
}

// 2026-11-14 (Dumidu): the main RPC first, the pool only as overflow (free pool plans ran dry under round-robin).
func TestPoolOverflowKeepsThePrimaryFirst(t *testing.T) {
	ok := `{"jsonrpc":"2.0","id":1,"result":"0x1"}`
	var a, b, c atomic.Int64
	main, p1, p2 := node(200, ok, &a), node(200, ok, &b), node(200, ok, &c)
	defer main.Close()
	defer p1.Close()
	defer p2.Close()
	cl := NewClient(main.URL)
	cl.Pool, cl.PoolOverflow = []string{p1.URL, p2.URL}, true
	var out string
	for i := 0; i < 6; i++ {
		_ = cl.Call(context.Background(), "eth_blockNumber", nil, &out)
	}
	if a.Load() != 6 || b.Load()+c.Load() != 0 {
		t.Fatalf("a healthy main takes every call: main %d pool %d", a.Load(), b.Load()+c.Load())
	}
	// main throttled: the overflow is spread over the pool members, never stuck on one
	var d, e, f atomic.Int64
	busy, q1, q2 := node(429, "", &d), node(200, ok, &e), node(200, ok, &f)
	defer busy.Close()
	defer q1.Close()
	defer q2.Close()
	cl2 := NewClient(busy.URL)
	cl2.Pool, cl2.PoolOverflow = []string{q1.URL, q2.URL}, true
	for i := 0; i < 6; i++ {
		if err := cl2.Call(context.Background(), "eth_blockNumber", nil, &out); err != nil {
			t.Fatal(err)
		}
	}
	if d.Load() != 1 || e.Load() != 3 || f.Load() != 3 {
		t.Fatalf("main %d, overflow %d / %d (want 1: benched after its 429, then 3 / 3)", d.Load(), e.Load(), f.Load())
	}
}

// 2026-11-14: the pool remembers refusals. A 429 benches that endpoint 2 s (a burst goes straight to the others,
// no wasted round-trip per call); a 402 / 403 (quota gone) benches it 30 min. A benched one is still tried last.
func TestPoolBenchesRefusingEndpoints(t *testing.T) {
	ok := `{"jsonrpc":"2.0","id":1,"result":"0x1"}`
	var a, b, c atomic.Int64
	busy, dry, good := node(429, "", &a), node(402, "Out of credits", &b), node(200, ok, &c)
	defer busy.Close()
	defer dry.Close()
	defer good.Close()
	cl := NewClient(busy.URL)
	cl.Pool, cl.PoolOverflow = []string{dry.URL, good.URL}, true
	var out string
	for i := 0; i < 10; i++ {
		if err := cl.Call(context.Background(), "eth_blockNumber", nil, &out); err != nil {
			t.Fatal(err)
		}
	}
	if c.Load() != 10 {
		t.Fatalf("every call must end on the good member: %d", c.Load())
	}
	if a.Load() > 1 || b.Load() > 1 {
		t.Fatalf("benched endpoints must not be asked again soon: 429 one %d, 402 one %d", a.Load(), b.Load())
	}
	// all benched -> still tried (never zero endpoints)
	var d atomic.Int64
	only := node(429, "", &d)
	defer only.Close()
	cl2 := NewClient(only.URL)
	cl2.MaxThrottleRetries = 0
	_ = cl2.Call(context.Background(), "eth_blockNumber", nil, &out)
	_ = cl2.Call(context.Background(), "eth_blockNumber", nil, &out)
	if d.Load() != 2 {
		t.Fatalf("a lone benched endpoint is still used: %d", d.Load())
	}
}
