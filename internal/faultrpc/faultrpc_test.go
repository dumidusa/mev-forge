package faultrpc

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dumidu/mev-sim/internal/eth"
)

// node: a tiny JSON-RPC node with a head, per-block nonces and storage (value = the block number asked).
type node struct {
	mu    sync.Mutex
	head  uint64
	calls []string
}

func (n *node) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var q struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params []any           `json:"params"`
	}
	b, _ := io.ReadAll(r.Body)
	json.Unmarshal(b, &q)
	n.mu.Lock()
	n.calls = append(n.calls, string(b))
	head := n.head
	n.mu.Unlock()
	at := func(i int) uint64 { // the block a state read is pinned to
		if len(q.Params) <= i {
			return head
		}
		switch t := q.Params[i].(type) {
		case string:
			if t == "latest" || t == "pending" {
				return head
			}
			var v uint64
			fmt.Sscanf(t, "0x%x", &v)
			return v
		}
		return head
	}
	var res any
	switch q.Method {
	case "eth_blockNumber":
		res = fmt.Sprintf("0x%x", head)
	case "eth_getTransactionCount", "eth_getBalance": // the value IS the block it was read at
		res = fmt.Sprintf("0x%x", at(1))
	case "eth_getStorageAt":
		res = fmt.Sprintf("0x%064x", at(2))
	case "eth_getBlockByNumber":
		res = map[string]any{"number": fmt.Sprintf("0x%x", at(0)), "hash": fmt.Sprintf("0x%064x", at(0))}
	case "eth_getBlockByHash":
		var v uint64
		fmt.Sscanf(q.Params[0].(string), "0x%x", &v)
		res = map[string]any{"number": fmt.Sprintf("0x%x", v), "hash": q.Params[0]}
	case "eth_getTransactionReceipt":
		res = map[string]any{"blockNumber": fmt.Sprintf("0x%x", head), "status": "0x1"}
	default:
		res = "0x1"
	}
	json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": q.ID, "result": res})
}

func setup(t *testing.T, p *Proxy) (*node, string) {
	t.Helper()
	n := &node{head: 100}
	up := httptest.NewServer(n)
	t.Cleanup(up.Close)
	p.Upstream = up.URL
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	return n, srv.URL
}

