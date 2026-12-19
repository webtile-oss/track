# Webtile Track (`webtile-track`) — Product & Architecture Specification (v0.1)

## 1. Purpose, Product Promise, and Suite Boundaries

Webtile Track is a local-first, single-binary (`CGO_ENABLED=0` Go) codebase bug-pattern memory and native MCP server. It captures resolved bugs, failed attempts ("dead ends"), structural fix recipes, verification commands, and blast-radius anchors per repository so AI coding agents retrieve exact debugging guidance immediately instead of repeating failed hypotheses across sessions.

### 1.1 Product Promise

- **Zero-inference ironclad core:** Every capture, signature extraction, deduplication, staleness check, and tiered lookup runs deterministically in Go with zero required LLM API keys, zero neural runtimes, and zero cloud dependencies.
- **Optional calling-agent semantic enrichment:** When a coding agent verifies a fix, a single `record` MCP tool call lets the active agent (which already holds the diagnosis in context) enrich the deterministic skeleton with causal `rootCause`, mental `deadEnds`, and generalized `fixPattern` at zero extra API-key cost.
- **Silent unless useful:** Hooks emit zero bytes on miss. Retrieval enforces a strict per-card IDF-mass relevance cutoff (`found` vs `none`) and surfaces store/daemon failures explicitly through typed error envelopes (`STORE_UNAVAILABLE`, `DAEMON_UNAVAILABLE`) so irrelevant cards never pollute agent context.
- **Zero repository pollution by default:** SQLite stores live under `<userDataDir>/webtile/track/repos/<repo-id>.db` keyed by canonical git common-dir (so all git worktrees share one store). Teams opt in to sharing via explicit JSONL export/import.
- **Unified Webtile suite citizen:** Shares the single Webtile installer (`https://webtile.sh/install`), `catalog.json` (`scrape` :4242, `focus` :4243, `search` :4244, `track` :4245), `setup`/`setup --undo` harness wiring, `0600` Unix-socket + loopback daemon conventions, and MIT licensing.

### 1.2 Explicit Non-Goals (v0.1)

- No general chat/conversation memory or session-transcript summarization daemon.
- No bundled cgo libraries (no cgo tree-sitter, no cgo SQLite, no Dolt, no Chroma sidecar, no Python/Node/Docker).
- No automatic writes to user repository `CLAUDE.md` / `AGENTS.md` / `docs/` directories.
- No blame-based SZZ presented as ground truth, no SBFL/Ochiai coverage matrices, no BugCache hotspot cards, and no automatic shell command execution by the server (`executedByServer: false` contract).

---

## 2. Pattern Card Data Model (`internal/model`)

Each Pattern Card is strictly size-budgeted (~150–350 tokens serialized) and carries explicit provenance and trust tiers:

- `id`: stable unique identifier (`pat_<hex>`).
- `tier`: `"verified"` (agent/human `record` or `workedCount > 0`), `"draft"` (auto-captured `fail -> pass` episode), or `"mined"` (deterministic git/session/doc mining).
- `source`: `"agent_record"`, `"hook_episode"`, `"git_mine"`, `"session_mine"`, `"import"`, or `"cli"`.
- `title`: concise <= 120 char identifier.
- `signature`:
  - `algo_version`: integer (v1).
  - `fp_app`: SHA-256 of normalized in-app stack frames / structured diagnostic signature.
  - `fp_all`: SHA-256 of all normalized frames / masked error lines.
  - `diag_code`: structured compiler/linter/SARIF code when present (e.g., `TS6305`, `E0382`, `nilness`).
  - `error_pattern`: masked/differenced canonical error line (<= 400 chars).
  - `category`: fixed fix-template or tool category (e.g., `nil_check_added`, `operator_changed`, `defer_cleanup_added`, `build_order`, `tool_suggested`).
  - `files`: anchored repository-relative file paths (capped at 12).
  - `symbols`: anchored function/type/method names (capped at 16).
- `root_cause`: causal explanation (from calling agent/human) or deterministic structural proxy (template + raise site + fix site + explicit inducing commit + verbatim commit/user line), <= 600 chars.
- `dead_ends`: up to 6 concise ruled-out attempts (each <= 200 chars): undone hunks during an episode, reverted commits, or agent-recorded failed hypotheses.
- `fix_pattern`: generalized fix recipe, tool-provided `SuggestedFix`, or minimized production-code edit summary, <= 800 chars.
- `verify`:
  - `repro`: reproduction command (<= 240 chars).
  - `confirm`: fix-verification command (<= 240 chars).
