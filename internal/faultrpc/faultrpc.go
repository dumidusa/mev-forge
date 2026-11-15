// Package faultrpc is a JSON-RPC proxy that fails ON PURPOSE, for drills (`liqbot drill`). It sits between the
// bot's RPC clients and a local node and plays the failures the live nights showed:
//
//	429         HTTP 429 (a free plan's rate limit)                      -> eth.Client: next endpoint / short wait
//	402 text    HTTP 402 + a text page, not JSON (quota used up)         -> eth.Client: endpoint benched 30 min
//	hang        no answer until the caller gives up                      -> the caller's own deadline
//	lag         a node N blocks behind: "latest" reads answer OLD state  -> silently wrong nonce / storage;
//	            (no error!), a newer block is "header not found"           the code must not trust it
//
// Faults come by request number (every Nth), so a drill is the same on every run.
package faultrpc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Stats counts what the proxy did.
type Stats struct {
	Requests int64 // all requests seen
	Passed   int64 // answered by the upstream node (fresh or stale)
	H429     int64
	H402     int64
	Hung     int64
	Stale    int64 // "latest" reads answered at an older block (lag)
	Unknown  int64 // "header not found" / null receipt for a block the lagging node has not seen
}

// Proxy forwards JSON-RPC to Upstream, with faults. The zero value forwards everything.
type Proxy struct {
	Upstream string
	// every Nth request (1-based count over the requests Only allows) gets the fault; 0 = never.
	// When several match the same request: hang, then 402, then 429.
	Every429, Every402, EveryHang int
	Hang                          time.Duration // how long a hung request is held (0 = 30 s); it ends early when the caller hangs up
	Only                          func(method string) bool
	// Lag > 0: this node is Lag blocks behind the upstream head (never below Floor).
	Lag, Floor uint64
	HTTP       *http.Client

	n                                                atomic.Int64
	requests, passed, h429, h402, hung, stale, unkwn atomic.Int64
	mu                                               sync.Mutex
	hashNum                                          map[string]uint64
	off                                              atomic.Bool
}

// Off switches every fault off (lag included) or on again: the drill's own bookkeeping reads through a clean path.
func (p *Proxy) Off(off bool) { p.off.Store(off) }

func (p *Proxy) Stats() Stats {
	return Stats{Requests: p.requests.Load(), Passed: p.passed.Load(), H429: p.h429.Load(), H402: p.h402.Load(),
		Hung: p.hung.Load(), Stale: p.stale.Load(), Unknown: p.unkwn.Load()}
}

func (p *Proxy) client() *http.Client {
	if p.HTTP != nil {
		return p.HTTP
	}
	return http.DefaultClient
}

type rpcReq struct {
	ID     json.RawMessage   `json:"id"`
	Method string            `json:"method"`
	Params []json.RawMessage `json:"params"`
}

