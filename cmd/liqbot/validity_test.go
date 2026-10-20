package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
