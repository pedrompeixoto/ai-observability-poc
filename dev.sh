#!/usr/bin/env bash
# Dev runner: builds the relay, runs it with -dev, and rebuilds + restarts it whenever a .go file
# or go.mod changes. Open dashboards reload on their own (see dev.go).
# Extra arguments go to the relay, e.g. ./dev.sh -addr :4319
# Uses fswatch when installed, otherwise polls every 0.5s (no dependencies).
set -u
cd "$(dirname "$0")"

bin="${TMPDIR:-/tmp}/observability-relay-dev"
stamp="${TMPDIR:-/tmp}/observability-relay-dev.stamp"
pid=""

stop() {
  if [ -n "$pid" ]; then
    kill "$pid" 2>/dev/null
    wait "$pid" 2>/dev/null
    pid=""
  fi
}
trap 'stop; rm -f "$stamp"; exit 0' INT TERM
trap 'stop; rm -f "$stamp"' EXIT

restart() {
  touch "$stamp"
  echo "dev.sh: building..."
  if go build -o "$bin" .; then
    stop
    "$bin" -dev "$@" &
    pid=$!
  else
    echo "dev.sh: build failed; fix it and save again (previous relay, if any, keeps running)" >&2
  fi
}

# Go sources: changes show up as files newer than the stamp; adds/deletes change the listing.
listing() { find . -path ./web -prune -o \( -name '*.go' -o -name go.mod \) -print | sort; }

restart "$@"

if command -v fswatch >/dev/null 2>&1; then
  echo "dev.sh: watching with fswatch"
  while read -r _; do
    restart "$@"
  done < <(fswatch -o -l 0.3 -e '.*' -i '\.go$' -i 'go\.mod$' .)
else
  echo "dev.sh: watching *.go by polling (install fswatch for event-based watching)"
  prev="$(listing)"
  while sleep 0.5; do
    cur="$(listing)"
    if [ "$cur" != "$prev" ] || [ -n "$(find . -path ./web -prune -o \( -name '*.go' -o -name go.mod \) -newer "$stamp" -print | head -n 1)" ]; then
      prev="$cur"
      restart "$@"
    fi
  done
fi
