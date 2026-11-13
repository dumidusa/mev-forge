package main

// W5.5 inside detect: metrics page, watchdog rules and alerts (terminal + optional webhook).
//
//	-metrics-addr 127.0.0.1:9108   GET /metrics (Prometheus text format)        "" = off
//	-alert-webhook-env ALERT_WEBHOOK   Discord / Slack webhook URL from the env    unset = terminal only
//	-rpc2-env RPC2_URL                 2nd RPC (e.g. https://mainnet.base.org)     unset = Alchemy only
//	-bot-address 0x..  -min-gas-eth    LOW_GAS alert when the bot wallet runs low

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/modules/liquidation"
	"github.com/dumidu/mev-sim/internal/monitor"
)

type mon struct {
	reg     *monitor.Registry
	n       *monitor.Notifier // prints + webhook
	hook    *monitor.Notifier // webhook only (the caller already printed the line)
	block   monitor.Value
	scanMs  monitor.Value
	gasETH  monitor.Value
	alerts  monitor.Value
	lastAt  atomic.Int64 // unix nanos of the last applied block (0 = none yet)
	startAt atomic.Int64 // unix nanos when live following began (0 = still starting up: snapshot, discovery)
	print   func(string) // set before any goroutine alerts (detect: the run's log once it exists)
	noBlock time.Duration
	routes  func(*http.ServeMux) // extra pages on the metrics server (the dashboard); nil = none
	liqs    liqCount             // daily report: liquidations by class since the last one
	races   liqCount             // daily report: our verdict per real Morpho race (in-time / late / dropped / no-plan)
	raceAll liqCount             // the same since start (dashboard; never reset)
	// missMinUSD: a MISSED liquidation alerts only when its repaid amount is at least this (USD); smaller ones
	// could never have paid our gas + tip (2026-11-12: $17 / $36 misses were Discord noise). 0 = every miss.
	missMinUSD float64
}

func newMon(webhook string, print func(string)) *mon {
	reg := monitor.NewRegistry()
	m := &mon{reg: reg, noBlock: 30 * time.Second, print: print,
		block:  reg.Gauge("liqbot_head_block", "last block applied"),
		scanMs: reg.Gauge("liqbot_scan_ms", "last scan: seen -> decided (ms)"),
		gasETH: reg.Gauge("liqbot_bot_gas_eth", "bot wallet balance (ETH; -1 = not watched)"),
		alerts: reg.Counter("liqbot_alerts_total", "alerts raised")}
	m.gasETH.Set(-1)
	sent := reg.Counter("liqbot_webhook_posts_total", "alerts posted to the webhook")
	m.n = &monitor.Notifier{Webhook: webhook, Print: func(s string) { m.alerts.Inc(); m.print(s) }, Sent: &sent}
	m.hook = &monitor.Notifier{Webhook: webhook, Sent: &sent}
	reg.GaugeFunc("liqbot_head_age_seconds", "seconds since the last applied block", func() float64 {
		if t := m.lastAt.Load(); t > 0 {
			return time.Since(time.Unix(0, t)).Seconds()
		}
		return -1
	})
	return m
}

func (m *mon) rpcStats(name string, c *eth.Client) {
	if m == nil || c == nil {
		return
	}
	for _, x := range []struct {
		n string
		v *atomic.Int64
	}{{"requests", &c.Stats.Requests}, {"throttled", &c.Stats.Throttled}, {"retried", &c.Stats.Retried}, {"fallbacks", &c.Stats.Fallbacks}, {"hedged", &c.Stats.Hedged}, {"hedge_wins", &c.Stats.HedgeWins}} {
		v := x.v
		m.reg.GaugeFunc(fmt.Sprintf("liqbot_rpc_%s_total{client=%q}", x.n, name), "RPC calls (eth.Client stats)", func() float64 { return float64(v.Load()) })
	}
}

// following: live following began at `at`; from now on NO_BLOCK also fires when the FIRST block never comes.
func (m *mon) following(at time.Time) {
	if m != nil {
		m.startAt.Store(at.UnixNano())
	}
}

func (m *mon) applied(number uint64, scanMs float64) {
	if m == nil {
		return
	}
	m.block.Set(float64(number))
	m.lastAt.Store(time.Now().UnixNano())
	if scanMs >= 0 {
		m.scanMs.Set(scanMs)
	}
}

// liq counts a real liquidation by class; MISSED (we could have seen it and did not) is an alert when its
// repaid amount (USD; < 0 = unknown, always alerts) reaches missMinUSD.
func (m *mon) liq(protocol, class string, live bool, what string, repaidUSD float64) {
	if m == nil {
		return
	}
	m.reg.Counter(fmt.Sprintf("liqbot_liquidations_total{protocol=%q,class=%q}", protocol, class), "real liquidations by class (W2.6)").Inc()
	m.liqs.add(class)
	if class == ClsMissed && live && (repaidUSD < 0 || repaidUSD >= m.missMinUSD) {
		m.n.Alert("MISSED", what)
	}
}

