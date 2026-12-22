#!/bin/sh
# Records demo.gif again: the recording shown at the top of the README.
# Needs asciinema (3 or newer) and agg, plus everything run.sh needs.
# Run it after a change to what the demo prints.
set -eu
cd "$(dirname "$0")/.."

cast=$(mktemp)
trap 'rm -f "$cast"' EXIT

# The first line shows the command a viewer would type. DEMO_PAUSE slows
# the scenes down enough to read along. At the end the demo waits for
# Enter. Nobody is there to press it, so its input is closed instead; the
# demo then has no terminal to ask about colours or width, which is why
# the colours are forced and the window is as wide as the demo's default.
asciinema rec --headless --window-size 110x34 --overwrite --quiet --idle-time-limit 2.5 \
  --command "sh -c 'printf \"\\033[1m\$ ./demo/run.sh\\033[0m\\n\"; sleep 1; FORCE_COLOR=1 DEMO_PAUSE=0.5 ./demo/run.sh </dev/null'" \
  "$cast"

agg --font-size 14 --line-height 1.3 --theme github-dark \
  --idle-time-limit 2.5 --last-frame-duration 8 --fps-cap 15 \
  "$cast" demo/demo.gif >/dev/null

echo "wrote demo/demo.gif"
