package eth_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dumidu/mev-sim/internal/eth"
)

// 2026-11-08 Oracle: the head poll (MaxThrottleRetries 0) must move to the next endpoint at once when one says
// "too fast", whether as HTTP 429 (dRPC) or as -32011 "request limit reached" (mainnet.base.org).
func TestThrottledCallMovesToFallbackAtOnce(t *testing.T) {
	var hits [3]atomic.Int64
	srv := func(i int, h http.HandlerFunc) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits[i].Add(1); h(w, r) }))
	}
	drpc := srv(0, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(429) })
	base := srv(1, func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"jsonrpc":"2.0","id":1,"error":{"code":-32011,"message":"request limit reached"}}`))
	})
	chainstack := srv(2, func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":"0x2a"}`))
	})
	defer drpc.Close()
	defer base.Close()
	defer chainstack.Close()
	c := eth.NewClient(drpc.URL)
	c.MaxRetries, c.MaxThrottleRetries = 0, 0
	c.Fallback = []string{base.URL, chainstack.URL}
	t0 := time.Now()
	n, err := c.BlockNumber(context.Background())
	if err != nil || n != 42 {
		t.Fatalf("n %d err %v", n, err)
	}
	if d := time.Since(t0); d > 500*time.Millisecond {
		t.Fatalf("took %s: a refused call must not wait", d)
	}
	if hits[0].Load() != 1 || hits[1].Load() != 1 || hits[2].Load() != 1 {
		t.Fatalf("hits %d %d %d", hits[0].Load(), hits[1].Load(), hits[2].Load())
	}
	if !eth.IsThrottle(&eth.RPCError{Code: -32011, Message: "request limit reached"}) {
		t.Fatal("mainnet.base.org's limit error is a throttle")
	}
}
