#!/usr/bin/env bash
# Checks a running compose gate keyed by host (compose.yaml with compose.host.yaml),
# without spending anything: the priced host asks for a payment however the host is
# spelled, and a host the table does not list is refused, whether Envoy routes it or not.
#
#   docker compose -f compose.yaml -f compose.host.yaml up -d --build && ./smoke.host.sh
set -euo pipefail

base=${BASE:-http://localhost:8080}
metrics=${METRICS:-http://localhost:9090/metrics}
fails=0

check() { # NAME EXPECTED GOT
  if [ "$2" = "$3" ]; then
    echo "PASS  $1"
  else
    echo "FAIL  $1: expected $2, got $3"
    fails=$((fails + 1))
  fi
}

status() { # HOST
  curl -s -o /dev/null -w '%{http_code}' -H "Host: $1" "$base/anything" || true
}

# Envoy answers 503 until the filter is up and has read the price table.
code=000
for _ in $(seq 1 60); do
  code=$(status paid.localhost)
  [ "$code" = 402 ] && break
  sleep 2
done
check "priced host asks for a payment" 402 "$code"
check "the same host with a port and capitals" 402 "$(status PAID.localhost:8080)"
check "a routed host the table does not list is refused" "x402 filter: route not priced|503" \
  "$(curl -s -w '|%{http_code}' -H 'Host: unlisted.localhost' "$base/anything" | tr -d '\n')"
# Envoy asks the filter before it looks for a route, so the filter answers this one too.
check "a host Envoy does not route is refused" "x402 filter: route not priced|503" \
  "$(curl -s -w '|%{http_code}' -H 'Host: other.localhost' "$base/anything" | tr -d '\n')"

m=$(curl -s "$metrics")
grep -q 'x402_filter_decisions_total{decision="payment_required",phase="request",reason="",route="paid.localhost"}' <<<"$m" && got=yes || got=no
check "metrics count the 402 under the host" yes "$got"
grep -q 'x402_filter_decisions_total{decision="unpriced_refused",phase="request",reason="",route="unknown"}' <<<"$m" && got=yes || got=no
check "a refused host is counted as unknown, not by name" yes "$got"

echo "$fails failed"
[ "$fails" = 0 ]
