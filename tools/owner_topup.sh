#!/usr/bin/env bash
# Refill a validity lane with ETH from the OWNER wallet's USDC profit (Base). Runs on the MAC: the owner key never
# goes to the server. DRY RUN by default: it only shows the plan. Nothing moves without --send.
#
#   ./tools/owner_topup.sh lane1 20          # dry run: quote $20 USDC -> ETH -> lane 1
#   ./tools/owner_topup.sh lane1 20 --send   # do it (asks the OWNER password once)
#   ./tools/owner_topup.sh lane1 weth --send # resume: a run that stopped after the swap -> unwrap the owner's WETH + send
#
# Steps with --send (each its own tx, each checked; if one fails, the funds stay in the owner wallet and a re-run
# is safe):  approve EXACT amount -> Uniswap V3 swap USDC->WETH (0.05 % pool, max 1 % slippage) -> unwrap WETH ->
# send that ETH to the lane.
# Safety: only to an address the Liquidator contract allows (isBot), $1..$200 per run, chain id 8453 only.
# Env: OWNER_KEYSTORE (default ~/mev-keys/owner; password asked once) · BASE_RPC (default https://mainnet.base.org)
#      TOPUP_SIGNER (tests only, e.g. an anvil key: replaces the keystore)
# Addresses verified on-chain 2026-11-15 (router + quoter -> factory 0x3312…FDfD, router WETH9 = 0x4200…0006).
set -euo pipefail

USDC=0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913
WETH=0x4200000000000000000000000000000000000006
ROUTER=0x2626664c2603336E57B271c5C0b26F421741e481 # Uniswap SwapRouter02 (Base)
QUOTER=0x3d4e44Eb1374240CE5F1B871ab261CD16335B76a # Uniswap QuoterV2 (Base)
LIQUIDATOR=0x186c6f0daCB95fe90F9F1Ce3DF26404b8483910B
FEE=500        # USDC/WETH 0.05 % pool (0xd0b5…F224)
SLIP_BPS=100   # 1 %
MAX_USD=200
LANE1=0x679d49A87Af1028A94F92C717FA394825345544d
LANE2=0x2FE5B386e7c799d6ACd7bC47568277fcF4D0624F

RPC=${BASE_RPC:-https://mainnet.base.org}
die() { echo "❌ $*" >&2; exit 1; }
command -v cast >/dev/null || PATH="$HOME/.foundry/bin:$PATH"
command -v cast >/dev/null || die "cast (Foundry) not found: install with  curl -L https://foundry.paradigm.xyz | bash && foundryup"

[ $# -ge 2 ] || { sed -n '2,9p' "$0"; exit 1; }
case "$1" in
lane1) LANE=$LANE1 ;; lane2) LANE=$LANE2 ;;
0x*) LANE=$1 ;; *) die "lane must be lane1, lane2 or a 0x address" ;;
esac
USD=$2
SEND=0; [ "${3:-}" = "--send" ] && SEND=1
RESUME=0; [ "$USD" = weth ] && RESUME=1 && USD=1
[[ $USD =~ ^[0-9]+$ ]] && [ "$USD" -ge 1 ] && [ "$USD" -le $MAX_USD ] || die "amount must be a whole number of USD, 1..$MAX_USD (or 'weth' to resume)"
AMT=$((USD * 1000000)) # USDC has 6 decimals

[ "$(cast chain-id --rpc-url "$RPC")" = 8453 ] || die "RPC is not Base (chain id 8453)"
[ "$(cast call $LIQUIDATOR 'isBot(address)(bool)' "$LANE" --rpc-url "$RPC")" = true ] ||
	die "$LANE is NOT a lane of the Liquidator (isBot false): refusing to send"

# signer: the owner keystore (password asked once, kept only in this process) or a test key
if [ -n "${TOPUP_SIGNER:-}" ]; then
	read -r -a SIGNER <<<"$TOPUP_SIGNER"
else
	KS=${OWNER_KEYSTORE:-$HOME/mev-keys/owner}
	[ -f "$KS" ] || die "owner keystore not found: $KS (set OWNER_KEYSTORE)"
	# the password goes to a private temp file (mode 600, deleted on exit): never on the command line (ps) or disk for long
	read -r -s -p "OWNER key password: " PW; echo
	PWD_DIR=$(mktemp -d); chmod 700 "$PWD_DIR"; trap 'rm -rf "$PWD_DIR"' EXIT
	(umask 077; printf '%s' "$PW" >"$PWD_DIR/p"); unset PW
	SIGNER=(--keystore "$KS" --password-file "$PWD_DIR/p")
fi
OWNER=$(cast wallet address "${SIGNER[@]}")

