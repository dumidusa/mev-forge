package rpctape

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/multicall"
)

const mcAddr = "0xcA11bde05977b3631167028862bE2a173976CA11"

// fakeNode answers like a node: aggregate3 echoes each sub-call's data back (ok unless the data starts with 0xff),
// eth_getLogs returns one log, eth_chainId 0x2105. calls counts what really reached it.
func fakeNode(t *testing.T, calls *atomic.Int64) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		b, _ := io.ReadAll(r.Body)
		var q rpcReq
		if err := json.Unmarshal(b, &q); err != nil {
			t.Errorf("bad request: %v", err)
		}
		res := `"0x2105"`
		switch q.Method {
		case "eth_call":
			o := q.Params[0].(map[string]any)
			data, _ := hex.DecodeString(strings.TrimPrefix(o["data"].(string), "0x"))
			cs, err := decodeAggregate3(data[4:])
			if err != nil {
				t.Errorf("node: %v", err)
			}
			ans := make([]subAnswer, len(cs))
			for i, c := range cs {
				ans[i] = subAnswer{OK: len(c.data) == 0 || c.data[0] != 0xff, D: "0x" + hex.EncodeToString(c.data)}
			}
			out, _ := encodeResults(ans)
			res = `"0x` + hex.EncodeToString(out) + `"`
		case "eth_getLogs":
			res = `[{"address":"0x00000000000000000000000000000000000000aa","topics":[],"data":"0x","blockNumber":"0x5","transactionHash":"0x01","transactionIndex":"0x0","logIndex":"0x0","blockHash":"0x02"}]`
		case "eth_getTransactionReceipt":
			res = `null`
		}
		w.Write([]byte(`{"jsonrpc":"2.0","id":` + string(q.ID) + `,"result":` + res + `}`))
	}))
}

func client(t *testing.T, url, dir string, offline bool) (*eth.Client, *Tape) {
	t.Helper()
	tp, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	tp.Offline, tp.Multicall = offline, mcAddr
	c := eth.NewClient(url)
	c.MaxRetries = 0
	c.HTTP = &http.Client{Transport: tp}
	return c, tp
}

func call(target string, data ...byte) multicall.Call {
	return multicall.Call{Target: target, Data: data}
}

func TestRecordThenReplayOffline(t *testing.T) {
	var n atomic.Int64
	srv := fakeNode(t, &n)
	defer srv.Close()
	dir := t.TempDir()
	ctx := context.Background()
	blk := map[string]any{"blockHash": "0xAB"}
	a, b, c := call("0x00000000000000000000000000000000000000a1", 1, 2, 3), call("0x00000000000000000000000000000000000000a2", 0xff, 9),
		call("0x00000000000000000000000000000000000000A3")

	rpc, tp := client(t, srv.URL, dir, false)
	res, err := multicall.Do(ctx, rpc, mcAddr, []multicall.Call{a, b, c}, blk)
	if err != nil {
		t.Fatal(err)
	}
	if !res[0].OK || res[1].OK || hex.EncodeToString(res[0].Data) != "010203" || len(res[2].Data) != 0 {
		t.Fatalf("first answer wrong: %+v", res)
	}
	if _, err := rpc.GetLogs(ctx, eth.LogFilter{FromBlock: 5, ToBlock: 5, Addresses: []string{"0xBB", "0xaa"}}); err != nil {
		t.Fatal(err)
	}
	if n.Load() != 2 || tp.Stats.Fetched.Load() != 2 {
		t.Fatalf("node calls %d, fetched %d, want 2", n.Load(), tp.Stats.Fetched.Load())
	}
	if err := tp.Close(); err != nil {
		t.Fatal(err)
	}

	// a new process, no network: the same reads in ANOTHER order and batching, addresses in another order / case
	rpc, tp = client(t, "http://127.0.0.1:1", dir, true)
	defer tp.Close()
	res, err = multicall.Do(ctx, rpc, mcAddr, []multicall.Call{c, a}, map[string]any{"blockHash": "0xab"})
	if err != nil {
		t.Fatal(err)
	}
	if !res[1].OK || hex.EncodeToString(res[1].Data) != "010203" || !res[0].OK {
		t.Fatalf("replayed answer wrong: %+v", res)
	}
	if res, err = multicall.Do(ctx, rpc, mcAddr, []multicall.Call{b}, blk); err != nil || res[0].OK || hex.EncodeToString(res[0].Data) != "ff09" {
		t.Fatalf("a failed sub-call must replay as failed: %+v %v", res, err)
	}
	logs, err := rpc.GetLogs(ctx, eth.LogFilter{FromBlock: 5, ToBlock: 5, Addresses: []string{"0xAA", "0xbb"}})
	if err != nil || len(logs) != 1 || logs[0].BlockNumber != 5 {
		t.Fatalf("logs replay: %v %+v", err, logs)
	}
	if tp.Stats.Hits.Load() != 3 || tp.Stats.Fetched.Load() != 0 {
		t.Fatalf("hits %d fetched %d, want 3 / 0", tp.Stats.Hits.Load(), tp.Stats.Fetched.Load())
	}
	// the same sub-call at ANOTHER block is not on the tape: an error, never a wrong answer
	if _, err := multicall.Do(ctx, rpc, mcAddr, []multicall.Call{a}, map[string]any{"blockHash": "0xcd"}); err == nil {
		t.Fatal("offline miss must fail")
	}
	if tp.Stats.Missing.Load() != 1 || tp.MissingByMethod() != "eth_call 1" {
		t.Fatalf("missing %d %q", tp.Stats.Missing.Load(), tp.MissingByMethod())
	}
}

