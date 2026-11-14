package main

// Tests from the live error census of 2026-11-14 (3 days of W6 on Base). Each one names the census line it fixes.

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dumidu/mev-sim/internal/chain"
	"github.com/dumidu/mev-sim/internal/chainconf"
	"github.com/dumidu/mev-sim/internal/modules/liquidation"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
	"github.com/dumidu/mev-sim/internal/strategy"
	"github.com/holiman/uint256"
)

// deadQuoter: the DEX quote never answers (a throttled RPC); it returns when the plan's context ends.
type deadQuoter struct{ calls atomic.Int32 }

func (q *deadQuoter) Sell(ctx context.Context, _, _ morpho.Addr, _ []*uint256.Int, _ string) ([]liquidation.Sale, error) {
	q.calls.Add(1)
	<-ctx.Done()
	return nil, ctx.Err()
}

type flatGas struct{}

func (flatGas) CostWei(context.Context, chain.Header, int) (*uint256.Int, error) {
	return uint256.NewInt(1e12), nil
}
func (flatGas) Used(int) uint64 { return 400_000 }

// which decisions mean "no plan exists because the RPC failed" (the scanner must hand the position again) and
// which are real answers (never retried: a refusal would loop).
func TestRetryable(t *testing.T) {
	for action, want := range map[string]bool{
		"simulate: quote: context deadline exceeded":                                        true, // 1,462 x
		"simulate: gas: L1 fee: context deadline exceeded":                                  true, // 18 x
		"simulate: quote: eth_call: still rate-limited after 20 waits (lower --rps): 429":   true,
		"simulate: loan approval not readable (0c00): rpc down":                             true,
		"send: nonce: context deadline exceeded":                                            true,
		"simulate: no size is profitable after gas and the slippage buffer":                 false, // a real answer
		"simulate: loan token not approved for Morpho on the Liquidator: 0c00":              false,
		"send: validity: every lane has a waiting tx (queued for the next free lane)":       false, // it IS queued
		"send: validity: sequencer: rpc error -32000: validity predicates already violated": false,
		"net 12¢ below min 500¢":                                                            false,
		"sent":                                                                              false,
		"dry-run":                                                                           false,
	} {
		if got := retryable(action); got != want {
			t.Errorf("retryable(%q) = %v, want %v", action, got, want)
		}
	}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out: %s", what)
}

// The whole path of census line 1 ("DECIDE M1w … simulate: quote: context deadline exceeded", 1,462 x):
// scanner hands a waiting plan -> M1's quote times out -> the decision is a drop. Before: the position stayed
// "handed" for 1500 blocks with no plan anywhere. Now the module runner gives it back and the scanner hands it
// again after the pause (50 blocks), so the quote is asked a second time.
func TestFailedWaitingPlanComesBackToTheScanner(t *testing.T) {
	d, agg, _ := earlyDetector(t)
	d.cfg = &chainconf.Config{Chain: "base"}
	d.wait = newWaitState(0.02, 20, 1500)
	q := &deadQuoter{}
	m1 := liquidation.New(liquidation.Config{MinGrossUSD: 1}, nil, q, flatGas{}, nil)
	r := strategy.NewRunner(nil, nil, nil)
	r.PlanTimeout = 30 * time.Millisecond
	if err := r.Add(m1, strategy.Limits{Enabled: true, MaxSizeCents: 1 << 40, MaxGasDayCents: 1 << 40}); err != nil {
		t.Fatal(err)
	}
	d.mod = &modRunner{r: r, ch: make(chan strategy.Event, 8), out: d.out, stopped: make(chan struct{}), actions: map[string]int{},
		eventTimeout: 2 * time.Second, retry: d.wait.retry}
	ctx, cancel := context.WithCancel(context.Background())
	defer func() { cancel(); <-d.mod.stopped }()
	go d.mod.run(ctx)

	d.wait.slotCh <- slotFound{agg: agg, base: 43, round: 7}
	d.anticipate(chain.Header{Number: 100, Timestamp: 1_700_000_000})
	waitFor(t, "the first quote", func() bool { return q.calls.Load() == 1 })
	waitFor(t, "the failed plan given back to the scanner", func() bool { return d.wait.retries() == 1 })
	d.anticipate(chain.Header{Number: 101, Timestamp: 1_700_000_000}) // books the pause: 101 + 50
	d.anticipate(chain.Header{Number: 151, Timestamp: 1_700_000_010})
	waitFor(t, "the plan priced again after the pause", func() bool { return q.calls.Load() == 2 })
}

