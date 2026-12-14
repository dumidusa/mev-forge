#!/usr/bin/env bash
# One command for all Base research steps. Writes ONE log file to attach in chat.
#
#   make research          full: tests → Stage 1 (90 d) → Stage 2 check + full → R2 oracle check → R5/R3 → W4 contract + fork replay
#   make research-vaults   F1 long tail: vault <-> DEX gaps on Base, 30 days (free public RPC OK; ENVIO_API_TOKEN finds more vaults)
#   make research-ethbundle  idea E: Ethereum liquidations by Flashbots-style bundle (Aave v3 + Spark + Morpho, 90 d):
#                          SVR / public split, winners' builder payment, est. for us at 2/5/10 %. Needs ENVIO_API_TOKEN
#                          (HyperSync logs); bribes via Blockscout, prices DefiLlama, no other key (~20-40 min)
#                          (ETHB_DAYS=7 for a sample first · ETHB_SOURCE=rpc ETHB_BLOCKS=7000 = last ~1 day, no key)
#   make research-liquity  idea D: Liquity v2 (BOLD) + forks liquidation rewards (gas comp + 0.5 % coll), 180 d: count, $,
#                          reward vs gas -> NET, leader share, blocks after the oracle crossing, batching, troves near MCR now.
#                          Ethereum = Blockscout v2 (no key); other chains need ENVIO_API_TOKEN (HyperSync).
#                          LIQUITY_CHAINS=ethereum,hyperevm,arbitrum,scroll LIQUITY_DAYS=180 (sample: LIQUITY_DAYS=7)
#   make research-uniswapx  idea B: UniswapX filling, 90 d per chain x reactor x month: fills, $ volume, fillers, filler
#                          GROSS/NET per fill (decoded orders, DefiLlama 5-min), auction phase at the fill, callback share,
#                          addressable pie -> est. for us. Ethereum = Blockscout + publicnode (no key); base/arbitrum/unichain
#                          need ENVIO_API_TOKEN (HyperSync). UNIX_CHAINS=ethereum,base,arbitrum,unichain UNIX_DAYS=90
#                          UNIX_PROBE=30 -> also poll the public order API 30 min (lead time order seen -> fill)
#   make research-quick    fast: tests → Stage 2 (cbXRP, 100 liqs) → R2   (Stage 1 only if liqs.csv is missing)
#   make proofs            the open Week 2-4 proofs, ~1 h 20 m: all offline tests → fork replay (W3.2 sizes)
#                          → liqbot detect 60 min (W2.1 drift with SVR, C4 poll speed, W3.4 latency)
#   make fork-proofs       fork tests only, ~5 min: W4.1 read · W3.3/W3.2 replay · W3.5 validity replay
#   make research-strategies   strategy sprint 1 (docs/STRATEGY.md): SVR share per chain → M1 report + niches
#                          → M3 L2 arb (Base, 1 day). Re-uses the Stage 1 files on disk.
#   make research-exit     R23 exit check of the gap markets + R22 G2 arb lag again (~15 min, after research-triggers)
#   make research-bids     R6 bid study: winners' priority fee per gas after Cobalt vs our bid rule (~10-20 min;
#                          refreshes the 60-day deep_liqs.csv first if it is missing or older than 3 days)
#   make research-arb      R9 Base DEX arb x validity txs: fresh study 06 for Base (1 day) -> backrun classes,
#                          winners' fees, what a validity-tx bot could take (M3 decision)
#   ARB_END=2026-10-27 make research-arb   R9 on a chosen (calm) day instead of the last 24 h
#   make research-cex      O2 step 1: seconds Binance leads Chainlink on Base (sample 1 h first, then the 8 h window)
#   make research-lanes    X4: closeness vs first-passage lane ranking on the newest detect run (offline)
#   make research-ci       X7: 30-day $ with 80 / 95 % intervals per chain + market (offline, Stage 1 on disk)
#   make research-bidx     X2: win rate per bid level of the randomized bid experiment (offline)
#   make research-sessions UTC sessions: liquidation $ in Asia / London / New York hours + weekends (offline, no keys)
#   make research-anatomy  M3.1d: where Base's arb $ is (shape, DEX, trigger, pairs, uncontested) from public receipts, no keys
#                          (ANATOMY_BLOCKS=18000 = 1 h of Base at 200 ms blocks, ~50 min to fetch · ANATOMY_CHAIN=arbitrum|optimism|unichain|ethereum|hyperevm · merges all samples)
#   make research-doors    I12: which contracts pay their CALLER (keeper bounties, fee auctions, unknown liquidations), no keys
#                          (DOOR_BLOCKS=900 = 30 min on Base · DOOR_CHAIN=...)
#   make research-newmarkets  idea A: do NEW Morpho markets get liquidated early, with fewer bots? (NM_DAYS=60, no keys)
#   make research-unmeasured  every scored idea nobody measured yet: M4 rate arb (F1+F2) · I1 intents · M5 CEX-DEX (R10)
#                          · R14 redemptions · I11 OEV bids · I9/I10 door scan on Ethereum + Arbitrum (ENVIO + ALCHEMY, ~2-4 h)
#   PUBLIC=1 make research-winners   who won the dry run's races: priority, gas, batching (server: races.csv is there)
#   make research-svrpublic  H1b: SVR prices that turn public (same-block leftovers + fallback), 30 days of Base Morpho,
#                          winners' priority, our share at 15.5-17 gwei. No keys (publicnode + mainnet.base.org), ~30 min
#                          (SVRPUB_DAYS=1 for a ~3 min sample first)
#   make research-flash    H8: flash-loan census, every tx that takes a flash loan -> clusters by kind x chain, NET /30 d,
#                          leader share, median / p90. No keys (public RPCs + DefiLlama; ENVIO_API_TOKEN = topic-only logs)
#                          FLASH_CHAINS=base,ethereum,arbitrum,optimism,hyperevm  FLASH_DAYS=7 (sample: FLASH_DAYS=1 FLASH_CHAINS=base)
#   make research-hyperarb idea F: HyperEVM DEX arbitrage (venues verified on-chain, arbs, winners, triggers, gap duration,
#                          flash sources, est. for us at 5/10/20 %). No keys (rpc.hyperliquid.xyz + DefiLlama), ~1 h for 7 d
#                          HYPERARB_DAYS=7 (sample: HYPERARB_DAYS=1, ~15 min; pieces are cached and re-used)
#   make research-dutch    track #1: Dutch-auction liquidations (Sky/Maker Clipper, Ajna, Euler v2), 365 d: auctions/month,
#                          GROSS $, decay point of the take, winners, flash-style share. Ethereum = Blockscout (no key);
#                          Base needs ENVIO_API_TOKEN (HyperSync). DUTCH_CHAINS=ethereum,base DUTCH_DAYS=365
#   make research-mslanded  track #3: dry-run would-sends whose user tx LANDED -> landed-only NET /30 d (RPC recheck)
#   make research-comet    idea A: Compound v3 (Comet) absorb + buyCollateral, 365 d: absorbs, buys, buyers, discount,
#                          GROSS/NET (gas + ETH builder bribes), flash-style share, reserves vs target now. Ethereum =
#                          Blockscout (no key); other chains need ENVIO_API_TOKEN (HyperSync).
#                          COMET_CHAINS=ethereum,base,arbitrum,optimism,polygon,scroll,mantle,linea,unichain,ronin COMET_DAYS=365
#   make research-mevshare  track #3: MEV-Share hints (results/mevshare from liqbot mevshare-listen) -> census, on-chain
#                          sample (landed / backrun / refund / searchers), est. for us /month. No keys (publicnode +
#                          DefiLlama), ~5 min for 400 hints (MS_SAMPLE=50 for a ~1 min sample first)
#   make research-arbtokens  are the arb's long-tail profit tokens real? (study 06 + R9 files on disk, no keys, ~1 min)
#   make research-longtail R15 long-tail forks + R12 scheduled cuts (Stage 1 files on disk) + idea A on HyperEVM
#   PUBLIC=1 make research-longtail   same with public RPCs + HyperSync only (the live bot keeps the dRPC key)
#                          (ALCHEMY_KEY or <CHAIN>_RPC_URL for names / archive reads; ENVIO_API_TOKEN for topic-only logs)
#   make research-lending  idea C: Stage 1 for Liquity v2 forks + Silo v2 + Dolomite + new chains (90 d, ENVIO + ALCHEMY)
#   make research-news     news days: liquidation $ around FOMC / CPI / jobs report (offline, no keys)
#   make research-races    W6.1 race check: split the newest detect run's in-time races into SVR vs PUBLIC
#   make research-triggers R21 interest-driven liquidations + R13 hard-exit collateral + R22 bot teardown + gaps
#                          (M1 / M3 / M4 study files on disk; ENVIO_API_TOKEN optional = bot activity)
#
# Stage 1 is skipped when its liqs.csv is younger than 24 h (FORCE=1 to rerun it).
# Keys come from the environment only (ALCHEMY_KEY, ENVIO_API_TOKEN); they are never printed.
set -u
# macOS: keep the Mac awake for the whole run (2026-10-30: the calm-day R9 run died at 10 % with no error).
# caffeinate -i stops idle sleep; closing the lid still sleeps the Mac.
if [ -z "${MEVFORGE_AWAKE:-}" ] && command -v caffeinate >/dev/null 2>&1; then
  MEVFORGE_AWAKE=1 exec caffeinate -i bash "$0" "$@"
