package main

// MEV-Share dashboard (2026-11-26): GET /dash (one page) + /state (JSON) served by the mevshare-dry process itself
// on -dash-addr (default 127.0.0.1:9118; tools/mevshare.sh publishes it to the server's localhost only).
// Read-only: it never sends, signs or changes anything.
//
//	main loop (1 s tick) ──► dr.publishDash(): one msDashState built from the counters (main goroutine only)
//	                         └► atomic pointer ──► HTTP goroutine encodes it (never touches msDry / msLive)
//
// No secrets: the state carries counts, public on-chain hashes / addresses and USD estimates only. No RPC / relay /
// webhook URL, no key, no file path (test: TestMsDashNoSecrets). The page loads nothing external (CSP header).

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"net/http"
	"sort"
	"strings"
	"time"
)

//go:embed mevshare_dash.html
var msDashHTML []byte

const msDashRecent = 50 // rows in the "recent bundles" table

// msDashState is everything the page shows. Money in ETH (float, display only) + USD (ESTIMATED).
type msDashState struct {
	Phase    string  `json:"phase"` // starting | running | finished
	Mode     string  `json:"mode"`  // live | dry
	Now      int64   `json:"now"`   // unix ms
	Started  int64   `json:"started"`
	Head     uint64  `json:"head"`
	HeadAge  float64 `json:"head_age_s"` // now - block timestamp
	BaseGwei float64 `json:"base_gwei"`
	EthUSD   float64 `json:"eth_usd"` // mid price from our pools (ESTIMATED)
	Pools    int     `json:"pools"`
	Pairs    int     `json:"pairs"`

	Money  msDashMoney  `json:"money"`
	Funnel []msDashStep `json:"funnel"`
	Health msDashHealth `json:"health"`
	Comp   msDashComp   `json:"comp"`
	Rows   []msDashRow  `json:"rows"`
	Limits msDashLimits `json:"limits"`
}

type msDashMoney struct {
	KeptEth      float64    `json:"kept_eth"` // all time (this process), OBSERVED from our contract's Backrun event
	KeptDayEth   float64    `json:"kept_day_eth"`
	Won          int        `json:"won"`
	WonDay       int        `json:"won_day"`
	Sent         int        `json:"sent"`
	SentDay      int        `json:"sent_day"`
	BidsEth      float64    `json:"bids_eth"`
	GasEth       float64    `json:"gas_eth"`
	LastWin      *msDashWin `json:"last_win,omitempty"`
	WouldNetUSD  float64    `json:"would_net_usd"` // dry: sum of predicted NET of WOULD SEND rows (ESTIMATED)
	WouldNetDays float64    `json:"would_net_day_usd"`
}

type msDashWin struct {
	T       int64   `json:"t"`
	Block   uint64  `json:"block"`
	Tx      string  `json:"tx"`
	Pair    string  `json:"pair"`
	KeptEth float64 `json:"kept_eth"`
}

type msDashStep struct {
	Key   string      `json:"key"`
	Label string      `json:"label"`
	N     int         `json:"n"`
	Off   bool        `json:"off,omitempty"` // dry run: this step does not exist
	Why   []msDashWhy `json:"why,omitempty"` // why the previous step's rest did not get here (biggest first)
}

type msDashWhy struct {
	Label string `json:"label"`
	N     int    `json:"n"`
}

type msDashHealth struct {
	Killed      string  `json:"killed,omitempty"`
	KillFile    bool    `json:"kill_file"`
	PausedS     float64 `json:"paused_s"` // seconds left of the relay-error pause (0 = none)
	RelayOK     int     `json:"relay_ok"`
	RelayErr    int     `json:"relay_err"`
	ErrRun      int     `json:"err_run"`
	Reverted    int     `json:"reverted"`
	GasDayEth   float64 `json:"gas_day_eth"`
	GasCapEth   float64 `json:"gas_cap_eth"`
	BotEth      float64 `json:"bot_eth"` // -1 = unknown
	BotFloorEth float64 `json:"bot_floor_eth"`
	LastHintS   float64 `json:"last_hint_s"` // -1 = none yet
	SimOK       int     `json:"sim_ok"`      // post-landing mev_simBundle of [user tx, our tx]
	SimRevert   int     `json:"sim_revert"`
	SimErr      int     `json:"sim_err"`
	SimNoLand   int     `json:"sim_no_land"` // sent, but the user's tx never landed (nothing to simulate)
	DecideN     int     `json:"decide_n"`
	DecideP50   float64 `json:"decide_p50_ms"`
	DecideP90   float64 `json:"decide_p90_ms"`
	Blocks      int     `json:"blocks"`
	BlockFails  int     `json:"block_fails"`
	Drops       int64   `json:"queue_drops"`
	Drift       int     `json:"drift"`
}