func post(t *testing.T, url, method, params string) (int, string) {
	t.Helper()
	resp, err := http.Post(url, "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":7,"method":"`+method+`","params":`+params+`}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestEveryNthRequestGetsItsFault(t *testing.T) {
	p := &Proxy{Every429: 2, Every402: 5}
	_, url := setup(t, p)
	var codes []int
	for i := 0; i < 10; i++ {
		c, body := post(t, url, "eth_blockNumber", "[]")
		codes = append(codes, c)
		if c == 402 && strings.HasPrefix(strings.TrimSpace(body), "{") {
			t.Fatalf("a 402 must be a TEXT page (the 2026-11-14 quota case), got JSON: %s", body)
		}
	}
	// request 5 is both: the rarer fault wins; 10 = 402 too
	want := []int{200, 429, 200, 429, 402, 429, 200, 429, 200, 402}
	if fmt.Sprint(codes) != fmt.Sprint(want) {
		t.Fatalf("codes %v, want %v", codes, want)
	}
	st := p.Stats()
	if st.Requests != 10 || st.H429 != 4 || st.H402 != 2 || st.Passed != 4 {
		t.Fatalf("stats %+v", st)
	}
}

func TestHangGivesNoAnswerUntilTheClientGivesUp(t *testing.T) {
	p := &Proxy{EveryHang: 1, Hang: 5 * time.Second}
	_, url := setup(t, p)
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", url, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"eth_blockNumber","params":[]}`))
	t0 := time.Now()
	_, err := http.DefaultClient.Do(req)
	if err == nil || time.Since(t0) > 2*time.Second {
		t.Fatalf("hang: err %v after %s, want the client's own timeout", err, time.Since(t0))
	}
	if p.Stats().Hung != 1 {
		t.Fatalf("stats %+v", p.Stats())
	}
}

func TestOnlyChoosesWhichMethodsAreFaulted(t *testing.T) {
	p := &Proxy{Every429: 1, Only: func(m string) bool { return m == "eth_call" }}
	_, url := setup(t, p)
	if c, _ := post(t, url, "eth_blockNumber", "[]"); c != 200 {
		t.Fatalf("a method outside Only was faulted: %d", c)
	}
	if c, _ := post(t, url, "eth_call", "[{},\"latest\"]"); c != 429 {
		t.Fatalf("eth_call not faulted: %d", c)
	}
}

// the lagging node: 30 blocks behind. "latest" reads answer OLD state (old nonce, old storage) without any
// error; a block it has not seen is "header not found" (the client's X14 path); a receipt of a newer block
// does not exist yet.
func TestLaggingNodeAnswersOldStateAndDoesNotKnowNewBlocks(t *testing.T) {
	p := &Proxy{Lag: 30}
	n, url := setup(t, p)
	n.head = 1000
	for _, x := range []struct{ method, params, want string }{
		{"eth_blockNumber", "[]", `"0x3ca"`}, // 970
		{"eth_getTransactionCount", `["0xabc","latest"]`, `"0x3ca"`},
		{"eth_getTransactionCount", `["0xabc","pending"]`, `"0x3ca"`},
		{"eth_getStorageAt", `["0xabc","0x1","latest"]`, `"0x00000000000000000000000000000000000000000000000000000000000003ca"`},
		{"eth_getBalance", `["0xabc","latest"]`, `"0x3ca"`},
		{"eth_getTransactionCount", `["0xabc","0x3c0"]`, `"0x3c0"`}, // an old block it has: as asked
	} {
		_, body := post(t, url, x.method, x.params)
		if !strings.Contains(body, `"result":`+x.want) {
			t.Fatalf("%s %s -> %s, want result %s", x.method, x.params, body, x.want)
		}
	}
	for _, x := range []struct{ method, params string }{
		{"eth_getTransactionCount", `["0xabc","0x3e8"]`}, // block 1000: Settle's read (AUDIT A4-3)
		{"eth_call", `[{},{"blockHash":"0x00000000000000000000000000000000000000000000000000000000000003e8"}]`},
		{"eth_getLogs", `[{"blockHash":"0x00000000000000000000000000000000000000000000000000000000000003e8"}]`},
		{"eth_getLogs", `[{"fromBlock":"0x3c0","toBlock":"0x3e8"}]`},
		{"eth_getBlockByNumber", `["0x3e8",false]`},
	} {
		_, body := post(t, url, x.method, x.params)
		if !strings.Contains(body, "header not found") {
			t.Fatalf("%s %s -> %s, want header not found", x.method, x.params, body)
		}
	}
	if _, body := post(t, url, "eth_getBlockByNumber", `["latest",false]`); !strings.Contains(body, `"number":"0x3ca"`) {
		t.Fatalf("latest block: %s", body)
	}
	if _, body := post(t, url, "eth_getTransactionReceipt", `["0x01"]`); !strings.Contains(body, `"result":null`) {
		t.Fatalf("a receipt of block 1000 on a node at 970: %s", body)
	}
	if st := p.Stats(); st.Stale == 0 || st.Unknown == 0 {
		t.Fatalf("stats %+v", st)
	}
	// Floor: never behind this block (a fork has no older local state)
	p.Floor = 990
	if _, body := post(t, url, "eth_blockNumber", "[]"); !strings.Contains(body, `"0x3de"`) {
		t.Fatalf("floor: %s", body)
	}
}

// what the bot's client makes of it: a 429 and a 402 text page on the main URL move the call to the pool.
func TestTheClientOverflowsToThePoolOnInjectedFaults(t *testing.T) {
	main := &Proxy{Every429: 2, Every402: 3}
	_, mainURL := setup(t, main)
	clean := &Proxy{}
	_, poolURL := setup(t, clean)
	c := eth.NewClient(mainURL)
	c.Pool, c.PoolOverflow = []string{poolURL}, true
	c.MaxRetries, c.MaxThrottleRetries = 1, 2
	c.BaseThrottleWait, c.MaxThrottleWait = time.Millisecond, 5*time.Millisecond
	for i := 0; i < 12; i++ {
		if _, err := c.BlockNumber(context.Background()); err != nil {
			t.Fatalf("call %d failed although the pool is healthy: %v", i, err)
		}
	}
	if clean.Stats().Passed == 0 {
		t.Fatal("nothing overflowed to the pool")
	}
}
