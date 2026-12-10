#!/usr/bin/env bash
# Lane C2: rebuild and rerun only the ncruces engine (FTS5 registered as extension) plus a no-FTS5 size probe.
set -u
cd "$(dirname "$0")"
mkdir -p tmp bin data out
export TMPDIR="$PWD/tmp" GOTMPDIR="$PWD/tmp" GOFLAGS=-mod=mod CGO_ENABLED=0

# keep the first (failed) run's files for the record
mkdir -p out/first-ncruces-attempt
mv out/load-ncruces-* out/idle-ncruces-* out/build-ncruces.log out/first-ncruces-attempt/ 2>/dev/null

go mod tidy > out/mod2.log 2>&1
echo "tidy_exit=$?" >> out/mod2.log
e=ncruces
go build -trimpath -ldflags='-s -w' -tags "$e" -o "bin/bench-$e" . > "out/build-$e.log" 2>&1
echo "build_exit=$?" >> "out/build-$e.log"
if [ -x "bin/bench-$e" ]; then
  echo "bin/bench-$e-with-fts5 $(stat -c '%s' "bin/bench-$e")" >> out/binsize.txt
  for run in 1 2 3; do
    timeout -k 10 900 "./bin/bench-$e" -mode load -dir "data/$e" -n 10000 > "out/load-$e-$run.json" 2> "out/load-$e-$run.err"
    echo "exit=$?" >> "out/load-$e-$run.err"
    timeout -k 10 120 "./bin/bench-$e" -mode idle -dir "data/$e" -n 10000 > "out/idle-$e-$run.json" 2> "out/idle-$e-$run.err"
    echo "exit=$?" >> "out/idle-$e-$run.err"
  done
fi
echo "lane C2 finished"
cat out/binsize.txt
tail -n 5 "out/build-$e.log"
for f in out/load-ncruces-*.err out/idle-ncruces-*.err; do echo "== $f"; cat "$f"; done
