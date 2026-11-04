package main

// RPC usage (2026-11-04): Alchemy's free 30M compute units per month ran out in 3.5 days of W5.7 (OBSERVED,
// dashboard). This turns the eth.Client per-method counters into "which calls burn the budget", per day.

import (
	"context"
	"fmt"
	"io"
	"sort"
	"time"

	"github.com/dumidu/mev-sim/internal/eth"
)

// alchemyCU: compute units per call (ASSUMED: Alchemy's compute-unit table as last read; other providers count
// differently, so read the CALL counts first and the CU column as Alchemy's view). Unknown methods: 26.
var alchemyCU = map[string]int64{
	"eth_call": 26, "eth_getLogs": 75, "eth_getBlockByNumber": 16, "eth_getBlockByHash": 16,
	"eth_blockNumber": 10, "eth_getStorageAt": 17, "eth_getBalance": 19, "eth_getCode": 26,
	"eth_getTransactionReceipt": 15, "eth_getBlockReceipts": 500, "eth_chainId": 0,
	"eth_getTransactionCount": 26, "eth_sendRawTransaction": 250, "eth_estimateGas": 87,
	"eth_gasPrice": 19, "eth_maxPriorityFeePerGas": 10, "eth_feeHistory": 10, "eth_getTransactionByHash": 17,
}

const freeCUPerDay = 30_000_000 / 30 // Alchemy free tier: 30M CU per month (OBSERVED on the dashboard)

func cuOf(method string) int64 {
	if v, ok := alchemyCU[method]; ok {
		return v
	}
	return 26
}

type methodUse struct {
	Method string
	Calls  int64
	CU     int64
}

// usageSince: calls per method since the baseline (taken when following started), summed over clients.
func usageSince(base map[string]int64, clients ...*eth.Client) []methodUse {
	sum := map[string]int64{}
	for _, c := range clients {
		if c == nil {
			continue
		}
		for m, n := range c.Stats.Methods() {
			sum[m] += n
		}
	}
	out := make([]methodUse, 0, len(sum))
	for m, n := range sum {
		if d := n - base[m]; d > 0 {
			out = append(out, methodUse{m, d, d * cuOf(m)})
		}
	}
	return sortUse(out)
}

// sortUse: biggest CU first (ties by name, so the report is stable)
func sortUse(out []methodUse) []methodUse {
	sort.Slice(out, func(i, j int) bool {
		if out[i].CU != out[j].CU {
			return out[i].CU > out[j].CU
		}
		return out[i].Method < out[j].Method
	})
	return out
}

// methodsNow: the current per-method totals of the clients (the baseline for usageSince).
func methodsNow(clients ...*eth.Client) map[string]int64 {
	out := map[string]int64{}
	for _, c := range clients {
		if c == nil {
			continue
		}
		for m, n := range c.Stats.Methods() {
			out[m] += n
		}
	}
	return out
}

// printUsage writes the report lines: top methods, calls/min, CU/day (ESTIMATED from this run's pace).
func printUsage(w io.Writer, use []methodUse, live time.Duration) {
	if len(use) == 0 || live <= 0 {
		return
	}
	perDay := float64(24*time.Hour) / float64(live)
	var cu, calls int64
	for _, u := range use {
		cu += u.CU
		calls += u.Calls
	}
	day := float64(cu) * perDay
	fmt.Fprintf(w, "%-34s %d HTTP calls in %s live = %.0f/min · ≈ %.1fM Alchemy CU/day (ESTIMATED pace, ASSUMED CU table) = %.1fx the free tier (%.1fM/day)\n",
		"rpc usage (who burns the budget)", calls, live.Round(time.Second), float64(calls)/live.Minutes(), day/1e6, day/freeCUPerDay, float64(freeCUPerDay)/1e6)
	for i, u := range use {
		if i == 8 {
			break
		}
		fmt.Fprintf(w, "%-34s %-26s %9d calls (%4.1f/min) · %5.1f%% of CU · ≈ %.2fM CU/day\n", "", u.Method, u.Calls,
			float64(u.Calls)/live.Minutes(), 100*float64(u.CU)/float64(max(cu, 1)), float64(u.CU)*perDay/1e6)
	}
	fmt.Fprintf(w, "%-34s websocket subscriptions (newHeads, logs) are not counted here\n", "")
}

// checkChainIDs: every non-empty endpoint that answers must answer eth_chainId = want (a wrong chain = error).
// An endpoint that does not answer (out of credits, 429, down) is only a warning: the fallback order carries
// the bot, as before this check existed. Names are printed, URLs never are.
func checkChainIDs(ctx context.Context, want uint64, urls map[string]string) (warn []string, err error) {
	names := make([]string, 0, len(urls))
	for n := range urls {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		u := urls[n]
		if u == "" {
			continue
		}
		id, cerr := chainIDOf(ctx, u)
		if cerr != nil {
			warn = append(warn, fmt.Sprintf("%s: eth_chainId failed (%v): not checked, calls fall back", n, cerr))
			continue
		}
		if id != want {
			return warn, fmt.Errorf("%s serves chain %d, this config is chain %d: wrong URL in the env", n, id, want)
		}
	}
	return warn, nil
}

var chainIDOf = func(ctx context.Context, url string) (uint64, error) {
	c := eth.NewClient(url)
	c.MaxRetries, c.MaxThrottleRetries = 2, 3
	c.BaseThrottleWait, c.MaxThrottleWait = 200*time.Millisecond, 2*time.Second
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return c.ChainID(cctx)
}
