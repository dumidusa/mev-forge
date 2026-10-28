package main

// W5.6 `liqbot latency`: run it on each candidate server (2-3 regions), compare, pick the fastest.
//
//	per endpoint:  DNS -> IPs · TCP connect x5 (= network round trip to the nearest edge)
//	               first call (TCP + TLS + answer) · N warm calls on one kept-alive connection (what the bot pays)
//
// The warm call is the number that matters: a CDN edge can be close while the node behind it is far.
// The sequencer gets our validity txs (W5.1b); the RPC feeds every block (detect: >99 % of the delay).

import (
	"bytes"
	"context"
	"crypto/tls"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dumidu/mev-sim/internal/chainconf"
)

type latTarget struct {
	name, url string
	secret    bool // the URL holds a key: print the host only
}

type latResult struct {
	t           latTarget
	host        string
	ips         []string
	tcp, warm   []time.Duration
	first, tlsT time.Duration
	status      string
	err         error
}

func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "?"
	}
	return u.Host
}

func measure(ctx context.Context, t latTarget, n int) latResult {
	return measureWith(ctx, t, n, &tls.Config{MinVersion: tls.VersionTLS12})
}

func measureWith(ctx context.Context, t latTarget, n int, tc *tls.Config) latResult {
	r := latResult{t: t, host: hostOf(t.url)}
	h := r.host
	if !strings.Contains(h, ":") {
		h += ":443"
	}
	if ips, err := net.DefaultResolver.LookupHost(ctx, strings.Split(r.host, ":")[0]); err == nil {
		r.ips = ips
	}
	for i := 0; i < 5; i++ {
		t0 := time.Now()
		c, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", h)
		if err != nil {
			r.tcp = nil // no direct route (proxy / firewall): still time the calls below
			break
		}
		r.tcp = append(r.tcp, time.Since(t0))
		c.Close()
	}
	tr := &http.Transport{Proxy: http.ProxyFromEnvironment, TLSClientConfig: tc, MaxIdleConnsPerHost: 1}
	cl := &http.Client{Transport: tr, Timeout: 10 * time.Second}
	defer tr.CloseIdleConnections()
	body := []byte(`{"jsonrpc":"2.0","id":1,"method":"eth_chainId","params":[]}`)
	call := func(trace bool) (time.Duration, error) {
		req, _ := http.NewRequestWithContext(ctx, "POST", t.url, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		var tlsStart time.Time
		if trace {
			req = req.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
				TLSHandshakeStart: func() { tlsStart = time.Now() },
				TLSHandshakeDone:  func(tls.ConnectionState, error) { r.tlsT = time.Since(tlsStart) },
			}))
		}
		t0 := time.Now()
		resp, err := cl.Do(req)
		if err != nil {
			return 0, err
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		took := time.Since(t0)
		// any HTTP answer is a valid round trip (the sequencer may refuse reads); remember what it said
		r.status = fmt.Sprintf("http %d %s", resp.StatusCode, strings.TrimSpace(string(b)))
		if len(r.status) > 70 {
			r.status = r.status[:70] + "…"
		}
		return took, nil
	}
	var err error
	if r.first, err = call(true); err != nil {
		r.err = fmt.Errorf("first call: %w", err)
		return r
	}
	for i := 0; i < n; i++ {
		d, err := call(false)
		if err != nil {
			r.err = fmt.Errorf("warm call %d: %w", i+1, err)
			return r
		}
		r.warm = append(r.warm, d)
	}
	return r
}

// redactURL: net/http errors quote the full URL; a URL with a key must never be printed.
func redactURL(s string, t latTarget) string {
	if t.secret {
		s = strings.ReplaceAll(s, t.url, "https://"+hostOf(t.url)+"/***")
	}
	return s
}

