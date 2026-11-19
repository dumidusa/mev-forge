package main

// Dashboard v2 (2026-11-15): the data the terminal page needs beyond lanes + blocks: every race with the
// winner's fee, the money ledger, the lane queue, limits and RPC health. Read-only; nothing here can send.

import (
	"strings"
	"sync"
	"time"

	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/pnl"
)

// raceView is one real liquidation race as the bot saw it.
type raceView struct {
	T        int64   `json:"t"` // unix ms (when the bot saw the liquidation)
	Block    uint64  `json:"block"`
	Tx       string  `json:"tx"`
	Pair     string  `json:"pair"`
	GrossUSD float64 `json:"gross_usd"` // ESTIMATED, -1 = unknown
	Class    string  `json:"class"`     // SAME-BLOCK / SEEN / MISSED ...
	Verdict  string  `json:"verdict"`   // in-time / in-time-waiting / late / dropped / no-plan
	Last     string  `json:"last"`      // our plan's last action or drop reason
	OurGwei  float64 `json:"our_gwei"`  // our tip per gas (0 = no send)
	NetUSD   float64 `json:"net_usd"`   // our plan's NET (ESTIMATED)
	WinGwei  float64 `json:"win_gwei"`  // winner's priority per gas (-1 = not read yet)
	WinLiqs  int     `json:"win_liqs"`  // liquidations in the winner's tx (batch size)
	Auction  bool    `json:"auction"`   // won by the SVR auction (Atlas): a private price, not a public race
}

const raceRing = 120

type winnerSeen struct {
	gwei    float64
	liqs    int
	auction bool
}

type raceFeed struct {
	mu   sync.Mutex
	rows []raceView
	win  map[string]winnerSeen // tx -> winner (winner info may come before or after the race row)
}

func (f *raceFeed) add(r raceView) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r.WinGwei = -1
	if w, ok := f.win[r.Tx]; ok {
		r.WinGwei, r.WinLiqs, r.Auction = w.gwei, w.liqs, w.auction
	}
	f.rows = append(f.rows, r)
	if len(f.rows) > raceRing {
		f.rows = f.rows[len(f.rows)-raceRing:]
	}
}

func (f *raceFeed) winner(tx string, gwei float64, liqs int, auction bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.win == nil {
		f.win = map[string]winnerSeen{}
	}
	if len(f.win) > 5000 {
		f.win = map[string]winnerSeen{}
	}
	f.win[tx] = winnerSeen{gwei, liqs, auction}
	for i := range f.rows {
		if f.rows[i].Tx == tx {
			f.rows[i].WinGwei, f.rows[i].WinLiqs, f.rows[i].Auction = gwei, liqs, auction
		}
	}
}

func (f *raceFeed) snapshot() []raceView {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]raceView, len(f.rows))
	copy(out, f.rows)
	return out
}

// moneyDay is one UTC day of the W6.3 ledger.
type moneyDay struct {
	Day      string  `json:"day"`
	Tx       int     `json:"tx"`
	Won      int     `json:"won"`
	Reverted int     `json:"reverted"`
	Lost     int     `json:"lost"`
	NetUSD   float64 `json:"net_usd"`
	GasUSD   float64 `json:"gas_usd"`
}

type moneyView struct {
	Days     []moneyDay `json:"days"` // oldest first, at most 30
	AllNet   float64    `json:"all_net_usd"`
	AllGas   float64    `json:"all_gas_usd"`
	AllTx    int        `json:"all_tx"`
	AllWon   int        `json:"all_won"`
	AllRev   int        `json:"all_rev"`
	LossDay  float64    `json:"loss_day_usd"`
	GasDay   float64    `json:"gas_day_usd"`
	StopAt   float64    `json:"stop_total_usd"` // Dumidu's rule: pause at -$25 total
	CapGwei  float64    `json:"cap_gwei"`
	Floor    float64    `json:"floor_gwei"`
	MinNet   float64    `json:"min_net_usd"`
	Ledger   bool       `json:"ledger"` // false = no ledger file yet
	LedgerAt int64      `json:"ledger_at"`
}

