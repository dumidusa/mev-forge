package chain

import (
	"context"
	"encoding/json"
	"fmt"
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
}

func (w *WSHeads) Run(ctx context.Context) {
	if w.URL == "" { // a provider set by URL only, without a websocket URL: the HTTP poll delivers the heads
		w.Logf("websocket: no URL set; new heads come from HTTP polling only")
		return
	}
	wait := 500 * time.Millisecond
	for first := true; ctx.Err() == nil; first = false {
		if !first {
			w.Reconnects.Add(1)
		}
		start := time.Now()
		err := w.session(ctx)
		if ctx.Err() != nil {
			return
		}
		if time.Since(start) > time.Minute {
			wait = 500 * time.Millisecond // it was healthy for a while: retry fast
		}
		w.Logf("websocket: %v; reconnect in %s", err, wait)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(2*wait, 10*time.Second)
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
