// Package chain follows the head of the chain: new block headers from a
// websocket (fast path) and polling (backup), with reorg handling.
package chain

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Header is the part of a block header the bot needs.
type Header struct {
	Number    uint64
	Hash      string // lowercase 0x..
	Parent    string // lowercase 0x..
	Timestamp uint64 // unix seconds
	SeenAt    time.Time
}

type rawHeader struct {
	Number     string `json:"number"`
	Hash       string `json:"hash"`
	ParentHash string `json:"parentHash"`
	Timestamp  string `json:"timestamp"`
}

// ParseHeader decodes a JSON-RPC block header (newHeads result or
// eth_getBlockBy* with full=false).
func ParseHeader(b []byte, seen time.Time) (Header, error) {
	var r rawHeader
	if err := json.Unmarshal(b, &r); err != nil {
		return Header{}, err
	}
	if r.Hash == "" || r.Number == "" {
		return Header{}, fmt.Errorf("header without number/hash")
	}
	n, err := qty(r.Number)
	if err != nil {
		return Header{}, fmt.Errorf("number: %w", err)
	}
	ts, err := qty(r.Timestamp)
	if err != nil {
		return Header{}, fmt.Errorf("timestamp: %w", err)
	}
	return Header{Number: n, Hash: strings.ToLower(r.Hash), Parent: strings.ToLower(r.ParentHash),
		Timestamp: ts, SeenAt: seen}, nil
}

func qty(s string) (uint64, error) {
	return strconv.ParseUint(strings.TrimPrefix(s, "0x"), 16, 64)
}
