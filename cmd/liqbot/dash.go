package main

// Live dashboard (Dumidu 2026-11-13): GET /dash (one page), /events (the bot's log lines as a live stream,
// Server-Sent Events) and /state (lanes, wallets, M1 counters as JSON) on the -metrics-addr server.
// Read-only: it never sends or changes anything. The server binds where -metrics-addr says (default 127.0.0.1):
// open it through an SSH tunnel, never on a public port. Log lines carry no secrets (AUDIT A8).

import (
	"context"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/modules/liquidation"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/dumidu/mev-sim/internal/strategy"
	"github.com/dumidu/mev-sim/internal/validity"
)

//go:embed dash.html
var dashHTML []byte

// dashEvent is one log line with the time it was printed.
type dashEvent struct {
	T    int64  `json:"t"` // unix ms
	Line string `json:"line"`
}

// hub keeps the last `size` lines and fans new ones out to the open pages. Push never blocks the bot:
// a page that cannot keep up misses lines (it still has /state).
type hub struct {
	mu     sync.Mutex
	ring   []dashEvent
	size   int
	blocks []dashEvent // BLOCK lines (5 per second) have their own small ring: they never push the events out
	subs   map[chan dashEvent]struct{}
}

const blockRing = 300 // 60 s of Base blocks

// pushBlock streams one applied block ("BLOCK <number> <unix s> <base fee wei>"); not printed to the log.
func (h *hub) pushBlock(number, ts, baseFee uint64) {
	if h == nil {
		return
	}
	e := dashEvent{T: time.Now().UnixMilli(), Line: fmt.Sprintf("BLOCK %d %d %d", number, ts, baseFee)}
	h.mu.Lock()
	h.blocks = append(h.blocks, e)
	if len(h.blocks) > blockRing {
		h.blocks = append(h.blocks[:0:0], h.blocks[len(h.blocks)-blockRing:]...)
	}
	for c := range h.subs {
		select {
		case c <- e:
		default:
		}
	}
	h.mu.Unlock()
}

func newHub(size int) *hub { return &hub{size: size, subs: map[chan dashEvent]struct{}{}} }

func (h *hub) push(line string) {
	if h == nil {
		return
	}
	e := dashEvent{T: time.Now().UnixMilli(), Line: line}
	h.mu.Lock()
	h.ring = append(h.ring, e)
	if len(h.ring) > h.size {
		h.ring = append(h.ring[:0:0], h.ring[len(h.ring)-h.size:]...)
	}
	for c := range h.subs {
		select {
		case c <- e:
		default:
		}
	}
	h.mu.Unlock()
}

func (h *hub) subscribe() (backlog []dashEvent, c chan dashEvent, cancel func()) {
	c = make(chan dashEvent, 256)
	h.mu.Lock()
	backlog = append(append([]dashEvent(nil), h.ring...), h.blocks...)
	h.subs[c] = struct{}{}
	h.mu.Unlock()
	return backlog, c, func() { h.mu.Lock(); delete(h.subs, c); h.mu.Unlock() }
}

func (h *hub) serveEvents(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	backlog, c, cancel := h.subscribe()
	defer cancel()
	send := func(e dashEvent) bool {
		b, _ := json.Marshal(e)
		if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil {
			return false
		}
		fl.Flush()
		return true
	}
	for _, e := range backlog {
		if !send(e) {
			return
		}
	}
	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case e := <-c:
			if !send(e) {
				return
			}
		case <-ping.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			fl.Flush()
		}
	}
}

// laneView is one validity lane on the page.
type laneView struct {
	Lane     int     `json:"lane"`
	Key      string  `json:"key"`
	NetCents int64   `json:"net_cents"`
	TipGwei  float64 `json:"tip_gwei"`
	MaxBlock uint64  `json:"max_block"`
	Reparks  int     `json:"reparks"`
	Hash     string  `json:"hash"`
	Pair     string  `json:"pair"`    // collateral/loan symbols
	Coll     string  `json:"coll"`    // collateral symbol (as in the PRICE lines)
	GapPct   float64 `json:"gap_pct"` // % the feed still had to move when the plan was priced (ESTIMATED)
	Below    bool    `json:"below"`   // the trigger is BELOW the price (the price must fall)
	P20      float64 `json:"p20"`     // chance to reach it within 20 s (X4, ESTIMATED; -1 = unknown)
	AgeSec   float64 `json:"age_sec"`
}

func lanesOf(ps []validity.Parked, sym func(morpho.Addr) string) []laneView {
	out := make([]laneView, 0, len(ps))
	for _, p := range ps {
		v := laneView{Lane: p.Lane + 1, Key: p.Key, NetCents: p.Plan.NetCents, TipGwei: float64(p.Tx.MaxPriorityWei) / 1e9,
			MaxBlock: p.MaxBlock, Reparks: p.Reparks, Hash: "0x" + hex.EncodeToString(p.Hash[:]), AgeSec: time.Since(p.SentAt).Seconds(), P20: -1}
		if mk, gap, below, p20, ok := liquidation.WaitView(p.Plan); ok {
			v.GapPct, v.Below, v.P20 = gap*100, below, p20
			if sym != nil {
				v.Coll = sym(mk.CollateralToken)
				v.Pair = v.Coll + "/" + sym(mk.LoanToken)
			}
		}
		out = append(out, v)
	}
	return out
}