func (p *Proxy) upstream(r *http.Request, body []byte) (int, []byte, error) {
	req, err := http.NewRequestWithContext(r.Context(), "POST", p.Upstream, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.client().Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, b, err
}

// ask sends one call of the proxy's own to the upstream node.
func (p *Proxy) ask(r *http.Request, method, params string, out any) error {
	_, b, err := p.upstream(r, []byte(`{"jsonrpc":"2.0","id":1,"method":"`+method+`","params":`+params+`}`))
	if err != nil {
		return err
	}
	var resp struct {
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(b, &resp); err != nil {
		return err
	}
	return json.Unmarshal(resp.Result, out)
}

func qty(s string) (uint64, bool) {
	v, err := strconv.ParseUint(strings.TrimPrefix(s, "0x"), 16, 64)
	return v, err == nil && strings.HasPrefix(s, "0x")
}

// lagHead: the head this node pretends to be at.
func (p *Proxy) lagHead(r *http.Request) (uint64, error) {
	var h string
	if err := p.ask(r, "eth_blockNumber", "[]", &h); err != nil {
		return 0, err
	}
	head, _ := qty(h)
	at := uint64(0)
	if head > p.Lag {
		at = head - p.Lag
	}
	return max(at, min(p.Floor, head)), nil
}

func (p *Proxy) numberOf(r *http.Request, hash string) (uint64, bool) {
	p.mu.Lock()
	n, ok := p.hashNum[strings.ToLower(hash)]
	p.mu.Unlock()
	if ok {
		return n, true
	}
	var blk struct {
		Number string `json:"number"`
	}
	if err := p.ask(r, "eth_getBlockByHash", `["`+hash+`",false]`, &blk); err != nil {
		return 0, false
	}
	n, ok = qty(blk.Number)
	if ok {
		p.mu.Lock()
		if p.hashNum == nil || len(p.hashNum) > 10_000 {
			p.hashNum = map[string]uint64{}
		}
		p.hashNum[strings.ToLower(hash)] = n
		p.mu.Unlock()
	}
	return n, ok
}

// tagAt: which parameter holds the block tag of a state read.
var tagAt = map[string]int{"eth_getTransactionCount": 1, "eth_getBalance": 1, "eth_getCode": 1, "eth_call": 1,
	"eth_getStorageAt": 2, "eth_getBlockByNumber": 0, "eth_estimateGas": 1}

// lagged rewrites a request for a node at block `at`. unknown = the node has not seen the block asked for.
func (p *Proxy) lagged(r *http.Request, q *rpcReq, at uint64) (body []byte, unknown, stale bool) {
	hexAt, _ := json.Marshal(fmt.Sprintf("0x%x", at))
	beyond := func(raw json.RawMessage) (isLatest, tooNew bool) {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			if s == "latest" || s == "pending" || s == "safe" || s == "finalized" {
				return true, false
			}
			n, ok := qty(s)
			return false, ok && n > at
		}
		var o struct {
			BlockHash   string `json:"blockHash"`
			BlockNumber string `json:"blockNumber"`
		}
		if json.Unmarshal(raw, &o) == nil {
			if o.BlockHash != "" {
				n, ok := p.numberOf(r, o.BlockHash)
				return false, !ok || n > at
			}
			if n, ok := qty(o.BlockNumber); ok {
				return false, n > at
			}
		}
		return false, false
	}
	switch q.Method {
	case "eth_getLogs":
		var f struct {
			BlockHash string `json:"blockHash"`
			ToBlock   string `json:"toBlock"`
		}
		if len(q.Params) > 0 && json.Unmarshal(q.Params[0], &f) == nil {
			if f.BlockHash != "" {
				n, ok := p.numberOf(r, f.BlockHash)
				return nil, !ok || n > at, false
			}
			if n, ok := qty(f.ToBlock); ok && n > at {
				return nil, true, false
			}
			if f.ToBlock == "" || f.ToBlock == "latest" || f.ToBlock == "pending" {
				var m map[string]json.RawMessage
				json.Unmarshal(q.Params[0], &m)
				m["toBlock"] = hexAt
				q.Params[0], _ = json.Marshal(m)
				stale = true
			}
		}
	case "eth_getBlockByHash":
		var h string
		if len(q.Params) > 0 && json.Unmarshal(q.Params[0], &h) == nil {
			if n, ok := p.numberOf(r, h); !ok || n > at {
				return nil, true, false
			}
		}
	default:
		i, ok := tagAt[q.Method]
		if !ok {
			break
		}
		for len(q.Params) <= i { // no tag given = latest
			if len(q.Params) < i {
				return nil, false, false // malformed: let the node answer
			}
			q.Params = append(q.Params, json.RawMessage(`"latest"`))
		}
		latest, tooNew := beyond(q.Params[i])
		if tooNew {
			return nil, true, false
		}
		if latest {
			q.Params[i] = hexAt
			stale = true
		}
	}
	body, _ = json.Marshal(map[string]any{"jsonrpc": "2.0", "id": q.ID, "method": q.Method, "params": q.Params})
	return body, false, stale
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 32<<20))
	p.requests.Add(1)
	var q rpcReq
	single := json.Unmarshal(body, &q) == nil && q.Method != ""
	if p.off.Load() || !single {
		p.forward(w, r, body)
		return
	}
	if p.Only == nil || p.Only(q.Method) {
		n := int(p.n.Add(1))
		hit := func(every int) bool { return every > 0 && n%every == 0 }
		switch {
		case hit(p.EveryHang):
			p.hung.Add(1)
			d := p.Hang
			if d <= 0 {
				d = 30 * time.Second
			}
			select {
			case <-r.Context().Done():
			case <-time.After(d):
			}
			if hj, ok := w.(http.Hijacker); ok { // no answer at all: cut the connection
				if c, _, err := hj.Hijack(); err == nil {
					c.Close()
					return
				}
			}
			w.WriteHeader(http.StatusGatewayTimeout)
			return
		case hit(p.Every402):
			p.h402.Add(1)
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusPaymentRequired)
			io.WriteString(w, "Payment Required: your plan's request quota is used up (drill)\n")
			return
		case hit(p.Every429):
			p.h429.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			io.WriteString(w, `{"jsonrpc":"2.0","error":{"code":429,"message":"rate limit exceeded (drill)"}}`)
			return
		}
	}
	if p.Lag == 0 {
		p.forward(w, r, body)
		return
	}
	at, err := p.lagHead(r)
	if err != nil {
		http.Error(w, "drill proxy: upstream: "+err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	reply := func(v string) { fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,%s}`, orNull(q.ID), v) }
	switch q.Method {
	case "eth_blockNumber":
		p.stale.Add(1)
		p.passed.Add(1)
		reply(fmt.Sprintf(`"result":"0x%x"`, at))
		return
	case "eth_getTransactionReceipt", "eth_getTransactionByHash":
		status, b, err := p.upstream(r, body)
		if err != nil {
			http.Error(w, "drill proxy: upstream: "+err.Error(), http.StatusBadGateway)
			return
		}
		var resp struct {
			Result *struct {
				BlockNumber string `json:"blockNumber"`
			} `json:"result"`
		}
		if json.Unmarshal(b, &resp) == nil && resp.Result != nil {
			if n, ok := qty(resp.Result.BlockNumber); ok && n > at {
				p.unkwn.Add(1)
				reply(`"result":null`)
				return
			}
		}
		p.passed.Add(1)
		w.WriteHeader(status)
		w.Write(b)
		return
	}
	nb, unknown, stale := p.lagged(r, &q, at)
	if unknown {
		p.unkwn.Add(1)
		reply(`"error":{"code":-32000,"message":"header not found"}`)
		return
	}
	if stale {
		p.stale.Add(1)
	}
	if nb == nil {
		nb = body
	}
	p.forward(w, r, nb)
}

func orNull(id json.RawMessage) string {
	if len(id) == 0 {
		return "null"
	}
	return string(id)
}

func (p *Proxy) forward(w http.ResponseWriter, r *http.Request, body []byte) {
	status, b, err := p.upstream(r, body)
	if err != nil {
		http.Error(w, "drill proxy: upstream: "+err.Error(), http.StatusBadGateway)
		return
	}
	p.passed.Add(1)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(b)
}
