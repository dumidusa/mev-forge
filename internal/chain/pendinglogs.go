package chain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/dumidu/mev-sim/internal/eth"
)

// PendingLog is one log from eth_subscribe("pendingLogs", filter) on a Flashblocks-aware node:
// a log of the NEWEST Flashblock only (base/base crates/execution/flashblocks rpc/pubsub.rs
// pending_logs_stream -> get_latest_flashblock_logs, read 2026-10-20), one log per message.
// Compared with "newFlashblocks" (the whole pending block with full txs again in every piece)
// it carries only what we filter for: a few hundred bytes instead of the whole block.
type PendingLog struct {
	Log    eth.Log
	SeenAt time.Time
}

// WSPendingLogs streams pendingLogs for the given topic filter, reconnecting on its own.
type WSPendingLogs struct {
	URL    string
	Topics [][]string // eth_getLogs-style topic filter (position 0 = event signatures)
	// Addresses (optional): only these contracts. Read at each subscribe; when the set changes the stream
	// resubscribes. An empty set never subscribes (no filter would mean EVERY contract's logs).
	Addresses  func() []string
	Out        chan<- PendingLog
	Logf       func(format string, a ...any) // must not block; caller redacts secrets
	Stale      time.Duration                 // no message for this long = dead connection
	Reconnects atomic.Int64
	Bytes      atomic.Int64 // bytes received (OBSERVED: what the stream costs)
	Dropped    atomic.Int64 // logs dropped because the consumer was too slow (should stay 0)
	Err        atomic.Value // last session error (string)
	Refused    atomic.Bool  // the provider keeps refusing (e.g. "Unsupported subscription"): retried every 10 min only
}

func (w *WSPendingLogs) Run(ctx context.Context) {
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
		if errors.Is(err, errAddrsChanged) { // not a failure: resubscribe with the new set at once
			wait = 500 * time.Millisecond
			continue
		}
		w.Err.Store(err.Error())
		d, show := nextWait(err, time.Since(start), wait, &refusals)
		w.Refused.Store(refusals >= refusalsOff)
		if refusals >= refusalsOff {
			if show {
				w.Logf("pendingLogs websocket: refused %d times in a row (%v): Flashblocks preview off; retrying every %s", refusals, err, d)
			}
		} else if show {
			w.Logf("pendingLogs websocket: %v; reconnect in %s", err, d)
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

func (w *WSPendingLogs) subscribeRequest(addrs []string) ([]byte, error) {
	f := map[string]any{"topics": w.Topics}
	if len(addrs) > 0 {
		f["address"] = addrs
	}
	return json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "eth_subscribe",
		"params": []any{"pendingLogs", f}})
}

func (w *WSPendingLogs) addrs() string {
	if w.Addresses == nil {
		return ""
	}
	as := append([]string(nil), w.Addresses()...)
	sort.Strings(as)
	return strings.Join(as, ",")
}

var errAddrsChanged = errors.New("address set changed: resubscribe")

func (w *WSPendingLogs) session(ctx context.Context) error {
	set := w.addrs()
	if w.Addresses != nil && set == "" { // nothing to watch yet: wait, never subscribe unfiltered
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
			return errAddrsChanged
		}
	}
	if w.Addresses != nil { // end the session when the set changes (checked every 5 s)
		var cancelSet context.CancelFunc
		ctx, cancelSet = context.WithCancel(ctx)
		defer cancelSet()
		go func() {
			t := time.NewTicker(5 * time.Second)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					if w.addrs() != set {
						cancelSet()
						return
					}
				}
			}
		}()
	}
	dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	conn, _, err := websocket.Dial(dctx, w.URL, nil)
	cancel()
	if err != nil {
		return fmt.Errorf("dial: %w", err)
	}
	defer conn.CloseNow()
	conn.SetReadLimit(1 << 20)
	var list []string
	if set != "" {
		list = strings.Split(set, ",")
	}
	sub, err := w.subscribeRequest(list)
	if err != nil {
		return err
	}
	wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	err = conn.Write(wctx, websocket.MessageText, sub)
	cancel()
	if err != nil {
		return fmt.Errorf("subscribe: %w", err)
	}
	subID := ""
	for {
		rctx, cancel := context.WithTimeout(ctx, w.Stale)
		_, data, err := conn.Read(rctx)
		seen := time.Now()
		cancel()
		if err != nil {
			if w.Addresses != nil && w.addrs() != set {
				return errAddrsChanged
			}
			return fmt.Errorf("read: %w", err)
		}
		w.Bytes.Add(int64(len(data)))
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
			l, err := eth.ParseLogJSON(m.Params.Result)
			if err != nil {
				return fmt.Errorf("pending log: %w", err)
			}
			select {
			case w.Out <- PendingLog{Log: l, SeenAt: seen}:
			default: // never block the reader (a stalled reader gets the connection dropped); counted
				w.Dropped.Add(1)
			}
		}
	}
}
