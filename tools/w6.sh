#!/usr/bin/env bash
# W6 live bot helper for the server (E5). One short command instead of long copy-paste blocks.
#   ./tools/w6.sh help
# Never prints keys, the password, .env or RPC URLs.
set -uo pipefail
cd "$(dirname "$0")/.." || exit 1
NAME=w6-live
OUT=results/10-detect-live/w6

up() { docker ps --filter name=$NAME --format '{{.Status}}'; }
logs() { docker logs $NAME 2>&1; }
# hide anything that looks like a URL or a provider host (QuickNode / Alchemy keys live in them)
clean() { sed -E 's#https?://[^ ]+#<url>#g; s#[a-z0-9.-]+\.(quiknode\.pro|g\.alchemy\.com|drpc\.org|drpc\.live)[^ ]*#<rpc-host>#g'; }

save_log() {
	if docker ps -a --format '{{.Names}}' | grep -qx $NAME; then
		f=~/w6-$(date +%m%d-%H%M).log
		logs >"$f"
		echo "log saved: $f ($(wc -l <"$f") lines)"
	fi
}

case "${1:-help}" in
start)
	if [ -n "$(up)" ]; then echo "already running: $(up)"; exit 0; fi
	docker rm -f $NAME >/dev/null 2>&1
	git pull -q && echo "code: $(git log --oneline -1)"
	docker compose build -q liqbot >/dev/null 2>&1 || docker compose build
	# NOW_LIVE=1 (Dumidu 2026-11-24, results/76 §4): lane 2 sends "now" plans (SVR leftovers, position-word guard),
	# waiting plans keep lane 1 only. Same caps and gates ($10/day loss, kill at 2 reverts in a row). Default: both lanes wait.
	LANES=/keys/lane1,/keys/lane2
	NOW_ARGS=()
	if [ "${NOW_LIVE:-0}" = "1" ]; then
		LANES=/keys/lane1
		NOW_ARGS=(-m1-now-validity -now-lane-keys /keys/lane2)
		# NOW_ALL=1 (2026-12-03): every liquidatable-NOW hit, not only SVR-priced markets (A1 Dec 3: 2,014 races dropped)
		[ "${NOW_ALL:-0}" = "1" ] && NOW_ARGS+=(-m1-now-all) && echo "NOW_ALL=1: now plans for EVERY market"
		echo "NOW_LIVE=1: lane 2 = \"now\" plans (SVR leftovers), lane 1 = waiting plans"
	fi
	# ONE_LANE=1 (Dumidu 2026-11-26): lane 2 is emptied to fund the Ethereum MEV-Share bot -> waiting plans use lane 1 only
	if [ "${ONE_LANE:-0}" = "1" ]; then
		LANES=/keys/lane1
		NOW_ARGS=()
		echo "ONE_LANE=1: only lane 1 (lane 2 is not used)"
	fi
	read -r -s -p "bot key password: " BOT_KEY_PW; echo; export BOT_KEY_PW
	docker run -d --name $NAME --env-file .env -e BOT_KEY_PW -u "$(id -u):$(id -g)" \
		--log-opt max-size=50m --log-opt max-file=5 \
		-p 127.0.0.1:9108:9108 \
		-v "$PWD/results:/app/results" -v "$PWD/data:/app/data" -v "$HOME/mev-keys:/keys:ro" liqbot:latest \
		detect -modules m1 -modules-config config/base_modules_w6.json -m1-wait-batch \
		-live -confirm-live base -bot-key /keys/bot \
		-validity-live -lane-keys "$LANES" ${NOW_ARGS[@]+"${NOW_ARGS[@]}"} \
		-gas-base 175000 -rpc-pool-overflow="${RPC_OVERFLOW:-false}" \
		-metrics-addr 0.0.0.0:9108 \
		-flashblocks=false -rps 3 -poll 2s -range-whole -range-blocks 20 -m1-wait-max 10 -duration 168h \
		-out-dir $OUT >/dev/null
	unset BOT_KEY_PW
	echo "starting... (60 s)"; sleep 60
	echo "status: $(up)"
	logs | grep -E '^live|^modules|^now|^ws first|^rps|refusing|  - |^error' | clean | cut -c1-220
	[ -z "$(up)" ] && echo "❌ NOT running: read the lines above (wrong password? gate failed?)"
	;;
stop)
	save_log
	docker stop -t 60 $NAME >/dev/null 2>&1 && docker rm $NAME >/dev/null && echo "stopped"
	;;
restart)
	"$0" stop; "$0" start
	;;