fi
cd "$(dirname "$0")/.."

MODE="${1:-full}"
PY="${PYTHON:-python3}"
# contracts/foundry.toml reads the fork RPC from BASE_FORK_RPC (2026-11-07: any provider); default = Alchemy as before
export BASE_FORK_RPC="${BASE_FORK_RPC:-https://base-mainnet.g.alchemy.com/v2/${ALCHEMY_KEY:-}}"
# unbuffered: progress lines ("100/400 receipts") show live through the log pipe, not all at once at the end
export PYTHONUNBUFFERED=1
STAMP="$(date +%Y-%m-%d_%H%M)"
LOG_DIR="results/_runs"
LOG="$LOG_DIR/${STAMP}_${MODE}.log"
LIQS="results/04-stage1-lending/base/liqs.csv"
mkdir -p "$LOG_DIR"

declare -a NAMES=() STATUS=()
say() { echo "$*" | tee -a "$LOG"; }

run() {   # run <name> <command...>
  local name="$1"; shift
  say ""
  say "════════ $name ════════  $(date +%H:%M:%S)"
  if "$@" 2>&1 | tee -a "$LOG"; then
    if [ "${PIPESTATUS[0]}" -eq 0 ]; then NAMES+=("$name"); STATUS+=("OK"); return 0; fi
  fi
  NAMES+=("$name"); STATUS+=("FAIL"); return 1
}

skip() { NAMES+=("$1"); STATUS+=("SKIP ($2)"); say ""; say "════════ $1 ════════  skipped: $2"; }