usdc_bal=$(cast call $USDC 'balanceOf(address)(uint256)' "$OWNER" --rpc-url "$RPC" | awk '{print $1}')
eth_bal=$(cast balance "$OWNER" --rpc-url "$RPC")
lane_bal=$(cast balance "$LANE" --rpc-url "$RPC")
quote=$(cast call $QUOTER 'quoteExactInputSingle((address,address,uint256,uint24,uint160))(uint256,uint160,uint32,uint256)' \
	"($USDC,$WETH,$AMT,$FEE,0)" --rpc-url "$RPC" | head -1 | awk '{print $1}')
min_out=$(python3 -c "print($quote*(10000-$SLIP_BPS)//10000)")
eth() { cast from-wei "$1" | awk '{printf "%.6f", $1}'; }
ge() { python3 -c "import sys; sys.exit(0 if int('$1') >= int('$2') else 1)"; } # exact big-int a >= b

if [ $RESUME = 1 ]; then
	got=$(cast call $WETH 'balanceOf(address)(uint256)' "$OWNER" --rpc-url "$RPC" | awk '{print $1}')
	echo "owner   $OWNER  ·  $(eth "$got") WETH to unwrap and send  ·  lane $LANE ($(eth "$lane_bal") ETH now)"
	ge "$got" 1 || die "owner holds no WETH: nothing to resume"
	[ $SEND = 1 ] || { echo "DRY RUN: nothing sent. Add --send to do it."; exit 0; }
fi
[ $RESUME = 1 ] || echo "owner   $OWNER  ·  $(python3 -c "print(f'{$usdc_bal/1e6:.2f}')") USDC  ·  $(eth "$eth_bal") ETH (pays the swap gas)"
[ $RESUME = 1 ] || echo "lane    $LANE  ·  $(eth "$lane_bal") ETH now  (allowed by the Liquidator ✅)"
[ $RESUME = 1 ] || echo "plan    \$$USD USDC -> ≈ $(eth "$quote") ETH (min $(eth "$min_out") at 1 % slippage) -> lane"
[ $RESUME = 1 ] || ge "$usdc_bal" "$AMT" || die "owner has less than \$$USD USDC"
ge "$eth_bal" 200000000000000 || die "owner needs ≥ 0.0002 ETH for gas"
if [ $RESUME = 0 ] && [ $SEND = 0 ]; then echo "DRY RUN: nothing sent. Add --send to do it."; exit 0; fi

# a receipt with status 0x1 -> its tx hash; anything else stops the run (funds stay in the owner wallet)
ok() { grep -q '"status":"0x1"' <<<"$1" || die "$2 failed: $(head -c 300 <<<"$1")
   funds stay in the owner wallet · after the swap step, resume with:  $0 <lane> weth --send"
   grep -o '"transactionHash":"0x[0-9a-f]*"' <<<"$1" | head -1 | cut -d'"' -f4; }
tx() { cast send "$@" "${SIGNER[@]}" --rpc-url "$RPC" --json 2>&1 || true; }

if [ $RESUME = 0 ]; then
allow=$(cast call $USDC 'allowance(address,address)(uint256)' "$OWNER" $ROUTER --rpc-url "$RPC" | awk '{print $1}')
if ! ge "$allow" "$AMT"; then
	echo "1/4 approve exactly $USD USDC ..."; ok "$(tx $USDC 'approve(address,uint256)' $ROUTER $AMT)" approve >/dev/null
else echo "1/4 approve: already enough"; fi
weth0=$(cast call $WETH 'balanceOf(address)(uint256)' "$OWNER" --rpc-url "$RPC" | awk '{print $1}')
echo "2/4 swap USDC -> WETH ..."
h=$(ok "$(tx $ROUTER 'exactInputSingle((address,address,uint24,address,uint256,uint256,uint160))' "($USDC,$WETH,$FEE,$OWNER,$AMT,$min_out,0)")" swap)
echo "    $h"
weth1=$(cast call $WETH 'balanceOf(address)(uint256)' "$OWNER" --rpc-url "$RPC" | awk '{print $1}')
got=$(python3 -c "print($weth1-$weth0)")
ge "$got" "$min_out" || die "swap gave $got wei < min $min_out (WETH stays in the owner wallet)"
fi
echo "3/4 unwrap $(eth "$got") WETH -> ETH ..."; ok "$(tx $WETH 'withdraw(uint256)' "$got")" unwrap >/dev/null
echo "4/4 send $(eth "$got") ETH -> lane ..."
h=$(ok "$(tx "$LANE" --value "$got")" send)
echo "    $h"
echo "✅ lane $LANE now $(eth "$(cast balance "$LANE" --rpc-url "$RPC")") ETH (was $(eth "$lane_bal"))"
