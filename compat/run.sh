#!/bin/sh
# Runs the compatibility checks: real client libraries and agent
# frameworks against a scripted model, directly and through Stoplog built
# from this checkout. Prints the tables of docs/compatibility.md.
#
#   ./compat/run.sh                 every client
#   ./compat/run.sh langgraph node  only these (libraries, langgraph, crewai, agents, node)
#
# Needs Docker. Building the images downloads the libraries; the checks
# themselves run on a network with no way out.
set -eu
cd "$(dirname "$0")"

clients="${*:-libraries langgraph crewai agents node}"
STOPLOG_VERSION="$(git describe --tags --always --dirty 2>/dev/null || echo dev)"
export STOPLOG_VERSION
results="$(mktemp)"

stop() {
  docker compose down --volumes --remove-orphans >/dev/null 2>&1 || true
  rm -f "$results"
}
trap stop EXIT

docker compose build --quiet stoplog-openai libraries $clients
docker compose --progress quiet up --detach --quiet-pull model stoplog-openai stoplog-openai-message stoplog-anthropic stoplog-anthropic-message

failed=0
for client in $clients; do
  echo "== $client" >&2
  docker compose --progress quiet run --rm -T "$client" >>"$results" || { echo "$client: the checks did not run to the end" >&2; failed=1; }
done

echo
docker compose --progress quiet run --rm -T libraries python report.py <"$results"
if grep -Eq "\"ok\": ?false" "$results"; then
  failed=1
fi
exit $failed