say "mev-forge research run  mode=$MODE  $(date '+%Y-%m-%d %H:%M %Z')  commit $(git rev-parse --short HEAD 2>/dev/null)"
KEYS="ALCHEMY_KEY ENVIO_API_TOKEN"; { [ "$MODE" = "proofs" ] || [ "$MODE" = "fork" ] || [ "$MODE" = "triggers" ] || [ "$MODE" = "exit" ] || [ "$MODE" = "races" ]; } && KEYS="ALCHEMY_KEY"
[ "$MODE" = "news" ] && KEYS=""
[ "$MODE" = "sessions" ] && KEYS=""
[ "$MODE" = "anatomy" ] && KEYS=""   # public receipts + DefiLlama, no keys
[ "$MODE" = "doors" ] && KEYS=""     # public receipts + DefiLlama, no keys
[ "$MODE" = "newmarkets" ] && KEYS=""   # public getLogs (one address) + DefiLlama, no keys
[ "$MODE" = "lanes" ] && KEYS=""
[ "$MODE" = "arbtokens" ] && KEYS=""
[ "$MODE" = "hyperarb" ] && KEYS=""     # idea F: public Hyperliquid RPC + DefiLlama, no keys
[ "$MODE" = "mslanded" ] && KEYS=""
[ "$MODE" = "mswhy" ] && KEYS=""     # track #3: dry-run CSV + public receipts, no keys
[ "$MODE" = "flash" ] && KEYS=""        # H8: public RPC logs + batched receipts + DefiLlama (HyperSync if ENVIO_API_TOKEN)
[ "$MODE" = "mevshare" ] && KEYS=""     # raw hints on disk + publicnode receipts/blocks + DefiLlama
[ "$MODE" = "svrpublic" ] && KEYS=""    # public logs (publicnode) + public archive state (mainnet.base.org) + DefiLlama
[ "$MODE" = "comet" ] && KEYS=""        # Blockscout (ETH) + public RPC latest + DefiLlama; other chains' logs only with ENVIO_API_TOKEN
[ "$MODE" = "dutch" ] && KEYS=""        # Blockscout (ETH) + publicnode latest + DefiLlama; Base logs only with ENVIO_API_TOKEN
[ "$MODE" = "winners" ] && KEYS=""      # receipts via PUBLIC=1 (publicnode) on the newest races.csv   # DefiLlama + GeckoTerminal on files already on disk, no keys
[ "$MODE" = "ci" ] && KEYS=""
[ "$MODE" = "bidx" ] && KEYS=""
[ "$MODE" = "cex" ] && KEYS="ALCHEMY_KEY"   # offline: Stage 1 files on disk only
[ "$MODE" = "uniswapx" ] && KEYS=""     # Blockscout (ETH) + publicnode + DefiLlama; L2 chains are skipped without ENVIO_API_TOKEN
[ "$MODE" = "liquity" ] && KEYS=""      # Blockscout v2 (ETH) + public RPC + DefiLlama; other chains only with ENVIO_API_TOKEN
[ "$MODE" = "ethbundle" ] && KEYS=""    # HyperSync via ENVIO_API_TOKEN (checked by the tool) or ETHB_SOURCE=rpc; Blockscout + DefiLlama
[ "$MODE" = "vaults" ] && KEYS=""   # free public RPC works; ALCHEMY_KEY / ENVIO_API_TOKEN used when set
# PUBLIC=1 (2026-11-08): free public RPCs only (publicnode, Hyperliquid), never the env URLs (the live bot's dRPC
# key) or Alchemy; logs via HyperSync. Today: make research-longtail PUBLIC=1 -> needs only ENVIO_API_TOKEN
if [ "${PUBLIC:-}" = "1" ]; then
  export RPC_PUBLIC_ONLY=1
  KEYS="ENVIO_API_TOKEN"
  say "PUBLIC=1: public RPCs only (publicnode / Hyperliquid), no dRPC, no Alchemy; logs via HyperSync"
fi
for k in $KEYS; do
  if [ -z "${!k:-}" ]; then say "ERROR: env $k is not set (export it first)"; exit 1; fi
done

# 1. offline tests (fast, no network) - stop here if any fail
ok=1
for t in tools/test_*.py; do
  run "test $(basename "$t")" "$PY" "$t" || ok=0
done
if [ "$ok" -eq 0 ]; then say ""; say "STOP: an offline test failed (see above). Nothing else was run."; fi

CASES_IN="results/11-same-block/deep_recent/deep_liqs.csv"
[ -f "$CASES_IN" ] || CASES_IN="results/02-base-morpho-deep/deep_liqs.csv"

if [ "$ok" -eq 1 ] && [ "$MODE" = "vaults" ]; then
  run "F1 long tail: vault <-> DEX gaps on Base, ${VAULT_DAYS:-30} days" "$PY" tools/vault_gap_scan.py --days "${VAULT_DAYS:-30}"
  say ""
  say "Report:  results/46-vault-gaps/report.txt · vaults.csv · episodes.csv"
  ok=0
fi

if [ "$ok" -eq 1 ] && [ "$MODE" = "ethbundle" ]; then
  # 2026-11-22 idea E step 1: Ethereum liquidations by bundle -> SVR share, open part, bribes, est. for us
  if [ "${ETHB_SOURCE:-auto}" = "rpc" ]; then
    run "idea E ETH bundle liqs: last ${ETHB_BLOCKS:-7000} blocks (rpc)" "$PY" tools/eth_bundle_liq.py --source rpc --blocks "${ETHB_BLOCKS:-7000}"
  elif [ -n "${ENVIO_API_TOKEN:-}" ]; then
    run "idea E ETH bundle liqs: ${ETHB_DAYS:-90} days (HyperSync)" "$PY" tools/eth_bundle_liq.py --source hypersync --days "${ETHB_DAYS:-90}"
  else
    skip "idea E ETH bundle liqs" "ENVIO_API_TOKEN not set (or ETHB_SOURCE=rpc for the last ~1 day)"
  fi
  say ""
  say "Report:  results/71-eth-liq-bundle/report.txt · liqs.csv · summary.json"
  ok=0
fi

if [ "$ok" -eq 1 ] && [ "$MODE" = "liquity" ]; then
  # 2026-11-22 idea D: Liquity v2 + forks, one chain at a time (non-Ethereum chains are skipped without ENVIO_API_TOKEN)
  for c in $(echo "${LIQUITY_CHAINS:-ethereum,hyperevm,arbitrum,scroll}" | tr ',' ' '); do
    run "idea D Liquity v2 liquidations: $c, ${LIQUITY_DAYS:-180} days" "$PY" tools/liquity_study.py --chains "$c" --days "${LIQUITY_DAYS:-180}" --redemptions
  done
  say ""
  say "Report:  results/70-liquity/<chain>/report.txt · txs.csv · liquidations.csv · monthly.csv · live.csv · forks.json"
  ok=0
fi

if [ "$ok" -eq 1 ] && [ "$MODE" = "uniswapx" ]; then
  # 2026-11-22 idea B: UniswapX filling, one chain at a time (an L2 without ENVIO_API_TOKEN is skipped, not failed)
  for c in $(echo "${UNIX_CHAINS:-ethereum,base,arbitrum,unichain}" | tr ',' ' '); do
    if [ "$c" != "ethereum" ] && [ -z "${ENVIO_API_TOKEN:-}" ]; then skip "idea B UniswapX: $c" "needs ENVIO_API_TOKEN"; continue; fi
    run "idea B UniswapX fills: $c, ${UNIX_DAYS:-90} days" "$PY" tools/uniswapx_study.py --chains "$c" --days "${UNIX_DAYS:-90}"
  done
  if [ -n "${UNIX_PROBE:-}" ]; then
    run "idea B UniswapX order API probe: ${UNIX_PROBE} min" "$PY" tools/uniswapx_study.py --chains "${UNIX_CHAINS:-ethereum,base,arbitrum,unichain}" --probe-minutes "$UNIX_PROBE"
  fi
  say ""
  say "Report:  results/69-uniswapx/<chain>/report.txt · fills.csv · monthly.csv · fillers.csv (probe: probe_report.txt · api_orders.csv)"
  ok=0
fi

