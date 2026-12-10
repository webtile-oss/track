# Contributing to Webtile Track (`webtile-track`)

Thank you for contributing to `webtile-track` (part of [Webtile](https://webtile.sh)). The codebase is written in Go under the MIT License and aims to stay small, auditable, fast, and free of runtime dependencies.

---

## MIT Licensing Policy

`webtile-track` is licensed under the **MIT License**:

1. **Original code only:** All contributions must be original work. Do **not** copy, translate, or adapt source code from copyleft (`GPL`, `AGPL`, `LGPL`) or proprietary repositories.
2. **Permissive dependencies only:** Every Go module in `go.mod` must use a permissive license (`MIT`, `BSD-2-Clause`, `BSD-3-Clause`, `Apache-2.0`, `ISC`, or `Unlicense`), verified by `make check-licenses`.

---

## Engineering Principles

- **Zero inference in the core:** Capture, fingerprinting, AST fix classification, git/session mining, freshness checks, and tiered FTS5 retrieval must remain 100% deterministic with zero LLM API calls or bundled neural weights.
- **Zero repo pollution by default:** Never create tracking files inside a user's git working tree unless the user runs an explicit `export`. Per-repo SQLite stores live under `<userDataDir>/webtile/track/repos/`.
- **Pin `modernc.org/libc`:** Keep `modernc.org/libc` pinned to a version verified compatible with `modernc.org/sqlite` (`make check-libc-pin`).
- **Silent unless hit:** Hook commands must write zero bytes to stdout on misses or backend errors and must never emit `decision: "block"`.
- **Never execute stored commands:** Verification commands in Pattern Cards are advisory strings only.

---

## Go Standards

- **Go version:** Go 1.27+ (`CGO_ENABLED=0` static builds).
- **Formatting & linting:** All code must pass `gofmt -s -l .`, `go vet ./...`, cross-OS `go vet`, and `golangci-lint run ./...` with `0 issues`.
- **Race detection & isolation:** All unit and stress tests must pass under `go test -race ./...` completely offline without touching `/tmp` or real `$HOME` directories (use `t.TempDir()`).
- **Logging:** Write logs strictly to `stderr` via `log/slog`; `stdout` is reserved for command output, hook JSON, and MCP JSON-RPC frames.

---

## Verification Workflow

Set a scratch `TMPDIR` / `GOTMPDIR` before running checks:

```sh
export TMPDIR=~/.local/state/pi/tmp/webtile-track
export GOTMPDIR=$TMPDIR
mkdir -p "$TMPDIR"

make check
make test-stress
make vet-cross
make check-install
make check-licenses
make vuln
./bin/webtile-track eval
```
