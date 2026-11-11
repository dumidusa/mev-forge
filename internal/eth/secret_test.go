package eth_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"

	"github.com/dumidu/mev-sim/internal/eth"
)

// AUDIT A8-1: provider URLs hold the API key (path or ?dkey=). net/http quotes the whole URL in its errors
// (`Post "https://host/v2/<key>": dial tcp ...`), and those errors are printed to stdout, CSVs and alerts.
// An error of the client must never carry the URL; the cause must stay (errors.Is still works).
func TestTransportErrorNeverCarriesTheURL(t *testing.T) {
	dead := httptest.NewServer(http.NotFoundHandler())
	base := dead.URL
	dead.Close() // nothing listens there any more: connection refused

	c := eth.NewClient(base + "/v2/PRIMARYKEY111?dkey=QUERYKEY222")
	c.Fallback = []string{base + "/rpc/FALLBACKKEY333"}
	c.MaxRetries = 0
	_, err := c.ChainID(context.Background())
	if err == nil {
		t.Fatal("a dead endpoint must fail")
	}
	for _, secret := range []string{"PRIMARYKEY111", "QUERYKEY222", "FALLBACKKEY333"} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("the URL (with its key %s) is inside the error: %v", secret, err)
		}
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		t.Fatalf("the cause must stay in the chain: %v", err)
	}
}
