package monitor

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMetricsText(t *testing.T) {
	r := NewRegistry()
	c := r.Counter(`liqbot_rpc_requests_total{client="hot"}`, "RPC requests")
	r.Counter(`liqbot_rpc_requests_total{client="bulk"}`, "RPC requests").Add(2)
	c.Inc()
	c.Inc()
	r.Gauge("liqbot_scan_ms", "last scan").Set(3.5)
	r.GaugeFunc("liqbot_head_age_seconds", "since the last block", func() float64 { return 7 })
	srv := httptest.NewServer(r.Handler())
	defer srv.Close()
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	got := string(b)
	want := `# HELP liqbot_head_age_seconds since the last block
# TYPE liqbot_head_age_seconds gauge
liqbot_head_age_seconds 7
# HELP liqbot_rpc_requests_total RPC requests
# TYPE liqbot_rpc_requests_total counter
liqbot_rpc_requests_total{client="bulk"} 2
liqbot_rpc_requests_total{client="hot"} 2
# HELP liqbot_scan_ms last scan
# TYPE liqbot_scan_ms gauge
liqbot_scan_ms 3.5
`
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestWatchdogEdgesAndWebhook(t *testing.T) {
	var mu sync.Mutex
	var posts []string
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		posts = append(posts, string(b))
		mu.Unlock()
	}))
	defer hook.Close()
	var lines []string
	n := &Notifier{Webhook: hook.URL, Cooldown: time.Hour, Print: func(s string) { lines = append(lines, s) }}
	age := 5.0
	reg := NewRegistry()
	firing := reg.Gauge("liqbot_alerts_firing", "rules firing")
	w := &Watchdog{N: n, Firing: &firing, Rules: []Rule{{Kind: "NO_BLOCK", Check: func() (bool, string) {
		return age > 30, "no new block for 40 s"
	}}}}
	w.Tick() // fine
	age = 40
	w.Tick() // fires
	w.Tick() // still firing: no second alert
	if len(lines) != 1 || !strings.Contains(lines[0], "NO_BLOCK no new block") || firing.Get() != 1 {
		t.Fatalf("lines %v firing %v", lines, firing.Get())
	}
	age = 1
	w.Tick() // resolves (printed; the webhook is in cooldown for this kind)
	if len(lines) != 2 || !strings.Contains(lines[1], "RESOLVED") || firing.Get() != 0 {
		t.Fatalf("lines %v", lines)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		k := len(posts)
		mu.Unlock()
		if k >= 1 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(posts) != 1 || !strings.Contains(posts[0], `"content":"liqbot ALERT  NO_BLOCK`) {
		t.Fatalf("webhook posts %v (cooldown: 1 per kind)", posts)
	}
}

func TestRate(t *testing.T) {
	var bad, all int64 = 0, 0
	r := NewRate(func() int64 { return bad }, func() int64 { return all })
	bad, all = 30, 100
	if s, n := r.Next(); s != 0.3 || n != 100 {
		t.Fatalf("%v %v", s, n)
	}
	if s, n := r.Next(); s != 0 || n != 0 {
		t.Fatal("no new requests = 0")
	}
}

func TestNotifierTest(t *testing.T) {
	var got string
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = string(b)
		w.WriteHeader(204) // Discord answers 204 No Content
	}))
	defer ok.Close()
	if err := (&Notifier{Webhook: ok.URL}).Test("hello"); err != nil || !strings.Contains(got, `"content":"hello"`) {
		t.Fatalf("%v %q", err, got)
	}
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(404) }))
	defer bad.Close()
	if err := (&Notifier{Webhook: bad.URL}).Test("x"); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("a deleted webhook must fail clearly: %v", err)
	}
	if err := (&Notifier{}).Test("x"); err == nil {
		t.Fatal("no webhook")
	}
}

// AUDIT A8-2: a Discord webhook URL IS the secret (…/api/webhooks/<id>/<token>). `liqbot alert-test` prints
// the error of Test: a network failure must not print the URL.
func TestNotifierTestErrorHidesTheWebhook(t *testing.T) {
	dead := httptest.NewServer(http.NotFoundHandler())
	u := dead.URL + "/api/webhooks/123/HOOKTOKEN999"
	dead.Close()
	err := (&Notifier{Webhook: u}).Test("x")
	if err == nil {
		t.Fatal("a dead webhook must fail")
	}
	if strings.Contains(err.Error(), "HOOKTOKEN999") || !strings.Contains(err.Error(), "network") {
		t.Fatalf("the webhook URL is inside the error: %v", err)
	}
}
