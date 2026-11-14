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