// dashState is what /state answers.
type dashState struct {
	Now       int64               `json:"now"`
	Block     float64             `json:"block"`
	HeadAge   float64             `json:"head_age_sec"`
	Live      bool                `json:"live"`
	Lanes     []laneView          `json:"lanes"`
	LaneCount int                 `json:"lane_count"`
	Queued    int                 `json:"queued"`
	RaceList  []raceView          `json:"race_list"`
	Money     moneyView           `json:"money"`
	RPC       []rpcView           `json:"rpc"`
	DecideMs  [3]int64            `json:"decide_ms"` // p50 / p90 / max of the last 200 DECIDE lines
	UptimeSec float64             `json:"uptime_sec"`
	LaneNeed  float64             `json:"lane_need_eth"`
	Providers []eth.ProviderUse   `json:"providers"`
	Speeds    []eth.ProviderSpeed `json:"speeds"`
	Budgets   map[string]float64  `json:"budgets"`
	Wallets   []walletBal         `json:"-"`
	WalletOut []map[string]any    `json:"wallets"`
	M1        *strategy.Stats     `json:"m1,omitempty"`
	Liqs      map[string]int64    `json:"liqs"`
	Races     map[string]int64    `json:"races"`
}

// dash wires the page to the running bot (each part may be nil: the page shows what it has).
type dash struct {
	hub       *hub
	mon       *mon
	live      bool
	laneCount int
	lanes     func() []validity.Parked
	sym       func(morpho.Addr) string // token symbols (set once the detector exists)
	stats     func() strategy.Stats
	rpc       *eth.Client
	wallets   []wallet
	usdc      string

	wmu    sync.Mutex
	wcache []walletBal
	wat    time.Time

	cmu  sync.Mutex
	liqs map[string]int64 // LIQ lines by class since start

	// v2 (2026-11-15)
	races    raceFeed
	ledger   string // W6.3 ledger path ("" = none)
	money    ledgerCache
	limits   moneyView // caps only (loss/day, gas/day, stop, bid cap / floor, min NET)
	clients  []namedClient
	lat      latency
	queued   func() int
	started  time.Time
	laneNeed float64 // ETH one park needs (LOW GAS alert on the page)
}

func (d *dash) count(line string) {
	d.lat.add(decideMs(line))
	cls := classOfLine(line)
	if cls == "" {
		return
	}
	d.cmu.Lock()
	defer d.cmu.Unlock()
	if d.liqs == nil {
		d.liqs = map[string]int64{}
	}
	d.liqs[cls]++
}

func (d *dash) walletsNow(ctx context.Context) []walletBal {
	if d.rpc == nil || len(d.wallets) == 0 {
		return nil
	}
	d.wmu.Lock()
	defer d.wmu.Unlock()
	if time.Since(d.wat) > time.Minute || d.wcache == nil {
		d.wcache, d.wat = readBalances(ctx, d.rpc, d.wallets, d.usdc), time.Now()
	}
	return d.wcache
}

func (d *dash) state(ctx context.Context) dashState {
	s := dashState{Now: time.Now().UnixMilli(), Live: d.live, LaneCount: d.laneCount}
	if d.queued != nil {
		s.Queued = d.queued()
	}
	s.RaceList = d.races.snapshot()
	s.Money = d.money.get(d.ledger)
	l := d.limits
	s.Money.LossDay, s.Money.GasDay, s.Money.StopAt, s.Money.CapGwei, s.Money.Floor, s.Money.MinNet = l.LossDay, l.GasDay, l.StopAt, l.CapGwei, l.Floor, l.MinNet
	s.RPC = rpcViews(d.clients)
	s.DecideMs = d.lat.pcts()
	s.LaneNeed = d.laneNeed
	s.Providers = eth.ProviderCounts()
	s.Speeds = eth.ProviderSpeeds()
	s.Budgets = eth.Budgets()
	if !d.started.IsZero() {
		s.UptimeSec = time.Since(d.started).Seconds()
	}
	if d.mon != nil {
		s.Block = d.mon.block.Get()
		if t := d.mon.lastAt.Load(); t > 0 {
			s.HeadAge = time.Since(time.Unix(0, t)).Seconds()
		}
	}
	if d.lanes != nil {
		s.Lanes = lanesOf(d.lanes(), d.sym)
	}
	if d.stats != nil {
		st := d.stats()
		s.M1 = &st
	}
	for _, w := range d.walletsNow(ctx) {
		s.WalletOut = append(s.WalletOut, map[string]any{"label": w.label, "eth": w.eth, "usdc": w.usdc})
	}
	d.cmu.Lock()
	s.Liqs, s.Races = map[string]int64{}, map[string]int64{}
	for k, v := range d.liqs {
		s.Liqs[k] = v
	}
	d.cmu.Unlock()
	if d.mon != nil {
		for k, v := range d.mon.raceAll.snapshot() {
			s.Races[k] = int64(v)
		}
	}
	return s
}

func (d *dash) handlers(mux *http.ServeMux) {
	mux.HandleFunc("/dash", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(dashHTML)
	})
	mux.HandleFunc("/events", d.hub.serveEvents)
	mux.HandleFunc("/state", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(d.state(ctx))
	})
}

// classOfLine: the class word of a LIQ / RACE line ("· SAME-BLOCK " -> SAME-BLOCK); "" for other lines.
func classOfLine(line string) string {
	if len(line) < 3 || line[:3] != "LIQ" {
		return ""
	}
	for _, c := range []string{ClsSameBlock, ClsSeen, ClsUnexplained, ClsMissedDust, ClsMissed, ClsStuck, ClsUnverified, ClsUntracked, ClsEarly} {
		if containsWord(line, "· "+c+" ") || containsWord(line, "· "+c+"\n") {
			return c
		}
	}
	return ""
}

func containsWord(s, w string) bool {
	for i := 0; i+len(w) <= len(s); i++ {
		if s[i:i+len(w)] == w {
			return true
		}
	}
	return false
}