- `blast_radius`: up to 8 coupled files/test files/side-effect warnings (each <= 200 chars).
- `provenance`:
  - `fix_commit`: git SHA when known.
  - `inducing_commit`: explicit reference only (`Fixes: <sha>` / `"regression from"`), never blame-SZZ fact.
  - `patch_id`: `git patch-id --stable` for deduplication across rebases/cherry-picks.
  - `worked_count`, `failed_count`: verified outcome counters driving Wilson lower-bound trust score.
  - `freshness`: `"fresh"`, `"drifted"`, or `"stale"`, computed deterministically from `git diff <fix_commit>..HEAD` and anchor line hashes.
  - `drift_reason`: short explanation when `drifted` or `stale`.
  - `created_at`, `updated_at`, `last_verified_at`: RFC 3339 UTC timestamps.

Every retrieved card is returned inside an explicit untrusted-data framing contract (`advisory: true`, `executed_by_server: false`) so agents verify guidance against live code before acting.

---

## 3. Deterministic Generation Pipelines

### 3.1 Signature Extraction (`internal/signature`)

1. **Structured-diagnostic-first (S1):** Parse `go test -json`, `rustc --message-format=json`, SARIF (`ruleId` + `partialFingerprints`), TypeScript/Go compiler error lines before falling back to unstructured text.
2. **Pass/fail log differencing (S5):** When a previous passing log for the same command exists in the session episode buffer, subtract masked lines seen in the passing run before fingerprinting.
3. **Sentry/Socorro layered stack grouping (S2–S3) + `maruel/panicparse/v2` (S4):** Parse Go panics and `-race` output cleanly; filter configurable irrelevant/runtime/stdlib frames; mask volatile paths, line numbers, timestamps, hex addresses, UUIDs, goroutine/PIDs; emit both `fp_app` and `fp_all` under `algo_version = 1`.
4. **Go source-derived error templates (S6):** For Go repos, parse `fmt.Errorf`, `errors.New`, `panic`, and `slog`/`log` string templates via stdlib `go/parser` to map runtime output back to its exact raise site and symbol.
5. **Code-aware tokenizer (R2):** Expand camelCase, snake_case, dotted identifiers, and file paths into normalized search tokens alongside the original tokens before FTS5 insert and query.

### 3.2 Fix Classification & Noise Filtering (`internal/classifier`)

1. **Tool-provided fixes (F2):** Capture `go/analysis` `SuggestedFixes` and `rustc` `suggested_replacement` verbatim as highest-trust `fix_pattern`.
2. **Fix-template classifier (F1):** Match Go before/after AST diffs via stdlib `go/parser` + `go/ast` against a fixed catalog (`nil_check_added`, `bounds_check_added`, `error_check_added`, `defer_cleanup_added`, `comparison_op_changed`, `boolean_op_changed`, `literal_changed`, `callee_or_args_changed`, `context_check_added`, `lock_guard_added`), with lightweight diff heuristics for non-Go files.
3. **Production/test split & noise removal (F7, G3, G4):** Drop whitespace-only, comment-only, and pure rename hunks; route `*_test.*` / `test_*` / `*.spec.*` hunks to `verify` and production hunks to `fix_pattern`; compute canonical `patch_id` (`git patch-id --stable` equivalent).

### 3.3 Live Episode Tracking & Grounded `record` (`internal/engine`)

- `PostToolUse` on failing shell/test commands opens or updates a SQLite-persisted session episode `(repoID, sessionID, command, fp_app, fp_all, rawError, touchedFiles, fileBaselines)` that survives daemon restarts and `--standalone` hooks.
- `PreToolUse` / `PostToolUse` on file edits captures pre-edit baselines, attaches edited files, and tracks reverted/undone hunks within the episode as deterministic `dead_ends`.
- When the same command transitions fail -> pass **with at least one real non-comment, non-whitespace code diff** (flaky-run guard L7; no-ops, comment-only changes, pure reverts, and doc-only edits leave no draft), the daemon saves a `draft` card (deduped by `patch_id`/`fp_app`) and returns a single compact nudge encouraging the agent to call `record` with causal `root_cause` and `dead_ends`.
- `record` runs the **Programmatic Grounding Gate**:
  1. Scrubs secrets (API keys, bearer tokens, PEM blocks, URL credentials, high-entropy strings; preserves standard exception class names such as `KeyError`) via `internal/safety`.
  2. Screens hardened cross-field prompt-injection heuristics (delimiter breakouts, homoglyph folding, line-continuation collapsing, subshell fetch patterns, base64 payloads); suspicious payloads are quarantined rather than indexed into active recall, and `<`/`>`/`&` are escaped in CLI precheck and MCP JSON text.
  3. Verifies cited `files` exist inside the repository working tree via `os.OpenRoot` (flags/drops nonexistent or escaping paths).
  4. Enforces strict field character/item caps.
  5. Deduplicates on `patch_id` / `fp_app` or explicitly supersedes prior cards (`supersedes`), never leaving silent contradictions.

