package chain

import (
	"context"
	"sync/atomic"
	"time"
)

// Pace hands heads from a fast source (websocket: Base makes 5 blocks/s) to the consumer at most once per
// `every`, always the newest one. The detector does a full round per head (one eth_getLogs for the range + the
// oracle reads), so raw websocket heads would multiply those calls; paced, the consumer sees the same rhythm as
// the HTTP poll, without the poll's eth_getBlockByNumber calls.
//
// Leading edge: a head that arrives when the last hand-off is older than `every` goes out at once (never slower
// than polling); heads inside the window are held, the newest wins, and it goes out when the window ends.
// seen (optional) gets the arrival time (unix ns) of every head: PollUnless uses it to stay quiet.
func Pace(ctx context.Context, in <-chan Header, out chan<- Header, every time.Duration, seen *atomic.Int64) {
	var held *Header
	var last time.Time
	t := time.NewTimer(time.Hour)
	t.Stop()
	armed := false
	send := func(h Header) bool {
		select {
		case out <- h:
			last = time.Now()
			return true
		case <-ctx.Done():
			return false
		}
	}
	for {
		select {
		case <-ctx.Done():
			return
		case h := <-in:
			if seen != nil {
				seen.Store(time.Now().UnixNano())
			}
			if held == nil || h.Number >= held.Number { // >= : a re-org's replacement head of the same height wins
				hh := h
				held = &hh
			}
			if wait := every - time.Since(last); wait <= 0 {
				if !send(*held) {
					return
				}
				held = nil
			} else if !armed {
				t.Reset(wait)
				armed = true
			}
		case <-t.C:
			armed = false
			if held != nil {
				if !send(*held) {
					return
				}
				held = nil
			}
		}
	}
}

// Quiet reports whether no head arrived in the last d (true when none ever did).
func Quiet(seen *atomic.Int64, d time.Duration) bool {
	n := seen.Load()
	return n == 0 || time.Since(time.Unix(0, n)) > d
}
