// Package cexfeed streams public Binance spot best bid / ask (bookTicker, no account, no key) for O2:
// Binance moved first in 52 % of 2,357 Chainlink updates on Base, lead p50 23 s (results/37-cex-lead,
// OBSERVED). It keeps the latest mid price and a per-second history (15 min) per symbol, so the bot can ask
// "how far has Binance moved since this feed's last answer?" -> how close a waiting plan really is.
//
//	wss://stream.binance.com:9443/stream?streams=xrpusdt@bookTicker/...   (combined stream)
//	message {"stream":"xrpusdt@bookTicker","data":{"s":"XRPUSDT","b":"0.5012","a":"0.5013",...}}
//
// USDT is taken as USD (ASSUMED): only MOVES are used, never levels, so the basis cancels.
package cexfeed

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

const histSec = 900 // per-second history kept per symbol (15 min: covers a feed's time since its last answer)

var alias = map[string]string{"CBBTC": "BTC", "WBTC": "BTC", "WETH": "ETH", "CBXRP": "XRP", "CBDOGE": "DOGE",
	"CBLTC": "LTC", "CBADA": "ADA"}

// SymbolFor maps a Chainlink feed description to a Binance spot symbol: "XRP / USD" -> "XRPUSDT",
// "cbBTC / USD" -> "BTCUSDT"; "" for non-USD quotes and ratios ("cbETH / ETH"). Same rule as
// tools/cex_lead.py binance_symbol. Pure: tested.
func SymbolFor(desc string) string {
	parts := strings.Split(desc, "/")
	if len(parts) != 2 || strings.ToUpper(strings.TrimSpace(parts[1])) != "USD" {
		return ""
	}
	base := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(parts[0]), " ", ""))
	if base == "" {
		return ""
	}
	for _, c := range base {
		if (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			return ""
		}
	}
	if a, ok := alias[base]; ok {
		base = a
	}
	return base + "USDT"
}

type ring struct {
	sec  [histSec]int64
	px   [histSec]float64
	last float64
	at   time.Time
}

// Feed is the price store + the stream that fills it.
type Feed struct {
	URL     string // default wss://stream.binance.com:9443/stream
	Symbols []string
	Logf    func(format string, a ...any)
	Stale   time.Duration // no message for this long = dead connection (0 = 30 s)
	Now     func() time.Time

	mu   sync.RWMutex
	hist map[string]*ring

	Msgs, Reconnects, BadMsgs atomic.Int64
}

func (f *Feed) now() time.Time {
	if f.Now != nil {
		return f.Now()
	}
	return time.Now()
}

// Put stores one mid price for a symbol at time t (the stream calls it; tests too).
func (f *Feed) Put(sym string, mid float64, t time.Time) {
	if mid <= 0 {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.hist == nil {
		f.hist = map[string]*ring{}
	}
	r := f.hist[sym]
	if r == nil {
		r = &ring{}
		f.hist[sym] = r
	}
	s := t.Unix()
	i := s % histSec
	r.sec[i], r.px[i], r.last, r.at = s, mid, mid, t
}

// Mid is the latest mid price and when it arrived.
func (f *Feed) Mid(sym string) (float64, time.Time, bool) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	r := f.hist[sym]
	if r == nil || r.last <= 0 {
		return 0, time.Time{}, false
	}
	return r.last, r.at, true
}

// At is the mid price at second unixSec (or the latest one up to 10 s before it); false if not kept.
func (f *Feed) At(sym string, unixSec int64) (float64, bool) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	r := f.hist[sym]
	if r == nil {
		return 0, false
	}
	for back := int64(0); back <= 10; back++ {
		s := unixSec - back
		if i := s % histSec; s >= 0 && r.sec[i] == s && r.px[i] > 0 {
			return r.px[i], true
		}
	}
	return 0, false
}

// Move is how far Binance moved since unixSec: now / then - 1 (e.g. -0.003 = fell 0.3 %). false when the
// latest price is older than 10 s or `then` is not in the history (feed answered > 15 min ago, or a gap).
func (f *Feed) Move(sym string, unixSec int64) (float64, bool) {
	now, at, ok := f.Mid(sym)
	if !ok || f.now().Sub(at) > 10*time.Second {
		return 0, false
	}
	then, ok := f.At(sym, unixSec)
	if !ok {
		return 0, false
	}
	return now/then - 1, true
}

// tickerMsg: the quantity fields "B" / "A" MUST be declared too - encoding/json matches names case-insensitively,
// so without them the bid / ask QUANTITY would be read as the price (caught by TestParseAndURL).
type tickerMsg struct {
	Data struct {
		S    string `json:"s"`
		B    string `json:"b"` // best bid price
		BQty string `json:"B"`
		A    string `json:"a"` // best ask price
		AQty string `json:"A"`
	} `json:"data"`
}

// parse turns one combined-stream message into (symbol, mid). Pure: tested.
func parse(data []byte) (string, float64, error) {
	var m tickerMsg
	if err := json.Unmarshal(data, &m); err != nil {
		return "", 0, err
	}
	b, err1 := strconv.ParseFloat(m.Data.B, 64)
	a, err2 := strconv.ParseFloat(m.Data.A, 64)
	if m.Data.S == "" || err1 != nil || err2 != nil || b <= 0 || a <= 0 {
		return "", 0, fmt.Errorf("not a bookTicker: %.120s", data)
	}
	return m.Data.S, (a + b) / 2, nil
}

// StreamURL builds the combined-stream URL for the symbols. Pure: tested.
func StreamURL(base string, symbols []string) string {
	if base == "" {
		base = "wss://stream.binance.com:9443/stream"
	}
	s := make([]string, 0, len(symbols))
	for _, sym := range symbols {
		s = append(s, strings.ToLower(sym)+"@bookTicker")
	}
	return base + "?streams=" + strings.Join(s, "/")
}

// Run streams until ctx ends, reconnecting with backoff (500 ms .. 10 s).
func (f *Feed) Run(ctx context.Context) {
	if len(f.Symbols) == 0 {
		return
	}
	wait := 500 * time.Millisecond
	for first := true; ctx.Err() == nil; first = false {
		if !first {
			f.Reconnects.Add(1)
		}
		start := time.Now()
		err := f.session(ctx)
		if ctx.Err() != nil {
			return
		}
		if time.Since(start) > time.Minute {
			wait = 500 * time.Millisecond
		}
		if f.Logf != nil {
			f.Logf("binance websocket: %v; reconnect in %s", err, wait)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(2*wait, 10*time.Second)
	}
}

func (f *Feed) session(ctx context.Context) error {
	stale := f.Stale
	if stale == 0 {
		stale = 30 * time.Second
	}
	dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	conn, _, err := websocket.Dial(dctx, StreamURL(f.URL, f.Symbols), nil)
	cancel()
	if err != nil {
		return fmt.Errorf("dial: %w", err)
	}
	defer conn.CloseNow()
	conn.SetReadLimit(1 << 16)
	for {
		rctx, cancel := context.WithTimeout(ctx, stale)
		_, data, err := conn.Read(rctx)
		cancel()
		if err != nil {
			return fmt.Errorf("read: %w", err)
		}
		sym, mid, err := parse(data)
		if err != nil {
			f.BadMsgs.Add(1)
			continue
		}
		f.Msgs.Add(1)
		f.Put(sym, mid, f.now())
	}
}
