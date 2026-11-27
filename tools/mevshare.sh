#!/usr/bin/env bash
# Track #3 (Ethereum MEV-Share backruns) helper for the A1 server. One short command instead of long copy-paste blocks.
#   ./tools/mevshare.sh help
# Never prints keys, the password, .env or RPC URLs. Live sending needs THREE things on purpose:
#   deployments/ethereum.json with the EthBackrun address · ~/mev-keys/eth-bot (keystore) · the password typed at start
set -uo pipefail
cd "$(dirname "$0")/.." || exit 1
NAME=mevshare
OUT=results/75-mevshare-dry
KILL=data/mevshare.KILL # the bot checks it before every send (inside the container: /app/data/mevshare.KILL)
RPC="${MS_RPC:-https://ethereum-rpc.publicnode.com}" # export MS_RPC=... for a private RPC (never printed)
# read-only dashboard: the bot serves /dash on 9118 inside the container; published to THIS server's localhost only
DASH=(-p 127.0.0.1:9118:9118)
DASHFLAG=(-dash-addr 0.0.0.0:9118)

up() { docker ps --filter name=$NAME --format '{{.Status}}'; }
logs() { docker logs $NAME 2>&1; }
clean() { sed -E 's#https?://[^ ]+#<url>#g'; }
contract() { sed -nE 's/.*"ethbackrun"[^"]*"(0x[0-9a-fA-F]{40})".*/\1/p' deployments/ethereum.json 2>/dev/null | head -1; }

save_log() {
	if docker ps -a --format '{{.Names}}' | grep -qx $NAME; then
		f=~/mevshare-$(date +%m%d-%H%M).log
		logs >"$f"
		echo "log saved: $f ($(wc -l <"$f") lines)"
	fi
}

build() {
	git pull -q && echo "code: $(git log --oneline -1)"
	docker compose build -q liqbot >/dev/null 2>&1 || docker compose build
	mkdir -p data "$OUT"
}

# common flags (caps: change them here, one place). Live searches sizes only up to CAP_SIZE_USD (-max-usd): before
# 2026-11-27 it searched up to $50k, then REFUSED every best size above the cap (A1: 14 of 14 would-sends refused
# "size $3.5k > cap $2k") instead of sending the best size within the cap. 0.98 x cap: a price tick between search and check cannot push it over.
CAPS=(-cap-size-usd "${CAP_SIZE_USD:-2000}" -cap-gas-eth-day "${CAP_GAS_ETH_DAY:-0.006}" -min-bot-eth "${MIN_BOT_ETH:-0.002}"
	-cap-bundles-day 5000 -pause-after-errors 10 -blocks-ahead 2 -gas 350000 -gas-limit 600000 -bid-share "${BID_SHARE:-0.90}")

case "${1:-help}" in
dry)
	# 24 h dry run, no keys (the step-1 measurement with the step-2 gas number and WETH-first cycles)
	if [ -n "$(up)" ]; then echo "already running: $(up)"; exit 0; fi
	docker rm -f $NAME >/dev/null 2>&1
	build
	docker run -d --name $NAME -u "$(id -u):$(id -g)" --log-opt max-size=50m --log-opt max-file=5 "${DASH[@]}" \
		-v "$PWD/results:/app/results" -v "$PWD/data:/app/data" liqbot:latest \
		mevshare-dry -rpc "$RPC" -logs-rpc "$RPC" -lookup-async -weth-first -gas 350000 -duration "${HOURS:-24}h" -out-dir $OUT \
		"${DASHFLAG[@]}" >/dev/null
	sleep 45; echo "status: $(up)"; logs | grep -E '^mevshare-dry|^csv' | clean | cut -c1-200
	;;
start)
	if [ -n "$(up)" ]; then echo "already running: $(up)"; exit 0; fi
	C=$(contract)
	[ -z "$C" ] && { echo "❌ no EthBackrun address in deployments/ethereum.json (deploy first: docs/MEVSHARE_LIVE.md)"; exit 1; }
	[ -f ~/mev-keys/eth-bot ] || { echo "❌ ~/mev-keys/eth-bot (bot keystore) not found"; exit 1; }
	[ -f "$KILL" ] && { echo "⚠️  kill file $KILL exists: nothing will be sent until ./tools/mevshare.sh resume"; }
	docker rm -f $NAME >/dev/null 2>&1
	build
	read -r -s -p "eth bot key password: " BOT_KEY_PW; echo; export BOT_KEY_PW
	docker run -d --name $NAME --env-file .env -e BOT_KEY_PW -u "$(id -u):$(id -g)" \
		--log-opt max-size=50m --log-opt max-file=5 "${DASH[@]}" \
		-v "$PWD/results:/app/results" -v "$PWD/data:/app/data" -v "$HOME/mev-keys:/keys:ro" liqbot:latest \
		mevshare-dry -rpc "$RPC" -logs-rpc "$RPC" -duration 168h -out-dir $OUT \
		-max-usd "$(awk -v c="${CAP_SIZE_USD:-2000}" 'BEGIN{print c*0.98}')" -lookup-async \
		-live on -confirm-live ethereum -contract "$C" -bot-key /keys/eth-bot -kill-file /app/data/mevshare.KILL \
		${LIVE_UNVERIFIED:+-live-unverified} "${CAPS[@]}" "${DASHFLAG[@]}" >/dev/null
	unset BOT_KEY_PW
	echo "starting... (60 s: the pool book loads first)"; sleep 60
	echo "status: $(up)"
	logs | grep -E '^LIVE|^mevshare-dry|refused|ALERT|^error' | clean | cut -c1-220
	[ -z "$(up)" ] && echo "❌ NOT running: read the lines above (wrong password? a gate refused?)"
	;;
