#!/usr/bin/env bash
# A1_SHAPE=VM.Standard.E2.1.Micro A1_SLEEP=120 ./tools/oci_a1_retry.sh  -> the AMD Micro instead (backup, ORACLE_MICRO.md)
# Oracle Always Free A1 (ARM) is "Out of host capacity" in Ashburn most of the time (2026-11-07, every try).
# This asks Oracle for ONE A1.Flex instance (1 OCPU / 6 GB = inside the Always Free limits) about once a minute,
# rotating the availability domains, until one is created. Then it stops (and pings Discord if ALERT_WEBHOOK is set).
#
#   setup once:  docs/ORACLE_A1.md (OCI CLI + an API key; the key lives in ~/.oci, never in the repo)
#   find ids:    ./tools/oci_a1_retry.sh --discover        (prints compartment, ADs, image, subnet; creates nothing)
#   run:         nohup ./tools/oci_a1_retry.sh > ~/a1_retry.log 2>&1 &      ·  watch: tail -f ~/a1_retry.log
#   self-test:   ./tools/oci_a1_retry.sh --selftest        (offline: how Oracle's error texts are read)
#
# Safety: it never creates a second one (checks for a live instance named $NAME first), stops on a limit error,
# and only asks for the Always Free shape. The SSH key = this server's ~/.ssh/authorized_keys (the same key you
# log in with), so the new instance opens with the key you already have.
set -u

SHAPE="${A1_SHAPE:-VM.Standard.A1.Flex}"   # or VM.Standard.E2.1.Micro (AMD, 1 OCPU / 1 GB, Always Free x2; docs/ORACLE_MICRO.md)
case "$SHAPE" in *Micro*) DEF_NAME=w6-micro ;; *) DEF_NAME=w6-a1 ;; esac
NAME="${A1_NAME:-$DEF_NAME}"
OCPUS="${A1_OCPUS:-1}"
MEM_GB="${A1_MEM_GB:-6}"
SUBNET_NAME="${A1_SUBNET_NAME:-public subnet-w6-vcn}"
SSH_KEYS="${A1_SSH_KEYS:-$HOME/.ssh/authorized_keys}"
SLEEP="${A1_SLEEP:-60}"
OCI="${OCI_BIN:-oci}"

log() { echo "$(date -u '+%F %T') UTC  $*"; }

# count: what `oci ... --query length(...)` printed -> a number, or "?" (2026-11-07: with NO matching instance the
# CLI prints nothing at all, not 0; the first version read "" as "one exists" and stopped at once)
count() {
  case "$1" in
    ""|null|"[]") echo 0 ;;
    *[!0-9]*) echo "?" ;;
    *) echo "$1" ;;
  esac
}

# classify: one line of Oracle's answer -> capacity | throttled | limit | auth | other
classify() {
  case "$1" in
    *"Out of host capacity"*|*"out of capacity"*|*"OutOfHostCapacity"*) echo capacity ;;
    *"TooManyRequests"*|*"Too many requests"*|*"429"*) echo throttled ;;
    *"LimitExceeded"*|*"limit"*"exceeded"*|*"QuotaExceeded"*) echo limit ;;
    *"NotAuthenticated"*|*"NotAuthorizedOrNotFound"*|*"401"*) echo auth ;;
    *) echo other ;;
  esac
}

if [ "${1:-}" = "--selftest" ]; then
  ok=1
  t() { got="$(classify "$1")"; [ "$got" = "$2" ] || { echo "FAIL: '$1' -> $got (want $2)"; ok=0; }; }
  t '"message": "Out of host capacity.", "status": 500' capacity
  t '"code": "TooManyRequests", "status": 429' throttled
  t '"code": "LimitExceeded", "message": "standard-a1-core-count limit exceeded"' limit
  t '"code": "NotAuthenticated", "status": 401' auth
  t '"code": "InvalidParameter"' other
  c() { got="$(count "$1")"; [ "$got" = "$2" ] || { echo "FAIL: count '$1' -> $got (want $2)"; ok=0; }; }
  c "" 0; c null 0; c "[]" 0; c 0 0; c 1 1; c "ServiceError: 401" "?"
  [ "$ok" = 1 ] && echo "selftest OK" || exit 1
  exit 0
fi

command -v "$OCI" >/dev/null || { echo "oci CLI not found: docs/ORACLE_A1.md step 1"; exit 1; }
C="${A1_COMPARTMENT:-$(sed -n 's/^tenancy *= *//p' ~/.oci/config | head -1)}"
[ -n "$C" ] || { echo "no tenancy in ~/.oci/config: docs/ORACLE_A1.md step 2"; exit 1; }

ADS="$($OCI iam availability-domain list -c "$C" --query 'data[].name' --raw-output 2>&1)" || { echo "AD list failed: $ADS"; exit 1; }
ADS="$(echo "$ADS" | python3 -c 'import json,sys; print("\n".join(json.load(sys.stdin)))')"
IMG="${A1_IMAGE:-$($OCI compute image list -c "$C" --operating-system "Canonical Ubuntu" --operating-system-version "24.04" \
  --shape "$SHAPE" --sort-by TIMECREATED --sort-order DESC --query 'data[0].id' --raw-output 2>&1)}"
