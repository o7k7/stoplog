#!/bin/sh
# Runs the Stoplog demo and removes its containers afterwards.
# Needs Docker with Compose. To slow it down for watching: DEMO_PAUSE=0.5 ./run.sh
# In a terminal it then waits, so that you can look at Stoplog's console.
# If port 8889 is taken on your machine: DEMO_CONSOLE_PORT=8899 ./run.sh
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

if [ -z "$(docker compose ps --status running -q stoplog 2>/dev/null)" ]; then
  port=${DEMO_CONSOLE_PORT:-8889}
  echo "Stoplog did not start. If port $port is in use on this machine, give its console another one:" >&2
  echo "    DEMO_CONSOLE_PORT=8899 ./demo/run.sh" >&2
  exit 1
fi

# Stoplog's own log lines, without the time, the request path and the
# conversation's id, so that each fits on a line.
echo "  What Stoplog wrote in its own log (shortened):"
docker compose logs --no-log-prefix stoplog 2>/dev/null | grep "finding" |
  sed -e 's/^.*finding: [A-Z]* [^ ]*: /    /' -e 's/ session=[^ ]*//'
echo

# In a terminal, keep Stoplog running until Enter, so that its console can
# be opened. A script or CI run has no one to look and ends here.
if [ "$status" -eq 0 ] && [ -t 1 ]; then
  echo "  Stoplog's console shows the four conversations as it recorded them:"
  echo "      http://127.0.0.1:${DEMO_CONSOLE_PORT:-8889}"
  echo
  echo "  Press Enter to end the demo and remove its containers."
  read -r _ || true
fi
exit "$status"
