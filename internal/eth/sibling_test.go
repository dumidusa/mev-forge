package eth

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// E5 dry run 2026-11-10 (dRPC free throttles 30-80 % of calls): M1 priced its plans on the BULK client. One 429
// there pauses EVERY user of that client (1 s, 2 s, 4 s ... up to 30 s), so a throttled drift check or NET quote
// froze M1's quote until the plan's deadline: 345 "quote: context deadline exceeded".
// A sibling has its own pause (and retry settings) but the SAME rate limiter: not one request more per second.
func TestSiblingIsNotFrozenByTheOtherClientsThrottle(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), "eth_getLogs") { // the bulk job the provider refuses
			w.WriteHeader(429)
			return
		}
		w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":"0x10"}`))
	}))
	defer srv.Close()
	bulk := NewClient(srv.URL)
	bulk.BaseThrottleWait, bulk.MaxThrottleWait, bulk.MaxThrottleRetries = 5*time.Second, 5*time.Second, 1
	m1 := bulk.Sibling()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go bulk.GetLogs(ctx, LogFilter{FromBlock: 1, ToBlock: 1}) // 429 -> the bulk client pauses ~5 s
	deadline := time.Now().Add(2 * time.Second)
	for bulk.Stats.Throttled.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if bulk.Stats.Throttled.Load() == 0 {
		t.Fatal("the bulk call was never throttled")
	}
	c, stop := context.WithTimeout(ctx, time.Second)
	defer stop()
	t0 := time.Now()
	if _, err := m1.BlockNumber(c); err != nil {
		t.Fatalf("the sibling waited for the bulk client's pause: %v after %s", err, time.Since(t0).Round(time.Millisecond))
	}
	if m1.Stats.Requests.Load() != 1 || m1 == bulk {
		t.Fatalf("the sibling must be its own client with its own stats (requests %d)", m1.Stats.Requests.Load())
	}
}

// The -rps budget stays ONE: 3 calls on each of the two clients at 20/s take 5 intervals (~250 ms), not ~100 ms.
func TestSiblingSharesTheRateLimiter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":"0x10"}`))
	}))
	defer srv.Close()
	bulk := NewClient(srv.URL)
	bulk.SetRPS(20)
	m1 := bulk.Sibling()
	var wg sync.WaitGroup
	t0 := time.Now()
	for i := 0; i < 3; i++ {
		for _, c := range []*Client{bulk, m1} {
			wg.Add(1)
			go func(c *Client) { defer wg.Done(); c.BlockNumber(context.Background()) }(c)
		}
	}
	wg.Wait()
	if d := time.Since(t0); d < 220*time.Millisecond {
		t.Fatalf("6 calls at 20/s took %s: the sibling has its own rate budget (more load on the provider)", d.Round(time.Millisecond))
	}
}