type msDashComp struct {
	WantedLanded int           `json:"wanted_landed"` // WOULD SEND hints whose user tx landed
	WantedBack   int           `json:"wanted_back"`   // ... and the next tx backran the pair (a rival)
	Rivals       []msDashRival `json:"rivals"`        // top 5 by count
	RivalsMore   int           `json:"rivals_more"`   // backruns by rivals outside the top 5
	BidShare     float64       `json:"bid_share"`     // ASSUMED setting
	Points       []msDashPoint `json:"points"`        // recent rows: predicted GROSS vs our bid
}

type msDashRival struct {
	Addr string `json:"addr"`
	N    int    `json:"n"`
}

type msDashPoint struct {
	Gross  float64 `json:"gross"`
	Bid    float64 `json:"bid"`
	Status string  `json:"status"`
}

type msDashRow struct {
	T          int64   `json:"t"`
	Pair       string  `json:"pair"`
	Unverified bool    `json:"unverified,omitempty"`
	SizeUSD    float64 `json:"size_usd"`
	GrossUSD   float64 `json:"gross_usd"`
	NetUSD     float64 `json:"net_usd"`
	BidUSD     float64 `json:"bid_usd"`
	Status     string  `json:"status"` // dry | refused | pending | won | not-included | relay-error | reverted
	Why        string  `json:"why,omitempty"`
	Tx         string  `json:"tx,omitempty"`
	Block      uint64  `json:"block,omitempty"`
}

type msDashLimits struct {
	SizeUSD float64 `json:"size_usd"`
	MinNet  float64 `json:"min_net_usd"`
	MinGap  float64 `json:"min_gap_usd"`
}

func weiEth(w *big.Int) float64 {
	if w == nil {
		return 0
	}
	f, _ := new(big.Float).Quo(new(big.Float).SetInt(w), big.NewFloat(1e18)).Float64()
	return f
}

// msTopWhy: a reason map as a list, biggest first, at most n (the rest folded into "other"). Pure: tested.
func msTopWhy(m map[string]int, n int) []msDashWhy {
	var out []msDashWhy
	for k, v := range m {
		if v > 0 {
			out = append(out, msDashWhy{k, v})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].N > out[j].N || (out[i].N == out[j].N && out[i].Label < out[j].Label)
	})
	if len(out) > n {
		rest := 0
		for _, w := range out[n:] {
			rest += w.N
		}
		out = append(out[:n], msDashWhy{"other", rest})
	}
	return out
}

// msRefusalGroup: the refusal text without its numbers ("size $2400 > cap $2000" -> "size > cap") so the funnel
// groups them. Pure: tested.
func msRefusalGroup(why string) string {
	switch {
	case strings.HasPrefix(why, "size "):
		return "size above cap"
	case strings.HasPrefix(why, "bot balance") && !strings.Contains(why, "unknown"):
		return "bot balance below floor"
	case strings.HasPrefix(why, "daily gas cap"):
		return "daily gas cap"
	case strings.HasPrefix(why, "daily bundle cap"):
		return "daily bundle cap"
	case strings.HasPrefix(why, "kill file"):
		return "kill file set"
	case strings.HasPrefix(why, "killed"):
		return "killed"
	case strings.HasPrefix(why, "sign:"):
		return "sign error"
	case strings.HasPrefix(why, "not a WETH cycle"):
		return "not a WETH pair"
	}
	return why
}

// rowStatus: one WOULD SEND row's state now. head = the newest applied block.
func (dr *msDry) rowStatus(r *msRow) (status, why string) {
	switch {
	case dr.live == nil:
		return "dry", ""
	case !r.sent:
		return "refused", msRefusalGroup(r.refused)
	case r.sendErr != "":
		return "relay-error", "" // never the error text: it can carry the relay URL
	case r.won:
		return "won", ""
	case r.wonGasWei != nil: // landed, status 0
		return "reverted", "landed reverted"
	case dr.head.Number > r.maxBlock:
		if r.landed && r.backrun && r.backTo != "" {
			return "not-included", "rival " + shortHex(r.backTo) + " backran it"
		}
		return "not-included", ""
	}
	return "pending", ""
}

