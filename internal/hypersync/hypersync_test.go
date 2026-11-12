package hypersync

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dumidu/mev-sim/internal/eth"
)

func TestGetLogsObjectFormRetryAndFilter(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 { // first try: server error -> client must retry
			w.WriteHeader(503)
			return
		}
		var q query
		json.NewDecoder(r.Body).Decode(&q)
		if q.ToBlock != 21 || len(q.Logs[0].Topics) != 2 || len(q.Logs[0].Topics[1]) != 0 {
			t.Errorf("query %+v", q)
		}
		// "data" as a single object, numbers as hex strings and ints, a log outside the range
		w.Write([]byte(`{"data":{"logs":[
		  {"block_number":"0xa","log_index":3,"transaction_index":"0x1","transaction_hash":"0xAB","address":"0xCD",
		   "topic0":"0xT0","topic1":"0xT1","topic2":null,"data":"0x01"},
		  {"block_number":99,"log_index":0,"address":"0xcd","topic0":"0xt0","data":"0x"}]},
		  "next_block":21,"archive_height":20}`))
	}))
	defer srv.Close()
	c := New(srv.URL, "x")
	c.MaxRetries = 2
	logs, err := c.GetLogs(context.Background(), eth.LogFilter{FromBlock: 5, ToBlock: 20, Topics: [][]string{{"0xt0"}, nil}})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("calls %d, want 2 (one retry)", calls)
	}
	if len(logs) != 1 {
		t.Fatalf("logs %+v", logs)
	}
	l := logs[0]
	if l.BlockNumber != 10 || l.LogIndex != 3 || l.TxIndex != 1 || l.Address != "0xcd" || l.TxHash != "0xab" ||
		len(l.Topics) != 2 || l.Topics[1] != "0xt1" || len(l.Data) != 1 {
		t.Fatalf("decoded %+v", l)
	}
}

func TestAuthErrorIsFatal(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(401)
	}))
	defer srv.Close()
	_, err := New(srv.URL, "bad").GetLogs(context.Background(), eth.LogFilter{FromBlock: 1, ToBlock: 2})
	if err == nil || !strings.Contains(err.Error(), "ENVIO_API_TOKEN") || calls != 1 {
		t.Fatalf("err %v after %d calls", err, calls)
	}
}

func TestURL(t *testing.T) {
	if URL(8453) != "https://8453.hypersync.xyz/query" {
		t.Fatal(URL(8453))
	}
}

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
	if time.Since(t0) < time.Second { // 429 -> gap 1 s (= Retry-After)
		t.Fatal("retried without waiting")
	}
	if c.Throttled != 1 || c.Gap() != 900*time.Millisecond { // 1 s, then one success: * 9/10
		t.Fatalf("throttled %d gap %s, want 1 and 900ms", c.Throttled, c.Gap())
	}
}

// Pacing is AIMD-like: x2 on each 429 (at least 1 s, at most MaxGap, never
// below Retry-After), x9/10 on each success, 0 below 100 ms.
func TestPacing(t *testing.T) {
	c := New("http://x", "")
	c.MaxGap = 8 * time.Second
	steps := []struct {
		throttled  bool
		retryAfter time.Duration
		want       time.Duration
	}{
		{true, 0, time.Second},
		{true, 0, 2 * time.Second},
		{true, 0, 4 * time.Second},
		{true, 0, 8 * time.Second},
		{true, 0, 8 * time.Second}, // capped
		{false, 0, 7200 * time.Millisecond},
		{false, 0, 6480 * time.Millisecond},
		{true, 20 * time.Second, 20 * time.Second}, // server says wait longer: obey
		{false, 0, 18 * time.Second},
	}
	for i, s := range steps {
		if s.throttled {
			c.slower(s.retryAfter)
		} else {
			c.faster()
		}
		if c.Gap() != s.want {
			t.Fatalf("step %d: gap %s, want %s", i, c.Gap(), s.want)
		}
	}
	c.gap = 105 * time.Millisecond
	if c.faster(); c.Gap() != 0 {
		t.Fatalf("gap %s, want 0 below 100ms", c.Gap())
	}
}

// Progress gets each page's logs and the next block, and a final call
// past the end.
func TestProgressPerPage(t *testing.T) {
	pages := []string{
		`{"data":[{"logs":[{"block_number":3,"topic0":"0xaa"}]}],"next_block":6}`,
		`{"data":[{"logs":[{"block_number":7,"topic0":"0xaa"},{"block_number":9,"topic0":"0xaa"}]}],"next_block":11}`,
	}
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(pages[calls.Add(1)-1]))
	}))
	defer srv.Close()
	c := New(srv.URL, "")
	var got []string
	c.Progress = func(page []eth.Log, next, to uint64) {
		got = append(got, fmt.Sprintf("%d logs, next %d/%d", len(page), next, to))
	}
	logs, err := c.GetLogs(context.Background(), eth.LogFilter{FromBlock: 1, ToBlock: 10})
	if err != nil || len(logs) != 3 {
		t.Fatalf("%d logs, %v", len(logs), err)
	}
	if want := "[1 logs, next 6/10 2 logs, next 11/10]"; fmt.Sprint(got) != want {
		t.Fatalf("progress %v, want %s", got, want)
	}
}

// ScannedTo says how far the scan really got: the filter's ToBlock when HyperSync has it, less when it is
// behind the chain (the restart from the position cache must not take "no logs" for "nothing happened").
func TestScannedToShowsWhenHyperSyncIsBehind(t *testing.T) {
	behind := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if behind {
			w.Write([]byte(`{"data":[],"next_block":15,"archive_height":14}`)) // has blocks up to 14 only
			return
		}
		w.Write([]byte(`{"data":[],"next_block":21,"archive_height":30}`))
	}))
	defer srv.Close()
	c := New(srv.URL, "tok")
	if _, err := c.GetLogs(context.Background(), eth.LogFilter{FromBlock: 5, ToBlock: 20}); err != nil || c.ScannedTo != 14 {
		t.Fatalf("behind: err %v, scanned to %d, want 14", err, c.ScannedTo)
	}
	behind = false
	if _, err := c.GetLogs(context.Background(), eth.LogFilter{FromBlock: 5, ToBlock: 20}); err != nil || c.ScannedTo != 20 {
		t.Fatalf("complete: err %v, scanned to %d, want 20", err, c.ScannedTo)
	}
}
