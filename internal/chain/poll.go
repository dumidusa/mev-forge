package chain

import (
	"context"
	"time"

	"github.com/dumidu/mev-sim/internal/eth"
)

// Poll asks for the newest header every interval and sends it when the
// number grows. It is the backup path when the websocket is down or slow.
func Poll(ctx context.Context, rpc *eth.Client, every time.Duration, out chan<- Header, logf func(string, ...any)) {
	PollUnless(ctx, rpc, every, out, logf, nil)
}

// PollUnless is Poll that skips a tick while skip() is true (2026-11-16: the websocket delivers heads for free;
// the HTTP poll only runs when it went quiet, so a dead websocket never leaves the bot blind).
func PollUnless(ctx context.Context, rpc *eth.Client, every time.Duration, out chan<- Header, logf func(string, ...any), skip func() bool) {
	var last uint64
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if skip != nil && skip() {
			continue
		}
		c, cancel := context.WithTimeout(ctx, 2*time.Second)
		h, err := HeaderBy(c, rpc, "eth_getBlockByNumber", "latest")
		cancel()
		if err != nil {
			if ctx.Err() == nil {
				logf("poll: %v", err)
			}
			continue
		}
		if h.Number > last {
			last = h.Number
			select {
			case out <- h:
			case <-ctx.Done():
				return
			}
		}
	}
}

// HeaderBy fetches one header (full=false) with eth_getBlockByNumber or
// eth_getBlockByHash. SeenAt is when the answer arrived.
func HeaderBy(ctx context.Context, rpc *eth.Client, method, arg string) (Header, error) {
	var raw jsonRaw
	if err := rpc.Call(ctx, method, []any{arg, false}, &raw); err != nil {
		return Header{}, err
	}
	return ParseHeader(raw, time.Now())
}

type jsonRaw []byte

func (r *jsonRaw) UnmarshalJSON(b []byte) error { *r = append((*r)[:0], b...); return nil }