kill)
	touch "$KILL" && echo "🛑 kill file set: no more bundles from now on (the process keeps measuring). resume: ./tools/mevshare.sh resume"
	;;
resume)
	rm -f "$KILL" && echo "▶️  kill file removed: sending again (if -live)"
	;;
stop)
	save_log
	docker stop -t 30 $NAME >/dev/null 2>&1 && docker rm $NAME >/dev/null && echo "stopped"
	;;
status)
	s=$(up)
	if [ -z "$s" ]; then echo "❌ OFF  → ./tools/mevshare.sh dry | start"; exit 1; fi
	L=$(logs)
	echo "✅ running: $s   code: $(git log --oneline -1 | cut -c1-60)   kill file: $([ -f "$KILL" ] && echo SET || echo no)"
	echo "would send $(grep -c 'WOULD SEND' <<<"$L") · sent $(grep -c '^  SENT' <<<"$L") · not sent $(grep -c 'not sent:' <<<"$L") · WON $(grep -c 'MEVSHARE_WON' <<<"$L") · relay errors $(grep -c 'MEVSHARE_SEND_ERR' <<<"$L") · KILLED $(grep -c 'MEVSHARE_KILLED' <<<"$L")"
	echo "sim after landing: ok $(grep -c '^  SIM ok' <<<"$L") · revert $(grep -c '^  SIM revert' <<<"$L") · error $(grep -c '^  SIM error' <<<"$L")   (revert = builders dropped it; reason in: ./tools/mevshare.sh log | grep SIM)"
	grep -E '^LIVE: ' <<<"$L" | tail -1 | cut -c1-300
	grep -E '^WOULD SEND [0-9]|^per day' <<<"$L" | tail -2 | cut -c1-220
	echo "rpc: 429 $(grep -c '429' <<<"$L") · panic $(grep -ciE 'panic|fatal' <<<"$L")"
	;;
report)
	logs | awk '/── mevshare-dry/{buf=""} {buf=buf $0 "\n"} END{printf "%s", buf}' | clean | tail -25
	;;
log)
	docker logs -f --tail 50 $NAME 2>&1 | clean
	;;
dash)
	if curl -fsS -m 3 -o /dev/null http://127.0.0.1:9118/state; then echo "✅ dashboard is up on this server (127.0.0.1:9118, localhost only)"
	else echo "❌ no dashboard on 127.0.0.1:9118 (bot off, or started before the dashboard existed: ./tools/mevshare.sh stop, then dry | start)"; fi
	echo "On your MAC (not here):   ssh -L 9119:127.0.0.1:9118 a1"
	echo "then open in the browser:  http://localhost:9119/dash"
	;;
save)
	save_log
	;;
*)
	cat <<'EOF'
./tools/mevshare.sh <command>          (track #3, Ethereum MEV-Share backruns)
  dry       24 h DRY RUN, no keys (HOURS=4 ./tools/mevshare.sh dry for a shorter one)
  start     LIVE: pull + build + start (asks the eth bot password). Needs deployments/ethereum.json + ~/mev-keys/eth-bot
            caps (env): CAP_SIZE_USD=2000 CAP_GAS_ETH_DAY=0.006 MIN_BOT_ETH=0.002 BID_SHARE=0.90 · LIVE_UNVERIFIED=1
  status    running? would-send / sent / WON / errors / kill (daily check)
  report    the last 10-min report block
  kill      stop SENDING at once (touches data/mevshare.KILL; the run keeps measuring)
  resume    send again (removes the kill file)
  log       live log (Ctrl-C stops the VIEW only)
  dash      is the read-only dashboard up? + the ssh tunnel command for the Mac
  stop      save the log, then stop
  save      save the log to ~/mevshare-<date>.log
EOF
	;;
esac
