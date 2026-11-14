package main

import (
	"context"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/dumidu/mev-sim/internal/multicall"
	"github.com/dumidu/mev-sim/internal/oracle"
	"github.com/dumidu/mev-sim/internal/protocols/morpho"
)

// Review 2026-11-14 (dashboard "read-only"). /state shows each lane's pair: the HTTP goroutine read the scanner's
// token map (detector.meta) while the scanner adds tokens to it when a market is created or gets its first
// borrower (trackMarket). An unsynchronised map read + write is a data race; Go can stop the whole process on it
// ("fatal error: concurrent map read and map write") = the live bot down because a page was open.
// Run with -race: before the fix this test reports the race.
func TestDashboardSymbolsDoNotRaceWithANewMarket(t *testing.T) {
	weth := oracle.Addr{0x42}
	d := &detector{meta: map[oracle.Addr]tokenMeta{weth: {symbol: "WETH", decimals: 18, ok: true}}}
	read := func(_ context.Context, calls []multicall.Call, _ string) ([]multicall.Result, error) {
		return make([]multicall.Result, len(calls)), nil // no answer: the token keeps its address as the symbol
	}
	done := make(chan struct{})
	go func() { // the scanner: 500 new tokens, one market at a time
		defer close(done)
		for i := 0; i < 500; i++ {
			d.learnMeta(context.Background(), read, []oracle.Addr{{0x01, byte(i), byte(i >> 8)}}, "0xhash")
		}
	}()
	for { // the dashboard: /state asks for a lane's symbols
		select {
		case <-done:
			if len(d.meta) != 501 || d.dashSym(morpho.Addr(weth)) != "WETH" {
				t.Fatalf("meta has %d tokens, WETH = %q", len(d.meta), d.dashSym(morpho.Addr(weth)))
			}
			return
		default:
			if got := d.dashSym(morpho.Addr(weth)); got != "WETH" {
				t.Fatalf("symbol %q", got)
			}
		}
	}
}

// Review 2026-11-14 of W6.6: the allowlist must be EXACTLY the aggregators the slot proof passed on. The proof's
// own report (results/60-svr-slot/report.txt, tools/svr_slot_check.py) is the source: every PASS row is listed,
// nothing else is (the two aggregators without a secondary update stay out), and the file's slot / bits are the
// ones the predicate watches (loadSVRProven refuses anything else).
func TestSVRAllowlistIsExactlyTheProofsPassRows(t *testing.T) {
	allow, _, err := loadSVRProven("../../config/base_svr_slot_proven.json")
	if err != nil {
		t.Fatal(err)
	}
	rep, err := os.ReadFile("../../results/60-svr-slot/report.txt")
	if err != nil {
		t.Fatal(err)
	}
	row := regexp.MustCompile(`(?m)^\s*(0x[0-9a-fA-F]{40})\s+block\s+\d+\s+round\s+\d+\s+PASS\b`)
	var pass []string
	for _, m := range row.FindAllStringSubmatch(string(rep), -1) {
		pass = append(pass, strings.ToLower(m[1]))
	}
	var listed []string
	for a := range allow {
		listed = append(listed, strings.ToLower(a.String()))
	}
	sort.Strings(pass)
	sort.Strings(listed)
	if len(pass) != 10 || strings.Join(pass, ",") != strings.Join(listed, ",") {
		t.Fatalf("allowlist != PASS rows of results/60:\n  PASS   %v\n  listed %v", pass, listed)
	}
	// a file that names another slot or other bits is refused: the allowlist proves THIS predicate only
	for name, body := range map[string]string{
		"slot":  `{"slot": 17, "bits": "80..111", "aggregators": ["0x05c84a58fe042275b37db038baacd15f410c7bb0"]}`,
		"bits":  `{"slot": 13, "bits": "48..79", "aggregators": ["0x05c84a58fe042275b37db038baacd15f410c7bb0"]}`,
		"empty": `{"slot": 13, "bits": "80..111", "aggregators": []}`,
	} {
		f := t.TempDir() + "/proven.json"
		if err := os.WriteFile(f, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := loadSVRProven(f); err == nil {
			t.Fatalf("wrong %s: the allowlist file must be refused", name)
		}
	}
}
