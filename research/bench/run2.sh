#!/usr/bin/env bash
# Lane C2: second measurement run (all engines, ncruces with FTS5 registered, query-shape variants). Outputs to out2/.
set -u
cd "$(dirname "$0")"
mkdir -p tmp bin data out2
export TMPDIR="$PWD/tmp" GOTMPDIR="$PWD/tmp" GOFLAGS=-mod=mod CGO_ENABLED=0

go mod tidy > out2/mod.log 2>&1
echo "tidy_exit=$?" >> out2/mod.log
go vet -tags modernc . > out2/vet-modernc.log 2>&1; echo "vet_exit=$?" >> out2/vet-modernc.log
go list -m all 2>/dev/null | grep -E '^(modernc.org/sqlite|modernc.org/libc|github.com/ncruces/|github.com/blevesearch/bleve/v2|go.etcd.io/bbolt)' > out2/versions.txt

: > out2/binsize.txt
for e in none modernc ncruces bleve; do
  go build -trimpath -ldflags='-s -w' -tags "$e" -o "bin/bench2-$e" . > "out2/build-$e.log" 2>&1
  echo "build_exit=$?" >> "out2/build-$e.log"
  [ -x "bin/bench2-$e" ] || continue
  stat -c '%n %s' "bin/bench2-$e" >> out2/binsize.txt
  if [ "$e" = none ]; then
    timeout -k 10 60 "./bin/bench2-$e" -mode baseline > "out2/baseline-none.json" 2> "out2/baseline-none.err"
    echo "exit=$?" >> "out2/baseline-none.err"
    continue
  fi
  for run in 1 2 3; do
    timeout -k 10 900 "./bin/bench2-$e" -mode load -dir "data/$e" -n 10000 > "out2/load-$e-$run.json" 2> "out2/load-$e-$run.err"
    echo "exit=$?" >> "out2/load-$e-$run.err"
    timeout -k 10 120 "./bin/bench2-$e" -mode idle -dir "data/$e" -n 10000 > "out2/idle-$e-$run.json" 2> "out2/idle-$e-$run.err"
    echo "exit=$?" >> "out2/idle-$e-$run.err"
  done
done

echo "lane C2 finished; outputs in $PWD/out2"
cat out2/binsize.txt
for f in out2/build-*.log out2/vet-*.log; do echo "== $f"; tail -n 6 "$f"; done
for f in out2/*.err; do echo "== $f"; cat "$f"; done