func TestNeverSendsAndNeverStoresBadAnswers(t *testing.T) {
	var n atomic.Int64
	srv := fakeNode(t, &n)
	defer srv.Close()
	dir := t.TempDir()
	rpc, tp := client(t, srv.URL, dir, false)
	ctx := context.Background()
	var out string
	if err := rpc.Call(ctx, "eth_sendRawTransaction", []any{"0x00"}, &out); err == nil || !strings.Contains(err.Error(), "never sends") {
		t.Fatalf("a send must be refused, got %v", err)
	}
	if n.Load() != 0 || tp.Stats.Refused.Load() != 1 {
		t.Fatalf("the send reached the node (%d calls)", n.Load())
	}
	var r any
	_ = rpc.Call(ctx, "eth_getTransactionReceipt", []any{"0x01"}, &r) // null result: an error for the client
	_ = rpc.Call(ctx, "eth_getTransactionReceipt", []any{"0x01"}, &r)
	if n.Load() != 2 || tp.Len() != 0 {
		t.Fatalf("a null answer was stored (node calls %d, tape %d)", n.Load(), tp.Len())
	}
	tp.Close()
}

func TestCutLastLineIsDropped(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "tape.jsonl"), []byte(`{"k":"aa","v":"0x1"}`+"\n"+`{"k":"bb","v":"0x`), 0o644)
	tp, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer tp.Close()
	if tp.Len() != 1 {
		t.Fatalf("tape has %d entries, want 1", tp.Len())
	}
}

// the aggregate3 codec agrees with internal/multicall (whose bytes are checked against eth_abi)
func TestCodecMatchesMulticallPackage(t *testing.T) {
	cs := []multicall.Call{call("0x00000000000000000000000000000000000000a1", 1, 2, 3, 4, 5), call(mcAddr)}
	data, err := multicall.Encode(cs)
	if err != nil {
		t.Fatal(err)
	}
	got, err := decodeAggregate3(data[4:])
	if err != nil || len(got) != 2 || got[0].target != "00000000000000000000000000000000000000a1" || hex.EncodeToString(got[0].data) != "0102030405" ||
		got[1].target != strings.ToLower(mcAddr[2:]) || len(got[1].data) != 0 {
		t.Fatalf("decode: %v %+v", err, got)
	}
	enc, err := encodeResults([]subAnswer{{OK: true, D: "0x" + strings.Repeat("11", 33)}, {OK: false, D: "0x"}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := multicall.Decode(enc, 2)
	if err != nil || !res[0].OK || len(res[0].Data) != 33 || res[1].OK || len(res[1].Data) != 0 {
		t.Fatalf("multicall.Decode of our encoding: %v %+v", err, res)
	}
}
