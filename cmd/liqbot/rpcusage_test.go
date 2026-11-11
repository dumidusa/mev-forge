package main

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestUsageSinceAndPrint(t *testing.T) {
	// hand-made: 10 min live; baseline (discovery) calls are subtracted
	base := map[string]int64{"eth_getLogs": 100}
	use := []methodUse{}
	for m, n := range map[string]int64{"eth_call": 600, "eth_getLogs": 300, "eth_blockNumber": 50} {
		if d := n - base[m]; d > 0 {
			use = append(use, methodUse{m, d, d * cuOf(m)})
		}
	}
	// what usageSince must return for these numbers, sorted by CU: getLogs 200 x 75 = 15,000 · call 600 x 26 =
	// 15,600 · blockNumber 50 x 10 = 500  -> call, getLogs, blockNumber
	got := sortUse(use)
	if got[0].Method != "eth_call" || got[1].Method != "eth_getLogs" || got[1].Calls != 200 || got[2].CU != 500 {
		t.Fatalf("order / numbers %+v", got)
	}
	var buf bytes.Buffer
	printUsage(&buf, got, 10*time.Minute)
	out := buf.String()
	// total CU 31,100 in 10 min -> x144 per day = 4,478,400 ≈ 4.5M/day = 4.5x the free 1.0M/day
	for _, want := range []string{"850 HTTP calls", "85/min", "≈ 4.5M Alchemy CU/day", "4.5x the free tier",
		"eth_call", "50.2% of CU", "≈ 2.25M CU/day"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	buf.Reset()
	printUsage(&buf, nil, time.Minute)
	if buf.Len() != 0 {
		t.Fatal("no calls -> no lines")
	}
	if cuOf("eth_unknownThing") != 26 || cuOf("eth_chainId") != 0 {
		t.Fatal("cu defaults")
	}
}

func TestCheckChainIDs(t *testing.T) {
	old := chainIDOf
	defer func() { chainIDOf = old }()
	chainIDOf = func(_ context.Context, url string) (uint64, error) {
		switch url {
		case "https://base":
			return 8453, nil
		case "https://hyper":
			return 999, nil
		}
		return 0, errors.New("429 capacity")
	}
	if w, err := checkChainIDs(context.Background(), 8453, map[string]string{"rpc": "https://base", "rpc2": ""}); err != nil || len(w) != 0 {
		t.Fatalf("good + empty: %v %v", w, err)
	}
	_, err := checkChainIDs(context.Background(), 999, map[string]string{"rpc": "https://hyper", "rpc2": "https://base"})
	if err == nil || !strings.Contains(err.Error(), "rpc2 serves chain 8453, this config is chain 999") {
		t.Fatalf("a Base RPC2 on HyperEVM must stop the bot: %v", err)
	}
	w, err := checkChainIDs(context.Background(), 8453, map[string]string{"rpc": "https://out-of-credits", "rpc2": "https://base"})
	if err != nil || len(w) != 1 || !strings.Contains(w[0], "rpc: eth_chainId failed") {
		t.Fatalf("an unreachable primary only warns (RPC2 carries the bot): %v %v", w, err)
	}
}

// AUDIT A8-1, the real caller: detect checks RANGE_RPC_URL (a 2nd free key, not in cfg.Redact) at start and
// prints the warning. A dead endpoint's warning must not carry the key.
func TestChainIDWarningHidesTheKey(t *testing.T) {
	dead := httptest.NewServer(http.NotFoundHandler())
	u := dead.URL + "/RANGEKEY444"
	dead.Close()
	warn, err := checkChainIDs(context.Background(), 8453, map[string]string{"RANGE_RPC_URL": u})
	if err != nil || len(warn) != 1 {
		t.Fatalf("a dead endpoint is one warning: %v %v", warn, err)
	}
	if strings.Contains(warn[0], "RANGEKEY444") {
		t.Fatalf("the key is printed: %s", warn[0])
	}
}
