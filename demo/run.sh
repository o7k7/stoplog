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

echo "  What Stoplog wrote in its own log:"
docker compose logs --no-log-prefix stoplog 2>/dev/null | grep "finding" | sed 's/^[0-9/]* [0-9:]* /    /'
echo
exit "$status"
