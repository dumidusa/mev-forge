package chain

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// A fake Flashblocks node: checks the pendingLogs subscribe request (method + topic filter),
// sends 2 logs (the 2nd without block number / hash, as a pending log may be), then drops the
// connection. The client must parse both, count bytes, and reconnect.
func TestWSPendingLogs(t *testing.T) {
	const topic = "0x0559884fd3a460db3073b7fc896cc77986f16e378210ded43186175bf646fc5f"
	var conns atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		n := conns.Add(1)
		ctx := r.Context()
		_, req, err := c.Read(ctx)
		var sub struct {
			Method string `json:"method"`
			Params []json.RawMessage
		}
		if err != nil || json.Unmarshal(req, &sub) != nil || sub.Method != "eth_subscribe" || len(sub.Params) != 2 ||
			string(sub.Params[0]) != `"pendingLogs"` || !strings.Contains(string(sub.Params[1]), topic) {
			t.Errorf("subscribe request %s err %v", req, err)
			return
		}
		c.Write(ctx, websocket.MessageText, []byte(`{"jsonrpc":"2.0","id":1,"result":"0xsub"}`))
		c.Write(ctx, websocket.MessageText, []byte(`{"jsonrpc":"2.0","method":"eth_subscription","params":{"subscription":"0xsub","result":`+
			`{"address":"0xAA","topics":["`+topic+`"],"data":"0x01","blockNumber":"0x10","blockHash":"0xBB","transactionHash":"0xT`+
			string(rune('0'+n))+`","transactionIndex":"0x5","logIndex":"0x2","removed":false}}}`))
		c.Write(ctx, websocket.MessageText, []byte(`{"jsonrpc":"2.0","method":"eth_subscription","params":{"subscription":"0xsub","result":`+
			`{"address":"0xaa","topics":["`+topic+`"],"data":"0x","blockHash":null,"transactionHash":"0xu","transactionIndex":"0x7"}}}`))
	}))
	defer srv.Close()

	out := make(chan PendingLog, 16)
	w := &WSPendingLogs{URL: "ws" + strings.TrimPrefix(srv.URL, "http"), Topics: [][]string{{topic}}, Out: out,
		Stale: 2 * time.Second, Logf: func(string, ...any) {}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go w.Run(ctx)
	var got []PendingLog
	for len(got) < 4 {
		select {
		case p := <-out:
			got = append(got, p)
		case <-ctx.Done():
			t.Fatalf("timeout, got %d", len(got))
		}
	}
	a, b := got[0].Log, got[1].Log
	if a.Address != "0xaa" || a.BlockNumber != 16 || a.TxIndex != 5 || a.LogIndex != 2 || a.TxHash != "0xt1" || got[0].SeenAt.IsZero() {
		t.Errorf("log 1: %+v", a)
	}
	if b.BlockNumber != 0 || b.BlockHash != "" || b.TxIndex != 7 || b.TxHash != "0xu" {
		t.Errorf("log 2 (pending, no block fields): %+v", b)
	}
	if got[2].Log.TxHash != "0xt2" || w.Reconnects.Load() < 1 || w.Bytes.Load() == 0 || w.Dropped.Load() != 0 {
		t.Errorf("after reconnect: %+v reconnects %d bytes %d dropped %d", got[2].Log, w.Reconnects.Load(), w.Bytes.Load(), w.Dropped.Load())
	}
}

// X9: an address-filtered stream (the book's pools) asks for those contracts only, in a stable order, and an
// empty set never subscribes (no "address" field would mean every contract of the chain).
func TestPendingLogsAddressFilter(t *testing.T) {
	set := []string{"0xbb", "0xaa"}
	w := &WSPendingLogs{Topics: [][]string{{"0x01"}}, Addresses: func() []string { return set }}
	if w.addrs() != "0xaa,0xbb" {
		t.Fatalf("sorted set %q", w.addrs())
	}
	b, err := w.subscribeRequest(strings.Split(w.addrs(), ","))
	if err != nil || !strings.Contains(string(b), `"address":["0xaa","0xbb"]`) || !strings.Contains(string(b), `"topics":[["0x01"]]`) {
		t.Fatalf("%s %v", b, err)
	}
	if b, _ := (&WSPendingLogs{Topics: [][]string{{"0x01"}}}).subscribeRequest(nil); strings.Contains(string(b), "address") {
		t.Fatal("no filter set: topics only (the price stream)")
	}
	set = nil
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := w.session(ctx); err == nil || (!errors.Is(err, errAddrsChanged) && ctx.Err() == nil) {
		t.Fatalf("an empty set must wait, not dial: %v", err)
	}
}