if [ "$ok" -eq 1 ] && [ "$MODE" = "retry" ]; then
  run "M4 rate arb, Ethereum (30 days, skips ranges that are too big)" "$PY" tools/rate_arb_scan.py --chains ethereum --days 30 --out-dir results/26-rate-arb/ethereum
  run "I1 intents, Ethereum (Across + UniswapX, 30 days)" "$PY" tools/intent_scan.py --across-chains ethereum --uniswapx-chains ethereum --days 30 --out-dir results/27-intents/ethereum
  run "M5 CEX-DEX markout, Base (Binance 1 s, 7 days)" "$PY" tools/cexdex_scan.py --days 7
  say ""
  say "Reports:  results/26-rate-arb/ethereum/report.txt · results/27-intents/ethereum/report.txt · results/28-cexdex/report.txt"
  ok=0
fi

if [ "$ok" -eq 1 ] && [ "$MODE" = "strategies" ]; then
  # sprint 2 (docs/STRATEGY.md): I5 new chains + I2 Silo v2 / Dolomite, then the classification (I4) over ALL data
  S2="results/04-stage1-lending/sprint2"
  fresh() { [ "${FORCE:-0}" != "1" ] && [ -n "$(find "$1" -name liqs.csv -mmin -4320 2>/dev/null)" ]; }   # < 3 days
  run "I5 chain probe (RPC, archive 90 d, HyperSync)" "$PY" tools/chain_probe.py --chains linea,sei,mantle,fraxtal,metis,mode
  NEW="$(cat results/25-strategies/chains_ok.txt 2>/dev/null)"
  if [ -z "$NEW" ]; then skip "I5 Stage 1 on new chains" "no chain passed the probe (see chain_probe.txt)"
  elif fresh "$S2/new_chains"; then skip "I5 Stage 1 on new chains" "done < 3 days ago; FORCE=1 to rerun"
  else run "I5 Stage 1 on new chains ($NEW, 90 days)" "$PY" tools/liq_stage1.py --chains "$NEW" --days 90 --out-dir "$S2/new_chains"
  fi
  SD="ethereum,arbitrum,sonic,avalanche,berachain,mantle,base,polygon"
  if fresh "$S2/silo_dolomite"; then skip "I2 Stage 1 Silo v2 + Dolomite" "done < 3 days ago; FORCE=1 to rerun"
  else run "I2 Stage 1 Silo v2 + Dolomite ($SD, 90 days)" "$PY" tools/liq_stage1.py --chains "$SD" --protocols silo,dolomite --days 90 --out-dir "$S2/silo_dolomite"
  fi
  run "M1 + I4 how each liquidation was won (OEV auctions vs open, biggest 150 txs/chain)" "$PY" tools/svr_multi.py --top 150
  run "M1 + I4 strategy report + niches R15 R17 R18" "$PY" tools/strategy_report.py
  run "R21 interest-driven liqs + R13 hard-exit collateral" "$PY" tools/trigger_scan.py --top 100
  run "R22 bot teardown + gaps (M1 / M3 / M4)" "$PY" tools/bot_teardown.py
  run "M4 rate arb, realized (vaults + PSMs vs DEX, ETH/Base/Arbitrum, 30 days)" "$PY" tools/rate_arb_scan.py --chains ethereum,base,arbitrum --days 30
  run "I1 intents: Across relayers + UniswapX fillers (30 days)" "$PY" tools/intent_scan.py --days 30
  run "M5 CEX-DEX markout, Base (Binance 1 s, 7 days)" "$PY" tools/cexdex_scan.py --days 7
  run "M3 L2 arb, Base, 1 day (spam vs winning-tx cost)" "$PY" tools/l2_arb_scan.py --chains base --days 1 --out-dir results/25-strategies/l2-arb --reuse-last
  say ""
  say "Reports:  results/25-strategies/strategy_report.txt · svr_multi.txt · chain_probe.txt · l2-arb/ · results/26-rate-arb/report.txt · results/27-intents/report.txt · results/28-cexdex/report.txt"
  ok=0
fi

if [ "$ok" -eq 1 ] && [ "$MODE" = "exit" ]; then
  run "R22 G2 again: arb lag (M3 Base, M4 Ethereum; 10-block log windows)" "$PY" tools/bot_teardown.py --only M3,M4 --no-part1 --out-dir results/31-teardown/g2
  run "R23 exit check: can the gap markets' collateral be sold / redeemed inside the tx?" "$PY" tools/exit_check.py
  say ""
  say "Reports:  results/32-exit/report.txt · results/31-teardown/g2/report.txt"
  ok=0
fi

if [ "$ok" -eq 1 ] && [ "$MODE" = "bids" ]; then
  RECENT="results/11-same-block/deep_recent"
  if [ -z "$(find "$RECENT/deep_liqs.csv" -mtime -3 2>/dev/null)" ]; then
    mkdir -p "$RECENT"
    START="$(date -u -d '60 days ago' +%F 2>/dev/null || date -u -v-60d +%F)"
    run "R3 deep study, last 60 days (input of R6)" "$PY" tools/base_morpho_deep.py --start "$START" --end "$(date -u +%F)" --out-dir "$RECENT"
  fi
  run "R6 bid study: winners' priority fee per gas vs our bid rule" "$PY" tools/bid_study.py --liqs "$RECENT/deep_liqs.csv" --top 400
  say ""
  say "Reports:  results/35-bids/bid_report.txt"
  ok=0
fi

if [ "$ok" -eq 1 ] && [ "$MODE" = "arb" ]; then
  # ARB_END=YYYY-MM-DD picks the day (default: the last 24 h); compare a calm day with a crash day
  END_ARGS=(); [ -n "${ARB_END:-}" ] && END_ARGS=(--end "$ARB_END")
  run "study 06 refresh: Base DEX arbitrage, 1 day up to ${ARB_END:-now} (input of R9)" "$PY" tools/l2_arb_scan.py --chains base --days 1 ${END_ARGS[@]+"${END_ARGS[@]}"}
  run "R9 Base arb x validity txs: backruns, winners' fees, our share" "$PY" tools/arb_validity_study.py --top 400
  run "arb token check: are the long-tail profit tokens real? (DefiLlama vs GeckoTerminal, liquidity)" "$PY" tools/arb_token_check.py
  say ""
  say "Reports:  results/12-arb-validity/report.txt · results/06-l2-arbitrage/base_*/report.txt · results/53-arb-tokens/report.txt"
  ok=0
fi