SUB="${A1_SUBNET:-$($OCI network subnet list -c "$C" --query "data[?\"display-name\"=='$SUBNET_NAME'].id | [0]" --raw-output 2>&1)}"

if [ "${1:-}" = "--discover" ]; then
  echo "compartment (tenancy): $C"
  echo "availability domains:"; echo "$ADS" | sed 's/^/  /'
  echo "image (Ubuntu 24.04 for $SHAPE): $IMG"
  echo "subnet '$SUBNET_NAME': $SUB"
  echo "ssh keys file: $SSH_KEYS ($(wc -l < "$SSH_KEYS" 2>/dev/null || echo missing) key line(s))"
  exit 0
fi

case "$IMG" in ocid1.image.*) ;; *) echo "image not found: $IMG"; exit 1 ;; esac
case "$SUB" in ocid1.subnet.*) ;; *) echo "subnet '$SUBNET_NAME' not found: $SUB"; exit 1 ;; esac
[ -s "$SSH_KEYS" ] || { echo "ssh keys file $SSH_KEYS missing"; exit 1; }

# the webhook: from the env, else the bot's .env (2026-11-09: started with nohup, the env had none -> no ping)
ENV_FILE="$(dirname "$0")/../.env"
if [ -z "${ALERT_WEBHOOK:-}" ] && [ -f "$ENV_FILE" ]; then
  ALERT_WEBHOOK="$(sed -n 's/^ALERT_WEBHOOK=//p' "$ENV_FILE" | head -1 | tr -d "\"'")"
fi

notify() {
  [ -n "${ALERT_WEBHOOK:-}" ] || return 0
  curl -s -m 10 -H 'Content-Type: application/json' -d "{\"content\":\"$1\"}" "$ALERT_WEBHOOK" >/dev/null || true
}

live() {  # number of instances named $NAME that are provisioning / running
  $OCI --no-retry compute instance list -c "$C" --display-name "$NAME" --all \
    --query "length(data[?\"lifecycle-state\"=='RUNNING' || \"lifecycle-state\"=='PROVISIONING' || \"lifecycle-state\"=='STARTING'])" \
    --raw-output 2>/dev/null || echo "?"
}

SHAPE_ARGS=(--shape "$SHAPE")
case "$SHAPE" in *Flex*) SHAPE_ARGS+=(--shape-config "{\"ocpus\":$OCPUS,\"memoryInGBs\":$MEM_GB}") ;; esac
log "asking for $NAME: $SHAPE $( [[ $SHAPE == *Flex* ]] && echo "$OCPUS OCPU / $MEM_GB GB" ), every ${SLEEP}s, ADs: $(echo $ADS) · Discord ping: $([ -n "${ALERT_WEBHOOK:-}" ] && echo on || echo OFF)"
if [ "${1:-}" = "--test-ping" ]; then
  notify "A1 retry script: test ping (Discord works)"
  log "test ping sent"
  exit 0
fi
n=0
nads=$(echo "$ADS" | wc -w)
while true; do
  limited=0   # ADs that said LimitExceeded this round (the Micro exists in ONE AD only: the others say limit 0)
  for AD in $ADS; do
    n=$((n + 1))
    have="$(count "$(live)")"
    if [ "$have" = "?" ]; then
      log "try $n: could not check for an existing $NAME (API hiccup): waiting, nothing created"
      sleep "$SLEEP"
      continue
    fi
    if [ "$have" -gt 0 ]; then
      log "an instance named $NAME already exists ($have): done"
      exit 0
    fi
    # --no-retry: the CLI otherwise retries "Out of host capacity" (a 500) by itself for minutes per try
    out="$($OCI --no-retry compute instance launch -c "$C" --availability-domain "$AD" --display-name "$NAME" \
      "${SHAPE_ARGS[@]}" \
      --image-id "$IMG" --subnet-id "$SUB" --assign-public-ip true --ssh-authorized-keys-file "$SSH_KEYS" 2>&1)"
    if [ $? -eq 0 ]; then
      log "✅ CREATED in $AD after $n tries. Console -> Compute -> Instances -> $NAME (public IP shows when RUNNING)"
      notify "A1 instance $NAME created in $AD after $n tries"
      exit 0
    fi
    kind="$(classify "$out")"
    case "$kind" in
      capacity)  log "try $n $AD: out of capacity" ;;
      throttled) log "try $n $AD: Oracle says too many requests: waiting 5 min"; sleep 300 ;;
      limit)
        limited=$((limited + 1))
        if [ "$limited" -ge "$nads" ]; then
          log "try $n $AD: LIMIT in every AD (the free quota is used, or this shape is not free here): stopping. $(echo "$out" | tr '\n' ' ' | cut -c1-160)"; exit 1
        fi
        log "try $n $AD: limit 0 in this AD (shape not offered here?): next AD" ;;
      auth)      log "try $n $AD: API key / permission problem: stopping. $(echo "$out" | tr '\n' ' ' | cut -c1-200)"; exit 1 ;;
      *)         log "try $n $AD: other error: $(echo "$out" | tr '\n' ' ' | cut -c1-200)" ;;
    esac
    sleep "$SLEEP"
  done
done
