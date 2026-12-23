#!/usr/bin/env bash
# The one-minute walkthrough against a live gateway: a 402, a paid call that is settled on
# chain before it is served, a replay refused, and a route that is never priced. With
# DEMO_KUBE=1 it first shows the PaymentPolicy, and at the end deletes and re-applies it
# to show the route going free and priced again.
#
#   make build                                   # bin/x402-buyer
#   bin/x402-buyer keygen                        # then send the address test USDC on Base
#                                                # Sepolia from https://faucet.circle.com
#   tools/demo/walkthrough.sh                    # Enter between steps
#
#   DEMO_FAST=1    run straight through
#   DEMO_PAUSE=3   wait that many seconds between steps instead of for Enter (recordings)
#   DEMO_KUBE=1    include the kubectl steps (needs access to the cluster)
#   BASE=http://…  the gateway; the default is the project's demo cluster
#   URL=http://…   the priced URL; the default is BASE/get
#
# Spends 0.002 test USDC per run (one paid call, one replayed signature that pays once).
# The recording in the README is this script: see tools/demo/README.md.
set -euo pipefail

BASE="${BASE:-http://x402-22ade072.nip.io}"
BUYER="${BUYER:-bin/x402-buyer}"
POLICY="${POLICY:-deploy/k8s/demo/40-paymentpolicy.yaml}"
URL="${URL:-$BASE/get}"

bold() { printf '\n\033[1m%s\033[0m\n' "$*"; }
run() { printf '\033[2m$ %s\033[0m\n' "$*"; "$@"; }
status() { curl -s -o /dev/null -w '%{http_code}' "$@"; }
pause() {
  if [[ -n "${DEMO_PAUSE:-}" ]]; then
    sleep "$DEMO_PAUSE"
  elif [[ "${DEMO_FAST:-}" != 1 ]]; then
    read -r -p "  [Enter] " _
  fi
}

[[ -x "$BUYER" ]] || { echo "no $BUYER: run make build" >&2; exit 1; }

if [[ "${DEMO_KUBE:-}" == 1 ]]; then
  bold "0. All the seller writes: a PaymentPolicy on an existing route"
  printf '\033[2m$ cat %s\033[0m\n' "$POLICY"
  grep -vE '^\s*#' "$POLICY" | sed -E 's/ +#.*//' | grep -vE '^\s*(description|mimeType|help|message|captureMode):'
  pause
fi

bold "1. No payment: 402 from the gateway. The backend never sees the request"
printf '\033[2m$ curl %s\033[0m\n' "$URL"; curl -s -o /dev/null -w 'HTTP %{http_code}  %{time_total}s\n' "$URL"
curl -s "$URL" | jq -c '.accepts[] | {scheme, network, amount, payTo}'
pause

bold "2. Pay: sign an EIP-3009 authorization, retry, get the response"
# A first-time payer can get one 503 + Retry-After while the gateway caches its balance;
# nothing is charged, and the retry signs a fresh authorization.
printf '\033[2m$ x402-buyer pay %s\033[0m\n' "$URL"
if ! out=$("$BUYER" pay "$URL"); then
  sleep 1
  out=$("$BUYER" pay "$URL")
fi
echo "what the backend saw:"
echo "$out" | jq -c '.headers | with_entries(select(.key | test("^X-X402-Payer"; "i")))'
pause

bold "3. Replay: the same signed payment twice. The second is refused"
sig=$("$BUYER" sign "$URL")
for i in 1 2; do
  echo "attempt $i: HTTP $(status -H "PAYMENT-SIGNATURE: $sig" "$URL")"
done
curl -s -H "PAYMENT-SIGNATURE: $sig" "$URL" | jq -r '.error' | cut -d: -f1
pause

bold "4. A route with no PaymentPolicy never reaches the filter"
printf '\033[2m$ curl %s\033[0m\n' "$BASE/anything/free"; curl -s -o /dev/null -w 'HTTP %{http_code}\n' "$BASE/anything/free"

if [[ "${DEMO_KUBE:-}" == 1 ]]; then
  pause
  bold "5. Delete the policy: the route is free. Apply it: priced again. No restarts"
  run kubectl delete -f "$POLICY"
  sleep 1
  echo "HTTP $(status "$URL")"
  run kubectl apply -f "$POLICY"
  for _ in $(seq 30); do
    [[ "$(status "$URL")" == 402 ]] && break
    sleep 0.1
  done
  echo "HTTP $(status "$URL")"
fi
pause
