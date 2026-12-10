# Webtile Track (`webtile-track`) — Implementation Plan (v0.1)

## Orchestration Strategy

- **Orchestrator (this session):** Owns repository scaffold, shared contracts (`internal/brand`, `internal/version`, `internal/terr`, `internal/config`, `internal/model`), `docs/`, `README.md`, `SECURITY.md`, `CONTRIBUTING.md`, merging verified worktree lanes, and running all final gates.
- **Workers (`pi-subagents` async workflow, `worker` agent on `anthropic/claude-haiku-5-5:xhigh`):** Isolated git worktrees (`worktree: true`), strict disjoint package ownership, max 3 parallel lanes per wave (rate-limit discipline). Every worker exports `TMPDIR` and `GOTMPDIR` to `~/.local/state/pi/tmp/<lane>` and runs `go test -race` + `go vet` on its packages.
- **Auditor (`reviewer` agent on `anthropic/claude-opus-5-5:xhigh`):** Independent read-only security, correctness, SQLite concurrency, and Webtile-conformance audit after Wave 2 integration.

---

## Base Commit (Orchestrator)

- Root project files: `LICENSE`, `.gitignore`, `.golangci.yml`, `Makefile`, `catalog.json`, `go.mod`, `go.sum`, `docs/SPEC.md`, `docs/PLAN.md`, `research/bench/` (preserved from `joxo-86`).
- Shared zero-conflict foundation packages:
  - `internal/brand` (Webtile Track identity + 4-product catalog)
  - `internal/version` (build ldflags)
  - `internal/terr` (typed error codes)
  - `internal/config` (defaults, env overrides, paths)
  - `internal/model` (Pattern Card, Episode, Anchor, Outcome, Request/Response envelopes, `Store` and `Backend` interfaces)

---

## Wave 1 — Foundation Engines (3 Parallel Worktree Lanes)

| Lane | Packages Owned | Deliverables & Verification |
| --- | --- | --- |
| **1A** | `internal/safety/`, `internal/repoid/` | Secret redaction (regex + Shannon entropy), 7 prompt-injection quarantine detectors, field cap enforcement, untrusted-data framing; canonical git common-dir repo identity + worktree/symlink resolution + network-FS guard. Unit + fuzz tests. |
| **1B** | `internal/signature/`, `internal/classifier/` | Structured diagnostics (S1), Sentry/Socorro layered 2-hash grouping (S2–S3), `maruel/panicparse/v2` Go panic/race parser (S4), pass/fail log differencing (S5), Go `go/parser` source template extractor (S6), code-aware tokenizer (R2), metamorphic stability tests; Go AST fix-template classifier (F1), tool-suggested fix parser (F2), noise filter + prod/test split + `patch_id` (F7, G3, G4). |
| **1C** | `internal/store/` | Pure-Go `modernc.org/sqlite` v1.64.0 store behind swappable driver interface, daemon-safe single-writer/4-reader pool, Error-14 diagnostics, integrity-check & FTS5 auto-rebuild, contentless `cards_fts` + `cards_tri` + `fts5vocab` DF-pruned BM25F tiered retrieval, RRF (`k=60`), Wilson score, strict IDF cutoff, quarantine storage, JSONL export/import, concurrency stress + 10k-card latency benchmarks. |

**Gate between Wave 1 and Wave 2:** Merge 1A, 1B, 1C into `main` cleanly; verify `go test -race ./...`, `golangci-lint run ./...`, `make check-libc-pin`.

---

## Wave 2 — Core Engine, Miners, Shared Daemon, MCP, Hooks, CLI & Installers (3 Parallel Worktree Lanes)

| Lane | Packages Owned | Deliverables & Verification |
| --- | --- | --- |
| **2A** | `internal/freshness/`, `internal/miner/`, `internal/engine/` | Bounded git-anchored freshness (`fresh \| drifted \| stale`) with HEAD-SHA cache; `mine --git` (fix commits, revert dead ends, explicit inducing refs, `patch_id` dedup, `code-maat` co-change), `mine --sessions` (Claude/Codex/Pi JSONL `fail -> edit -> pass`), doc/format importers (`docs/solutions/`, `.projectmem/`, `.agent-memory/`); `TrackService` (`model.Backend`) with live episode tracker, flaky-run guard, undone-hunk dead ends, grounded `record`, `lookup`, `feedback`, `inspect`, `precheck`, `export`/`import`. |
| **2B** | `internal/daemon/`, `internal/mcpserver/` | Shared local daemon (`0600` Unix socket + loopback `:4245`, DNS-rebinding Host validation, Bearer auth on non-loopback TCP, cross-OS lockfiles, detached autostart, 30m idle shutdown, HTTP REST `/v1/*` + `/healthz` + `/mcp`, typed HTTP client); native MCP server (`webtile-track`, 5 closed-schema tools: `lookup`, `record`, `feedback`, `inspect`, `precheck`). |
| **2C** | `internal/agentskill/`, `internal/setup/`, `internal/selfupdate/`, `cmd/webtile-track/`, `scripts/`, `deploy/` | Embedded `webtile-track/SKILL.md`; multi-harness `setup`/`--undo`/`--dry-run`/`--hooks`; opt-in `selfupdate` (off by default); full CLI + silent-unless-hit `hook` command (`PreToolUse`/`PostToolUse`); unified & standalone installers (`install.sh`, `install.ps1`, `webtile-install.sh`, `webtile-install.ps1`, `install_test.sh`); systemd user unit + non-root Dockerfile. |

**Gate between Wave 2 and Wave 3:** Merge 2A, 2B, 2C into `main`; wire any tiny integration glue (`cmd/webtile-track/cli/backend.go` -> `engine.NewService` + `daemon.Client`); verify full `make check`, `make vet-cross`, `make check-install`.

---

## Wave 3 — Reproducible Eval Harness & Independent Opus 5.5 Audit (2 Parallel Lanes)

| Lane | Agent / Model | Scope |
| --- | --- | --- |
| **3A** | `worker` (`anthropic/claude-haiku-5-5:xhigh`, `worktree: true`) | `internal/eval/` + `eval` CLI wiring: metamorphic signature stability, real-repo repeat-failure Recall@1/@3/MRR, unseen-failure silence rate, field coverage, contentless FTS5 1k/10k latency & RSS, and `SIGKILL` crash-recovery integrity test. |
| **3B** | `reviewer` (`anthropic/claude-opus-5-5:xhigh`, read-only) | Deep security, concurrency, Windows/cross-OS, SQLite WAL, prompt-injection/secret-redaction, and SPEC-conformance audit across the integrated repo. |

---

## Final Integration & Docs (Orchestrator Only)

- Merge Wave 3A (`internal/eval/`), resolve all blocking findings from Wave 3B (Opus 5.5 auditor).
- Run `webtile-track eval` and capture real measured in-house numbers with workload and method.
- Author `README.md`, `SECURITY.md`, `CONTRIBUTING.md`, and `docs/UNIFIED_INSTALL.md` (orchestrator-only per `JOXO.md`).
- Run full Webtile verification gates in foreground (`make check`, `make test-stress`, `make vet-cross`, `make check-install`, `make check-licenses`, `govulncheck ./...`, `webtile-track eval`).
