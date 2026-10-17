package hypersync

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dumidu/mev-sim/internal/eth"
)

// A 429 is retried (not fatal) and the next attempt succeeds.
func TestRetriesAfter429(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			http.Error(w, "rate limited", http.StatusTooManyRequests)
			return
		}
		w.Write([]byte(`{"data":[],"next_block":11,"archive_height":20}`))
	}))
	defer srv.Close()

	c := New(srv.URL, "tok")
	c.MaxRetries = 2
	t0 := time.Now()
	if _, err := c.GetLogs(context.Background(), eth.LogFilter{FromBlock: 1, ToBlock: 10}); err != nil {
		t.Fatal(err)
	}
	if n := calls.Load(); n != 2 {
		t.Fatalf("calls = %d, want 2", n)
	}
	if time.Since(t0) < 2*time.Second { // first backoff is 2 s, Retry-After 1 s is lower
		t.Fatal("retried without waiting")
	}
}