if [ "$ok" -eq 1 ] && [ "$MODE" = "cex" ]; then
  if run "O2 step 1 SAMPLE: 1 h, 3 feeds (Binance + Alchemy reachable?)" "$PY" tools/cex_lead.py --sample --out-dir results/37-cex-lead/sample; then
    run "O2 step 1: Binance lead over Chainlink, 8 h detect window 2026-10-29" "$PY" tools/cex_lead.py
  else
    skip "O2 step 1 full window" "the sample failed (see above)"
  fi
  say ""
  say "Report:  results/37-cex-lead/report.txt · updates.csv"
  ok=0
fi

if [ "$ok" -eq 1 ] && [ "$MODE" = "lanes" ]; then
  run "X4 lane check: closeness vs first-passage ranking (newest *_waits.csv, offline)" "$PY" tools/lane_eval.py
  ok=0
fi

if [ "$ok" -eq 1 ] && [ "$MODE" = "ci" ]; then
  run "X7 bootstrap: 30-day GROSS with 80 / 95 % intervals (Stage 1 on disk, offline)" "$PY" tools/bootstrap_ci.py
  say ""
  say "Report:  results/39-bootstrap-ci/report.txt · ci.csv"
  ok=0
fi

if [ "$ok" -eq 1 ] && [ "$MODE" = "bidx" ]; then
  run "X2 bid experiment: win rate per bid level (offline)" "$PY" tools/bid_experiment.py
  ok=0
fi

if [ "$ok" -eq 1 ] && [ "$MODE" = "news" ]; then
  run "news days: liquidation \$ in the hours after FOMC / CPI / jobs report (Stage 1 on disk, offline)" "$PY" tools/news_days.py
  say ""
  say "Report:  results/36-news-days/report.txt · days.csv"
  ok=0
fi

if [ "$ok" -eq 1 ] && [ "$MODE" = "sessions" ]; then
  run "sessions: liquidation \$ per UTC session (Asia / London / New York) + weekend (Stage 1 on disk, offline)" "$PY" tools/test_session_study.py
  run "sessions: the study" "$PY" tools/session_study.py
  say ""
  say "Report:  results/45-sessions/report.txt · hours.csv"
  ok=0
fi

if [ "$ok" -eq 1 ] && [ "$MODE" = "anatomy" ]; then
  run "M3.1d arb anatomy: tests (offline)" "$PY" tools/test_arb_anatomy.py
  AD="results/47-arb-anatomy/$(date -u '+%a-%m%d-%H%M' | tr 'A-Z' 'a-z')"
  run "M3.1d arb anatomy: last ${ANATOMY_BLOCKS:-1800} ${ANATOMY_CHAIN:-base} blocks via public receipts" \
    "$PY" tools/arb_anatomy.py --chain "${ANATOMY_CHAIN:-base}" --blocks "${ANATOMY_BLOCKS:-1800}" --out-dir "$AD"
  run "M3.1d arb anatomy: which pairs repeat across all samples on disk" "$PY" tools/arb_anatomy.py --merge results/47-arb-anatomy/*/
  say ""
  say "Report:  $AD/report_<block>.txt · pairs_<block>.csv · tokens_<block>.txt (m3-detect --tokens)"
  ok=0
fi

if [ "$ok" -eq 1 ] && [ "$MODE" = "doors" ]; then
  run "I12 door scan: tests (offline)" "$PY" tools/test_door_scan.py
  DD="results/48-doors/$(date -u '+%a-%m%d-%H%M' | tr 'A-Z' 'a-z')"
  run "I12 door scan: last ${DOOR_BLOCKS:-900} ${DOOR_CHAIN:-base} blocks via public receipts" \
    "$PY" tools/door_scan.py --chain "${DOOR_CHAIN:-base}" --blocks "${DOOR_BLOCKS:-900}" --out-dir "$DD"
  run "I12 door scan: which doors repeat across all windows on disk" "$PY" tools/door_scan.py --merge results/48-doors/*/
  say ""
  say "Report:  $DD/report_<block>.txt · doors_<block>.csv · txs_<block>.csv"
  ok=0
fi

if [ "$ok" -eq 1 ] && [ "$MODE" = "newmarkets" ]; then
  run "Idea A new markets: tests (offline)" "$PY" tools/test_new_market_study.py
  run "Idea A new markets: Morpho Blue Base, last ${NM_DAYS:-60} days (public getLogs + DefiLlama daily)" \
    "$PY" tools/new_market_study.py --days "${NM_DAYS:-60}"
  say ""
  say "Report:  results/49-new-markets/report.txt · liqs.csv · markets.csv"
  ok=0
fi

if [ "$ok" -eq 1 ] && [ "$MODE" = "mevshare" ]; then
  # 2026-11-22 track #3 step 2: is an Ethereum bundle bot (MEV-Share backruns) worth >= $500/month for us?
  run "MEV-Share backrun study: census, on-chain sample, est. for us" "$PY" tools/mevshare_study.py --in-dir "${MS_DIR:-results/mevshare}" --sample "${MS_SAMPLE:-400}"
  say ""
  say "Report:  results/66-mevshare/report.txt · sample.jsonl"
  ok=0
fi

if [ "$ok" -eq 1 ] && [ "$MODE" = "mslanded" ]; then
  # 2026-11-26 track #3: NET of the dry run's would-sends whose user tx LANDED (the real pie), with the amount-match recheck
  run "MEV-Share dry run: landed-only NET (recheck by amount)" "$PY" tools/mevshare_landed.py --dir "${MS_DRY_DIR:-results/75-mevshare-dry}" --recheck
  say ""
  say "Report:  results/75-mevshare-dry/landed_report.txt"
  ok=0
fi

if [ "$ok" -eq 1 ] && [ "$MODE" = "mswhy" ]; then
  # 2026-11-28 track #3 live: top would-sends with sanity flags + why each landed would-send was not sent
  run "MEV-Share live: why not sent + sanity of the big rows" "$PY" tools/mevshare_why.py --dir "${MS_DRY_DIR:-results/75-mevshare-dry}"
  say ""
  say "Report:  results/75-mevshare-dry/why_report.txt"
  ok=0
fi

if [ "$ok" -eq 1 ] && [ "$MODE" = "svrpublic" ]; then
  # 2026-11-11 H1b: liquidations after an SVR update by another tx (same block) and after the SVR fallback (no event)
  run "H1b SVR prices that turn public: groups, winners' priority, our share at 15.5-17 gwei" "$PY" tools/svr_public.py --days "${SVRPUB_DAYS:-30}"
  run "W6.6 step 1: SVR latestSecondaryRoundId = slot 13 bits 80..111 on every SVR feed" "$PY" tools/svr_slot_check.py --blocks "${SVRSLOT_BLOCKS:-160000}"
  say ""
  say "Report:  results/57-svr-public/report.txt · groups.csv · liqs.csv"
  ok=0
