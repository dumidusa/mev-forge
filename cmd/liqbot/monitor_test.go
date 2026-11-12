package main

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/monitor"
)

func TestMonRulesAndMetrics(t *testing.T) {
	var lines []string
	m := newMon("", func(s string) { lines = append(lines, s) })
	hot := eth.NewClient("http://unused")
	m.rpcStats("hot", hot)
	m.gasETH.Set(0.001)
	wd := &monitor.Watchdog{N: m.n, Rules: m.rules(hot, nil, 0.005)}

	wd.Tick()
	if len(lines) != 1 || !strings.Contains(lines[0], "LOW_GAS bot wallet 0.00100 ETH") {
		t.Fatalf("no block yet = no NO_BLOCK; low gas fires: %v", lines)
	}
	m.lastAt.Store(time.Now().Add(-time.Minute).UnixNano())
	hot.Stats.Requests.Add(100)
	hot.Stats.Throttled.Add(30)
	wd.Tick()
	// 30 % throttled no longer alerts (2026-11-10: flapping noise); only > 90 % for 3 checks in a row does
	if len(lines) != 2 || !strings.Contains(strings.Join(lines, "|"), "NO_BLOCK no new block applied for 1m0s") ||
		strings.Contains(strings.Join(lines, "|"), "RPC_ERRORS") {
		t.Fatalf("%v", lines)
	}
	for i := 0; i < 3; i++ {
		hot.Stats.Requests.Add(100)
		hot.Stats.Throttled.Add(95)
		wd.Tick()
	}
	if !strings.Contains(strings.Join(lines, "|"), "RPC_ERRORS 95% of 100") {
		t.Fatalf("3 checks > 90 %% must alert: %v", lines)
	}
	m.applied(123, 4.5)
	wd.Tick()
	if !strings.Contains(lines[len(lines)-2], "NO_BLOCK RESOLVED") && !strings.Contains(lines[len(lines)-1], "NO_BLOCK RESOLVED") {
		t.Fatalf("a new block resolves NO_BLOCK: %v", lines)
	}

	m.liq("morpho", ClsMissed, true, "morpho cbBTC/USDC 0xab… block 9", 5_000)
	m.liq("morpho", ClsSeen, true, "x", 5_000)
	if !strings.Contains(lines[len(lines)-1], "MISSED morpho cbBTC/USDC") {
		t.Fatalf("a missed liquidation is an alert: %v", lines)
	}
	// 2026-11-12 (Dumidu): Discord only for misses that could have paid us; $17 / $36 repaid were noise
	n := len(lines)
	m.missMinUSD = 500
	m.liq("morpho", ClsMissed, true, "morpho cbETH/USDC tiny", 17.26)
	if len(lines) != n {
		t.Fatalf("a $17 miss must not alert: %v", lines[n:])
	}
	m.liq("morpho", ClsMissed, true, "morpho cbETH/USDC unknown size", -1) // no price: alert (never hide)
	if len(lines) != n+1 {
		t.Fatal("a miss of unknown size must still alert")
	}
	m.decision("M1", "dry-run")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m.serve(ctx, "127.0.0.1:0", t.Logf) // port 0: the test only checks it does not fail
	var sb strings.Builder
	m.reg.WriteText(&sb)
	txt := sb.String()
	for _, want := range []string{"liqbot_head_block 123", "liqbot_scan_ms 4.5", `liqbot_rpc_throttled_total{client="hot"} 315`,
		`liqbot_liquidations_total{protocol="morpho",class="` + ClsMissed + `"} 3`, `liqbot_decisions_total{module="M1",action="dry-run"} 1`,
		"liqbot_bot_gas_eth 0.001"} {
		if !strings.Contains(txt, want) {
			t.Errorf("metrics miss %q:\n%s", want, txt)
		}
	}
}

func TestMonServe(t *testing.T) {
	m := newMon("", func(string) {})
	m.applied(7, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m.serve(ctx, "127.0.0.1:19108", t.Logf)
	var body string
	for i := 0; i < 50; i++ {
		resp, err := http.Get("http://127.0.0.1:19108/metrics")
		if err == nil {
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			body = string(b)
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(body, "liqbot_head_block 7") {
		t.Fatalf("/metrics: %q", body)
	}
}
