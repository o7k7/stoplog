#!/bin/sh
# Runs the Stoplog demo and removes its containers afterwards.
# Needs Docker with Compose. To slow it down for watching: DEMO_PAUSE=0.5 ./run.sh
set -eu
cd "$(dirname "$0")"

cleanup() { docker compose down --volumes --remove-orphans >/dev/null 2>&1 || true; }
trap cleanup EXIT
# Ctrl-C and a closed terminal end the script the normal way, so that the
# containers are removed then as well.
trap 'exit 130' INT TERM HUP

echo "Building the demo. The first run takes a minute or two."
docker compose --progress quiet build

status=0
docker compose --progress quiet run --rm agent || status=$?

# Stoplog's own log lines, without the time, the request path and the
# conversation's id, so that each fits on a line.
echo "  What Stoplog wrote in its own log (shortened):"
docker compose logs --no-log-prefix stoplog 2>/dev/null | grep "finding" |
  sed -e 's/^.*finding: [A-Z]* [^ ]*: /    /' -e 's/ session=[^ ]*//'
echo
exit "$status"
