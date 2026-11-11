// Package monitor is W5.5: metrics (Prometheus text format, no client library: low fixed costs), alerts
// (terminal + optional webhook) and a watchdog that turns "something is wrong" into an alert.
//
//	Registry   counters / gauges / gauge funcs  ──► GET /metrics (scraped by Prometheus or curl)
//	Watchdog   rules every 10 s ──► FIRING (edge) ──► Notifier ──► stdout + webhook (Discord / Slack)
//	                              └► RESOLVED
//
// Everything here is safe to call from any goroutine (atomics / one mutex), and never blocks the
// caller: the webhook is sent from its own goroutine with a bounded queue.
package monitor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ---------------------------------------------------------------- metrics

type metric struct {
	help, kind string
	bits       atomic.Uint64 // float64 bits
	fn         func() float64
}

// Value is a counter / gauge handle.
type Value struct{ m *metric }

func (v Value) Set(x float64) { v.m.bits.Store(math.Float64bits(x)) }
func (v Value) Add(x float64) {
	for {
		old := v.m.bits.Load()
		if v.m.bits.CompareAndSwap(old, math.Float64bits(math.Float64frombits(old)+x)) {
			return
		}
	}
}
func (v Value) Inc()         { v.Add(1) }
func (v Value) Get() float64 { return math.Float64frombits(v.m.bits.Load()) }

// Registry holds named series. A name may carry labels: `liqbot_rpc_requests_total{client="hot"}`.
type Registry struct {
	mu sync.Mutex
	m  map[string]*metric
}

func NewRegistry() *Registry { return &Registry{m: map[string]*metric{}} }

func (r *Registry) get(name, help, kind string) *metric {
	r.mu.Lock()
	defer r.mu.Unlock()
	if m, ok := r.m[name]; ok {
		return m
	}
	m := &metric{help: help, kind: kind}
	r.m[name] = m
	return m
}

func (r *Registry) Counter(name, help string) Value { return Value{r.get(name, help, "counter")} }
func (r *Registry) Gauge(name, help string) Value   { return Value{r.get(name, help, "gauge")} }

// GaugeFunc is read at scrape time (e.g. seconds since the last block).
func (r *Registry) GaugeFunc(name, help string, f func() float64) {
	m := r.get(name, help, "gauge")
	r.mu.Lock()
	m.fn = f
	r.mu.Unlock()
}

func base(name string) string {
	if i := strings.IndexByte(name, '{'); i >= 0 {
		return name[:i]
	}
	return name
}

// WriteText writes the Prometheus text exposition format (sorted: stable output).
func (r *Registry) WriteText(w io.Writer) {
	r.mu.Lock()
	names := make([]string, 0, len(r.m))
	for n := range r.m {
		names = append(names, n)
	}
	sort.Strings(names)
	ms := make([]*metric, len(names))
	fns := make([]func() float64, len(names))
	for i, n := range names {
		ms[i], fns[i] = r.m[n], r.m[n].fn
	}
	r.mu.Unlock()
	described := map[string]bool{}
	for i, n := range names {
		b := base(n)
		if !described[b] {
			described[b] = true
			fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n", b, ms[i].help, b, ms[i].kind)
		}
		v := math.Float64frombits(ms[i].bits.Load())
		if fns[i] != nil {
			v = fns[i]()
		}
		fmt.Fprintf(w, "%s %s\n", n, fmtFloat(v))
	}
}

func fmtFloat(v float64) string {
	switch {
	case math.IsNaN(v):
		return "NaN"
	case math.IsInf(v, 1):
		return "+Inf"
	case math.IsInf(v, -1):
		return "-Inf"
	case v == math.Trunc(v) && math.Abs(v) < 1e15:
		return fmt.Sprintf("%d", int64(v))
	}
	return fmt.Sprintf("%g", v)
}

func (r *Registry) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		r.WriteText(w)
	})
}

// ---------------------------------------------------------------- alerts

// Notifier prints every alert and, if Webhook is set, posts it (Discord "content" / Slack "text").
// The same kind is sent at most once per Cooldown (the terminal still shows every one).
type Notifier struct {
	Webhook  string // from an env variable, never a file (it is a secret)
	Cooldown time.Duration
	Print    func(string)
	Sent     *Value // counts webhook posts (optional)

	mu    sync.Mutex
	last  map[string]time.Time
	q     chan string
	once  sync.Once
	HTTP  *http.Client
	Fails atomic.Int64
}

