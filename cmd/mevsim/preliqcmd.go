package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"

	"github.com/dumidu/mev-sim/internal/eth"
	"github.com/dumidu/mev-sim/internal/preliq"
)

// Morpho Blue has the same address on these chains. Factory addresses and
// deployment blocks come from morpho-org/sdks (packages/morpho-ts/src/addresses.ts).
const morphoBlue = "0xbbbbbbbbbb9cc5e90e3b3af64bdaf62c37eeffcb"

type preliqChain struct {
	Factory string
	Start   uint64
}

var preliqChains = map[string]preliqChain{
	"ethereum": {"0x6ff33615e792e35ed1026ea7caccf42d9bf83476", 21414664},
	"base":     {"0x8cd16b62e170ee0ba83d80e1f80e6085367e2aef", 23779056},
	"arbitrum": {"0x635c31b5df1f7efbcbc07e302335ef4230758e3d", 307326238},
	"optimism": {"0x3d05c01ee8e97361b9e19d172128255eae5f98b9", 132139369},
	"polygon":  {"0xedadde37d76c72b98725614d0b41c20fe612d304", 68074185},
}

func cmdPreliq(args []string) int {
	fs := flag.NewFlagSet("preliq", flag.ExitOnError)
	chain := fs.String("chain", "base", "ethereum | base | arbitrum | optimism | polygon | custom (needs --factory, --morpho, --from-block)")
	rpc := fs.String("rpc", "", "RPC URL (or env MEVSIM_RPC_URL). Archive node needed for --event-prices and old --at-block")
	factory := fs.String("factory", "", "override PreLiquidationFactory address")
	morpho := fs.String("morpho", morphoBlue, "Morpho Blue address")
	from := fs.Uint64("from-block", 0, "first block (default: factory deployment)")
	to := fs.Uint64("to-block", 0, "last block (default: latest)")
	at := fs.Uint64("at-block", 0, "snapshot block for positions (default: --to-block)")
	span := fs.Uint64("log-span", 10_000, "starting eth_getLogs block range (halves on provider limits)")
	maxSpan := fs.Uint64("max-log-span", 100_000, "max eth_getLogs block range (use 500 on Alchemy free tier)")
	rps := fs.Float64("rps", 10, "max RPC requests per second (0 = no limit)")
	workers := fs.Int("workers", 8, "parallel eth_calls for the snapshot")
	prices := fs.Bool("event-prices", true, "value past pre-liquidations with the oracle at their block (archive)")
	out := fs.String("out", "", "write CSVs here (default: data/preliq/<chain>)")
	fs.Parse(args)

	cfg := preliq.Config{Morpho: *morpho, To: *to, SnapshotBlock: *at, LogSpan: *span, MaxLogSpan: *maxSpan,
		Workers: *workers, PriceEvents: *prices,
		Logf: func(f string, a ...any) { fmt.Fprintf(os.Stderr, f+"\n", a...) }}
	if c, ok := preliqChains[*chain]; ok {
		cfg.Factory, cfg.From = c.Factory, c.Start
	} else if *chain != "custom" {
		log.Fatalf("unknown --chain %q", *chain)
	}
	if *factory != "" {
		cfg.Factory = *factory
	}
	if *from != 0 {
		cfg.From = *from
	}
	if cfg.Factory == "" {
		log.Fatal("--chain custom needs --factory and --from-block")
	}

	client := eth.NewClient(rpcURL(*rpc))
	client.SetRPS(*rps)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	r, err := preliq.New(client, cfg).Run(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		if eth.IsLogLimit(err) || strings.Contains(err.Error(), "range") {
			fmt.Fprintln(os.Stderr, "hint: lower --max-log-span (e.g. 500 for Alchemy free, 2000 for public RPCs)")
		}
		return 1
	}
	preliq.WriteReport(os.Stdout, *chain, r)

	dir := *out
	if dir == "" {
		dir = filepath.Join("data", "preliq", *chain)
	}
	files, err := preliq.WriteCSVs(dir, r)
	if err != nil {
		fmt.Fprintln(os.Stderr, "csv:", err)
		return 1
	}
	fmt.Printf("csv: %s\n", strings.Join(files, ", "))
	fmt.Printf("rpc: %d requests, %d rate-limited\n", client.Stats.Requests.Load(), client.Stats.Throttled.Load())
	return 0
}
