#!/usr/bin/env bash
# Integration test for the standalone installer. Requires python3, curl and lsof.
set -euo pipefail

repo=$(cd "$(dirname "$0")/.." && pwd -P)
for tool in python3 curl lsof go; do
  command -v "$tool" >/dev/null || { printf 'Missing prerequisite %s\n' "$tool" >&2; exit 1; }
done

if ! ps -axww -o pid= -o command= >/dev/null; then
  printf 'This test needs permission to inspect local processes.\n' >&2
  exit 1
fi

tmp=$(mktemp -d)
tmp=$(cd "$tmp" && pwd -P)
export GOCACHE="$(go env GOCACHE)"
export GOMODCACHE="$(go env GOMODCACHE)"
export HOME="$tmp/home"
export XDG_CONFIG_HOME="$HOME/.config"
export XDG_DATA_HOME="$HOME/.local/share"
export XDG_STATE_HOME="$HOME/.local/state"
export XDG_CACHE_HOME="$HOME/.cache"
bin_dir="$HOME/.local/bin"
bin="$bin_dir/reeve"
project="$tmp/standalone project"

owned_pids() {
  # Only processes launched with this test's unique installed path belong to us.
  ps -axww -o pid= -o command= | awk -v bin="$bin" '
    { pid = $1; sub(/^[[:space:]]*[0-9]+[[:space:]]+/, "") }
    $0 == bin " web --no-open" || $0 == bin " daemon" { print pid }
  '
}

