package main

// Daily Discord report (Dumidu 2026-11-12): once a day at 23:55 UTC (before the Runner's UTC day roll resets its
// day counters) one message: liquidations on the chain by class, what M1 did, NET / gas of the day and in total,
// and the wallet balances. Read-only: it never sends a transaction.

import (
	"context"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/strategy"
)

// wallet is one address the report shows (label: BOT, LANE1, OWNER).
type wallet struct{ label, addr string }

type walletBal struct {
	label     string
	eth, usdc float64 // -1 = could not read
}

// liqCount: real liquidations by class since the last report (all bots).
type liqCount struct {
	mu sync.Mutex
	n  map[string]int
}

func (l *liqCount) add(class string) {
	l.mu.Lock()
	if l.n == nil {
		l.n = map[string]int{}
	}
	l.n[class]++
	l.mu.Unlock()
}

// snapshot: a copy, without resetting (dashboard).
func (l *liqCount) snapshot() map[string]int {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make(map[string]int, len(l.n))
	for k, v := range l.n {
		out[k] = v
	}
	return out
}

func (l *liqCount) take() map[string]int {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.n
	l.n = map[string]int{}
	return out
}

func dayUSD(cents int64) string {
	s := ""
	if cents < 0 {
		s, cents = "-", -cents
	}
	return fmt.Sprintf("%s$%d.%02d", s, cents/100, cents%100)
}

// dailyReport formats the message (pure: tested with hand-made numbers).
func dailyReport(day string, liqs, races map[string]int, st strategy.Stats, bals []walletBal) string {
	var b strings.Builder
	fmt.Fprintf(&b, "📊 DAILY %s (UTC)\n", day)
	total, keys := 0, make([]string, 0, len(liqs))
	for k, v := range liqs {
		total += v
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s %d", k, liqs[k]))
	}
	fmt.Fprintf(&b, "chain: %d liquidations by all bots (%s)\n", total, strings.Join(parts, " · "))
	if len(races) > 0 { // our plan vs each real Morpho race: in time = we were in it (won or outbid)
		in := races["in-time"] + races["in-time-waiting"]
		fmt.Fprintf(&b, "races: in time %d (waiting %d, on a lane at the race %d) · late %d · dropped %d · no plan %d\n",
			in, races["in-time-waiting"], races["waiting-on-lane"], races["late"], races["dropped"], races["no-plan"])
	}
	fmt.Fprintf(&b, "M1 since start: detected %d · simulated %d · sent %d · landed %d · reverted %d · lost %d\n",
		st.Detected, st.Simulated, st.Sent, st.Landed, st.Reverted, st.Lost)
	fmt.Fprintf(&b, "NET today %s · gas today %s · NET since start %s", dayUSD(st.NetDayCents), dayUSD(st.GasDayCents), dayUSD(st.NetAllCents))
	if st.Killed {
		fmt.Fprintf(&b, " · ⚠ KILLED: %s", st.KillReason)
	}
	b.WriteString("\nwallets:")
	for _, w := range bals {
		e := "?"
		if w.eth >= 0 {
			e = fmt.Sprintf("%.5f ETH", w.eth)
		}
		fmt.Fprintf(&b, " %s %s", w.label, e)
		if w.usdc > 0 {
			fmt.Fprintf(&b, " + %.2f USDC", w.usdc)
		}
		b.WriteString(" ·")
	}
	return strings.TrimSuffix(b.String(), " ·")
}

// nextReport: the next 23:55 UTC after now.
func nextReport(now time.Time) time.Time {
	t := time.Date(now.Year(), now.Month(), now.Day(), 23, 55, 0, 0, time.UTC)
	if !t.After(now) {
		t = t.Add(24 * time.Hour)
	}
	return t
}

func readBalances(ctx context.Context, rpc *eth.Client, ws []wallet, usdcAddr string) []walletBal {
	out := make([]walletBal, 0, len(ws))
	for _, w := range ws {
		wb := walletBal{label: w.label, eth: -1}
		c, cancel := context.WithTimeout(ctx, 30*time.Second)
		for try := 0; try < 3 && wb.eth < 0; try++ { // 2026-11-13: a busy free RPC at 23:55 left "BOT ?" in the report
			if try > 0 {
				time.Sleep(2 * time.Second)
			}
			var h string
			if rpc.Call(c, "eth_getBalance", []any{w.addr, "latest"}, &h) == nil {
				if v, ok := new(big.Int).SetString(strings.TrimPrefix(h, "0x"), 16); ok {
					wb.eth = weiETH(v)
				}
			}
		}
		if usdcAddr != "" {
			data := "0x70a08231" + strings.Repeat("0", 24) + strings.TrimPrefix(strings.ToLower(w.addr), "0x") // balanceOf(address), keccak 70a08231
			var r string
			if rpc.Call(c, "eth_call", []any{map[string]string{"to": usdcAddr, "data": data}, "latest"}, &r) == nil {
				if v, ok := new(big.Int).SetString(strings.TrimPrefix(r, "0x"), 16); ok {
					f, _ := new(big.Float).Quo(new(big.Float).SetInt(v), big.NewFloat(1e6)).Float64()
					wb.usdc = f
				}
			}
		}
		cancel()
		out = append(out, wb)
	}
	return out
}

// daily posts the report every day at 23:55 UTC until ctx ends.
func (m *mon) daily(ctx context.Context, rpc *eth.Client, ws []wallet, usdcAddr string, stats func() strategy.Stats) {
	if m == nil {
		return
	}
	for {
		t := time.NewTimer(time.Until(nextReport(time.Now().UTC())))
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		day := time.Now().UTC().Format("2006-01-02")
		msg := dailyReport(day, m.liqs.take(), m.races.take(), stats(), readBalances(ctx, rpc, ws, usdcAddr))
		m.print(msg)
		m.hook.Alert("DAILY", msg)
	}
}