### 3.4 Cold-Start Deterministic Miners (`internal/miner`)

- **`mine --git`:** Scans `git log` for fix commits (`fix:`, `bug:`, `Fixes #`), extracts explicit inducing-commit references (`Fixes: <sha>`, `"regression from"`, G1), detects `Revert "..."` -> subsequent fix pairs as deterministic `dead_ends`, computes production/test split (G3) and `patch_id` (G4), and builds the file co-change coupling table with `code-maat` thresholds (min 5 revisions, min 30% coupling, ignore changesets > 30 files, G5). Stored as tier `"mined"`.
- **`mine --sessions` (opt-in):** Scans local Claude Code / Codex / Pi JSONL transcripts for mechanical `fail -> edit -> fail -> edit -> pass` episodes and verbatim user corrections after errors.
- **`import`:** Imports `docs/solutions/*.md` (YAML frontmatter + headings), `.projectmem/events.jsonl`, `.agent-memory/records.jsonl`, or `webtile-track` JSONL snapshots.

---

## 4. Storage Engine, Schema & Tiered Retrieval (`internal/store`)

### 4.1 Storage Engine Contract

- Primary engine: `modernc.org/sqlite` v1.64.0 (pure Go, `CGO_ENABLED=0`, SQLite 3.54.1, bundled FTS5) with `modernc.org/libc` version pinned and enforced by `make check-libc-pin`.
- Isolated behind a thin `database/sql` driver interface so `ncruces/go-sqlite3` remains a drop-in fallback.
- Operational safety rules (derived from `cznic/sqlite` and `ncruces/go-sqlite3` issue audits):
  1. Daemon-only write ownership; single writer pool (`SetMaxOpenConns(1)`, `_txlock=immediate`) and bounded read pool (max 4). Opening an up-to-date schema takes zero write locks; read-only `--standalone` CLI commands open with `mode=ro` (skipping write-based FTS5 checks) so they run inside read-only sandboxes.
  2. `journal_mode=WAL`, `synchronous=NORMAL`, `busy_timeout=5000`, `foreign_keys=ON`; stale and scar filters execute in SQL before `LIMIT`.
  3. Create parent directory before open (skipped on read-only open of an existing DB); translate SQLite Error 14 (`SQLITE_CANTOPEN`) and sandbox `EPERM`/`EROFS` errors into actionable diagnostics.
  4. Refuse WAL on detected network filesystems on Linux and macOS (`statfs` check; Windows defers to local-filesystem defaults). On Linux and macOS, per-repo data defaults to `$XDG_DATA_HOME/webtile/track` or `~/.local/share/webtile/track` (no silent data migration), while config/cache use OS user directories (`~/Library/Application Support` and `~/Library/Caches` on macOS unless `XDG_*` is set).
  5. `cards` table is authoritative; `cards_fts` (`content=''`, `contentless_delete=1`, `unicode61`) and `cards_tri` (`content=''`, `contentless_delete=1`, `trigram`) are derived and automatically rebuilt if `PRAGMA quick_check` or FTS5 `integrity-check` fails on open. Freshness verdicts are computed live per checkout without writing worktree-specific staleness back to the shared database.

### 4.2 Tiered Retrieval & Strict Cutoff

Lookup executes tiers in order and exits early on authoritative hits:

