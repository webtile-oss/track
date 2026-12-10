#!/usr/bin/env bash
# Lane C: build and run the storage measurement. No analysis. Does not fix failures.
set -u
cd "$(dirname "$0")"
mkdir -p tmp bin data out
export TMPDIR="$PWD/tmp" GOTMPDIR="$PWD/tmp" GOFLAGS=-mod=mod CGO_ENABLED=0

{
  go version
  go env GOOS GOARCH CGO_ENABLED
  echo "nproc=$(nproc)"
  grep -m1 'model name' /proc/cpuinfo
  grep -m1 MemTotal /proc/meminfo
  uname -sr
  df -T "$PWD" | tail -1
} > out/env.txt 2>&1

if [ ! -f go.mod ]; then go mod init trackbench > out/mod.log 2>&1; fi
go get modernc.org/sqlite@latest github.com/ncruces/go-sqlite3@latest github.com/blevesearch/bleve/v2@latest >> out/mod.log 2>&1
echo "get_exit=$?" >> out/mod.log
go mod tidy >> out/mod.log 2>&1
echo "tidy_exit=$?" >> out/mod.log
go list -m all 2>/dev/null | grep -E '^(modernc.org/sqlite|modernc.org/libc|github.com/ncruces/|github.com/tetratelabs/wazero|github.com/blevesearch/bleve/v2|go.etcd.io/bbolt|github.com/blevesearch/zapx)' > out/versions.txt

: > out/binsize.txt
for e in none modernc ncruces bleve; do
  go build -trimpath -ldflags='-s -w' -tags "$e" -o "bin/bench-$e" . > "out/build-$e.log" 2>&1
  echo "build_exit=$?" >> "out/build-$e.log"
  [ -x "bin/bench-$e" ] || continue
  stat -c '%n %s' "bin/bench-$e" >> out/binsize.txt
  if [ "$e" = none ]; then
    timeout -k 10 60 "./bin/bench-$e" -mode baseline > "out/baseline-none.json" 2> "out/baseline-none.err"
    echo "exit=$?" >> "out/baseline-none.err"
    continue
  fi
  for run in 1 2 3; do
    timeout -k 10 900 "./bin/bench-$e" -mode load -dir "data/$e" -n 10000 > "out/load-$e-$run.json" 2> "out/load-$e-$run.err"
    echo "exit=$?" >> "out/load-$e-$run.err"
    timeout -k 10 120 "./bin/bench-$e" -mode idle -dir "data/$e" -n 10000 > "out/idle-$e-$run.json" 2> "out/idle-$e-$run.err"
    echo "exit=$?" >> "out/idle-$e-$run.err"
  done
done

ls -la out > out/listing.txt
echo "lane C finished; outputs in $PWD/out"
cat out/binsize.txt
tail -n 3 out/mod.log
for f in out/build-*.log; do echo "== $f"; tail -n 5 "$f"; done
for f in out/*.err; do echo "== $f"; cat "$f"; done
