package pricecheck

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCurrentAndCheck(t *testing.T) {
	var asked string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = r.URL.Path
		json.NewEncoder(w).Encode(map[string]any{"coins": map[string]any{
			"base:0x0000000000000000000000000000000000000001": map[string]any{"price": 1.0, "symbol": "USDC", "confidence": 0.99},
			"base:0x0000000000000000000000000000000000000002": map[string]any{"price": 2400.0, "symbol": "WETH", "confidence": 0.99},
		}})
	}))
	defer srv.Close()
	c := New("base")
	c.URL = srv.URL
	var usdc, weth, fake Addr
	usdc[19], weth[19], fake[19] = 1, 2, 3
	ps, err := c.Current(context.Background(), []Addr{usdc, weth, fake})
	if err != nil || len(ps) != 2 || ps[weth].USD != 2400 {
		t.Fatalf("%v %v", ps, err)
	}
	if !strings.Contains(asked, "/prices/current/base:0x0000000000000000000000000000000000000001,base:") {
		t.Errorf("path %s", asked)
	}
	// oracle 2500 USDC per WETH vs DefiLlama 2400: 4.2% off -> OK
	if v := Check(2500, ps[weth], ps[usdc], true, true); !v.OK || v.Implied != 2500 {
		t.Errorf("%+v", v)
	}
	// oracle 3100 vs 2400: 29% off -> excluded (Stage 1: > 25%)
	if v := Check(3100, ps[weth], ps[usdc], true, true); v.OK || !strings.Contains(v.Reason, "29% off") {
		t.Errorf("%+v", v)
	}
	if v := Check(1, ps[fake], ps[usdc], false, true); v.OK || v.Reason != "collateral not listed on DefiLlama" {
		t.Errorf("%+v", v)
	}
}
