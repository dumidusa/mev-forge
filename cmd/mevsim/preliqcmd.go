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
	"github.com/dumidu/mev-sim/internal/hypersync"
	"github.com/dumidu/mev-sim/internal/preliq"
)

// Morpho Blue has the same address on these chains. Factory addresses and
// deployment blocks come from morpho-org/sdks (packages/morpho-ts/src/addresses.ts).
const morphoBlue = "0xbbbbbbbbbb9cc5e90e3b3af64bdaf62c37eeffcb"

type preliqChain struct {
	Factory string
	Start   uint64
	ChainID uint64
	Alchemy string // Alchemy URL slug
}

var preliqChains = map[string]preliqChain{
	"ethereum": {"0x6ff33615e792e35ed1026ea7caccf42d9bf83476", 21414664, 1, "eth-mainnet"},
	"base":     {"0x8cd16b62e170ee0ba83d80e1f80e6085367e2aef", 23779056, 8453, "base-mainnet"},
	"arbitrum": {"0x635c31b5df1f7efbcbc07e302335ef4230758e3d", 307326238, 42161, "arb-mainnet"},
	"optimism": {"0x3d05c01ee8e97361b9e19d172128255eae5f98b9", 132139369, 10, "opt-mainnet"},
	"polygon":  {"0xedadde37d76c72b98725614d0b41c20fe612d304", 68074185, 137, "polygon-mainnet"},
}

func cmdPreliq(args []string) int {
	fs := flag.NewFlagSet("preliq", flag.ExitOnError)
	chain := fs.String("chain", "base", "ethereum | base | arbitrum | optimism | polygon | custom (needs --factory, --morpho, --from-block)")
	rpc := fs.String("rpc", "", "RPC URL (default: env MEVSIM_RPC_URL, else Alchemy from env ALCHEMY_KEY). Archive needed for --event-prices")
	logsSrc := fs.String("logs", "auto", "where to read logs: hypersync | rpc | auto (hypersync when ENVIO_API_TOKEN is set)")
	envio := fs.String("envio-token", os.Getenv("ENVIO_API_TOKEN"), "HyperSync token (default: env ENVIO_API_TOKEN)")
	hsURL := fs.String("hypersync-url", os.Getenv("HYPERSYNC_URL"), "HyperSync endpoint (default: https://<chainid>.hypersync.xyz/query)")
	factory := fs.String("factory", "", "override PreLiquidationFactory address")
	morpho := fs.String("morpho", morphoBlue, "Morpho Blue address")
	from := fs.Uint64("from-block", 0, "first block (default: factory deployment)")
	to := fs.Uint64("to-block", 0, "last block (default: latest)")
	at := fs.Uint64("at-block", 0, "snapshot block for positions (default: --to-block)")
	span := fs.Uint64("log-span", 10_000, "starting eth_getLogs block range (halves on provider limits)")
	maxSpan := fs.Uint64("max-log-span", 100_000, "max eth_getLogs block range with --logs rpc (Alchemy free tier: 10)")
	rps := fs.Float64("rps", 10, "max RPC requests per second (0 = no limit)")
	workers := fs.Int("workers", 8, "parallel eth_calls for the snapshot")
	prices := fs.Bool("event-prices", true, "value past pre-liquidations with the oracle at their block (archive)")
	out := fs.String("out", "", "write CSVs here (default: results/03-preliquidations/<chain>)")
	fs.Parse(args)

	cfg := preliq.Config{Morpho: *morpho, To: *to, SnapshotBlock: *at, LogSpan: *span, MaxLogSpan: *maxSpan,
		Workers: *workers, PriceEvents: *prices,
		Logf: func(f string, a ...any) { fmt.Fprintf(os.Stderr, f+"\n", a...) }}
	preset, known := preliqChains[*chain]
	if known {
		cfg.Factory, cfg.From = preset.Factory, preset.Start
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

	url := *rpc
	if url == "" {
		url = os.Getenv("MEVSIM_RPC_URL")
	}
	if url == "" && os.Getenv("ALCHEMY_KEY") != "" && known {
		url = fmt.Sprintf("https://%s.g.alchemy.com/v2/%s", preset.Alchemy, os.Getenv("ALCHEMY_KEY"))
	}
	if url == "" {
		log.Fatal("no RPC: pass --rpc, or set MEVSIM_RPC_URL, or set ALCHEMY_KEY")
	}
	client := eth.NewClient(url)
	client.SetRPS(*rps)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	id, err := client.ChainID(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error: RPC not reachable:", err)
		return 1
	}
	if known && id != preset.ChainID {
		fmt.Fprintf(os.Stderr, "error: --chain %s is chain id %d, but the RPC is chain id %d\n", *chain, preset.ChainID, id)
		return 1
	}

	var chainSrc eth.Chain = client
	var hs *hypersync.Client
	useHS := *logsSrc == "hypersync" || (*logsSrc == "auto" && *envio != "")
	switch {
	case *logsSrc != "auto" && *logsSrc != "hypersync" && *logsSrc != "rpc":
		log.Fatal("--logs must be hypersync | rpc | auto")
	case useHS && *envio == "":
		log.Fatal("--logs hypersync needs ENVIO_API_TOKEN (free: envio.dev/app/api-tokens)")
	case useHS:
		u := *hsURL
		if u == "" {
			u = hypersync.URL(id)
		}
		hs = hypersync.New(u, *envio)
		hs.Logf = cfg.Logf
		chainSrc = &hypersync.Chain{Chain: client, HS: hs}
		// HyperSync pages internally: ask for the whole range in one call
		cfg.LogSpan, cfg.MaxLogSpan = 1<<40, 1<<40
		fmt.Fprintf(os.Stderr, "logs: HyperSync (%s); eth_call: RPC\n", u)
	default:
		fmt.Fprintf(os.Stderr, "logs + eth_call: RPC (eth_getLogs up to %d blocks per call)\n", *maxSpan)
	}

	r, err := preliq.New(chainSrc, cfg).Run(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		if eth.IsLogLimit(err) || strings.Contains(err.Error(), "range") {
			fmt.Fprintln(os.Stderr, "hint: set ENVIO_API_TOKEN to read logs from HyperSync, or lower --max-log-span")
		}
		return 1
	}
	preliq.WriteReport(os.Stdout, *chain, r)

	dir := *out
	if dir == "" {
		dir = filepath.Join("results", "03-preliquidations", *chain)
	}
	files, err := preliq.WriteCSVs(dir, r)
	if err != nil {
		fmt.Fprintln(os.Stderr, "csv:", err)
		return 1
	}
	fmt.Printf("csv: %s\n", strings.Join(files, ", "))
	fmt.Printf("rpc: %d requests, %d rate-limited\n", client.Stats.Requests.Load(), client.Stats.Throttled.Load())
	if hs != nil {
		fmt.Printf("hypersync: %d requests\n", hs.Requests)
	}
	return 0
}