fi

if [ "$ok" -eq 1 ] && [ "$MODE" = "flash" ]; then
  # 2026-11-12 H8: every flash-loan tx -> who profits, how much, doing what (one chain at a time: a dead RPC skips one)
  for c in $(echo "${FLASH_CHAINS:-base,ethereum,arbitrum,optimism,hyperevm}" | tr ',' ' '); do
    run "H8 flash-loan census: $c, ${FLASH_DAYS:-7} day(s)" "$PY" tools/flash_census.py --chains "$c" --days "${FLASH_DAYS:-7}"
  done
  say ""
  say "Report:  results/58-flash-census/<chain>_<date>_<N>d/report.txt · clusters.csv · bots.csv · txs.csv"
  ok=0
fi

if [ "$ok" -eq 1 ] && [ "$MODE" = "hyperarb" ]; then
  # 2026-11-22 idea F: HyperEVM DEX arbitrage, read-only (never sends a tx)
  run "idea F HyperEVM DEX arb: ${HYPERARB_DAYS:-7} day(s)" "$PY" tools/hyperevm_arb_study.py --days "${HYPERARB_DAYS:-7}"
  say ""
  say "Report:  results/72-hyperevm-arb/<date>_<N>d/report.txt · arbs.csv · bots.csv · venues.csv · pairs.csv · gaps.csv · flash.csv"
  ok=0
fi

if [ "$ok" -eq 1 ] && [ "$MODE" = "dutch" ]; then
  # 2026-11-22 track #1: Dutch-auction liquidations, one chain at a time (Base is skipped without ENVIO_API_TOKEN)
  for c in $(echo "${DUTCH_CHAINS:-ethereum,base}" | tr ',' ' '); do
    run "track #1 Dutch auctions: $c, ${DUTCH_DAYS:-365} days" "$PY" tools/dutch_auction_study.py --chains "$c" --days "${DUTCH_DAYS:-365}"
  done
  say ""
  say "Report:  results/67-dutch-auctions/<chain>/report.txt · maker_takes.csv · ajna_takes.csv · euler_liqs.csv · monthly.csv"
  ok=0
fi

if [ "$ok" -eq 1 ] && [ "$MODE" = "comet" ]; then
  # 2026-11-22 idea A: Compound v3 absorb + buyCollateral, one chain at a time (non-Ethereum chains skip without ENVIO_API_TOKEN)
  for c in $(echo "${COMET_CHAINS:-ethereum,base,arbitrum,optimism,polygon,scroll,mantle,linea,unichain,ronin}" | tr ',' ' '); do
    run "idea A Comet: $c, ${COMET_DAYS:-365} days" "$PY" tools/comet_study.py --chains "$c" --days "${COMET_DAYS:-365}"
  done
  run "idea A Comet: merge all chains" "$PY" tools/comet_study.py --merge
  say ""
  say "Report:  results/68-comet/report_all.txt · <chain>/report.txt · buys.csv · absorbs.csv · markets.csv · monthly.csv"
  ok=0
fi

if [ "$ok" -eq 1 ] && [ "$MODE" = "winners" ]; then
  # 2026-11-09: who won the races of the newest detect dry run, their priority + gas (run on the server: races.csv is there)
  run "race winners: who won our in-time races, priority, gas per liquidation, batching" "$PY" tools/race_winners.py
  say ""
  say "Report:  results/54-race-winners/report.txt · winners.csv"
  ok=0
fi

if [ "$ok" -eq 1 ] && [ "$MODE" = "arbtokens" ]; then
  # 2026-11-08: only the token check, on the study 06 + R9 files already on disk (no keys, no RPC)
  run "arb token check: are the long-tail profit tokens real? (DefiLlama vs GeckoTerminal, liquidity)" "$PY" tools/arb_token_check.py
  say ""
  say "Report:  results/53-arb-tokens/report.txt · tokens.csv"
  ok=0
fi

if [ "$ok" -eq 1 ] && [ "$MODE" = "longtail" ]; then
  # 2026-11-07: R15 + R12 + idea A on chain #2. Read-only, no capital.
  run "R15 long-tail forks: Stage 1 rows per deployment (names via RPC)" "$PY" tools/long_tail_scan.py
  run "R12 scheduled liquidations: threshold cuts + governance lead time" "$PY" tools/scheduled_liq_scan.py
  run "Idea A new markets: Morpho Blue HyperEVM, last ${NM_DAYS:-60} days" \
    "$PY" tools/new_market_study.py --chain hyperevm --days "${NM_DAYS:-60}"
  say ""
  say "Reports:  results/18-long-tail/report.txt · results/15-scheduled/report.txt · results/49-new-markets/hyperevm/report.txt"
  ok=0
fi