1. **Tier 1 (Exact fingerprint, ~3 us):** `fp_app`, then `fp_all` (`algo_version = 1`).
2. **Tier 2 (Structured diagnostic):** Exact `diag_code` + file/symbol anchor overlap.
3. **Tier 3 (DF-pruned BM25F):** Code-aware tokenization -> query `fts5vocab` document frequencies -> drop common tokens exceeding the DF ratio threshold (keeping >= 2 rarest tokens) -> `AND` query first, fallback to `OR` only if `< 3` hits -> `bm25(cards_fts, 8.0, 4.0, 2.0, 1.0)`.
4. **Tier 4 (Trigram fallback):** Only when Tier 3 returns 0 hits, query `cards_tri` on `signature` and `symbols`.
5. **Graph boost + Fusion + Trust + Cutoff:** Add 1-hop `cochange` coupled-file boost -> Reciprocal Rank Fusion (`k = 60`) -> multiply by Wilson lower bound on `(worked_count, failed_count)` (with tier prior: `verified > draft > mined`) and git freshness multiplier (`fresh: 1.0`, `drifted: 0.65`, `stale: 0.0` excluded unless `include_stale: true`) -> enforce minimum IDF-mass + anchor/signature match cutoff. Return `status: "none"` rather than noise.

---

## 5. Shared Daemon, MCP Server, Hooks & CLI

### 5.1 Shared Daemon (`internal/daemon`)

- Default socket: `$XDG_RUNTIME_DIR/webtile/track/daemon.sock` (or, only when `XDG_RUNTIME_DIR` is unset, owner-verified `/run/user/<uid>/webtile/track/daemon.sock` on Linux, fallback `<userCacheDir>/webtile/track/daemon.sock`, `0600` in a `0700` dir). A set but too long `XDG_RUNTIME_DIR` gets its own short hashed temp directory keyed by the user ID and the `XDG_RUNTIME_DIR` value, never `/run/user/<uid>`, so a sandboxed process never reaches the real user's daemon. Enforces OS `sun_path` limits (`103` bytes on macOS/BSD, `107` bytes on Linux), falling back automatically to a short hashed `0700` temp directory when the default exceeds the limit and exiting `2` on an explicit oversized `--socket`.
- Default listener: Unix socket only (`--listen off`) on Linux and macOS; loopback TCP (`127.0.0.1:4245`) on Windows.
- Environment isolation: detached daemon startup scrubs harness session temp overrides (such as Pi `bwrap` session temp variables) and points `TMPDIR`/`GOTMPDIR` to `<cache>/webtile/track/tmp`.
- Authentication & DNS-rebinding: `Host` and `Origin` allowlist validation; **all** TCP listeners (including loopback `127.0.0.1:4245`) require Bearer authentication on `/v1/*` and `/mcp` using an explicit `--auth-token`/`WEBTILE_TRACK_AUTH_TOKEN` or an auto-generated `0600` per-user token at `<userDataDir>/webtile/track/token`, plus mutual server authentication via `HMAC-SHA256` challenge-response on `GET /healthz?nonce=...` before clients send any token or payload. Non-loopback TCP refuses to start without an explicit token. Unix socket connections are authenticated by `0600` OS socket permissions.
- Lifecycle: file-locked detached autostart, 30-minute idle shutdown, graceful drain, lazy connection on first MCP `tools/call`, and automatic reconnect + keepalive once connected.
- Refused requests (v0.1.4): when a TCP request is refused before its body is read, the unread body is drained for at most 250 ms and 1 MiB before the connection closes, so the client reads the answer instead of a reset (Windows discards a buffered answer on reset). A request with `Expect: 100-continue` whose body was never read is not drained.
- Stdio MCP input (v0.1.4): one input line is one JSON-RPC message, and a bad line never ends the session. A line that is not JSON gets `-32700` `Parse error` (`id` null); a JSON value the SDK would refuse fatally (`123`, `{}`, `[]`, a wrong `jsonrpc` version) gets `-32600` `Invalid Request`; a batch array gets `-32600` `batch requests are not supported` unless the server's `initialize` result named `2024-11-05` or `2025-03-26`. A line over the SDK's 16 MiB frame limit still ends the session.
- Directory failures (v0.1.4): a store or daemon directory that cannot be created is reported with its real code (`STORE_UNAVAILABLE` or `DAEMON_UNAVAILABLE`), the path and the OS reason (for example `read-only file system`) by the CLI and the MCP tools, instead of `INTERNAL_ERROR: internal error`. The CLI hint names the directory and `WEBTILE_TRACK_DATA_DIR` (or `XDG_DATA_HOME`); it no longer suggests `--standalone`, which opens the same store.
- HTTP endpoints: `GET /healthz` (`service: "webtile-track"`), `POST /v1/lookup`, `POST /v1/record`, `POST /v1/feedback`, `POST /v1/inspect`, `POST /v1/precheck`, `POST /v1/hook/event` (up to 8 MiB request body), `POST /v1/mine`, `POST /v1/export`, `POST /v1/import`, `GET|POST /v1/status`, `POST /v1/shutdown`, and Streamable HTTP MCP on `/mcp`.

