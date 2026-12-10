#!/bin/sh
set -eu

sqlite_dir=$(go list -m -f '{{.Dir}}' modernc.org/sqlite)
expected=$(awk '/modernc\.org\/libc / {print $2; exit}' "$sqlite_dir/go.mod")
actual=$(go list -m -f '{{.Version}}' modernc.org/libc)

if [ -z "$expected" ] || [ -z "$actual" ]; then
	echo "check-libc-pin: could not resolve modernc.org/libc versions (expected='$expected', actual='$actual')" >&2
	exit 1
fi

if [ "$expected" != "$actual" ]; then
	echo "check-libc-pin: modernc.org/libc drift: modernc.org/sqlite expects $expected, go.mod has $actual" >&2
	exit 1
fi