if [ "$ok" -eq 1 ] && [ "$MODE" = "unmeasured" ]; then
  # 2026-11-03: every scored idea nobody measured yet (docs/IDEAS.md board), in one run. All read-only, no capital.
  for t in test_rpc_url test_redemption_scan test_oev_bids test_door_scan test_rate_arb_scan test_intent_scan test_cexdex_scan; do
    run "tests: $t (offline)" "$PY" "tools/$t.py" || ok=0
  done
  if [ "$ok" -eq 0 ]; then say ""; say "STOP: an offline test failed (see above). Nothing else was run."; else
  # UM_SKIP=M4,I1,M5,R14,I11,DOORS skips steps (2026-11-08 Mac run: M4 on Ethereum was 12 % after 81 min:
  # HyperSync answers too big -> 2-block windows + 429s). M4_DAYS / M4_CHAINS shrink M4 instead.
  want() { case ",${UM_SKIP:-}," in *",$1,"*) skip "$2" "UM_SKIP=$1"; return 1 ;; esac; return 0; }
  want M4 "M4 rate arb" && run "M4 = F1 + F2 rate arb: vaults + PSMs vs DEX (${M4_CHAINS:-ethereum,base,arbitrum}, ${M4_DAYS:-30} days)" \
    "$PY" tools/rate_arb_scan.py --chains "${M4_CHAINS:-ethereum,base,arbitrum}" --days "${M4_DAYS:-30}"
  want I1 "I1 intents" && run "I1 intents: Across relayers + UniswapX fillers (30 days)" "$PY" tools/intent_scan.py --days 30
  want M5 "M5 CEX-DEX" && run "M5 = R10 CEX-DEX markout, Base (Binance 1 s, 7 days)" "$PY" tools/cexdex_scan.py --days 7
  want R14 "R14 redemptions" && run "R14 Liquity v2 redemptions (Felix, BOLD, forks; ${RD_DAYS:-90} days)" "$PY" tools/redemption_scan.py \
    --chains "${RD_CHAINS:-hyperevm,ethereum,arbitrum,base,optimism,sonic,avalanche,berachain}" --days "${RD_DAYS:-90}"
  if want I11 "I11 OEV bids"; then
  if [ ! -f results/25-strategies/svr_multi.csv ]; then
    run "I11 input: how each big liquidation was won (svr_multi, 150 biggest per chain)" "$PY" tools/svr_multi.py --top 150
  fi
  run "I11 other OEV auctions: bids of API3 OEV / Atlas / SVR winners vs GROSS" "$PY" tools/oev_bids.py
  fi
  DU="$(date -u '+%a-%m%d-%H%M' | tr 'A-Z' 'a-z')"
  if want DOORS "I9 + I10 door scans"; then
  run "I9 + I10 door scan: Ethereum, last ${DOOR_ETH_BLOCKS:-300} blocks (1 h)" "$PY" tools/door_scan.py --chain ethereum \
    --blocks "${DOOR_ETH_BLOCKS:-300}" --out-dir "results/48-doors/eth-$DU"
  run "I9 + I10 door scan: Arbitrum, last ${DOOR_ARB_BLOCKS:-3600} blocks (15 min)" "$PY" tools/door_scan.py --chain arbitrum \
    --blocks "${DOOR_ARB_BLOCKS:-3600}" --out-dir "results/48-doors/arb-$DU"
  fi
  say ""
  say "Reports:  results/26-rate-arb/ · results/27-intents/ · results/28-cexdex/ · results/52-redemptions/report.txt ·"
  say "          results/51-oev-bids/report.txt · results/48-doors/eth-$DU/ · results/48-doors/arb-$DU/"
  fi
  ok=0
fi

if [ "$ok" -eq 1 ] && [ "$MODE" = "lending" ]; then
  # idea C: lending protocols / chains Stage 1 did not cover yet (I2 + I5 + Liquity v2 forks), 90 days, verified prices
  LD="results/04-stage1-lending/idea_c"
  run "idea C: Liquity v2 + forks (gas-comp bounty), 90 days" "$PY" tools/liq_stage1.py \
    --chains "${LQ_CHAINS:-ethereum,arbitrum,base,optimism,hyperevm,sonic,avalanche,berachain}" --protocols liquity2 --days 90 --out-dir "$LD/liquity2"
  run "idea C: Silo v2 + Dolomite, 90 days" "$PY" tools/liq_stage1.py \
    --chains "${SD_CHAINS:-ethereum,arbitrum,sonic,avalanche,berachain,mantle,base,polygon}" --protocols silo,dolomite --days 90 --out-dir "$LD/silo_dolomite"
  run "idea C: chain probe (Linea, Sei, Mantle, Fraxtal, Metis, Mode)" "$PY" tools/chain_probe.py --chains linea,sei,mantle,fraxtal,metis,mode
  NEW="$(cat results/25-strategies/chains_ok.txt 2>/dev/null)"
  if [ -z "$NEW" ]; then skip "idea C: Stage 1 on new chains" "no chain passed the probe (see results/25-strategies/chain_probe.txt)"
  else run "idea C: Stage 1 on new chains ($NEW, all protocols, 90 days)" "$PY" tools/liq_stage1.py --chains "$NEW" --days 90 --out-dir "$LD/new_chains"
  fi
  say ""
  say "Reports:  $LD/liquity2/ · $LD/silo_dolomite/ · $LD/new_chains/ (each: report.txt per chain) · results/25-strategies/chain_probe.txt"
  ok=0
fi

if [ "$ok" -eq 1 ] && [ "$MODE" = "races" ]; then
  if run "W6.1 race check: in-time races split SVR vs PUBLIC (newest races.csv)" "$PY" tools/race_svr_split.py; then
    run "X1 EV-optimal bid: every bid policy scored on the same races (offline)" "$PY" tools/bid_ev.py
  fi
  ok=0
fi

if [ "$ok" -eq 1 ] && [ "$MODE" = "triggers" ]; then
  run "R21 interest-driven liqs + R13 hard-exit collateral (Stage 1 files on disk)" "$PY" tools/trigger_scan.py --top 100
  run "R22 bot teardown + gaps: how the top bots win + where they are not (M1 / M3 / M4)" "$PY" tools/bot_teardown.py
  run "R23 exit check of the gap markets (uses R22 output)" "$PY" tools/exit_check.py
  say ""
  say "Reports:  results/30-triggers/report.txt · results/31-teardown/report.txt · results/32-exit/report.txt"
  ok=0
fi

if [ "$ok" -eq 1 ] && [ "$MODE" = "fork" ]; then
  if command -v forge >/dev/null 2>&1 && [ -d contracts/lib/forge-std ]; then
    run "W4 contract tests (offline)" sh -c "cd contracts && forge test --no-match-contract 'Replay|ReadMorpho|ValidityReplay'" || ok=0
    [ -f contracts/test/fixtures/replays.json ] || run "W4 replay cases (25 biggest)" "$PY" tools/w4_replay_cases.py --liqs "$CASES_IN" --n 25
    [ -f contracts/test/fixtures/validity.json ] || run "W3.5 validity cases (same-block, non-SVR)" "$PY" tools/w3_validity_cases.py --liqs "$CASES_IN" --n 15
    run "W4.1 fork read (Morpho getters == raw slots)" sh -c "cd contracts && forge test --match-contract ReadMorpho -vv"
    run "W3.2 + W3.3 fork replay (routes x 100/50/25% size)" sh -c "cd contracts && forge test --match-contract ReplayMorpho -vv"
    run "W3.5 validity-tx replay (update -> our liq)" sh -c "cd contracts && forge test --match-contract ValidityReplay -vv"
  else
    skip "fork tests" "forge not installed or forge-std missing (see contracts/README.md)"
  fi
  ok=0
fi