cleanup() {
  local status=$?
  trap - EXIT
  local pids pid
  pids=$(owned_pids) || pids=$(jobs -pr)
  for pid in $pids; do
    kill -TERM "$pid" 2>/dev/null || true
  done
  if (( status != 0 )) && [[ -s "$tmp/server.log" ]]; then
    cat "$tmp/server.log" >&2
  fi
  rm -rf "$tmp"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

fail() {
  printf 'FAIL %s\n' "$*" >&2
  exit 1
}

port=$(python3 - <<'PY'
import socket

with socket.socket() as sock:
    sock.bind(("127.0.0.1", 0))
    print(sock.getsockname()[1])
PY
)
url="http://127.0.0.1:$port"
mkdir -p "$project/.reeve" "$XDG_CONFIG_HOME/reeve"
cat > "$XDG_CONFIG_HOME/reeve/config.toml" <<'TOML'
[agents.agy]
binary = "/nonexistent/reeve-test-agy"

[models.local-llama]
kind = "openai"
TOML
cat > "$project/.reeve/config.toml" <<EOF_CONFIG
[daemon]
listen = "127.0.0.1:$port"
EOF_CONFIG

listener() {
  lsof -nP -a -iTCP@"127.0.0.1:$port" -sTCP:LISTEN -t
}

wait_for_health() {
  local attempt
  for ((attempt = 0; attempt < 50; attempt++)); do
    if curl --noproxy '*' -fsS --max-time 1 "$url/api/v1/health" >/dev/null 2>&1; then
      return
    fi
    sleep 0.2
  done
  fail "Server did not become healthy on $url"
}

assert_project() {
  local bootstrap
  bootstrap=$(curl --noproxy '*' -fsS --max-time 2 "$url/api/v1/bootstrap")
  [[ "$bootstrap" == *"\"default_project_dir\":\"$project\""* ]] ||
    fail "Server did not retain its project working directory"
}

cd "$repo"
./install.sh --bin-dir "$bin_dir"
[[ -x "$bin" ]] || fail "Fresh install did not create the executable"
"$bin" --help >/dev/null
[[ -z "$(owned_pids)" ]] || fail "Fresh install started a server without --start"
[[ -z "$(listener || true)" ]] || fail "Test address is already in use"

(
  cd "$project"
  exec "$bin" web --no-open
) >"$tmp/server.log" 2>&1 &
original_pid=$!
wait_for_health
[[ "$(listener)" == "$original_pid" ]] || fail "Manual launch did not own the listener"
assert_project

./install.sh --bin-dir "$bin_dir"
wait_for_health
upgraded_pid=$(listener)
[[ "$upgraded_pid" != "$original_pid" ]] || fail "Upgrade left the original server running"
assert_project
[[ "$(ps -ww -p "$upgraded_pid" -o command=)" == "$bin web --no-open" ]] ||
  fail "Upgrade did not preserve web --no-open"

cp "$bin" "$tmp/previous"
GOFLAGS="${GOFLAGS:+$GOFLAGS }-tags=reeve_install_test" ./install.sh --bin-dir "$bin_dir" --no-restart
if cmp -s "$bin" "$tmp/previous"; then
  fail "--no-restart did not install the new build"
fi
wait_for_health
[[ "$(listener)" == "$upgraded_pid" ]] || fail "--no-restart replaced the server"

./install.sh --bin-dir "$bin_dir"
wait_for_health
restarted_pid=$(listener)
[[ "$restarted_pid" != "$upgraded_pid" ]] || fail "Upgrade did not replace the server after --no-restart"
assert_project

cp "$bin" "$tmp/previous"
if GOFLAGS=-invalid-reeve-test-flag ./install.sh --bin-dir "$bin_dir" >"$tmp/failed-install.log" 2>&1; then
  fail "Install unexpectedly succeeded with invalid Go build flags"
fi
if ! grep -Fq 'invalid-reeve-test-flag' "$tmp/failed-install.log"; then
  cat "$tmp/failed-install.log" >&2
  fail "Install failed for a reason other than the injected Go build error"
fi
cmp -s "$bin" "$tmp/previous" || fail "Failed build changed the installed binary"
wait_for_health
[[ "$(listener)" == "$restarted_pid" ]] || fail "Failed build interrupted the server"

# Build a valid replacement executable that exits at startup via Go's overlay.
# Keep the source tree untouched and let the installer restore the prior binary.
cat > "$tmp/broken-main.go" <<'GO'
package main

import "os"

func main() {
	os.Exit(42)
}
GO
python3 - "$repo/cmd/reeve/main.go" "$tmp/broken-main.go" > "$tmp/overlay.json" <<'PYTHON'
import json
import sys

json.dump({"Replace": {sys.argv[1]: sys.argv[2]}}, sys.stdout)
PYTHON
if GOFLAGS="${GOFLAGS:+$GOFLAGS }-overlay=$tmp/overlay.json" ./install.sh --bin-dir "$bin_dir" >"$tmp/rollback.log" 2>&1; then
  fail "Install unexpectedly succeeded with a server that exits immediately"
fi
if ! grep -Fq 'rolled back installation' "$tmp/rollback.log"; then
  cat "$tmp/rollback.log" >&2
  fail "Installer did not report rolling back after replacement failed to start"
fi
cmp -s "$bin" "$tmp/previous" || fail "Rollback did not restore the previous binary"
wait_for_health
restored_pid=$(listener)
[[ "$restored_pid" != "$restarted_pid" ]] || fail "Rollback left the previous server PID unchanged"
assert_project
[[ "$(ps -ww -p "$restored_pid" -o command=)" == "$bin web --no-open" ]] ||
  fail "Rollback did not relaunch the installed web command"

kill -TERM "$restored_pid"
for ((attempt = 0; attempt < 50; attempt++)); do
  [[ -n "$(listener || true)" ]] || break
  sleep 0.2
done
[[ -z "$(listener || true)" ]] || fail "Server did not stop before --start"

(
  cd "$project"
  "$repo/install.sh" --bin-dir "$bin_dir" --start
)
wait_for_health
assert_project
[[ "$(ps -ww -p "$(listener)" -o command=)" == "$bin daemon" ]] ||
  fail "--start did not launch the installed daemon"

printf 'Verified fresh install, upgrade, --no-restart, failed-build preservation, rollback and --start.\n'
