package chain

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// A fake node: answers eth_subscribe, sends two heads, then drops the
// connection. The client must reconnect and keep streaming.
func TestWSHeadsReconnects(t *testing.T) {
	var conns atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		n := conns.Add(1)
		ctx := r.Context()
		if _, req, err := c.Read(ctx); err != nil || !strings.Contains(string(req), `"newHeads"`) {
			t.Errorf("subscribe request %q err %v", req, err)
			return
		}
		c.Write(ctx, websocket.MessageText, []byte(`{"jsonrpc":"2.0","id":1,"result":"0xsub"}`))
		for i := int32(0); i < 2; i++ {
			num := 10*n + i // conn 1: 10,11  conn 2: 20,21
			c.Write(ctx, websocket.MessageText, []byte(`{"jsonrpc":"2.0","method":"eth_subscription","params":{"subscription":"0xsub","result":{"number":"0x`+
				strings.TrimLeft(hex(uint64(num)), "0")+`","hash":"0xh","parentHash":"0xp","timestamp":"0x1"}}}`))
		}
		c.Write(ctx, websocket.MessageText, []byte(`{"jsonrpc":"2.0","method":"eth_subscription","params":{"subscription":"0xother","result":{}}}`))
		// return = connection dropped
	}))
	defer srv.Close()

	out := make(chan Header, 16)
	w := &WSHeads{URL: "ws" + strings.TrimPrefix(srv.URL, "http"), Out: out, Stale: 2 * time.Second,
		Logf: func(string, ...any) {}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go w.Run(ctx)

	var got []uint64
	for len(got) < 4 {
		select {
		case h := <-out:
			if h.SeenAt.IsZero() {
				t.Fatal("SeenAt not set")
			}
			got = append(got, h.Number)
		case <-ctx.Done():
			t.Fatalf("timeout, got %v", got)
		}
	}
	if !eq(got, 10, 11, 20, 21) {
		t.Fatalf("got %v", got)
	}
	cancel()
	if w.Reconnects.Load() < 1 {
		t.Fatalf("reconnects %d", w.Reconnects.Load())
	}
}

func hex(n uint64) string {
	const d = "0123456789abcdef"
	s := ""
	for ; n > 0; n /= 16 {
		s = string(d[n%16]) + s
	}
	return "0" + s
}
