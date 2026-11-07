package chain

import (
	"context"
	"fmt"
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

// 2026-11-07 (dRPC free plan): refusals in a row switch a stream to a quiet 10-minute retry; any other error,
// or a session that was healthy for a while, resets the count.
func TestNextWaitRefusals(t *testing.T) {
	r := 0
	lim := fmt.Errorf("rpc error: You reached free plan rate limit, please upgrade to paid plan")
	d, show := nextWait(lim, time.Second, 2*time.Second, &r)
	if d != 2*time.Second || !show || r != 1 {
		t.Fatalf("1st refusal: %v %v %d", d, show, r)
	}
	nextWait(fmt.Errorf("rpc error: Subscription limit exceeded"), time.Second, 4*time.Second, &r)
	d, show = nextWait(fmt.Errorf("rpc error: Unsupported subscription"), time.Second, 8*time.Second, &r)
	if d != refusalBackoff || !show || r != 3 {
		t.Fatalf("3rd refusal must switch to the back-off and log once: %v %v %d", d, show, r)
	}
	d, show = nextWait(lim, time.Second, 8*time.Second, &r)
	if d != refusalBackoff || show {
		t.Fatalf("4th refusal: quiet back-off, got %v %v", d, show)
	}
	d, show = nextWait(fmt.Errorf("dial: connection reset"), time.Second, 8*time.Second, &r)
	if r != 0 || d != 8*time.Second || !show {
		t.Fatalf("a normal error resets: %v %v %d", d, show, r)
	}
	d, _ = nextWait(lim, 2*time.Minute, 8*time.Second, &r)
	if r != 0 || d != 500*time.Millisecond {
		t.Fatalf("a long healthy session is not a refusal: %v %d", d, r)
	}
	if refused(nil) || !refused(fmt.Errorf("the method eth_subscribe does not exist/is not available")) {
		t.Fatal("refused()")
	}
}
