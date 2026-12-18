#!/usr/bin/env bash
set -euo pipefail

usage() {
    cat <<'USAGE'
Usage: ./install.sh [--bin-dir DIR] [--no-restart | --start]

Build and install Reeve from this checkout on macOS or Linux.
The installer upgrades the existing Reeve binary on PATH, or uses
GOBIN (defaulting to GOPATH/bin). A running standalone server is restarted
from its original working directory. The installer refuses to restart a
server with active runs.

  --bin-dir DIR  Install into DIR and only restart a server using that binary.
  --no-restart   Install the binary and leave running processes alone.
  --start        Also start the daemon from the current directory if stopped.
  -h, --help     Show this help.
USAGE
}

fail() {
    printf 'install: %s\n' "$*" >&2
    exit 1
}

bin_dir=
mode=restart
while (($#)); do
    case $1 in
        --bin-dir)
            (($# >= 2)) && [[ -n $2 && $2 != --* ]] || fail '--bin-dir requires a directory'
            bin_dir=$2
            shift
            ;;
        --no-restart|--start)
            [[ $mode == restart || $mode == "$1" ]] || fail '--no-restart and --start are mutually exclusive'
            mode=$1
            ;;
        -h|--help) usage; exit 0 ;;
        *) fail "unknown option $1 (see --help)" ;;
    esac
    shift
done

case $(uname -s) in
    Darwin|Linux) ;;
    *) fail 'this installer supports macOS and Linux' ;;
esac
command -v go >/dev/null || fail 'Go is required (see go.mod for the version)'

caller_dir=$(pwd -P)
source_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
if [[ -n $bin_dir ]]; then
    target=$bin_dir/reeve
    scope=target
else
    target=$(command -v reeve || true)
    if [[ -z $target ]]; then
        go_bin=$(go -C "$source_dir" env GOBIN)
        if [[ -z $go_bin ]]; then
            go_path=$(go -C "$source_dir" env GOPATH)
            if [[ -z $go_path ]]; then
                fail "could not determine install path: set --bin-dir or configure GOBIN/GOPATH"
            fi
            go_bin=${go_path%%:*}/bin
        fi
        target=$go_bin/reeve
    fi
    scope=default
fi

staging=$(mktemp -d "${TMPDIR:-/tmp}/reeve-install.XXXXXX")
trap 'rm -rf -- "$staging"' EXIT

printf 'Building Reeve from %s\n' "$source_dir"
CGO_ENABLED=0 go -C "$source_dir" build -o "$staging/reeve" ./cmd/reeve
CGO_ENABLED=0 go -C "$source_dir" build -o "$staging/installer" ./cmd/reeve-install
"$staging/installer" "$staging/reeve" "$target" "$mode" "$scope" "$source_dir" "$caller_dir"
