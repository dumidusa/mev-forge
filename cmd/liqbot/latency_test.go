package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMeasure(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(5 * time.Millisecond)
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":"0x2105"}`))
	}))
	defer srv.Close()
	// the test server's own certificate is trusted through its client TLS config
	r := measureWith(context.Background(), latTarget{name: "x", url: srv.URL}, 4, srv.Client().Transport.(*http.Transport).TLSClientConfig)
	if r.err != nil || len(r.tcp) != 5 || len(r.warm) != 4 || !strings.Contains(r.status, "0x2105") {
		t.Fatalf("%+v", r)
	}
	if p50, _, _ := pct(r.warm); p50 < 5*time.Millisecond {
		t.Fatalf("warm p50 %s must include the 5 ms answer time", p50)
	}
	if r.first < r.warm[0] && r.tlsT == 0 {
		t.Fatal("the first call pays TLS")
	}
	s := redactURL(`Post "https://x.g.alchemy.com/v2/SECRETKEY": eof`, latTarget{url: "https://x.g.alchemy.com/v2/SECRETKEY", secret: true})
	if strings.Contains(s, "SECRETKEY") {
		t.Fatal(s)
	}
}