### 5.2 Native MCP Server (`internal/mcpserver`)

Server identity: `webtile-track` (`Webtile Track`), using `github.com/modelcontextprotocol/go-sdk v1.9.0` with strict closed JSON schemas, lazy daemon startup (first `tools/call` only), front-loaded initialization instructions (all 5 tools within the first 220 characters), HTML-escaped JSON text with matching `structuredContent`, and 5 focused tools:

| Tool | Purpose |
| --- | --- |
| `lookup` | Query by error output, `diag_code`, symptom text, file, or symbol. Returns `status` (`found \| none`) + 1–3 compact Pattern Cards, or a typed error envelope if the store/daemon is unavailable. |
| `record` | Save or supersede a verified Pattern Card (runs secret scrubbing, full-field injection quarantine, file-anchor validation, cap enforcement, and `patch_id` dedup). |
| `feedback` | Record `worked`, `failed`, `stale`, or `did_not_apply` outcome for a card ID (updates smoothed Wilson confidence and freshness immediately). |
| `inspect` | Inspect one card's full provenance/outcomes (`id`), list unrefined `draft` episodes (`mode: "drafts"`), view store statistics (`mode: "stats"`), or inspect quarantined entries (`mode: "quarantine"`, `advisory: true`). |
| `precheck` | File-scoped advisory check returning active `dead_ends`, coupled `blast_radius`, and open scars for target file(s). |

### 5.3 Silent-Unless-Hit Harness Hooks (`webtile-track hook`)

Supports `--harness claude|agy|codex|pi|opencode|generic` and `--phase pre|post|pre-invoke`:

