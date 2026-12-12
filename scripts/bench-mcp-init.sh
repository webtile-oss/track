#!/bin/sh
# Measure the cold stdio initialize latency of `webtile-track mcp`.
#
# The stripped binary is built as in the README measurement: CGO_ENABLED=0 go build -trimpath -ldflags "-s -w".
# scripts/bench-mcp-init then runs n cold samples (default 15). Every sample gets fresh HOME and XDG_* directories
# under a scratch directory created in $TMPDIR, so no owner state, socket or daemon is used, and the daemon each
# sample starts is stopped by its PID. The scratch directory is kept; it holds the binary and each sample's logs.
#
# Usage: TMPDIR=<disk-backed scratch directory> sh scripts/bench-mcp-init.sh [n]
set -eu

: "${TMPDIR:?set TMPDIR to a disk-backed scratch directory}"
N=${1:-15}

ROOT=$(cd "$(dirname "$0")/.." && pwd)
WORK=$(mktemp -d "$TMPDIR/mib.XXXXXX")
BIN="$WORK/webtile-track"

cd -- "$ROOT"
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o "$BIN" ./cmd/webtile-track

SIZE=$(wc -c < "$BIN" | tr -d ' ')
SIZE_MIB=$(awk -v s="$SIZE" 'BEGIN { printf "%.2f", s / 1048576 }')
CPU=$(awk -F': ' '/^model name/ { print $2; exit }' /proc/cpuinfo)
DISTRO=$(awk -F= '/^PRETTY_NAME=/ { gsub(/"/, "", $2); print $2; exit }' /etc/os-release)
KERNEL=$(uname -sr)
COMMIT=$(git rev-parse --short HEAD)

printf 'commit: %s\n' "$COMMIT"
printf 'cpu: %s\n' "$CPU"
printf 'os: %s, kernel %s\n' "$DISTRO" "$KERNEL"
printf 'go: %s\n' "$(go version)"
printf 'binary: %s bytes (%s MiB), CGO_ENABLED=0 go build -trimpath -ldflags "-s -w"\n' "$SIZE" "$SIZE_MIB"
printf 'workload: webtile-track mcp, one JSON-RPC initialize request on stdin, cold shared daemon per sample\n'
printf 'scratch: %s\n' "$WORK"

go run ./scripts/bench-mcp-init -bin "$BIN" -root "$WORK" -n "$N"
