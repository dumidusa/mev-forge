package hypersync

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dumidu/mev-sim/internal/eth"
)

func TestGetLogsObjectFormRetryAndFilter(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 { // first try: server error -> client must retry
			w.WriteHeader(503)
			return
		}
		var q query
		json.NewDecoder(r.Body).Decode(&q)
		if q.ToBlock != 21 || len(q.Logs[0].Topics) != 2 || len(q.Logs[0].Topics[1]) != 0 {
			t.Errorf("query %+v", q)
		}
		// "data" as a single object, numbers as hex strings and ints, a log outside the range
		w.Write([]byte(`{"data":{"logs":[
		  {"block_number":"0xa","log_index":3,"transaction_index":"0x1","transaction_hash":"0xAB","address":"0xCD",
		   "topic0":"0xT0","topic1":"0xT1","topic2":null,"data":"0x01"},
		  {"block_number":99,"log_index":0,"address":"0xcd","topic0":"0xt0","data":"0x"}]},
		  "next_block":21,"archive_height":20}`))
	}))
	defer srv.Close()
	c := New(srv.URL, "x")
	c.MaxRetries = 2
	logs, err := c.GetLogs(context.Background(), eth.LogFilter{FromBlock: 5, ToBlock: 20, Topics: [][]string{{"0xt0"}, nil}})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("calls %d, want 2 (one retry)", calls)
	}
	if len(logs) != 1 {
		t.Fatalf("logs %+v", logs)
	}
	l := logs[0]
	if l.BlockNumber != 10 || l.LogIndex != 3 || l.TxIndex != 1 || l.Address != "0xcd" || l.TxHash != "0xab" ||
		len(l.Topics) != 2 || l.Topics[1] != "0xt1" || len(l.Data) != 1 {
		t.Fatalf("decoded %+v", l)
	}
}

func TestAuthErrorIsFatal(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(401)
	}))
	defer srv.Close()
	_, err := New(srv.URL, "bad").GetLogs(context.Background(), eth.LogFilter{FromBlock: 1, ToBlock: 2})
	if err == nil || !strings.Contains(err.Error(), "ENVIO_API_TOKEN") || calls != 1 {
		t.Fatalf("err %v after %d calls", err, calls)
	}
}

func TestURL(t *testing.T) {
	if URL(8453) != "https://8453.hypersync.xyz/query" {
		t.Fatal(URL(8453))
	}
}