func (n *Notifier) start() {
	n.q = make(chan string, 32)
	if n.HTTP == nil {
		n.HTTP = &http.Client{Timeout: 5 * time.Second}
	}
	go func() {
		for msg := range n.q {
			b, _ := json.Marshal(map[string]string{"content": msg, "text": msg})
			resp, err := n.HTTP.Post(n.Webhook, "application/json", bytes.NewReader(b))
			if err != nil || resp.StatusCode >= 300 {
				n.Fails.Add(1)
			} else if n.Sent != nil {
				n.Sent.Inc()
			}
			if resp != nil {
				resp.Body.Close()
			}
		}
	}()
}

// Test posts one message now and waits for the answer (liqbot alert-test): nil = the webhook accepted it.
func (n *Notifier) Test(msg string) error {
	if n.Webhook == "" {
		return fmt.Errorf("no webhook set")
	}
	c := n.HTTP
	if c == nil {
		c = &http.Client{Timeout: 10 * time.Second}
	}
	b, _ := json.Marshal(map[string]string{"content": msg, "text": msg})
	resp, err := c.Post(n.Webhook, "application/json", bytes.NewReader(b))
	if err != nil {
		var ue *url.Error // AUDIT A8-2: net/http quotes the full URL, and the webhook URL is the secret
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("post failed (network): %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("the webhook answered HTTP %d (wrong / deleted URL?)", resp.StatusCode)
	}
	return nil
}

// Alert never blocks: a full queue drops the webhook post (the terminal line is always printed).
func (n *Notifier) Alert(kind, msg string) {
	line := fmt.Sprintf("ALERT  %s %s", kind, msg)
	if n.Print != nil {
		n.Print(line)
	}
	if n.Webhook == "" {
		return
	}
	cd := n.Cooldown
	if cd == 0 {
		cd = 10 * time.Minute
	}
	n.mu.Lock()
	if n.last == nil {
		n.last = map[string]time.Time{}
	}
	if t, ok := n.last[kind]; ok && time.Since(t) < cd {
		n.mu.Unlock()
		return
	}
	n.last[kind] = time.Now()
	n.mu.Unlock()
	n.once.Do(n.start)
	select {
	case n.q <- "liqbot " + line:
	default:
		n.Fails.Add(1)
	}
}

// ---------------------------------------------------------------- watchdog

// Rule returns firing = true and a message while the condition holds.
type Rule struct {
	Kind  string
	Check func() (firing bool, msg string)
}

// Watchdog alerts on the edges: once when a rule starts firing, once when it resolves.
type Watchdog struct {
	Rules  []Rule
	N      *Notifier
	Firing *Value // gauge: rules firing now (optional)
	state  map[string]bool
}

// Tick evaluates every rule once (Run calls it; tests call it directly).
func (w *Watchdog) Tick() {
	if w.state == nil {
		w.state = map[string]bool{}
	}
	n := 0
	for _, r := range w.Rules {
		on, msg := r.Check()
		if on {
			n++
		}
		switch {
		case on && !w.state[r.Kind]:
			w.N.Alert(r.Kind, msg)
		case !on && w.state[r.Kind]:
			w.N.Alert(r.Kind, "RESOLVED")
		}
		w.state[r.Kind] = on
	}
	if w.Firing != nil {
		w.Firing.Set(float64(n))
	}
}

func (w *Watchdog) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			w.Tick()
		}
	}
}

// Rate is the share of `part` in `total` since the previous call (for "RPC errors > X % last minute").
type Rate struct {
	part, total func() int64
	p0, t0      int64
}

func NewRate(part, total func() int64) *Rate {
	return &Rate{part: part, total: total, p0: part(), t0: total()}
}

// Next returns the share and the number of new totals since the last call.
func (r *Rate) Next() (share float64, n int64) {
	p, t := r.part(), r.total()
	dp, dt := p-r.p0, t-r.t0
	r.p0, r.t0 = p, t
	if dt <= 0 {
		return 0, 0
	}
	return float64(dp) / float64(dt), dt
}
