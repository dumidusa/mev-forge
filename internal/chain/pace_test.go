package chain

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dumidu/mev-sim/internal/eth"
)

// 5 heads/s for 1 s through a 400 ms pacer: about 3 hand-offs (leading edge + 2 windows), never 5x the work,
// the first immediately and the last one the newest head.
func TestPaceCoalescesToTheNewestHead(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	in, out := make(chan Header), make(chan Header, 64)
	var seen atomic.Int64
	go Pace(ctx, in, out, 400*time.Millisecond, &seen)
	start := time.Now()
	in <- Header{Number: 1}
	first := <-out
	if first.Number != 1 || time.Since(start) > 50*time.Millisecond {
		t.Fatalf("leading edge: got %d after %s", first.Number, time.Since(start))
	}
	for n := uint64(2); n <= 5; n++ {
		time.Sleep(200 * time.Millisecond)
		in <- Header{Number: n}
	}
	time.Sleep(500 * time.Millisecond) // let the last window close
	got := []uint64{1}
	for len(out) > 0 {
		got = append(got, (<-out).Number)
	}
	if len(got) > 4 || got[len(got)-1] != 5 {
		t.Fatalf("hand-offs %v: want <= 4, the last = 5", got)
	}
	for i := 1; i < len(got); i++ {
		if got[i] <= got[i-1] {
			t.Fatalf("not increasing: %v", got)
		}
	}
	if Quiet(&seen, time.Second) {
		t.Fatal("heads arrived: not quiet")
	}
}

// a re-org replacement of the same height (new hash) must win over the one held
func TestPaceKeepsTheReorgReplacement(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	in, out := make(chan Header), make(chan Header, 8)
	go Pace(ctx, in, out, 300*time.Millisecond, nil)
	in <- Header{Number: 10, Hash: "a"}
	<-out
	in <- Header{Number: 11, Hash: "b"}
	in <- Header{Number: 11, Hash: "c"}
	select {
	case h := <-out:
		if h.Hash != "c" {
			t.Fatalf("held %q, want the replacement c", h.Hash)
		}
	case <-time.After(time.Second):
		t.Fatal("nothing handed off")
	}
}

// the HTTP poll stays quiet while the websocket delivers, and polls again within a tick once it stops
func TestPollUnlessOnlyPollsWhenTheWebsocketIsQuiet(t *testing.T) {
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"number":"0x` + string(rune('0'+n%10)) + `","hash":"0x01","parentHash":"0x00","timestamp":"0x1"}}`))
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var seen atomic.Int64
	seen.Store(time.Now().UnixNano())
	stopWS := make(chan struct{})
	go func() { // a live websocket: a head every 50 ms until stopped
		for {
			select {
			case <-stopWS:
				return
			case <-time.After(50 * time.Millisecond):
				seen.Store(time.Now().UnixNano())
			}
		}
	}()
	out := make(chan Header, 64)
	go PollUnless(ctx, eth.NewClient(srv.URL), 100*time.Millisecond, out, func(string, ...any) {}, func() bool { return !Quiet(&seen, 300*time.Millisecond) })
	time.Sleep(600 * time.Millisecond)
	if n := calls.Load(); n != 0 {
		t.Fatalf("websocket alive: %d HTTP polls, want 0", n)
	}
	close(stopWS)
	time.Sleep(700 * time.Millisecond) // 300 ms to go quiet + a few ticks
	if n := calls.Load(); n == 0 {
		t.Fatal("websocket dead: the HTTP poll never came back")
	}
}