// dashSnapshot (main goroutine): the page's state from the counters. O(recent rows + rivals + 4k decisions).
func (dr *msDry) dashSnapshot(now time.Time, phase string) *msDashState {
	s := dr.stats
	ethUSD := dr.usd[dr.weth]
	st := &msDashState{Phase: phase, Mode: "dry", Now: now.UnixMilli(), Started: dr.started.UnixMilli(), Head: dr.head.Number,
		BaseGwei: float64(dr.head.BaseFee) / 1e9, EthUSD: ethUSD, Pools: len(dr.pools), Pairs: len(dr.pairs),
		Limits: msDashLimits{MinNet: dr.minNet, MinGap: dr.minUSD}, Rows: []msDashRow{}}
	if dr.head.Timestamp > 0 {
		st.HeadAge = math.Max(0, float64(now.Unix())-float64(dr.head.Timestamp))
	}
	h := &st.Health
	h.BotEth, h.LastHintS = -1, -1
	if dr.live != nil {
		h.SimOK, h.SimRevert, h.SimErr, h.SimNoLand = dr.live.simOK, dr.live.simRevert, dr.live.simErr, dr.live.simNoLand
	}
	if t := dr.lastHintNs.Load(); t > 0 {
		h.LastHintS = math.Max(0, now.Sub(time.Unix(0, t)).Seconds())
	}
	h.Blocks, h.BlockFails, h.Drops, h.Drift = s.blocks, s.blockFails, dr.drops.Load(), s.drift
	if n := len(s.decide); n > 0 {
		w := append([]time.Duration(nil), s.decide[max(0, n-4096):]...)
		sort.Slice(w, func(i, j int) bool { return w[i] < w[j] })
		h.DecideN, h.DecideP50, h.DecideP90 = len(w), float64(w[len(w)/2])/1e6, float64(w[len(w)*9/10])/1e6
	}

	gapHints := s.evaluated - s.noGap
	st.Funnel = []msDashStep{
		{Key: "hints", Label: "hints", N: s.hints},
		{Key: "swap", Label: "swap hints", N: s.swapHints, Why: []msDashWhy{{"not a swap", s.hints - s.swapHints}}},
		{Key: "pools", Label: "our pools", N: s.evaluated, Why: msTopWhy(map[string]int{"swap amounts hidden": s.hidden,
			"other DEX only": s.otherDex, "pool not watched": s.unwatched}, 3)},
		{Key: "gap", Label: "gap found", N: gapHints, Why: []msDashWhy{{fmt.Sprintf("no gap ≥ $%.2f", dr.minUSD), s.noGap}}},
		{Key: "would", Label: "would send", N: s.wouldSend, Why: []msDashWhy{{fmt.Sprintf("NET < $%.2f after gas + bid", dr.minNet),
			max(0, gapHints-s.wouldSend)}}},
		{Key: "sent", Label: "sent", Off: true, Why: []msDashWhy{{"dry run: sends nothing", s.wouldSend}}},
		{Key: "won", Label: "won", Off: true},
	}
	for i := range st.Funnel { // drop zero reasons
		k := st.Funnel[i].Why[:0]
		for _, w := range st.Funnel[i].Why {
			if w.N > 0 {
				k = append(k, w)
			}
		}
		st.Funnel[i].Why = k
	}

	var sumNet float64
	if l := dr.live; l != nil {
		st.Mode = "live"
		gs := l.guard.Status()
		l.rollDay(now)
		m := &st.Money
		m.KeptEth, m.KeptDayEth, m.Won, m.WonDay, m.Sent, m.SentDay = weiEth(l.keptWei), weiEth(l.keptDayWei), l.won, l.wonDay, l.sent, gs.Sent
		m.BidsEth, m.GasEth = weiEth(l.bidWei), weiEth(l.gasWei)
		if w := l.lastWin; w != nil {
			m.LastWin = &msDashWin{T: w.at.UnixMilli(), Block: w.block, Tx: w.tx, Pair: w.pair, KeptEth: weiEth(w.keptWei)}
		}
		h.Killed, h.KillFile, h.ErrRun, h.Reverted = gs.Killed, gs.KillFile, gs.ErrRun, gs.Reverted
		if !gs.PauseTill.IsZero() {
			h.PausedS = gs.PauseTill.Sub(now).Seconds()
		}
		h.RelayOK, h.RelayErr = l.accepted, l.errs
		h.GasDayEth, h.GasCapEth, h.BotFloorEth = weiEth(gs.GasWei), weiEth(l.guard.L.MaxGasWeiDay), weiEth(l.guard.L.MinBotWei)
		if gs.BotWei != nil {
			h.BotEth = weiEth(gs.BotWei)
		}
		st.Limits.SizeUSD = l.guard.L.MaxSizeUSD
		refused := map[string]int{}
		for k, v := range l.refused {
			refused[msRefusalGroup(k)] += v
		}
		pending := 0
		for _, r := range l.sentTx {
			if r.sendErr == "" && !r.won {
				pending++
			}
		}
		notIncl := max(0, l.sent-l.won-l.revertedWins-l.errs-pending)
		st.Funnel[5] = msDashStep{Key: "sent", Label: "sent", N: l.sent, Why: msTopWhy(refused, 3)}
		st.Funnel[6] = msDashStep{Key: "won", Label: "won", N: l.won, Why: msTopWhy(map[string]int{"not included": notIncl,
			"waiting for its block": pending, "relay error": l.errs, "landed reverted": l.revertedWins}, 4)}
	}

	c := &st.Comp
	c.WantedLanded, c.WantedBack, c.BidShare = dr.wantedLanded, dr.wantedBack, dr.bidShare
	top := msTopWhy(dr.wanted, 5)
	for _, t := range top {
		if t.Label == "other" {
			c.RivalsMore = t.N
			continue
		}
		c.Rivals = append(c.Rivals, msDashRival{Addr: t.Label, N: t.N})
	}
	if c.Rivals == nil {
		c.Rivals = []msDashRival{}
	}
	c.Points = []msDashPoint{}
	for i := len(dr.recent) - 1; i >= 0; i-- { // newest first
		r := dr.recent[i]
		status, why := dr.rowStatus(r)
		bid := r.bidUSD
		if r.bidWei != nil && ethUSD > 0 {
			bid = weiEth(r.bidWei) * ethUSD
		}
		row := msDashRow{T: r.recv.UnixMilli(), Pair: r.pair, Unverified: r.unverified, SizeUSD: r.sizeUSD, GrossUSD: r.grossUSD,
			NetUSD: r.netUSD, BidUSD: bid, Status: status, Why: why, Tx: r.txHash}
		if r.won {
			row.Block = r.landBlock
		}
		st.Rows = append(st.Rows, row)
		if status != "refused" {
			c.Points = append(c.Points, msDashPoint{Gross: r.grossUSD, Bid: bid, Status: status})
		}
	}
	sumNet = dr.wouldNetUSD
	st.Money.WouldNetUSD = sumNet
	if el := now.Sub(dr.started).Seconds(); el > 600 {
		st.Money.WouldNetDays = sumNet * 86400 / el
	}
	return st
}