// summarizeLedger: per-day totals of the ledger rows (pure: tested).
func summarizeLedger(rows []pnl.Row) moneyView {
	var mv moneyView
	byDay := map[string]*moneyDay{}
	var order []string
	for _, r := range rows {
		d := r.Time.UTC().Format("2006-01-02")
		md := byDay[d]
		if md == nil {
			md = &moneyDay{Day: d}
			byDay[d] = md
			order = append(order, d)
		}
		md.Tx++
		switch r.Status {
		case "landed":
			md.Won++
		case "reverted":
			md.Reverted++
		default:
			md.Lost++
		}
		md.NetUSD += float64(r.NetCents) / 100
		md.GasUSD += float64(r.GasCents) / 100
	}
	sortStrings(order)
	if len(order) > 30 {
		order = order[len(order)-30:]
	}
	for _, d := range order {
		mv.Days = append(mv.Days, *byDay[d])
	}
	for _, md := range byDay {
		mv.AllNet += md.NetUSD
		mv.AllGas += md.GasUSD
		mv.AllTx += md.Tx
		mv.AllWon += md.Won
		mv.AllRev += md.Reverted
	}
	return mv
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// ledgerCache reads the ledger at most every 30 s.
type ledgerCache struct {
	mu   sync.Mutex
	at   time.Time
	view moneyView
}

func (c *ledgerCache) get(path string) moneyView {
	c.mu.Lock()
	defer c.mu.Unlock()
	if path == "" {
		return moneyView{}
	}
	if time.Since(c.at) < 30*time.Second && !c.at.IsZero() {
		return c.view
	}
	rows, err := pnl.Load(path)
	c.view = summarizeLedger(rows)
	c.view.Ledger, c.view.LedgerAt = err == nil, time.Now().UnixMilli()
	c.at = time.Now()
	return c.view
}

// rpcView is one RPC client's counters (never its URL: provider keys live in URLs).
type rpcView struct {
	Name      string `json:"name"`
	Requests  int64  `json:"requests"`
	Throttled int64  `json:"throttled"`
	Retried   int64  `json:"retried"`
	Fallbacks int64  `json:"fallbacks"`
	Pool      int    `json:"pool"`    // pool members
	Benched   int    `json:"benched"` // pool members benched right now (429 / 402)
}

type namedClient struct {
	name string
	c    *eth.Client
}

func rpcViews(cs []namedClient) []rpcView {
	var out []rpcView
	for _, n := range cs {
		if n.c == nil {
			continue
		}
		out = append(out, rpcView{Name: n.name, Requests: n.c.Stats.Requests.Load(), Throttled: n.c.Stats.Throttled.Load(),
			Retried: n.c.Stats.Retried.Load(), Fallbacks: n.c.Stats.Fallbacks.Load(), Pool: len(n.c.Pool), Benched: n.c.Benched()})
	}
	return out
}

// decideMs pulls "[1234 ms" from a DECIDE line (-1 = none).
func decideMs(line string) int64 {
	if !strings.HasPrefix(line, "DECIDE") {
		return -1
	}
	i := strings.LastIndex(line, "[")
	if i < 0 {
		return -1
	}
	var n int64
	j := i + 1
	for ; j < len(line) && line[j] >= '0' && line[j] <= '9'; j++ {
		n = n*10 + int64(line[j]-'0')
	}
	if j == i+1 || !strings.HasPrefix(line[j:], " ms") {
		return -1
	}
	return n
}

// latency keeps the last decide times (ms) for the health panel.
type latency struct {
	mu sync.Mutex
	ms []int64
}

func (l *latency) add(v int64) {
	if v < 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ms = append(l.ms, v)
	if len(l.ms) > 200 {
		l.ms = l.ms[len(l.ms)-200:]
	}
}

// pcts: p50 / p90 / max of the kept values (-1 when empty).
func (l *latency) pcts() [3]int64 {
	l.mu.Lock()
	v := append([]int64(nil), l.ms...)
	l.mu.Unlock()
	if len(v) == 0 {
		return [3]int64{-1, -1, -1}
	}
	for i := 1; i < len(v); i++ {
		for j := i; j > 0 && v[j] < v[j-1]; j-- {
			v[j], v[j-1] = v[j-1], v[j]
		}
	}
	return [3]int64{v[len(v)/2], v[len(v)*9/10], v[len(v)-1]}
}
