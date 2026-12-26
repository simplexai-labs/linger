#!/bin/bash
# Checks Relay nodes' public /healthz endpoints. Exits 1 when any checked node
# does not answer 200 within three tries.
#
# Configure endpoints with environment variables:
#   RELAY_GLOBAL_URL    (default: https://relay.heylinger.com)
#   RELAY_MAINLAND_URL  (optional; required when explicitly checking mainland)
#
#   apps/relay/deploy/healthcheck.sh            # check configured nodes
#   apps/relay/deploy/healthcheck.sh global     # check one node
set -uo pipefail

healthz_url() {
  local base=${1%/}
  case "$base" in
    */healthz) echo "$base" ;;
    *) echo "$base/healthz" ;;
  esac
}

url_of() {
  case $1 in
    global)
      healthz_url "${RELAY_GLOBAL_URL:-https://relay.heylinger.com}"
      ;;
    mainland)
      if [ -z "${RELAY_MAINLAND_URL:-}" ]; then
        return 2
      fi
      healthz_url "$RELAY_MAINLAND_URL"
      ;;
    *) return 1 ;;
  esac
}

if [ $# -gt 0 ]; then
  nodes=("$@")
  explicit=1
else
  nodes=(global mainland)
  explicit=0
fi

failed=0
for node in "${nodes[@]}"; do
  url=$(url_of "$node")
  rc=$?
  if [ "$rc" -eq 2 ]; then
    if [ "$explicit" -eq 1 ]; then
      echo "$node: RELAY_MAINLAND_URL is not set" >&2
      exit 2
    fi
    echo "$node skipped (RELAY_MAINLAND_URL not set)"
    continue
  elif [ "$rc" -ne 0 ]; then
    echo "unknown node: $node" >&2
    exit 2
  fi
  if curl -fsS --retry 2 --retry-delay 5 --retry-all-errors --max-time 10 -o /dev/null "$url"; then
    echo "$node ok ($url)"
  else
    echo "$node DOWN ($url)"
    failed=1
  fi
done
exit $failed