// An event that waited too long in the module queue (RPC outage: each plan burns its deadline) is not priced any
// more - its block is old and the queue would take minutes to drain - but its positions go back to the scanner.
// Seen = zero (backtest, tests) is never stale.
func TestStaleWaitingEventIsSkippedAndGivenBack(t *testing.T) {
	d, agg, _ := earlyDetector(t)
	d.cfg = &chainconf.Config{Chain: "base"}
	d.wait = newWaitState(0.02, 20, 1500)
	q := &deadQuoter{}
	m1 := liquidation.New(liquidation.Config{MinGrossUSD: 1}, nil, q, flatGas{}, nil)
	r := strategy.NewRunner(nil, nil, nil)
	r.PlanTimeout = 30 * time.Millisecond
	_ = r.Add(m1, strategy.Limits{Enabled: true, MaxSizeCents: 1 << 40, MaxGasDayCents: 1 << 40})
	d.mod = &modRunner{r: r, ch: make(chan strategy.Event, 8), out: d.out, stopped: make(chan struct{}), actions: map[string]int{},
		eventTimeout: 2 * time.Second, staleAfter: time.Minute, retry: d.wait.retry}
	ctx, cancel := context.WithCancel(context.Background())
	defer func() { cancel(); <-d.mod.stopped }()
	go d.mod.run(ctx)

	d.wait.slotCh <- slotFound{agg: agg, base: 43, round: 7}
	d.anticipate(chain.Header{Number: 100, Timestamp: 1_700_000_000, SeenAt: time.Now().Add(-2 * time.Minute)})
	waitFor(t, "the stale event given back", func() bool { return d.wait.retries() == 1 })
	if q.calls.Load() != 0 {
		t.Fatal("a 2-minute-old event must not be priced")
	}
}

// A full module queue drops the event (counted since W5.0c); its positions must not stay "handed" for 1500 blocks.
func TestDroppedEventIsGivenBack(t *testing.T) {
	d, agg, _ := earlyDetector(t)
	d.cfg = &chainconf.Config{Chain: "base"}
	d.wait = newWaitState(0.02, 20, 1500)
	d.mod = &modRunner{ch: make(chan strategy.Event), retry: d.wait.retry} // no reader, no buffer: every submit is dropped
	d.wait.slotCh <- slotFound{agg: agg, base: 43, round: 7}
	d.anticipate(chain.Header{Number: 100, Timestamp: 1_700_000_000})
	if d.mod.dropped.Load() != 1 || d.wait.retries() != 1 {
		t.Fatalf("dropped %d, given back %d (want 1, 1)", d.mod.dropped.Load(), d.wait.retries())
	}
}

// Live census 2026-11-14: "validity: … not parked: storage read: eth_getStorageAt: still rate-limited after 20
// waits". 20 waits on the bulk client = 1 + 2 + 4 + 8 + 16 + 15 x 30 s ≈ 8 minutes inside ONE live tick: no lane
// was settled or refilled and no receipt was read in that time. Every tick now has its own time limit; a tick
// that hangs is cut and the next one runs.
// Hand numbers: tick every 10 ms, limit 30 ms, each tick hangs until it is cut -> ~6 ticks in 200 ms (before: 1).
func TestLiveTickCannotHangTheLoop(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var ticks atomic.Int32
	done := make(chan struct{})
	go func() {
		tickLoop(ctx, 10*time.Millisecond, 30*time.Millisecond, func(c context.Context) {
			ticks.Add(1)
			<-c.Done() // an RPC that never answers
		})
		close(done)
	}()
	time.Sleep(200 * time.Millisecond)
	n := ticks.Load()
	cancel()
	<-done
	if n < 3 {
		t.Fatalf("%d tick(s) in 200 ms: the loop hung on a tick that never returned", n)
	}
}