status)
	s=$(up)
	if [ -z "$s" ]; then echo "❌ bot is OFF  → ./tools/w6.sh start"; exit 1; fi
	L=$(logs | grep -v '^monitor ')   # the startup line lists the alert NAMES it watches: not alerts
	echo "✅ running: $s   code: $(git log --oneline -1 | cut -c1-60)"
	echo "results : landed $(grep -c 'RESULT.* landed' <<<"$L") · reverted $(grep -c 'RESULT.* reverted' <<<"$L") · not-included \$0 $(grep -c 'RESULT.* not-included' <<<"$L")"
	echo "lanes   : replaced (preempt) $(grep -c ' replaced ' <<<"$L") · lanes full $(grep -c 'every lane has a waiting tx' <<<"$L")"
	echo "now     : plans $(grep -c '^DECIDE M1n' <<<"$L") · sent $(grep -c '^DECIDE M1n .*: sent ·' <<<"$L")   (NOW_LIVE=1; landed / reverted are in 'results' above)"
	echo "rpc     : 429 $(grep -c '429' <<<"$L") · 402 $(grep -c '402' <<<"$L") · timeouts $(grep -ciE 'timeout|deadline exceeded' <<<"$L")"
	echo "alerts  : LOW_GAS $(grep -c 'LOW_GAS' <<<"$L") · KILLED $(grep -c 'M1_KILLED' <<<"$L") · panic $(grep -ciE 'panic|fatal' <<<"$L")"
	;;
money)
	L=$(logs)
	echo "--- last results (landed = win · reverted = loss ~\$7 · not-included = \$0)"
	grep 'RESULT' <<<"$L" | tail -10 | clean | cut -c1-200
	echo "--- ledger (all runs)"
	docker run --rm -u "$(id -u):$(id -g)" -v "$PWD/data:/app/data" liqbot:latest pnl 2>&1 | clean | tail -25
	echo "--- last daily report"
	grep -q 'DAILY' <<<"$L" && grep -A8 'DAILY' <<<"$L" | tail -9 | clean || echo "(none yet in this run: it comes at 23:55 UTC)"
	;;
races)
	# newest races*.csv FILE (an empty find must not fall back to "ls -t" of the current folder: printed "data")
	R=$(find $OUT results/10-detect-live -type f -name 'races*.csv' -printf '%T@ %p\n' 2>/dev/null | sort -rn | head -1 | cut -d' ' -f2-)
	[ -z "$R" ] && { echo "no races.csv yet"; exit 0; }
	echo "file: $R ($(($(wc -l <"$R") - 1)) races)"
	echo "--- class";   cut -d, -f4 "$R" | tail -n +2 | sort | uniq -c | sort -rn | head -6
	echo "--- verdict"; cut -d, -f5 "$R" | tail -n +2 | sort | uniq -c | sort -rn | head -6
	;;
lanes)
	logs | grep -E 'validity: | replaced |LOW_GAS|lane [0-9] holds' | tail -15 | clean | cut -c1-200
	;;
log)
	docker logs -f --tail 50 $NAME 2>&1 | clean
	;;
save)
	save_log
	;;
dash)
	echo "On your MAC (not here):   ssh -L 9108:127.0.0.1:9108 e5"
	echo "then open in the browser:  http://localhost:9108/dash"
	;;
*)
	cat <<'EOF'
./tools/w6.sh <command>
  status    is it running? wins / losses / lane + RPC counts   (daily check)
  money     last results, the profit ledger, last DAILY report
  races     races seen: class + verdict
  lanes     what the 2 lanes did lately (park / replace / LOW_GAS)
  log       live log (Ctrl-C stops the VIEW only, not the bot)
  start     pull + build + start (asks the bot password)
            RPC load is split evenly over BASE_RPC_URL + BASE_RPC_POOL (RPC_OVERFLOW=true: main first, pool only on refusal)
            NOW_LIVE=1 ./tools/w6.sh restart : lane 2 sends "now" plans (SVR leftovers), lane 1 keeps the waiting plans
            NOW_LIVE=1 NOW_ALL=1 ./tools/w6.sh restart : lane 2 = now plans for ALL markets (not only SVR)
            ONE_LANE=1 ./tools/w6.sh restart : lane 1 only (lane 2 emptied / not used)
            heads come by websocket when BASE_WS_URL is set in .env (free: wss://base-rpc.publicnode.com)
  stop      save the log, then stop
  restart   stop + start (after a code update)
  save      save the log to ~/w6-<date>.log
  dash      how to open the dashboard from your Mac
EOF
	;;
esac