if [ "$ok" -eq 1 ] && [ "$MODE" = "proofs" ]; then
  run "Go vet + tests" sh -c "go vet ./... && go test ./... -count=1" || ok=0
  run "build liqbot" go build -o bin/liqbot ./cmd/liqbot || ok=0
  if command -v forge >/dev/null 2>&1 && [ -d contracts/lib/forge-std ]; then
    run "W4 contract tests (offline)" sh -c "cd contracts && forge test --no-match-contract 'Replay|ReadMorpho'" || ok=0
  else
    skip "W4 contract tests" "forge not installed or forge-std missing (see contracts/README.md)"
  fi
  if [ "$ok" -eq 1 ]; then
    [ -f contracts/test/fixtures/replays.json ] || run "W4 replay cases (25 biggest)" "$PY" tools/w4_replay_cases.py --liqs "$CASES_IN" --n 25
    [ -f contracts/test/fixtures/replays.json ] &&
      run "W3.2 + W3.3 fork replay (routes x 100/50/25% size)" sh -c "cd contracts && forge test --match-contract Replay -vv"
    run "W2.1 + C4 + W3.4 detect live (60 min)" ./bin/liqbot detect --duration 60m --quiet
  else
    say ""; say "STOP: an offline test failed (see above). Nothing live was run."
  fi
  ok=0 # the research steps below are not part of the proofs
fi

if [ "$ok" -eq 1 ]; then
  # 2. Stage 1 (only if needed)
  fresh=0
  if [ -f "$LIQS" ] && [ -n "$(find "$LIQS" -mmin -1440 2>/dev/null)" ]; then fresh=1; fi
  if [ "${FORCE:-0}" = "1" ] || [ ! -f "$LIQS" ] || { [ "$MODE" = "full" ] && [ "$fresh" -eq 0 ]; }; then
    run "Stage 1 (Base, 90 days)" "$PY" tools/liq_stage1.py --chains base --days 90
  else
    skip "Stage 1 (Base, 90 days)" "liqs.csv is recent; FORCE=1 to rerun"
  fi

  # 3. Stage 2 (net after selling collateral)
  if run "Stage 2 quoter check" "$PY" tools/liq_net_stage2.py --check; then
    if [ "$MODE" = "quick" ]; then
      run "Stage 2 net (cbXRP, 100 liqs)" "$PY" tools/liq_net_stage2.py --pairs cbXRP/USDC --max-liqs 100
    else
      run "Stage 2 net (top 5 pairs)" "$PY" tools/liq_net_stage2.py
    fi
  else
    skip "Stage 2 net" "quoter check failed"
  fi

  # 4. R2 oracle check
  run "R2 oracle check (top 8 markets, 30 days)" "$PY" tools/market_oracle_check.py

  # 5. R5 same-block race: the full-year study 02 data (if present) + R3 recent 60 days WITH failed attempts
  DEEP="results/02-base-morpho-deep/deep_liqs.csv"
  if [ -f "$DEEP" ]; then
    run "R5 same-block study (study 02, full year)" "$PY" tools/sameblock_study.py --liqs "$DEEP"
  else
    skip "R5 same-block study (study 02, full year)" "no $DEEP (run base_morpho_deep.py once, see results/11-same-block)"
  fi
  if [ "$MODE" = "full" ]; then
    RECENT="results/11-same-block/deep_recent"
    mkdir -p "$RECENT"
    START="$(date -u -d '60 days ago' +%F 2>/dev/null || date -u -v-60d +%F)"
    if run "R3 deep study, last 60 days, with failed attempts" "$PY" tools/base_morpho_deep.py --start "$START" --end "$(date -u +%F)" --out-dir "$RECENT"; then
      run "R5 same-block study (last 60 days)" "$PY" tools/sameblock_study.py --liqs "$RECENT/deep_liqs.csv" --out-dir "$RECENT"
    fi
  else
    skip "R3 deep study (60 days, failed attempts)" "full mode only (slow)"
  fi

  # R2b: how much liquidation money goes through Chainlink SVR (price written inside the winner's tx)
  SVR_IN="results/11-same-block/deep_recent/deep_liqs.csv"
  [ -f "$SVR_IN" ] || SVR_IN="results/02-base-morpho-deep/deep_liqs.csv"
  if [ -f "$SVR_IN" ]; then
    run "R2b SVR check (300 biggest liquidations)" "$PY" tools/svr_check.py --liqs "$SVR_IN" --top 300
    run "R20 SVR auction bids (Atlas)" "$PY" tools/svr_bids.py --liqs "$SVR_IN" --top 300
    run "R6 bid study (priority fee per gas vs our rule)" "$PY" tools/bid_study.py --liqs "$SVR_IN" --top 400
  else
    skip "R2b SVR check" "no deep_liqs.csv"
  fi

  # W4 contract: offline tests always; fork replay of real liquidations in full mode
  if command -v forge >/dev/null 2>&1 && [ -d contracts/lib/forge-std ]; then
    run "W4 contract tests (offline)" sh -c "cd contracts && forge test --no-match-contract 'Replay|ReadMorpho|ValidityReplay'"
    if [ "$MODE" = "full" ] && [ -f "$CASES_IN" ]; then
      run "W4 replay cases (25 biggest)" "$PY" tools/w4_replay_cases.py --liqs "$CASES_IN" --n 25
      run "W3.5 validity cases (same-block, non-SVR)" "$PY" tools/w3_validity_cases.py --liqs "$CASES_IN" --n 15
      run "W4 fork tests (read slots + replay + validity)" sh -c "cd contracts && forge test --match-contract 'Replay|ReadMorpho|ValidityReplay' -vv"
    fi
  else
    skip "W4 contract tests" "forge not installed or forge-std missing (see contracts/README.md)"
  fi
fi

say ""
say "════════ SUMMARY ════════"
for i in "${!NAMES[@]}"; do say "$(printf '  %-45s %s' "${NAMES[$i]}" "${STATUS[$i]}")"; done
say ""
if [ "$MODE" = "proofs" ] || [ "$MODE" = "fork" ]; then
  say "Key lines (also in the log above):"
  KEY="$(grep -E '^(PASS|FAIL|WARN|INFO) |replayed [0-9]|USDC-loan cases|median gas|oracle drift|oracle poll \(C4\)|apply: where|seen -> decided \(total\)|decided -> tx built|hiccups|Suite result|\[FAIL|W3\.5:|not liquidatable right|FAILED on every|SKIP:' "$LOG")"
  say "$KEY"
  say ""
fi
say "Reports:  results/04-stage1-lending/base/report.txt · results/07-stage2-net/stage2_report.txt"
say "          results/08-market-checks/oracle_report.txt · results/11-same-block/sameblock_report.txt"
say "          results/11-same-block/deep_recent/{deep_report.txt,sameblock_report.txt}"
say "Attach this ONE file in chat:  $LOG"
