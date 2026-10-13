# mev-sim

Research for an **EVM MEV bot**: which strategy, chain and protocol is worth building, measured from real on-chain data.
Goal: **$100k / month**. Status: research done → building the **Base liquidation bot (Go)**.

## Start here
| File | What |
|---|---|
| [`CLAUDE.md`](CLAUDE.md) | Goal, project map, decisions, next steps (short) |
| [`results/README.md`](results/README.md) | Every study and its result, one table |
| [`tools/README.md`](tools/README.md) | The Python scanners: what each one measures, how to run |

## Results in one picture (our ESTIMATED share per month)
```text
TARGET                 $100k  ████████████████████████████████████████
Liquidations, all chains  $28–34k  ████████████   (Base ~$17.5k, HyperEVM ~$3k)
ETH V2 arbitrage          $8–16k   █████
L2 DEX arbitrage          $3–7k    ██
Pre-liq, backrun, Euler, Fluid  ~$0
TOTAL                    ~$39–57k  (about half the target)
```

## Folders
```text
cmd/mevsim, internal/   Go: ETH V2 arbitrage simulator, pre-liquidation scanner, HyperSync client
                        (next: the liquidation bot)
tools/                  Python research scanners + offline tests
results/<NN-study>/     output of every study + a README
docs/                   design notes (docs/old/ = early plans)
examples/               synthetic test chain
data/                   local databases (git-ignored, can be large)
```

## Build and test
```bash
make test && make build                     # Go → bin/mevsim
python3 tools/test_liq_stage1.py            # Python scanners: offline tests
python3 tools/test_l2_arb_scan.py
export ALCHEMY_KEY=...  ENVIO_API_TOKEN=... # keys only from env, never in files
```

## The first study (ETH V2 arbitrage simulator)
Replays Ethereum history tx by tx over Uniswap V2 / SushiSwap, reserves exact to 0 wei vs archive node.
Naive result $14.3M/month, but real bots took ~175 ETH/week and pay 58–82% to builders →
realistic for a solo searcher **~$8–16k/month**. Details: [`results/01-eth-v2-arbitrage/`](results/01-eth-v2-arbitrage/),
[`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md), [`docs/SCANNER_DESIGN.md`](docs/SCANNER_DESIGN.md), [`docs/VALIDATION.md`](docs/VALIDATION.md).

Built with AI assistance (Claude): code mostly AI-written under my direction; research questions,
data pipeline, all runs and conclusions are mine. Claims are backed by tests and real-data validation.

MIT license
