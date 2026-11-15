package main

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dumidu/mev-sim/internal/strategy"
	"github.com/dumidu/mev-sim/internal/validity"
)

func TestHubKeepsTheLastLinesAndNeverBlocks(t *testing.T) {
	h := newHub(3)
	_, c, cancel := h.subscribe()
	defer cancel()
	for i := 0; i < 500; i++ { // the subscriber never reads: push must not block
		h.push("line")
	}
	back, _, cancel2 := h.subscribe()
	defer cancel2()
	if len(back) != 3 {
		t.Fatalf("backlog %d, want the last 3", len(back))
	}
	if len(c) != cap(c) {
		t.Fatalf("a slow page gets what fits (%d of %d), the rest is dropped", len(c), cap(c))
	}
}

func TestEventsStreamBacklogThenLive(t *testing.T) {
	d := &dash{hub: newHub(10)}
	d.hub.push("PRICE  block 1  CBETH / USD 2210 -> 2206")
	mux := http.NewServeMux()
	d.handlers(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/events", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	sc := bufio.NewScanner(resp.Body)
	var got []string
	go func() {
		time.Sleep(200 * time.Millisecond)
		d.hub.push("LIQ    morpho cbETH/USDC x · SAME-BLOCK  tx 0x1")
	}()
	for sc.Scan() && len(got) < 2 {
		if l := sc.Text(); strings.HasPrefix(l, "data: ") {
			var e dashEvent
			if err := json.Unmarshal([]byte(l[6:]), &e); err != nil {
				t.Fatal(err)
			}
			got = append(got, e.Line)
		}
	}
	if len(got) != 2 || !strings.HasPrefix(got[0], "PRICE") || !strings.HasPrefix(got[1], "LIQ") {
		t.Fatalf("stream %v", got)
	}
}

func TestStateAndPage(t *testing.T) {
	m := newMon("", func(string) {})
	m.applied(56_912_404, 3)
	d := &dash{hub: newHub(10), mon: m, live: true, laneCount: 2,
		lanes: func() []validity.Parked {
			return []validity.Parked{{Key: "v:0x0ca1:0x5c9a:r39500", Lane: 1, SentAt: time.Now(),
				Plan: strategy.Plan{NetCents: 2700}, Tx: strategy.Tx{MaxPriorityWei: 23e9}}}
		},
		stats: func() strategy.Stats { return strategy.Stats{Sent: 41, Lost: 1, NetAllCents: -250} }}
	d.count("LIQ    morpho cbETH/USDC 0x5c9a…080e block 1 by 0x3848…: repaid 205 USDC · SAME-BLOCK  tx 0x9bbb")
	d.count("LIQ    morpho cbBTC/USDC x · UNEXPLAINED  tx 0x1")
	m.raceVerdict("no-plan")
	m.raceVerdict("in-time-waiting")
	d.count("DECIDE not a liq line")
	mux := http.NewServeMux()
	d.handlers(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/state", nil))
	var s dashState
	if err := json.Unmarshal(rec.Body.Bytes(), &s); err != nil {
		t.Fatal(err)
	}
	if s.Block != 56_912_404 || !s.Live || s.LaneCount != 2 || len(s.Lanes) != 1 || s.Lanes[0].Lane != 2 ||
		s.Lanes[0].TipGwei != 23 || s.M1 == nil || s.M1.Sent != 41 || s.M1.NetAllCents != -250 {
		t.Fatalf("state %+v", s)
	}
	if s.Liqs["SAME-BLOCK"] != 1 || s.Liqs["UNEXPLAINED"] != 1 || s.Races["no-plan"] != 1 || s.Races["in-time-waiting"] != 1 || len(s.Liqs) != 2 {
		t.Fatalf("counts liqs %v races %v", s.Liqs, s.Races)
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/dash", nil))
	if b := rec.Body.String(); !strings.Contains(b, "<title>liqbot terminal</title>") || !strings.Contains(b, "EventSource(\"events\")") {
		t.Fatal("the page is not served")
	}
}

func TestClassOfLine(t *testing.T) {
	for line, want := range map[string]string{
		"LIQ    morpho a · MISSED-DUST  tx 0x1": ClsMissedDust,
		"LIQ    morpho a · MISSED  tx 0x1":      ClsMissed,
		"LIQ    morpho a · SEEN 1 blocks":       ClsSeen,
		"PRICE  block 1":                        "",
	} {
		if got := classOfLine(line); got != want {
			t.Errorf("%q -> %q, want %q", line, got, want)
		}
	}
}

func TestBlocksHaveTheirOwnRing(t *testing.T) {
	h := newHub(5)
	h.push("PRICE  block 1  CBETH / USD 1 -> 2")
	for n := uint64(0); n < 1000; n++ {
		h.pushBlock(n, 1_700_000_000, 5_000_000)
	}
	back, _, cancel := h.subscribe()
	defer cancel()
	if len(back) != 1+blockRing || back[0].Line[:5] != "PRICE" || back[len(back)-1].Line != "BLOCK 999 1700000000 5000000" {
		t.Fatalf("backlog %d first %q last %q", len(back), back[0].Line, back[len(back)-1].Line)
	}
}
