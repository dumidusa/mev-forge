package cexfeed

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestSymbolFor(t *testing.T) {
	for desc, want := range map[string]string{"XRP / USD": "XRPUSDT", "cbBTC / USD": "BTCUSDT", "WETH/USD": "ETHUSDT",
		"cbETH / ETH": "", "EUR/USD Exchange": "", " / USD": "", "BTC-X / USD": ""} {
		if got := SymbolFor(desc); got != want {
			t.Errorf("%q -> %q, want %q", desc, got, want)
		}
	}
}

func TestParseAndURL(t *testing.T) {
	sym, mid, err := parse([]byte(`{"stream":"xrpusdt@bookTicker","data":{"u":1,"s":"XRPUSDT","b":"0.5000","B":"10","a":"0.5002","A":"9"}}`))
	if err != nil || sym != "XRPUSDT" || math.Abs(mid-0.5001) > 1e-12 {
		t.Fatalf("%s %v %v", sym, mid, err)
	}
	if _, _, err := parse([]byte(`{"result":null,"id":1}`)); err == nil {
		t.Fatal("not a ticker")
	}
	if u := StreamURL("", []string{"XRPUSDT", "BTCUSDT"}); u != "wss://stream.binance.com:9443/stream?streams=xrpusdt@bookTicker/btcusdt@bookTicker" {
		t.Fatal(u)
	}
}

// Move: 0.5000 at t0, 0.4985 now -> -0.3 %; stale (> 10 s) or unknown second -> no answer.
func TestMove(t *testing.T) {
	t0 := time.Unix(1_000_000, 0)
	now := t0.Add(20 * time.Second)
	f := &Feed{Now: func() time.Time { return now }}
	f.Put("XRPUSDT", 0.5000, t0)
	f.Put("XRPUSDT", 0.4985, now)
	m, ok := f.Move("XRPUSDT", t0.Unix())
	if !ok || math.Abs(m-(-0.003)) > 1e-12 {
		t.Fatalf("move %v %v", m, ok)
	}
	if p, ok := f.At("XRPUSDT", t0.Unix()+5); !ok || p != 0.5 { // the latest price up to 10 s before
		t.Fatalf("at +5 s: %v %v", p, ok)
	}
	if _, ok := f.Move("XRPUSDT", t0.Unix()-60); ok {
		t.Fatal("a second we never saw must not answer")
	}
	now = now.Add(11 * time.Second)
	if _, ok := f.Move("XRPUSDT", t0.Unix()); ok {
		t.Fatal("a price older than 10 s is stale")
	}
	f.Put("XRPUSDT", 0.6, t0.Add(histSec*time.Second)) // the ring wraps: t0's slot now holds a newer second
	if _, ok := f.At("XRPUSDT", t0.Unix()); ok {
		t.Fatal("an overwritten second must not answer")
	}
	if _, _, ok := f.Mid("NOPE"); ok {
		t.Fatal("unknown symbol")
	}
}

// Run against a local websocket server: one ticker in, the price is stored.
func TestRunStores(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.RawQuery, "xrpusdt@bookTicker") {
			http.Error(w, "bad streams", 400)
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"stream":"xrpusdt@bookTicker","data":{"s":"XRPUSDT","b":"1","a":"3"}}`))
		_ = c.Write(r.Context(), websocket.MessageText, []byte(`garbage`))
		<-r.Context().Done()
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	f := &Feed{URL: "ws" + strings.TrimPrefix(srv.URL, "http") + "/stream", Symbols: []string{"XRPUSDT"}}
	go f.Run(ctx)
	for ctx.Err() == nil {
		if p, _, ok := f.Mid("XRPUSDT"); ok {
			if p != 2 || f.BadMsgs.Load() > 1 {
				t.Fatalf("mid %v bad %d", p, f.BadMsgs.Load())
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no price stored")
}
