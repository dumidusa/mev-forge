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

// Flashblock is one ~200 ms piece of a Base block. Two wire forms:
//   - infrastructure stream (docs.base.org Flashblocks API, read 2026-10-20):
//     payload_id / index / diff; index 0 = system txs + header ("base"),
//     user txs from index 1; all pieces of one block share PayloadID
//   - RPC eth_subscribe("newFlashblocks") on a node/provider (what we use):
//     the pending block so far; turned into diffs by differ (see Accumulated)
type Flashblock struct {
	PayloadID string
	Index     int
	Block     uint64   // from base.block_number (index 0) or metadata.block_number; 0 = unknown
	TxHashes  []string // keccak256 of each raw (EIP-2718) tx in diff.transactions, in order
	SeenAt    time.Time

	// Accumulated: the message was a pending BLOCK (TxHashes = every tx of the
	// block so far), not a Flashblock diff. Base's RPC newFlashblocks sends
	// that form (base/base crates/execution/flashblocks rpc/pubsub.rs:
	// get_latest_block(true); test: 2nd message = 1 + 9 txs, same number);
	// only the infrastructure stream sends payload_id/index/diff.
	Accumulated bool
}

// pendingBlock is the RPC form: a normal block object with full txs (or hashes).
type pendingBlock struct {
	Number       string            `json:"number"`
	Transactions []json.RawMessage `json:"transactions"`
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
		return parsePendingBlock(b, seen)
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
	var df differ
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
			f, ok := df.apply(f)
			if !ok {
				continue
			}
			select {
			case w.Out <- f:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
}

func parsePendingBlock(b []byte, seen time.Time) (Flashblock, error) {
	var p pendingBlock
	if err := json.Unmarshal(b, &p); err != nil {
		return Flashblock{}, err
	}
	if p.Number == "" {
		return Flashblock{}, fmt.Errorf("neither a Flashblock (payload_id) nor a pending block (number): %.120s", b)
	}
	n, err := strconv.ParseUint(strings.TrimPrefix(p.Number, "0x"), 16, 64)
	if err != nil {
		return Flashblock{}, fmt.Errorf("number: %w", err)
	}
	f := Flashblock{PayloadID: "block:" + strconv.FormatUint(n, 10), Block: n, SeenAt: seen, Accumulated: true}
	for _, t := range p.Transactions {
		var h string
		if json.Unmarshal(t, &h) != nil { // full tx object
			var o struct {
				Hash string `json:"hash"`
			}
			if err := json.Unmarshal(t, &o); err != nil || o.Hash == "" {
				return f, fmt.Errorf("tx without hash: %.80s", t)
			}
			h = o.Hash
		}
		f.TxHashes = append(f.TxHashes, strings.ToLower(h))
	}
	return f, nil
}

// differ turns accumulated pending blocks into per-piece diffs: the txs not
// in the previous message of the same block. Index = message number within
// the block as WE saw it (0 = first message we got; a skipped message merges
// two pieces), so it is ESTIMATED, unlike the infrastructure stream's index.
type differ struct {
	block uint64
	n     int // txs already emitted for block
	idx   int
}

func (d *differ) apply(f Flashblock) (Flashblock, bool) {
	if !f.Accumulated {
		return f, true
	}
	if f.Block != d.block {
		if f.Block < d.block { // an old block arriving late: ignore
			return f, false
		}
		d.block, d.n, d.idx = f.Block, 0, 0
	} else {
		d.idx++
	}
	if len(f.TxHashes) < d.n { // reorg of the pending block: start again
		d.n = 0
	}
	f.TxHashes = f.TxHashes[d.n:]
	d.n += len(f.TxHashes)
	f.Index = d.idx
	return f, true
}
