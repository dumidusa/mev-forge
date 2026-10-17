// liqbot: the Base liquidation bot (Morpho Blue + Aave V3).
//
// Phase 0: only `doctor` exists. It proves the machine, keys, RPC, indexer,
// contract addresses and event topics are ready before Week 1 code is built
// on top of them. It never sends a transaction.
package main

import (
	"fmt"
	"os"
)

func usage() {
	fmt.Fprintln(os.Stderr, `usage:
  liqbot doctor [--config config/base.json] [--window 43200] [--watch 20s]
      read-only readiness check: env keys, RPC, HyperSync, contracts, event topics, latency`)
	os.Exit(2)
}

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	switch os.Args[1] {
	case "doctor":
		os.Exit(cmdDoctor(os.Args[2:]))
	default:
		usage()
	}
}
