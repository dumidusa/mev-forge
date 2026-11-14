package eth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func okServer() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":"0x10"}`))
	}))
}

// Live census 2026-11-14 (3 days of W6): 1,462 x "simulate: quote: context deadline exceeded" + 18 x "gas: L1 fee".
// M1's client shares ONE -rps queue with the bulk client, first come first served: a drift check (4 workers) or
// the NET worker books the next slots and every M1 call waits behind all of them (at -rps 3 that is ~2 s per
// call, ~6 calls per plan, 10 plans per scan = far past the 20 s deadline).
// Hand numbers: 10 slots/s = one every 100 ms. 8 bulk calls are queued (slots at 0, 100 ... 700 ms). An urgent
// call that arrives at ~30 ms must get the NEXT slot (100 ms -> ~70 ms wait), not the 9th (800 ms).
// The budget stays one: all 9 calls still take 8 intervals (>= ~800 ms).
func TestUrgentCallGoesBeforeQueuedBulkCalls(t *testing.T) {
	srv := okServer()
	defer srv.Close()
	bulk := NewClient(srv.URL)
	bulk.SetRPS(10)
	m1 := bulk.Sibling()
	m1.Urgent = true
	ctx := context.Background()
	var wg sync.WaitGroup
	t0 := time.Now()
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); bulk.BlockNumber(ctx) }()
	}
	time.Sleep(30 * time.Millisecond) // the bulk calls are all in the queue now
	t1 := time.Now()
	if _, err := m1.BlockNumber(ctx); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(t1); d > 350*time.Millisecond {
		t.Fatalf("the urgent call waited %s behind the bulk queue (want the next slot, ~70 ms)", d.Round(time.Millisecond))
	}
	wg.Wait()
	if d := time.Since(t0); d < 760*time.Millisecond {
		t.Fatalf("9 calls at 10/s took %s: the urgent call got an extra slot (more load on the provider)", d.Round(time.Millisecond))
	}
}

// A caller whose deadline passes while it waits for its turn must not take a slot with it: the old limiter booked
// the slot first and slept after, so every timed-out caller pushed all later calls one interval back.
// Hand numbers: 5 slots/s = one every 200 ms. A takes 0 ms. B (deadline 20 ms) waits for 200 ms and gives up.
// C must get 200 ms (B's place), not 400 ms.
func TestCancelledWaiterDoesNotTakeASlot(t *testing.T) {
	srv := okServer()
	defer srv.Close()
	c := NewClient(srv.URL)
	c.SetRPS(5)
	bg := context.Background()
	t0 := time.Now()
	if _, err := c.BlockNumber(bg); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(bg, 20*time.Millisecond)
	defer cancel()
	if _, err := c.BlockNumber(short); err == nil {
		t.Fatal("B must give up: its slot is 200 ms away, its deadline 20 ms")
	}
	if _, err := c.BlockNumber(bg); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(t0); d > 330*time.Millisecond {
		t.Fatalf("C went at %s: B's unused slot was lost (want ~200 ms)", d.Round(time.Millisecond))
	}
	if n := c.Stats.Requests.Load(); n != 2 {
		t.Fatalf("%d requests sent, want 2 (B never reached the wire)", n)
	}
}
