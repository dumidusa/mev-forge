package chain

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// WSHeads streams new heads from an eth_subscribe("newHeads") websocket.
// It reconnects on its own; every (re)connect after the first is counted
// in Reconnects. Out receives headers with SeenAt set right after the frame
// was read, before JSON decoding.
type WSHeads struct {
	URL        string
	Out        chan<- Header
	Logf       func(format string, a ...any) // must not block; caller redacts secrets
	Stale      time.Duration                 // no message for this long = dead connection
	Reconnects atomic.Int64
	Refused    atomic.Bool // the provider keeps refusing (plan limit / unsupported): retried every 10 min only
}

// refusalWait (2026-11-07): dRPC's free plan answered "You reached free plan rate limit", "Subscription limit
// exceeded" and "Unsupported subscription" and the streams retried every 10 s for the whole run (61 reconnects
// in 10 min, OBSERVED). After refusalsOff such answers in a row, a stream waits refusalBackoff between tries:
// the HTTP poll carries the heads meanwhile, and a provider that recovers is still picked up.
const (
	refusalsOff    = 3
	refusalBackoff = 10 * time.Minute
)

var refusalMarks = []string{"rate limit", "subscription limit", "unsupported subscription", "upgrade to paid",
	"method not found", "not supported", "does not exist/is not available"}

// refused: an answer a quick retry will not change (a plan limit, a method the provider lacks).
func refused(err error) bool {
	if err == nil {
		return false
	}
	m := strings.ToLower(err.Error())
	for _, k := range refusalMarks {
		if strings.Contains(m, k) {
			return true
		}
	}
	return false
}

// nextWait: the reconnect wait after a failed session (and whether to log it). refusals counts refusals in a row.
func nextWait(err error, healthyFor time.Duration, wait time.Duration, refusals *int) (time.Duration, bool) {
	if refused(err) && healthyFor < 30*time.Second {
		*refusals++
	} else {
		*refusals = 0
	}
	if *refusals >= refusalsOff {
		return refusalBackoff, *refusals == refusalsOff // log the switch once, then stay quiet
	}
	if healthyFor > time.Minute {
		return 500 * time.Millisecond, true // it was healthy for a while: retry fast
	}
	return wait, true
}

func (w *WSHeads) Run(ctx context.Context) {
	if w.URL == "" { // a provider set by URL only, without a websocket URL: the HTTP poll delivers the heads
		w.Logf("websocket: no URL set; new heads come from HTTP polling only")
		return
	}
	wait, refusals := 500*time.Millisecond, 0
	for first := true; ctx.Err() == nil; first = false {
		if !first {
			w.Reconnects.Add(1)
		}
		start := time.Now()
		err := w.session(ctx)
		if ctx.Err() != nil {
			return
		}
		d, show := nextWait(err, time.Since(start), wait, &refusals)
		w.Refused.Store(refusals >= refusalsOff)
		if refusals >= refusalsOff {
			if show {
				w.Logf("websocket: refused %d times in a row (%v): new heads come from HTTP polling; retrying every %s", refusals, err, d)
			}
		} else if show {
			w.Logf("websocket: %v; reconnect in %s", err, d)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(d):
		}
		if refusals < refusalsOff {
			wait = min(2*d, 10*time.Second)
		}
	}
}

type wsMsg struct {
	ID     int             `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
	Params *struct {
		Subscription string          `json:"subscription"`
		Result       json.RawMessage `json:"result"`
	} `json:"params"`
}

func (w *WSHeads) session(ctx context.Context) error {
	dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	conn, _, err := websocket.Dial(dctx, w.URL, nil)
	cancel()
	if err != nil {
		return fmt.Errorf("dial: %w", err)
	}
	defer conn.CloseNow()
	conn.SetReadLimit(1 << 20)

	sub := []byte(`{"jsonrpc":"2.0","id":1,"method":"eth_subscribe","params":["newHeads"]}`)
	wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	err = conn.Write(wctx, websocket.MessageText, sub)
	cancel()
	if err != nil {
		return fmt.Errorf("subscribe: %w", err)
	}

	var subID string
	for {
		rctx, cancel := context.WithTimeout(ctx, w.Stale)
		_, data, err := conn.Read(rctx)
		seen := time.Now()
		cancel()
		if err != nil {
			return fmt.Errorf("read: %w", err)
		}
		var m wsMsg
		if err := json.Unmarshal(data, &m); err != nil {
			return fmt.Errorf("decode: %w", err)
		}
		switch {
		case m.Error != nil:
			return fmt.Errorf("rpc error: %s", m.Error.Message)
		case m.ID == 1 && subID == "":
			if err := json.Unmarshal(m.Result, &subID); err != nil || subID == "" {
				return fmt.Errorf("bad subscribe answer: %.200s", data)
			}
		case m.Params != nil && m.Params.Subscription == subID:
			h, err := ParseHeader(m.Params.Result, seen)
			if err != nil {
				return fmt.Errorf("header: %w", err)
			}
			select {
			case w.Out <- h:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
}
