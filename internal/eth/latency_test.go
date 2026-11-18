package eth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func server(delay time.Duration, n *atomic.Int64, status int) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		time.Sleep(delay)
		if status != 200 {
			w.WriteHeader(status)
			_, _ = w.Write([]byte("payment required"))
			return
		}
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":"0x1"}`))
	}))
}

// the bulk client measures every member; then the URGENT client sends to the fast pair, never the slow one
func TestUrgentCallsGoToTheFastestEndpoints(t *testing.T) {
	var nSlow, nFastA, nFastB atomic.Int64
	slow, fa, fb := server(150*time.Millisecond, &nSlow, 200), server(5*time.Millisecond, &nFastA, 200), server(6*time.Millisecond, &nFastB, 200)
	defer slow.Close()
	defer fa.Close()
	defer fb.Close()
	bulk := NewClient(slow.URL)
	bulk.Pool = []string{fa.URL, fb.URL}
	var out string
	for i := 0; i < 9; i++ { // round-robin: each member answers 3x and gets a speed
		if err := bulk.Call(context.Background(), "eth_call", nil, &out); err != nil {
			t.Fatal(err)
		}
	}
	urgent := bulk.Sibling()
	urgent.Urgent = true
	s0, a0, b0 := nSlow.Load(), nFastA.Load(), nFastB.Load()
	for i := 0; i < 20; i++ {
		if err := urgent.Call(context.Background(), "eth_call", nil, &out); err != nil {
			t.Fatal(err)
		}
	}
	if ds := nSlow.Load() - s0; ds != 0 {
		t.Fatalf("urgent calls hit the slow endpoint %d times", ds)
	}
	if da, db := nFastA.Load()-a0, nFastB.Load()-b0; da < 5 || db < 5 {
		t.Fatalf("fast pair %d / %d: the urgent load must be spread over the fast group", da, db)
	}
}

// a member that refuses at once (402) answers fast but is not a real answer: it must never be ranked fast
func TestARefusingEndpointNeverLooksFast(t *testing.T) {
	var nDry, nOK atomic.Int64
	dry, ok := server(0, &nDry, 402), server(40*time.Millisecond, &nOK, 200)
	defer dry.Close()
	defer ok.Close()
	c := NewClient(ok.URL)
	c.Pool = []string{dry.URL}
	var out string
	for i := 0; i < 4; i++ {
		_ = c.Call(context.Background(), "eth_call", nil, &out)
	}
	if latencyOf(dry.URL) != time.Second {
		t.Fatalf("the refusing endpoint got a speed: %s", latencyOf(dry.URL))
	}
	if got := fastestFirst([]string{dry.URL, ok.URL}, 0)[0]; got != ok.URL {
		t.Fatal("the endpoint that refuses was ranked first")
	}
}