// publishDash (main goroutine): build + store the snapshot the HTTP side serves.
func (dr *msDry) publishDash(phase string) {
	dr.dashState.Store(dr.dashSnapshot(time.Now(), phase))
}

// msDashHandlers: /dash (page), /state (JSON), / -> /dash. GET only; nothing external may load (CSP).
func msDashHandlers(mux *http.ServeMux, state func() *msDashState) {
	sec := func(w http.ResponseWriter) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; "+
			"connect-src 'self'; img-src 'self' data:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	}
	get := func(f http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				http.Error(w, "read-only", http.StatusMethodNotAllowed)
				return
			}
			sec(w)
			f(w, r)
		}
	}
	mux.HandleFunc("/dash", get(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(msDashHTML)
	}))
	mux.HandleFunc("/state", get(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		s := state()
		if s == nil {
			s = &msDashState{Phase: "starting", Now: time.Now().UnixMilli(), Funnel: []msDashStep{}, Rows: []msDashRow{}}
		}
		_ = json.NewEncoder(w).Encode(s)
	}))
	mux.HandleFunc("/", get(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		http.Redirect(w, r, "/dash", http.StatusFound)
	}))
}

// msServeDash: the dashboard server until ctx ends. A failed listen is printed, never fatal (the bot keeps running).
func msServeDash(ctx context.Context, addr string, dr *msDry) {
	mux := http.NewServeMux()
	msDashHandlers(mux, dr.dashState.Load)
	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(c)
	}()
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Println("dash: not served:", err)
		}
	}()
}
