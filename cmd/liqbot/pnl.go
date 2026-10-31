package main

// W6.3: `liqbot pnl` prints the live money per UTC day x market from the ledger the live loop writes
// (data/pnl_<chain>.csv, one row per finished tx) + the W6.4 clean-days line. Offline: no RPC, no keys.

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/dumidu/mev-sim/internal/pnl"
)

func pnlPath(chain string) string { return filepath.Join("data", "pnl_"+chain+".csv") }

func cmdPnl(args []string) int {
	fs := flag.NewFlagSet("pnl", flag.ExitOnError)
	chainName := fs.String("chain", "base", "chain whose ledger to read")
	path := fs.String("ledger", "", "ledger file (default data/pnl_<chain>.csv)")
	days := fs.Int("days", 0, "only the last N UTC days (0 = all)")
	_ = fs.Parse(args)
	if *path == "" {
		*path = pnlPath(*chainName)
	}
	rows, err := pnl.Load(*path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "pnl:", err)
		return 1
	}
	var since time.Time
	if *days > 0 {
		y, m, d := time.Now().UTC().AddDate(0, 0, 1-*days).Date()
		since = time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	}
	fmt.Printf("ledger %s (%d txs)\n", *path, len(rows))
	pnl.Summarize(rows, since).Write(os.Stdout, nil)
	return 0
}