// forward posts an alert the detector already printed (RULE, NEW MARKET, DRIFT ...).
func (m *mon) forward(kind, what string) {
	if m == nil {
		return
	}
	m.alerts.Inc()
	m.hook.Alert(kind, what)
}

// raceVerdict counts what M1 had for a real Morpho liquidation (daily report).
func (m *mon) raceVerdict(v string) {
	if m != nil {
		m.races.add(v)
		m.raceAll.add(v)
	}
}

func (m *mon) decision(module, action string) {
	if m == nil {
		return
	}
	m.reg.Counter(fmt.Sprintf("liqbot_decisions_total{module=%q,action=%q}", module, action), "module decisions (W5.0c)").Inc()
}

// serve starts the metrics page; a busy port is a warning, never a stop.
func (m *mon) serve(ctx context.Context, addr string, logf func(string, ...any)) {
	if addr == "" {
		return
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		logf("metrics: %v (continuing without /metrics)", err)
		return
	}
	mux := http.NewServeMux()
	mux.Handle("/metrics", m.reg.Handler())
	if m.routes != nil {
		m.routes(mux)
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { <-ctx.Done(); _ = srv.Close() }()
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logf("metrics: %v", err)
		}
	}()
}

// watchBalance polls the bot wallet every 5 min (cheap: one call).
func (m *mon) watchBalance(ctx context.Context, rpc *eth.Client, addr string, logf func(string, ...any)) {
	read := func() {
		var h string
		c, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := rpc.Call(c, "eth_getBalance", []any{addr, "latest"}, &h); err != nil {
			logf("gas balance: %v", err)
			return
		}
		if v, ok := new(big.Int).SetString(strings.TrimPrefix(h, "0x"), 16); ok {
			f, _ := new(big.Float).Quo(new(big.Float).SetInt(v), big.NewFloat(1e18)).Float64()
			m.gasETH.Set(f)
		}
	}
	read()
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			read()
		}
	}
}

// rules: the watchdog's checks (ASSUMED thresholds; tune after the W5.7 dry-run).
func (m *mon) rules(hot *eth.Client, mod *modRunner, minGasETH float64) []monitor.Rule {
	rs := []monitor.Rule{{Kind: "NO_BLOCK", Check: func() (bool, string) {
		t := m.lastAt.Load()
		if t == 0 {
			// no block yet: silent during start-up, but once following began the clock runs (rehearsal 2026-11-11:
			// "following live" and then 0 blocks for 5 min, no alert: a live bot blind from the start)
			if t = m.startAt.Load(); t == 0 {
				return false, ""
			}
			age := time.Since(time.Unix(0, t))
			return age > m.noBlock, fmt.Sprintf("no block applied since following started %s ago (RPC / range call / websocket?)", age.Round(time.Second))
		}
		age := time.Since(time.Unix(0, t))
		return age > m.noBlock, fmt.Sprintf("no new block applied for %s (RPC / websocket down?)", age.Round(time.Second))
	}}}
	if hot != nil {
		rate := monitor.NewRate(func() int64 { return hot.Stats.Throttled.Load() + hot.Stats.Retried.Load() }, hot.Stats.Requests.Load)
		var hy hysteresis
		rs = append(rs, monitor.Rule{Kind: "RPC_ERRORS", Check: func() (bool, string) {
			share, n := rate.Next()
			// 2026-11-10: dRPC free throttles 30-80 % of checks (the client retries, the bot keeps deciding): the
			// old 20 % edge flapped and filled Discord. Alert only when it STAYS bad: > 90 % for 3 checks in a row,
			// resolved after 3 checks < 50 %. The real stop signals are NO_BLOCK and M1_KILLED
			on := hy.next(n >= 20 && share > 0.9, n < 20 || share < 0.5)
			return on, fmt.Sprintf("%.0f%% of %d hot RPC calls throttled / retried, 3 checks in a row (the bot may be blind: check NO_BLOCK / DECIDE)", 100*share, n)
		}})
	}
	if mod != nil {
		rs = append(rs, monitor.Rule{Kind: "M1_KILLED", Check: func() (bool, string) {
			st := mod.r.Stats()[liquidation.Name]
			return st.Killed, "M1 kill switch: " + st.KillReason + " (manual reset only)"
		}})
	}
	if minGasETH > 0 {
		rs = append(rs, monitor.Rule{Kind: "LOW_GAS", Check: func() (bool, string) {
			g := m.gasETH.Get()
			return g >= 0 && g < minGasETH, fmt.Sprintf("bot wallet %.5f ETH < %.5f ETH", g, minGasETH)
		}})
	}
	return rs
}

// hysteresis: on after `need` bad checks in a row, off after `need` good ones (no flapping alerts).
type hysteresis struct {
	on        bool
	bad, good int
}

func (h *hysteresis) next(bad, good bool) bool {
	const need = 3
	switch {
	case bad:
		h.bad, h.good = h.bad+1, 0
	case good:
		h.good, h.bad = h.good+1, 0
	default: // in between: keep the state, reset both runs
		h.bad, h.good = 0, 0
	}
	if !h.on && h.bad >= need {
		h.on = true
	}
	if h.on && h.good >= need {
		h.on = false
	}
	return h.on
}
