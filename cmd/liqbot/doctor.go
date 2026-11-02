package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/dumidu/mev-sim/internal/chainconf"
	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/hypersync"
	"github.com/dumidu/mev-sim/internal/protocols/aave"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
)

// doctor prints one line per check: PASS / WARN / FAIL, the value, and its
// label (OBSERVED = read now from chain or network, EXACT, ASSUMED = config).
type doctor struct {
	cfg   *chainconf.Config
	fails int
	warns int
}

func (d *doctor) line(status, name, value string) {
	switch status {
	case "FAIL":
		d.fails++
	case "WARN":
		d.warns++
	}
	fmt.Printf("%-4s  %-34s %s\n", status, name, d.cfg.Redact(value))
}

func (d *doctor) section(title string) { fmt.Printf("\n== %s\n", title) }

func cmdDoctor(args []string) int {
	fs := flag.NewFlagSet("doctor", flag.ExitOnError)
	path := fs.String("config", "config/base.json", "chain config")
	window := fs.Uint64("window", 43200, "blocks of history to scan for event topics (43200 x 2 s = 1 day)")
	watch := fs.Duration("watch", 20*time.Second, "how long to watch new blocks arrive (0 = skip)")
	fs.Parse(args)

	cfg, err := chainconf.Load(*path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	d := &doctor{cfg: cfg}
	ctx, stop := context.WithTimeout(context.Background(), 10*time.Minute)
	defer stop()

	d.section("machine")
	d.line("PASS", "go runtime", runtime.Version()+" "+runtime.GOOS+"/"+runtime.GOARCH)
	if p, err := exec.LookPath("forge"); err == nil {
		d.line("PASS", "foundry (forge)", p)
	} else {
		d.line("WARN", "foundry (forge)", "not on PATH (needed in Week 4: curl -L https://foundry.paradigm.xyz | bash)")
	}

	d.section("keys (values are never printed)")
	keyOK := envCheck(d, cfg.RPC.KeyEnv)
	tokOK := envCheck(d, cfg.HyperSync.TokenEnv)

	var rpc *eth.Client
	var head uint64
	if keyOK {
		url, _ := cfg.RPCURL()
		rpc = eth.NewClient(url)
		rpc.MaxRetries = 1
		head = d.checkRPC(ctx, rpc)
	}
	if rpc != nil && head > 0 {
		d.checkContracts(ctx, rpc)
	}
	if tokOK {
		d.checkHyperSync(ctx, head, *window)
	}
	if rpc != nil && head > 0 && *watch > 0 {
		d.watchBlocks(ctx, rpc, *watch)
	}

	fmt.Printf("\nresult: %d FAIL, %d WARN\n", d.fails, d.warns)
	if d.fails > 0 {
		return 1
	}
	return 0
}

func envCheck(d *doctor, name string) bool {
	v := os.Getenv(name)
	if v == "" {
		d.line("FAIL", name, "not set (export it in your shell profile; never put it in the repo)")
		return false
	}
	d.line("PASS", name, "set")
	return true
}

func timed(ctx context.Context, f func(context.Context) error) (time.Duration, error) {
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	t0 := time.Now()
	err := f(c)
	return time.Since(t0), err
}

func (d *doctor) checkRPC(ctx context.Context, rpc *eth.Client) uint64 {
	d.section("RPC (Alchemy " + d.cfg.RPC.AlchemyNetwork + ")")
	var id uint64
	took, err := timed(ctx, func(c context.Context) (e error) { id, e = rpc.ChainID(c); return })
	if err != nil {
		d.line("FAIL", "eth_chainId", err.Error())
		return 0
	}
	if id != d.cfg.ChainID {
		d.line("FAIL", "eth_chainId", fmt.Sprintf("%d, config says %d", id, d.cfg.ChainID))
		return 0
	}
	d.line("PASS", "eth_chainId", fmt.Sprintf("%d (first call incl. TLS setup %s, OBSERVED)", id, ms(took)))

	// Latency over the warm keep-alive connection: this is what the bot pays per call.
	var lat []time.Duration
	var head uint64
	for i := 0; i < 20; i++ {
		took, err := timed(ctx, func(c context.Context) (e error) { head, e = rpc.BlockNumber(c); return })
		if err != nil {
			d.line("FAIL", "eth_blockNumber", err.Error())
			return 0
		}
		lat = append(lat, took)
	}
	p50, p95, max := pct(lat)
	status := "PASS"
	if p95 > 300*time.Millisecond {
		status = "WARN" // slow from this location; a server near the RPC will be faster
	}
	d.line(status, "RPC latency, 20 warm calls", fmt.Sprintf("p50 %s  p95 %s  max %s (OBSERVED from this machine)", ms(p50), ms(p95), ms(max)))

	ts, err := blockTime(ctx, rpc, head)
	if err != nil {
		d.line("FAIL", "latest block header", err.Error())
		return 0
	}
	lag := time.Since(time.Unix(int64(ts), 0))
	status = "PASS"
	if lag > time.Duration(d.cfg.MaxHeadLagS)*time.Second {
		status = "FAIL" // stale node or sequencer down: the bot must pause in this state
	}
	d.line(status, "head block", fmt.Sprintf("%d, %.1f s behind wall clock (OBSERVED; limit %d s)", head, lag.Seconds(), d.cfg.MaxHeadLagS))
	return head
}

func blockTime(ctx context.Context, rpc *eth.Client, n uint64) (uint64, error) {
	var hdr struct {
		Timestamp string `json:"timestamp"`
	}
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := rpc.Call(c, "eth_getBlockByNumber", []any{eth.Qty(n), false}, &hdr); err != nil {
		return 0, err
	}
	return strconv.ParseUint(strings.TrimPrefix(hdr.Timestamp, "0x"), 16, 64)
}

func (d *doctor) checkContracts(ctx context.Context, rpc *eth.Client) {
	d.section("contracts (config/" + d.cfg.Chain + ".json)")
	for _, name := range d.cfg.Names() {
		var code string
		_, err := timed(ctx, func(c context.Context) error {
			return rpc.Call(c, "eth_getCode", []any{d.cfg.Contracts[name].Address, "latest"}, &code)
		})
		switch {
		case err != nil:
			d.line("FAIL", name, err.Error())
		case len(code) <= 2:
			d.line("FAIL", name, "no code at "+d.cfg.Contracts[name].Address)
		default:
			d.line("PASS", name, fmt.Sprintf("%s has %d bytes of code (OBSERVED)", d.cfg.Contracts[name].Address, (len(code)-2)/2))
		}
	}
	// The provider is Aave's own registry: it must point at our pool and oracle.
	provider := d.cfg.Contracts["aave_v3_pool_addresses_provider"].Address
	aaveChecks := []struct {
		fn, want string
		sel      []byte
	}{
		{"getPool()", "aave_v3_pool", aave.SelectorGetPool},
		{"getPriceOracle()", "aave_v3_oracle", aave.SelectorGetPriceOracle},
	}
	if !d.cfg.HasAave() { // chain #2 can be Morpho only (config/hyperevm.json)
		d.line("SKIP", "aave", "no Aave V3 addresses in the config (Morpho only)")
		aaveChecks = nil
	}
	for _, c := range aaveChecks {
		var out []byte
		_, err := timed(ctx, func(cx context.Context) (e error) {
			var res string
			e = rpc.Call(cx, "eth_call", []any{map[string]string{"to": provider, "data": eth.Hex(c.sel)}, "latest"}, &res)
			out, _ = eth.ParseBytes(res)
			return
		})
		name := "provider." + c.fn
		if err != nil || len(out) != 32 {
			d.line("FAIL", name, fmt.Sprintf("bad answer (%v)", err))
			continue
		}
		got := eth.Hex(out[12:])
		if got != d.cfg.Addr(c.want) {
			d.line("FAIL", name, fmt.Sprintf("chain says %s, config %s = %s", got, c.want, d.cfg.Addr(c.want)))
		} else {
			d.line("PASS", name, "= config "+c.want+" (OBSERVED)")
		}
	}
}

func (d *doctor) checkHyperSync(ctx context.Context, rpcHead, window uint64) {
	d.section("HyperSync (Envio)")
	token := os.Getenv(d.cfg.HyperSync.TokenEnv)
	height, took, err := hsHeight(ctx, d.cfg.HyperSync.URL, token)
	if err != nil {
		d.line("FAIL", "height", err.Error())
		return
	}
	behind := ""
	if rpcHead > 0 && rpcHead >= height {
		behind = fmt.Sprintf(", %d blocks behind RPC head", rpcHead-height)
	}
	d.line("PASS", "height", fmt.Sprintf("%d (%s%s, OBSERVED)", height, ms(took), behind))

	if height < window {
		window = height
	}
	from, to := height-window, height
	hs := hypersync.New(d.cfg.HyperSync.URL, token)
	// Free-tier tokens are rate-limited (http 429): keep the default retries
	// with growing waits, and show each retry so a slow run is not silent.
	hs.Logf = func(format string, a ...any) { fmt.Fprintln(os.Stderr, d.cfg.Redact(fmt.Sprintf(format, a...))) }
	d.section(fmt.Sprintf("event topics, blocks %d..%d (%d blocks)", from, to, window))
	d.topics(ctx, hs, "morpho", d.cfg.Addr("morpho_blue"), morpho.Events, from, to)
	if d.cfg.HasAave() {
		d.topics(ctx, hs, "aave", d.cfg.Addr("aave_v3_pool"), aave.Events, from, to)
	}
}

// topics counts logs per topic0 from one contract. A topic we compute that
// shows up in real logs is proven right (OBSERVED). A topic0 the contract
// emits that we do not track is listed so we can decide if we need it.
func (d *doctor) topics(ctx context.Context, hs *hypersync.Client, proto, addr string, events map[string]string, from, to uint64) {
	logs, err := hs.GetLogs(ctx, eth.LogFilter{FromBlock: from, ToBlock: to, Addresses: []string{addr}})
	if err != nil {
		d.line("FAIL", proto+" logs", err.Error())
		return
	}
	count := map[string]int{}
	for _, l := range logs {
		if len(l.Topics) > 0 {
			count[strings.ToLower(l.Topics[0])]++
		}
	}
	names := make([]string, 0, len(events))
	for n := range events {
		names = append(names, n)
	}
	sort.Strings(names)
	known := map[string]bool{}
	for _, n := range names {
		t := events[n]
		known[t] = true
		if c := count[t]; c > 0 {
			d.line("PASS", proto+"."+n, fmt.Sprintf("%d logs (OBSERVED)", c))
		} else {
			// Rare events (Liquidate in a calm day, CreateMarket) can be 0: try --window 500000.
			d.line("WARN", proto+"."+n, "0 logs in window: not proven yet")
		}
	}
	var other []string
	for t, c := range count {
		if !known[t] {
			other = append(other, fmt.Sprintf("%s x%d", t, c))
		}
	}
	sort.Strings(other)
	for _, o := range other {
		d.line("INFO", proto+" untracked topic0", o)
	}
}

func hsHeight(ctx context.Context, queryURL, token string) (uint64, time.Duration, error) {
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(c, "GET", strings.TrimSuffix(queryURL, "/query")+"/height", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	t0 := time.Now()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, 0, err
	}
	defer resp.Body.Close()
	took := time.Since(t0)
	if resp.StatusCode != 200 {
		return 0, took, fmt.Errorf("http %d", resp.StatusCode)
	}
	var out struct {
		Height uint64 `json:"height"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return 0, took, err
	}
	return out.Height, took, nil
}

// watchBlocks polls for new heads and records when each one is first seen.
// Polling is a Phase 0 stand-in; Week 1 replaces it with a websocket newHeads
// subscription and compares the two.
func (d *doctor) watchBlocks(ctx context.Context, rpc *eth.Client, dur time.Duration) {
	d.section(fmt.Sprintf("new blocks, polling every 100 ms for %s", dur))
	var last uint64
	var gaps, delays []time.Duration
	var lastSeen time.Time
	skipped := 0
	end := time.Now().Add(dur)
	for time.Now().Before(end) {
		var n uint64
		_, err := timed(ctx, func(c context.Context) (e error) { n, e = rpc.BlockNumber(c); return })
		seen := time.Now()
		if err == nil && n > last {
			if last > 0 {
				skipped += int(n - last - 1)
				gaps = append(gaps, seen.Sub(lastSeen))
				if ts, err := blockTime(ctx, rpc, n); err == nil {
					delays = append(delays, seen.Sub(time.Unix(int64(ts), 0)))
				}
			}
			last, lastSeen = n, seen
		}
		time.Sleep(100 * time.Millisecond)
	}
	if len(gaps) == 0 {
		d.line("WARN", "new blocks", "none seen")
		return
	}
	p50, p95, max := pct(gaps)
	d.line("PASS", "time between new heads", fmt.Sprintf("p50 %s  p95 %s  max %s, %d blocks, %d skipped (OBSERVED; config %d ms)",
		ms(p50), ms(p95), ms(max), len(gaps), skipped, d.cfg.BlockTimeMs))
	if len(delays) > 0 {
		p50, p95, max = pct(delays)
		d.line("PASS", "seen after block timestamp", fmt.Sprintf("p50 %s  p95 %s  max %s (ESTIMATED: timestamps have 1 s resolution)", ms(p50), ms(p95), ms(max)))
	}
}

func pct(v []time.Duration) (p50, p95, max time.Duration) {
	s := append([]time.Duration(nil), v...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	at := func(q float64) time.Duration { return s[int(q*float64(len(s)-1)+0.5)] }
	return at(0.50), at(0.95), s[len(s)-1]
}

func ms(t time.Duration) string { return fmt.Sprintf("%.0f ms", float64(t.Microseconds())/1000) }