func cmdLatency(args []string) int {
	fs := flag.NewFlagSet("latency", flag.ExitOnError)
	path := fs.String("config", "config/base.json", "chain config (Alchemy network + key env)")
	label := fs.String("label", "", "name of this machine / region, e.g. aws-us-east-1 (required: it is how runs are compared)")
	n := fs.Int("n", 30, "warm calls per endpoint")
	seq := fs.String("sequencer", "https://mainnet-sequencer.base.org", "Base sequencer (validity txs go here)")
	public := fs.String("public", "https://mainnet.base.org", "public Base RPC")
	rpc2Env := fs.String("rpc2-env", "RPC2_URL", "env variable with the 2nd RPC (measured if set)")
	outDir := fs.String("out-dir", "results/33-latency", "report folder")
	fs.Parse(args)
	if *label == "" {
		fmt.Fprintln(os.Stderr, "error: --label is required (e.g. --label hetzner-ash or --label home-colombo)")
		return 2
	}
	cfg, err := chainconf.Load(*path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	targets := []latTarget{{name: "sequencer", url: *seq}}
	if u, err := cfg.RPCURL(); err == nil {
		targets = append(targets, latTarget{name: "alchemy", url: u, secret: true})
	}
	if u := os.Getenv(*rpc2Env); u != "" {
		targets = append(targets, latTarget{name: "rpc2", url: u, secret: true})
	}
	targets = append(targets, latTarget{name: "public", url: *public})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	stamp := time.Now().UTC().Format("20060102-1504")
	var b strings.Builder
	w := io.MultiWriter(os.Stdout, &b)
	fmt.Fprintf(w, "latency  %s  %s UTC  (%d warm calls each; OBSERVED from this machine)\n\n", *label, stamp, *n)
	fmt.Fprintf(w, "%-10s %-34s %9s %9s %9s %9s %9s  %s\n", "endpoint", "host", "tcp p50", "tls", "warm p50", "warm p95", "warm max", "answer")
	var rows []string
	res := map[string]latResult{}
	for _, t := range targets {
		r := measure(ctx, t, *n)
		res[t.name] = r
		if r.err != nil {
			fmt.Fprintf(w, "%-10s %-34s FAIL %v\n", t.name, r.host, redactURL(cfg.Redact(r.err.Error()), t))
			rows = append(rows, fmt.Sprintf("%s,%s,%s,%s,,,,,FAIL", stamp, *label, t.name, r.host))
			continue
		}
		tp, tcpS := time.Duration(0), "-"
		if len(r.tcp) > 0 {
			tp, _, _ = pct(r.tcp)
			tcpS = ms(tp)
		}
		p50, p95, mx := pct(r.warm)
		fmt.Fprintf(w, "%-10s %-34s %9s %9s %9s %9s %9s  %s\n", t.name, r.host, tcpS, ms(r.tlsT), ms(p50), ms(p95), ms(mx), r.status)
		rows = append(rows, fmt.Sprintf("%s,%s,%s,%s,%d,%d,%d,%d,%d,ok", stamp, *label, t.name, r.host,
			tp.Microseconds(), r.tlsT.Microseconds(), p50.Microseconds(), p95.Microseconds(), mx.Microseconds()))
	}
	fmt.Fprintln(w)
	for _, name := range []string{"sequencer", "alchemy", "rpc2", "public"} {
		if r, ok := res[name]; ok && len(r.ips) > 0 {
			fmt.Fprintf(w, "ips  %-10s %s\n", name, strings.Join(r.ips, " "))
		}
	}
	// score = what one block costs us: RPC (detect reads every block) + the sequencer (our tx)
	score := time.Duration(0)
	parts := []string{}
	for _, name := range []string{"alchemy", "sequencer"} {
		if r, ok := res[name]; ok && r.err == nil {
			p50, _, _ := pct(r.warm)
			score += p50
			parts = append(parts, name)
		}
	}
	fmt.Fprintf(w, "\nscore    %s = warm p50 of %s (lower = better; compare the same score across regions)\n", ms(score), strings.Join(parts, " + "))
	fmt.Fprintln(w, "note     behind a proxy / VPN these numbers are the proxy's, not this machine's")

	if err := os.MkdirAll(*outDir, 0o755); err == nil {
		rep := filepath.Join(*outDir, fmt.Sprintf("latency_%s_%s.txt", *label, stamp))
		_ = os.WriteFile(rep, []byte(b.String()), 0o644)
		csv := filepath.Join(*outDir, "latency.csv")
		_, statErr := os.Stat(csv)
		f, err := os.OpenFile(csv, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err == nil {
			if os.IsNotExist(statErr) {
				fmt.Fprintln(f, "utc,label,endpoint,host,tcp_us,tls_us,warm_p50_us,warm_p95_us,warm_max_us,status")
			}
			for _, r := range rows {
				fmt.Fprintln(f, r)
			}
			f.Close()
		}
		fmt.Printf("\nsaved    %s (+ a row per endpoint in %s)\n", rep, csv)
	}
	return 0
}
