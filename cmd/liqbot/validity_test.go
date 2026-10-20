package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/oracle"
	"github.com/dumidu/mev-sim/internal/validity"
	"github.com/holiman/uint256"
)

// A fake node with one OCR2 aggregator: round 7, answer 3500e8, mapping at
// slot `base`. accessList=false makes eth_createAccessList fail (fallback).
func fakeAggregatorNode(t *testing.T, base uint64, accessList bool) *httptest.Server {
	slot := validity.TransmissionSlot(base, 7)
	var word uint256.Int
	word.Lsh(uint256.NewInt(1_760_000_000), 224)
	word.Or(&word, uint256.NewInt(3500e8))
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params []json.RawMessage
		}
		json.Unmarshal(b, &req)
		reply := func(res any, errMsg string) {
			out := map[string]any{"jsonrpc": "2.0", "id": req.ID}
			if errMsg != "" {
				out["error"] = map[string]any{"code": -32601, "message": errMsg}
			} else {
				out["result"] = res
			}
			json.NewEncoder(w).Encode(out)
		}
		switch req.Method {
		case "eth_call": // latestRoundData: (roundId 7, answer, startedAt, updatedAt, answeredInRound)
			var x []byte
			for _, v := range []uint64{7, 3500e8, 1, 2, 7} {
				wv := uint256.NewInt(v).Bytes32()
				x = append(x, wv[:]...)
			}
			reply(eth.Hex(x), "")
		case "eth_createAccessList":
			if !accessList {
				reply(nil, "method not found")
				return
			}
			s := slot.Bytes32()
			reply(map[string]any{"accessList": []any{map[string]any{"address": "0x00000000000000000000000000000000000000a9",
				"storageKeys": []string{eth.Hex(make([]byte, 32)), eth.Hex(s[:])}}}}, "")
		case "eth_getStorageAt":
			var key string
			json.Unmarshal(req.Params[1], &key)
			s := slot.Bytes32()
			if strings.EqualFold(key, eth.Hex(s[:])) {
				wb := word.Bytes32()
				reply(eth.Hex(wb[:]), "")
				return
			}
			reply(eth.Hex(make([]byte, 32)), "")
		default:
			reply(nil, "unexpected "+req.Method)
		}
	}))
}

func TestFindTransmissionSlot(t *testing.T) {
	agg, _ := oracle.ParseAddr("0x00000000000000000000000000000000000000a9")
	for _, c := range []struct {
		base uint64
		al   bool
		how  string
	}{{43, true, "access list"}, {5, false, "slot search"}} {
		srv := fakeAggregatorNode(t, c.base, c.al)
		rpc := eth.NewClient(srv.URL)
		base, round, answer, how, err := findTransmissionSlot(context.Background(), rpc, agg, 100)
		srv.Close()
		if err != nil || base != c.base || round != 7 || answer.Uint64() != 3500e8 || how != c.how {
			t.Errorf("base %d: got base %d round %d answer %s how %q err %v", c.base, base, round, answer.Dec(), how, err)
		}
	}
}

func TestClassifyFlash(t *testing.T) {
	t0 := time.Unix(1000, 0)
	u := &upd{block: 100, txi: 40, fb: 3, seen: t0}
	for _, c := range []struct {
		block, txi uint64
		piece      int
		known      bool
		best       *upd
		want       string
	}{
		{100, 42, 3, true, u, "SAME-PIECE-NEXT-TX"}, // 2 txs later, same 200 ms piece: the winner was waiting
		{100, 90, 3, true, u, "SAME-PIECE"},
		{100, 95, 5, true, u, "LATER-PIECE(+2)"}, // a reactive bot had ~400 ms
		{101, 5, 1, true, u, "NEXT-BLOCK"},
		{104, 5, 1, true, u, "LATER-BLOCK"},
		{100, 50, -1, true, u, "SAME-BLOCK (piece unknown)"},
		{100, 50, 3, true, nil, "NO-RECENT-UPDATE"},
		{100, 50, 3, false, u, "FEEDS-UNKNOWN"},
	} {
		got := classifyFlash(c.block, c.txi, c.piece, t0.Add(400*time.Millisecond), c.known, c.best)
		if got.class != c.want {
			t.Errorf("block %d txi %d piece %d: %s, want %s", c.block, c.txi, c.piece, got.class, c.want)
		}
	}
	if c := classifyFlash(100, 95, 5, t0.Add(400*time.Millisecond), true, u); c.dTime != 400*time.Millisecond || c.gap != 55 {
		t.Errorf("later piece timing %+v", c)
	}
}

func TestUpdateKind(t *testing.T) {
	w := func() []byte { return make([]byte, 32) }
	direct := append([]byte{0xba, 0x0c, 0xb2, 0x9e}, w()...)
	if updateKind(direct) != "transmitSecondary" {
		t.Error("direct transmitSecondary")
	}
	// forward(to, data): selector | to | offset 0x40 | length | inner call
	fw := append([]byte{0x6f, 0xad, 0xcf, 0x72}, w()...)
	fw = append(append(fw, w()...), w()...)
	fw = append(fw, 0xb1, 0xdc, 0x65, 0xa4)
	if updateKind(fw) != "transmit" {
		t.Error("forwarded transmit")
	}
	if updateKind([]byte{1, 2}) != "other" {
		t.Error("short input")
	}
}