- Streaming JSON decode reads large hook payloads (>1 MiB, up to 32 MiB) without truncation or 413 errors, skipping oversized edit diff blobs while keeping head+tail command output and exact file paths (including `notebook_path` / `NotebookEdit` and Antigravity edit tools).
- **`pre` (Edit/Write `PreToolUse`):** Runs `precheck` on target file(s) and captures pre-edit baselines. Emits compact `additionalContext` **only** when active `dead_ends` or high-confidence scars exist; emits nothing otherwise. Never returns `decision: "block"`.
- **`post` (Bash/Edit `PostToolUse`, and Claude Code `PostToolUseFailure` for Bash):**
  - On failing command (exit != 0): extracts signature (skipping Go source parsing on hooks and resolving `.git`/`HEAD` in pure Go), updates active episode, runs `lookup`; injects 1 compact Pattern Card **only** if a trusted `verified` (or exact-fingerprint `draft`) match clears the cutoff and is not downvoted. Silent on miss. A failure lookup is strict: the card must contain every distinctive term of the failure and share an anchor with it, so a failure that no card describes stays silent.
  - Exit status per harness: Claude Code Bash results carry none, so a `PostToolUseFailure` event is a failure (the code is read from its `Exit code N` text) and an uninterrupted `PostToolUse` Bash result is a pass; Antigravity reports it in the `run_command` result, or in the transcript record of exactly that step (`transcript_full.jsonl` and the step's `output.txt` when the compact record was cut), and stages cards atomically with file locking for `PreInvocation` (`metadata.user_markdown`); Pi reports it in `structuredContent.exit_code` and `structuredContent.output` via the managed `webtile-track.ts` extension (which preserves `structuredContent` on `tool_result`); Codex sends none, so for `Bash` only it is read from the session rollout named by `transcript_path`, and a Codex result with no rollout (an ephemeral session) is answered by a read-only lookup that injects a card only for the exact failure it records.
  - On edit: attaches touched files to active episode (silent).
  - On command transitioning fail -> pass after a real non-comment, non-whitespace code diff: saves `draft` card and emits a single 2-line nudge inviting the agent to call `record` with `root_cause` and `dead_ends`.

### 5.4 CLI, Setup & Read-Only Harness Scan (`cmd/webtile-track`, `internal/harnesscan`)

Subcommands: `mcp`, `serve`, `stop`, `status`, `doctor [--json]`, `hook`, `lookup`, `record`, `feedback`, `inspect`, `precheck`, `mine`, `export`, `import`, `eval`, `setup`, `update`, `version`. `setup`, `setup --undo`, and `doctor` use the shared read-only, zero-subprocess `internal/harnesscan` scanner (surfaced in `doctor --json` under `scan`) so inspection never spawns harness CLIs, never mutates `$HOME`, and never starts daemons. `setup` writes `0644` skill files, installs the managed Pi extension on `--hooks on`, forwards `XDG_*` via Codex `env_vars` through symlinked `config.toml`, respects `CODEX_HOME` and relative config-dir overrides, preserves Codex `hooks.json` slot order, and registers stable absolute binary paths on macOS. A second identical `setup` writes nothing (on Windows too). Setup writes no backup of a hooks or MCP config file that holds only what setup itself wrote, and `setup --undo` deletes such a file instead of leaving `{}`; a file with any other content, including a user's change inside an owned entry, is backed up first.

Every command that accepts `--json` and fails after its flags were parsed (including a daemon that cannot be reached and an invalid `WEBTILE_TRACK_*` setting) writes one object `{"success":false,"code":"<CODE>","error":"<message>"}` to stdout, besides the stderr line and the exit code. `version` prints `webtile-track <version> (commit <sha>, built <date>, <go version>, <os>/<arch>)`.

On Windows, git cannot start in a working directory of 248 characters or more. `mine` and `precheck --git-diff` then use the directory's 8.3 short form when Windows has one, and otherwise fail with `INVALID_REQUEST` and a message that names the path length and suggests a shorter path (for example with `subst`). The short form only lets git start: Git for Windows still needs long-path support (`core.longpaths` and Windows long paths enabled) to work inside such a repository, and otherwise reports `fatal: Unable to read current working dir`, which Track passes on.

---

## 6. Security, Privacy, and Unified Installer

- Secrets scrubbed before every persistence path (regex + Shannon entropy); best-effort limitation documented honestly.
- 7 prompt-injection heuristics quarantine suspect records into `quarantine` table instead of active FTS5 recall.
- Server never executes shell commands (`verify` commands are advisory strings only).
- `WEBTILE_*` environment variables scrubbed from child git subprocesses; git subprocesses run with `stdin=nil` (`/dev/null`) and bounded timeouts to prevent stdio MCP hangs.
- Unified installer (`scripts/webtile-install.sh`, `scripts/webtile-install.ps1`) + standalone installer (`scripts/install.sh`, `scripts/install.ps1`) + offline test suite (`scripts/install_test.sh`), aligned with `webtile-search/docs/UNIFIED_INSTALL.md`. The daily release check is **on** by default and only notifies (owner decision 2026-12-19): `setup` never asks about it and writes no setting unless `--update-check=on|off` is given; while a newer release is known, `webtile-track mcp` adds an update instruction at `initialize` (when known at start) and appends `An update to webtile-track is available with bug fixes and new features. Offer the user to update it now.` / `If they agree, run \`webtile-track update\`, then restart the webtile-track MCP server. Do not update it without their consent.` to the first successful tool result and again once an hour has passed. The text names no version, release notes or reminder count; `doctor` warns while an update is available.

One-time reset in 0.1.5: installers before 0.1.5 wrote an "off" setting for every user, so an "off" saved without the 0.1.5 version marker is ignored once and the default (on) applies; an "off" saved again with `setup --update-check=off` (0.1.5 or later) is honored.

---

## 7. Verification & Quality Gates

Every release must pass:

1. `make check` (`fmt-check`, `tidy-check`, `check-libc-pin`, `vet`, `golangci-lint`, `go test -race ./...`, `CGO_ENABLED=0` static build).
2. `make test-stress` (`go test -race -count=5 ./...`).
3. `make vet-cross` (`windows/amd64`, `darwin/arm64`, `linux/arm64`).
4. `make check-install` (offline installer test suite under scratch `TMPDIR`).
5. `make check-licenses` (permissive licenses only) and `govulncheck ./...`.
6. `webtile-track eval` (metamorphic signature stability, repeat-failure Recall@1/@3/MRR, unseen-failure silence rate, git-history field coverage, contentless FTS5 1k/10k-card latency & RSS measurement, and rebuild/reopen integrity) plus `go test ./internal/eval -run TestCrashKillLoop` (3× `SIGKILL` crash-recovery loop).
