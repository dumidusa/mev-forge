package chain

import (
	"context"
	hexenc "encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/dumidu/mev-sim/internal/keccak"
)

// Flashblock is one ~200 ms piece of a Base block (eth_subscribe
// "newFlashblocks", docs.base.org Flashblocks API, read 2026-10-20).
// Index 0 carries only system txs and the block header ("base"); user txs
// start at index 1. All pieces of one block share PayloadID.
type Flashblock struct {
	PayloadID string
	Index     int
	Block     uint64   // from base.block_number (index 0) or metadata.block_number; 0 = unknown
	TxHashes  []string // keccak256 of each raw (EIP-2718) tx in diff.transactions, in order
	SeenAt    time.Time
}

type rawFlashblock struct {
	PayloadID string `json:"payload_id"`
	Index     int    `json:"index"`
	Base      *struct {
		BlockNumber string `json:"block_number"`
	} `json:"base"`
	Diff struct {
		Transactions []string `json:"transactions"`
	} `json:"diff"`
	Metadata *struct {
		BlockNumber json.Number `json:"block_number"`
	} `json:"metadata"`
}

// ParseFlashblock decodes one Flashblock object. A tx hash is keccak256 of
// the raw tx bytes (for typed txs: type byte || RLP payload), which is
// exactly what diff.transactions holds.
func ParseFlashblock(b []byte, seen time.Time) (Flashblock, error) {
	var r rawFlashblock
	if err := json.Unmarshal(b, &r); err != nil {
		return Flashblock{}, err
	}
	if r.PayloadID == "" {
		return Flashblock{}, fmt.Errorf("flashblock without payload_id")
	}
	f := Flashblock{PayloadID: r.PayloadID, Index: r.Index, SeenAt: seen}
	switch {
	case r.Base != nil && r.Base.BlockNumber != "":
		n, err := strconv.ParseUint(strings.TrimPrefix(r.Base.BlockNumber, "0x"), 16, 64)
		if err != nil {
			return f, fmt.Errorf("base.block_number: %w", err)
		}
		f.Block = n
	case r.Metadata != nil && r.Metadata.BlockNumber != "":
		if n, err := strconv.ParseUint(r.Metadata.BlockNumber.String(), 10, 64); err == nil {
			f.Block = n
		}
	}
	for _, t := range r.Diff.Transactions {
		raw, err := hexenc.DecodeString(strings.TrimPrefix(t, "0x"))
		if err != nil {
			return f, fmt.Errorf("tx hex: %w", err)
		}
		h := keccak.Sum256(raw)
		f.TxHashes = append(f.TxHashes, "0x"+hexenc.EncodeToString(h[:]))
	}
	return f, nil
}

// WSFlashblocks streams eth_subscribe("newFlashblocks") from a
// Flashblocks-capable provider websocket, reconnecting on its own.
type WSFlashblocks struct {
	URL        string
	Out        chan<- Flashblock
	Logf       func(format string, a ...any) // must not block; caller redacts secrets
	Stale      time.Duration
	Reconnects atomic.Int64
	Err        atomic.Value // last session error (string), for "provider does not support it"
}

func (w *WSFlashblocks) Run(ctx context.Context) {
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
		w.Err.Store(err.Error())
		if time.Since(start) > time.Minute {
			wait = 500 * time.Millisecond
		}
		w.Logf("flashblocks websocket: %v; reconnect in %s", err, wait)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(2*wait, 10*time.Second)
	}
}

func (w *WSFlashblocks) session(ctx context.Context) error {
	dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	conn, _, err := websocket.Dial(dctx, w.URL, nil)
	cancel()
	if err != nil {
		return fmt.Errorf("dial: %w", err)
	}
	defer conn.CloseNow()
	conn.SetReadLimit(32 << 20) // a busy Flashblock carries hundreds of raw txs
	sub := []byte(`{"jsonrpc":"2.0","id":1,"method":"eth_subscribe","params":["newFlashblocks"]}`)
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
			f, err := ParseFlashblock(m.Params.Result, seen)
			if err != nil {
				return fmt.Errorf("flashblock: %w", err)
			}
			select {
			case w.Out <- f:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
}
