// liqbot: the Base liquidation bot (Morpho Blue + Aave V3).
//
// `doctor` (Phase 0) proves the machine, keys, RPC, indexer,
// contract addresses and event topics are ready before Week 1 code is built
// on top of them. `heads` (Week 1) follows new blocks; `positions` keeps
// every Morpho + Aave borrower exact, live. Nothing sends a transaction.
package main

import (
	"fmt"
	"os"
)

// version is set at build time: -ldflags "-X main.version=v0.1.0" (release workflow, Dockerfile).
var version = "dev"

func usage() {
	fmt.Fprintln(os.Stderr, `usage:
  liqbot version
      print the build version
  liqbot healthcheck [--url http://127.0.0.1:9108/metrics]
      exit 0 if the running bot's metrics server answers (Docker HEALTHCHECK; distroless has no curl)
  liqbot doctor [--config config/base.json] [--window 43200] [--watch 20s]
      read-only readiness check: env keys, RPC, HyperSync, contracts, event topics, latency
  liqbot heads [--duration 2m] [--poll 100ms] [--quiet]
      follow new blocks (websocket + polling), handle reorgs/gaps, measure which is faster
  liqbot positions [--protocols morpho,aave] [--duration 10m] [--drift 1m] [--sample 200] [--aave-sample 100]
      every Morpho + Aave borrower: discover, exact snapshot, follow live, drift-check against chain
  liqbot oracles [--duration 30m] [--drift 1m] [--aave] [--top 15] [--quiet]
      price of every Morpho market with debt (+ Aave assets): load, follow AnswerUpdated live, prove == price()
  liqbot detect [--duration 30m] [--aave] [--net-min-usd 1] [--gas-used 600000] [--out-dir results/10-detect-live] [--quiet]
      Week 2: liquidatable positions live (log only, no tx): NEW/GONE + GROSS/NET, new markets,
      every real liquidation SEEN / SAME-BLOCK / MISSED, rule-change alerts
  liqbot validity-check [--sample 200] [--nearest 15] [--ping-sequencer]
      R5: prove Chainlink + Morpho storage slots for Base validity txs; triggers of the nearest positions
  liqbot flashwatch [--duration 1h]
      R5: in which Flashblock do price updates and winning liquidations land? (needs a Flashblocks websocket)
  liqbot latency --label <region> [--n 30]
      W5.6: network + call time to the Base sequencer, Alchemy, RPC2 and the public RPC from THIS machine
  liqbot validity-e2e --flag 0x.. --key-a FILE --key-b FILE
      W5.1b(c): park -> trigger -> promote -> expire on the REAL Base Sepolia sequencer (test keys only)
  liqbot validity-race --race 0x.. --key-a FILE --key-b FILE --key-c FILE [-mainnet i-pay-real-gas]
      results/76: is a validity tx that LOSES the race (a higher fee took it first) re-checked = $0, or reverted = gas?
  liqbot pnl [--days 7] [--chain base]
      W6.3: live NET per UTC day x market from data/pnl_<chain>.csv (written by detect -live) + W6.4 clean days
  liqbot alert-test
      W5.5: send one test message to the alert webhook (env ALERT_WEBHOOK) and say if it arrived
  liqbot clmm-check [--rpc https://mainnet.base.org] [--span 3] [--moves 0.0001,0.001,0.01,0.03,0.1]
      X5: local Uniswap V3 / Slipstream quotes vs the DEX quoter at the same block (wei-exact or exit 1)
  liqbot mevshare-listen [--duration 48h] [--out-dir results/mevshare]
      ETH track #3: READ-ONLY MEV-Share hint listener (SSE): hints/day by kind, swap pools, raw events saved (sends nothing)
  liqbot mevshare-dry [--duration 24h] [--gas 250000] [--bid-share 0.90] [--out-dir results/75-mevshare-dry]
      ETH track #3 step 1 DRY RUN: per V2/V3 swap hint, the best 2-pool backrun on cloned pools (GROSS, NET), then
      did it land, was it backrun, by whom. Report every 10 min + CSV (sends nothing)
  liqbot m3-detect [--duration 1h] [--max-usd 20000] [--tip-share 0.56]
  liqbot hyper-arb [--duration 1h] [--max-usd 2000] [--poll 4s]   HyperEVM 2-pool arb DRY RUN (idea F, sends nothing)
      M3 DRY RUN: replay each block tx by tx, log every two-pool backrun gap + who took it (sends nothing)
  liqbot backtest (--from N --to M | --races <recorded races.csv>) [--offline] [--compare <live decisions.csv>]
      B1: replay past blocks through the real detector + M1 + Runner: per race our plan, our bid, the winner's bid,
      would-win, NET. First run records the RPC answers (tape), later runs need no network. Never sends
  liqbot drill [--block 56493240] [--faults=true] [--lanes 2] [--gas-base 175000] [-v]
      fire drill of the LIVE path on a local anvil fork: a real past race through detector -> M1 -> validity sender
      -> a stand-in sequencer -> promote -> books, with injected RPC failures. Test keys made in memory, own chain
      id, 127.0.0.1 only: it cannot send to a real chain. A table of stage verdicts; exit 1 on FAIL`)
	os.Exit(2)
}

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	switch os.Args[1] {
	case "doctor":
		os.Exit(cmdDoctor(os.Args[2:]))
	case "heads":
		os.Exit(cmdHeads(os.Args[2:]))
	case "positions":
		os.Exit(cmdPositions(os.Args[2:]))
	case "oracles":
		os.Exit(cmdOracles(os.Args[2:]))
	case "detect":
		os.Exit(cmdDetect(os.Args[2:]))
	case "validity-check":
		os.Exit(cmdValidityCheck(os.Args[2:]))
	case "flashwatch":
		os.Exit(cmdFlashwatch(os.Args[2:]))
	case "latency":
		os.Exit(cmdLatency(os.Args[2:]))
	case "validity-e2e":
		os.Exit(cmdValidityE2E(os.Args[2:]))
	case "validity-race":
		os.Exit(cmdValidityRace(os.Args[2:]))
	case "pnl":
		os.Exit(cmdPnl(os.Args[2:]))
	case "alert-test":
		os.Exit(cmdAlertTest(os.Args[2:]))
	case "clmm-check":
		os.Exit(cmdClmmCheck(os.Args[2:]))
	case "m3-detect":
		os.Exit(cmdM3Detect(os.Args[2:]))
	case "mevshare-dry":
		os.Exit(cmdMevShareDry(os.Args[2:]))
	case "hyper-arb":
		os.Exit(cmdHyperArb(os.Args[2:]))
	case "mevshare-listen":
		os.Exit(cmdMevShareListen(os.Args[2:]))
	case "backtest":
		os.Exit(cmdBacktest(os.Args[2:]))
	case "drill":
		os.Exit(cmdDrill(os.Args[2:]))
	case "healthcheck":
		os.Exit(cmdHealthcheck(os.Args[2:]))
	case "version", "-version", "--version":
		fmt.Println("liqbot", version)
	default:
		usage()
	}
}
