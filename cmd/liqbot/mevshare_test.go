package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// the A1 sample (2026-11-22): an ETH transfer hint -> "transfer", no swaps
const msSampleTransfer = `{"hash":"0x8dab","logs":[{"address":"0x585cac791aa752dadb330bbe36fde3b9102a92c5","topics":["0xb9c5ff0840f34dace677d1503ba5a20c3401b742cc09b9405cf12e962eeb76dc"],"data":"0x58"},{"address":"0xeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee","topics":["0xddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef","0x01","0x02"],"data":"0x00"}]}`

func TestClassifyMevShareHints(t *testing.T) {
	var e msEvent
	if err := json.Unmarshal([]byte(msSampleTransfer), &e); err != nil {
		t.Fatal(err)
	}
	if k, sw := classify(e); k != "transfer" || len(sw) != 0 {
		t.Fatalf("sample: %s %v", k, sw)
	}
	swap := msEvent{Logs: []msLog{
		{Address: "0xPOOL3", Topics: []string{topicV3Swap}, Data: "0x"},           // amounts hidden
		{Address: "0xPOOL2", Topics: []string{topicV2Swap}, Data: "0x0000000a00"}, // amounts shared
	}}
	k, sw := classify(swap)
	if k != "swap" || len(sw) != 2 || sw[0].Kind != "univ3" || sw[0].Visible || sw[1].Kind != "univ2" || !sw[1].Visible || sw[0].Pool != "0xpool3" {
		t.Fatalf("swap: %s %+v", k, sw)
	}
	if k, _ := classify(msEvent{}); k != "empty" {
		t.Fatalf("empty: %s", k)
	}
}

func TestReadSSESkipsPingsAndKeepsData(t *testing.T) {
	in := ": ping\n\ndata: {\"hash\":\"0x1\"}\n\nevent: x\ndata: {\"hash\":\"0x2\"}\n\n"
	var got []string
	err := readSSE(context.Background(), strings.NewReader(in), time.Second, func(p []byte) { got = append(got, string(p)) })
	if len(got) != 2 || got[1] != `{"hash":"0x2"}` || err == nil {
		t.Fatalf("got %v, err %v (want 2 payloads, then EOF)", got, err)
	}
}

func TestStampLine(t *testing.T) {
	now := time.UnixMilli(1700000000123)
	if g := string(stampLine([]byte(`{"hash":"0x1"}`), now)); g != `{"_t":1700000000123,"hash":"0x1"}` {
		t.Fatal(g)
	}
	if g := string(stampLine([]byte(`{}`), now)); g != `{"_t":1700000000123}` {
		t.Fatal(g)
	}
	if g := string(stampLine([]byte(`[1]`), now)); g != `[1]` {
		t.Fatal(g)
	}
}

// the raw-hint cap counts the COMPRESSED bytes on disk (it used to count the input: 1 GB of input ~ a few hours)
func TestRawLogCountsCompressedBytes(t *testing.T) {
	dir := t.TempDir()
	r := &rawLog{dir: dir, maxBytes: 1 << 40}
	line := []byte(`{"hash":"0x` + strings.Repeat("ab", 32) + `","logs":[]}`)
	for i := 0; i < 5000; i++ {
		if err := r.write(line); err != nil {
			t.Fatal(err)
		}
	}
	r.close()
	in := int64(5000 * (len(line) + 1))
	if r.written <= 0 || r.written >= in/5 { // repeated lines compress > 5x
		t.Fatalf("counted %d bytes for %d bytes of input: not the compressed size", r.written, in)
	}
	full := &rawLog{dir: dir, maxBytes: 0, written: 1}
	if err := full.write(line); err != nil || !full.full {
		t.Fatal("over the cap: nothing written, flagged once")
	}
}
