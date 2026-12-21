<a href="https://webtile.sh/track/">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/banner-dark.gif">
    <source media="(prefers-color-scheme: light)" srcset="assets/banner-light.gif">
    <img alt="Webtile Track: local bug-pattern memory for AI coding agents. A Bayer-dithered open hand holds a single pink river stone with slow concentric ripples." src="assets/banner-light.gif" width="100%">
  </picture>
</a>

Webtile Track is a local-first codebase bug-pattern memory and native MCP server (`webtile-track mcp`) backed by a shared local daemon. It stores compact Pattern Cards (failure signatures, root causes, dead ends that failed, fix patterns, verification commands, and blast radius) in a single static Go binary (`CGO_ENABLED=0`) with embedded pure-Go SQLite and contentless FTS5.

Multiple agent sessions, hooks, and subagents share one warm daemon on your machine so debugging knowledge persists across sessions and git worktrees without writing files into your repository. The core capture, fingerprinting, mining, freshness, and tiered retrieval pipeline runs deterministically with zero LLM inference or API keys; calling agents optionally enrich cards through `record` after confirming a fix.

## Install

All Webtile products share one unified installer.

macOS and Linux (interactive menu lets you pick `scrape`, `focus`, `track`, or `all`):

```sh
curl -fsSL https://webtile.sh/install | sh
```

Windows, in PowerShell 5.1 or 7:

```powershell
irm https://webtile.sh/install.ps1 | iex
```

Non-interactive install (for coding agents and scripts):

```sh
curl -fsSL https://webtile.sh/install | sh -s -- --list
curl -fsSL https://webtile.sh/install | sh -s -- --products track --yes
curl -fsSL https://webtile.sh/install | sh -s -- --products focus,track --yes
```

```powershell
& ([scriptblock]::Create((irm https://webtile.sh/install.ps1))) -List
& ([scriptblock]::Create((irm https://webtile.sh/install.ps1))) -Products track -Yes
& ([scriptblock]::Create((irm https://webtile.sh/install.ps1))) -Products focus,track -Yes
```

Standalone installer for `webtile-track` only:

```sh
curl -fsSL https://raw.githubusercontent.com/webtile-oss/track/main/scripts/install.sh | sh
```

```powershell
irm https://raw.githubusercontent.com/webtile-oss/track/main/scripts/install.ps1 | iex
```

Every installer verifies the release archive against `checksums.txt`, installs into your user folder (`~/.local/bin`, or `%LOCALAPPDATA%\Programs\webtile`), updates `PATH` once when needed, and runs `webtile-track setup`. Once a day, `webtile-track mcp` asks GitHub Releases whether a newer version is out. When one is, your agent offers you the update, and brings it up again later if you put it off. Nothing is installed unless you agree. Turn the check off with `webtile-track setup --update-check=off` or `WEBTILE_TRACK_UPDATE_CHECK=off`. See [`docs/UNIFIED_INSTALL.md`](docs/UNIFIED_INSTALL.md) for the full installer specification.

Or build from source:

```sh
go install github.com/webtile-oss/track/cmd/webtile-track@latest
webtile-track setup
```

<details>
<summary>Other ways to install, and installer options</summary>

| Method | Install | Update |
| --- | --- | --- |
| Homebrew (macOS, Linux) | `brew install webtile-oss/tap/webtile-track` | `brew upgrade webtile-track` |
| Scoop (Windows) | `scoop bucket add webtile-oss https://github.com/webtile-oss/scoop-bucket`<br>`scoop install webtile-oss/webtile-track` | `scoop update webtile-track` |
| Go 1.27 or later | `go install github.com/webtile-oss/track/cmd/webtile-track@latest` | the same command |
| Standalone binary | an archive from [Releases](https://github.com/webtile-oss/track/releases) | replace the binary |

After a package manager install, run `webtile-track setup` to connect your agents.

Installer options: `PRODUCTS`, `VERSION`, `VERSION_TRACK`, `INSTALL_DIR`, `BASE_URL`, and `NO_SETUP=1` override defaults; `--no-setup`, `--add-to-path`, and `--no-modify-path` control setup and shell profile edits. Installers refuse to run as root or Administrator unless `ALLOW_ROOT=1`, and refuse to overwrite package-manager paths, symlinks, files owned by another user, or files that are not a `webtile-track` binary unless `FORCE=1`.

</details>

## Connect your agents

```sh
webtile-track setup
```

Setup registers the product-scoped `webtile-track` MCP server, its `SKILL.md` (mode `0644`), and optional silent-unless-hit hooks at user scope without overwriting sibling Webtile tools (`webtile-scrape`, `webtile-focus`).

- **Supported harnesses:** Claude Code, Antigravity (`agy`), Codex CLI, Grok Build / Cursor (`grok` CLI with `~/.cursor/mcp.json` fallback), Pi, and opencode.
- **Read-only scanning:** Planning, `doctor`, and no-op `--undo` scan harness configuration files read-only without spawning harness CLIs or daemons.
- **macOS:** Registers the stable absolute binary path (keeping symlinks such as Homebrew's) so desktop-launched agents work without a shell `PATH`.
- **Codex CLI:** Respects `CODEX_HOME`, adds `env_vars` (`XDG_RUNTIME_DIR`, `XDG_DATA_HOME`, `XDG_CACHE_HOME`, `XDG_CONFIG_HOME`) through symlinked `config.toml`, preserves hook array indices in `hooks.json`, and warns on `--undo` if removing hooks shifts subsequent `[hooks.state]` indices.
- **Pi:** `--hooks on` installs a managed `$PI_CODING_AGENT_DIR/extensions/webtile-track.ts` extension (removed by `--undo`), and `--pi-exposure` updates existing entries cleanly.
- **Flags:** `--harness claude,agy,codex,grok,pi,opencode` (`antigravity` and `cursor` aliases are also accepted) limits targets, `--hooks on|off` controls hook wiring, `--dry-run` previews changes, `--yes` accepts without prompting, and `--undo` removes what setup added.

<details>
<summary>Register by hand</summary>

```sh
claude mcp add --scope user webtile-track -- webtile-track mcp
codex mcp add webtile-track -- webtile-track mcp
grok mcp add webtile-track -- webtile-track mcp
pi mcp add webtile-track -- webtile-track mcp
opencode mcp add webtile-track --global -- webtile-track mcp
```

Any other MCP client takes the same command in its JSON configuration:

```json
{
  "mcpServers": {
    "webtile-track": { "command": "webtile-track", "args": ["mcp"] }
  }
}
```

</details>

## MCP tools

The MCP server is named `webtile-track` (title `Webtile Track`) and exposes five tools with strict closed JSON schemas (`additionalProperties: false`). Daemon startup is lazy: `initialize` and `tools/list` spawn zero daemons, and the shared daemon connects on the first `tools/call`. Initialization instructions front-load all five tool names and triggers within the first 220 characters. Every successful response carries HTML-escaped minified JSON text together with a matching `structuredContent` object, and every retrieved card is returned with `advisory: true` and `executed_by_server: false`.

| Tool | Key Inputs | Returns |
| --- | --- | --- |
| `lookup` | `workspace`, `error_output`, `diag_code`, `query`, `files`, `symbols`, `limit`, `include_stale` | Lookup `status` (`found` or `none`), 1–3 ranked compact Pattern Cards, match reasons, and freshness state (`fresh`, `drifted`, `stale`). Store/daemon failures return typed error envelopes (`STORE_UNAVAILABLE`, `DAEMON_UNAVAILABLE`), which represent an `unknown` verdict (distinct from `none`). |
| `record` | `workspace`, `title`, `error_output`, `error_pattern`, `diag_code`, `category`, `files`, `symbols`, `root_cause`, `dead_ends`, `fix_pattern`, `verify_repro`, `verify_confirm`, `blast_radius`, `fix_commit`, `inducing_commit`, `patch_id`, `supersedes` | Stored or deduplicated card ID, tier (`verified` or `draft`), and whether secret scrubbing or injection quarantine triggered. |
| `feedback` | `workspace`, `card_id`, `result` (`worked`, `failed`, `stale`, `did_not_apply`), `note` | Updated `worked_count`, `failed_count`, smoothed Wilson trust score, and freshness state. |
| `inspect` | `workspace`, `mode` (`card`, `drafts`, `stats`, `quarantine`), `id`, `limit` | Full provenance and outcome history for one card, unrefined auto-captured drafts, store statistics, or sanitized quarantined entries (`advisory: true`, `executed_by_server: false`). |
| `precheck` | `workspace`, `files`, `limit`, `include_stale` | File-scoped advisory warnings for active `dead_ends`, coupled `blast_radius` partners, and known scars before editing. |

## CLI and hooks

Every MCP capability is also available from the terminal and agent hooks:

```sh
webtile-track mcp                           # stdio MCP server (joins or starts shared daemon)
webtile-track serve                         # shared daemon (0600 Unix socket on Unix; loopback TCP + token on Windows)
webtile-track stop                          # stop the running shared daemon
webtile-track status                        # daemon health, repo ID, and card counts
webtile-track doctor [--json]               # read-only check of data dir, git, daemon, and harness scan
webtile-track lookup --error "..."          # tiered fingerprint + DF-pruned BM25F lookup
webtile-track precheck --file auth.go       # check recorded dead ends and blast radius before editing
webtile-track record --title "..." ...      # record a grounded Pattern Card
webtile-track feedback --id ... --result worked
webtile-track inspect --mode stats          # inspect a card, drafts, stats, or quarantine
webtile-track mine --mode git               # mine fix commits & co-change graph (no blame SZZ)
webtile-track mine --mode sessions --session-path /path/to/session.jsonl
webtile-track export --out .track.jsonl     # opt-in JSONL export (repo root or <dataDir>/exports)
webtile-track import --path .track.jsonl    # import JSONL, docs/solutions, .projectmem, or .agent-memory
webtile-track eval                          # run the reproducible evaluation harness
webtile-track hook --harness claude --phase pre
webtile-track setup                         # connect agent harnesses
webtile-track update                        # check for or install a newer release
webtile-track version                       # build version, commit, Go version, and platform
```

Silent-unless-hit hook behavior:

- `hook --phase pre` checks target files via `precheck` and writes zero bytes to stdout when no active dead ends or scars apply. It never emits `decision: "block"`.
- `hook --phase post` streams large payloads cleanly, extracts a normalized failure signature on non-zero command exits, queries for trusted `verified` (or exact-fingerprint `draft`) hits, and stays silent on misses or downvoted cards. Episodes persist in SQLite across daemon restarts; on a fail -> real code edit -> pass transition (non-comment, non-whitespace diff; flaky runs, comment-only changes, pure reverts, and doc-only edits create no draft), it saves a `draft` card and emits one short nudge inviting `record`.
- All injected hook text is wrapped client-side inside a single `<untrusted_pattern_card advisory="true" executed_by_server="false">...</untrusted_pattern_card>` frame.
- Read-only CLI commands (`lookup`, `precheck`, `inspect`, `status`, `export`) with `--standalone` open SQLite in true read-only mode (`mode=ro`) so they work inside read-only sandboxes without taking write locks.

## Storage and retrieval

- **Zero repo pollution by default:** Per-repository SQLite databases live under `<userDataDir>/webtile/track/repos/<repo-id>.db`, keyed by the canonical git common directory resolved in pure Go (no `git` subprocesses on hooks) so linked git worktrees share one store automatically while freshness stays checkout-local. On both Linux and macOS, `<userDataDir>` defaults to `$XDG_DATA_HOME/webtile/track` or `~/.local/share/webtile/track` (existing stores are never moved silently), while config and cache files follow OS user directories (`~/.config` and `~/.cache` on Linux; `~/Library/Application Support` and `~/Library/Caches` on macOS unless `XDG_CONFIG_HOME`/`XDG_CACHE_HOME` are set). Daemon Unix sockets respect OS `sun_path` limits (`103` bytes on macOS/BSD, `107` bytes on Linux) with an automatic short `0700` fallback directory when the default path is too long.
- **Pure-Go SQLite + contentless FTS5:** Built with `modernc.org/sqlite` v1.64.0 (SQLite 3.54.1, `CGO_ENABLED=0`), single-writer WAL + 4-reader pool (zero write locks when opening an up-to-date store), local-filesystem validation on Linux and macOS (`statfs`), and contentless `cards_fts` (`unicode61`) + `cards_tri` (`trigram`) using `contentless_delete=1`. Derived FTS5 indexes are rebuilt automatically from `cards` if `PRAGMA quick_check` or FTS5 `integrity-check` reports corruption on open (skipped in read-only `--standalone` opens).
- **Tiered lookup with strict per-card cutoff:** Exact normalized fingerprints (`fp_app`, `fp_all`) -> structured diagnostic code (`diag_code`) + file/symbol anchor -> `fts5vocab` document-frequency-pruned BM25F (`AND` then `OR`) -> trigram fallback -> 1-hop git co-change boost -> Reciprocal Rank Fusion (`k = 60`) weighted by smoothed Wilson lower bound, tier prior (`verified > draft > mined`), and git freshness (`fresh` / `drifted` / `stale`). Each candidate card must clear the IDF-mass cutoff independently so weak partial hits do not ride along.
- **Deterministic grounding:** Every `record` verifies repo-relative file anchors, scrubs secrets (regex + Shannon entropy), screens all text fields for prompt-injection patterns (quarantining suspect records), enforces field size caps, and deduplicates by stable `patch_id` or `fp_app`. Imported JSONL files are treated as untrusted teammate input: `tier` is clamped to at most `draft`, outcome counters reset to zero, and every text field is scrubbed and screened.

## Measured performance and evaluation

Measured in-house on `go1.27.4 linux/amd64` (20 CPUs, pre-v0.1.2 commit `25b3151`) via `WEBTILE_TRACK_EVAL_SCALE=10000 ./bin/webtile-track eval --workspace .`, `go test ./internal/eval -run TestCrashKillLoop -count=1`, and `/proc/<pid>/status` on a live daemon:

| Metric | Workload & Method | Measured Value |
| --- | --- | --- |
| Static binary size | `CGO_ENABLED=0` `go build -trimpath -ldflags "-s -w"` (`linux/amd64`) | `16 MB` |
| Idle daemon RSS | `webtile-track serve --listen off` (`/proc/<pid>/status` `VmRSS`) | `18.6 MiB` (`19,084 KiB`) |
| Warm daemon RSS | After opening 1 repo SQLite WAL DB and serving `status` | `23.4 MiB` (`23,988 KiB`) |
| Signature stability | 17 failure families × 6 perturbations (checkout dir, worktree, lines, timestamps, hex addresses, goroutine/PID); 60 applicable pairs | `60/60` (`1.000`) unchanged |
| Signature collisions | Pairwise comparison across 17 distinct failure families (136 pairs) | `0/136` (`0.000`) on `fp_app` and `fp_all` |
| Synthetic repeat-failure Recall@1 / MRR | 17 families + 30 distractors, 51 repeats (same checkout, worktree, reworded), repeats never stored (zero self-hit leakage) | `51/51` (`1.000`) Recall@1, `1.000` MRR |
| Synthetic unseen-failure silence | 10 unrelated failures queried at default hook limit | `8/10` (`0.800`) silent (`2` false positives on shared diagnostic/race class) |
| Exact `fp_app` lookup (1,000 / 10,000 cards) | Zipf synthetic store (119 Zipf + 1 unique token/card), 1,000 timed samples after 50 warm-up | `35.8 µs` p50 / `135.8 µs` p99 (1k); `31.0 µs` p50 / `96.1 µs` p99 (10k) |
| Rare-token lexical lookup (1k / 10k cards) | 1 unique token via `LookupLexical`, 1,000 samples | `197.3 µs` p50 / `627.5 µs` p99 (1k); `143.7 µs` p50 / `402.0 µs` p99 (10k) |
| Common-token DF-pruned lookup (1k / 10k) | 3 common terms (89–91%, 50%, 40% DF), 0.25 DF prune, 1,000 samples | `0.73 ms` p50 / `2.10 ms` p99 (1k); `2.64 ms` p50 / `3.62 ms` p99 (10k) |
| Unseen-token silence lookup (1k / 10k) | 2 absent tokens, 1,000 samples | `0.74 ms` p50 / `0.85 ms` p99 (1k); `0.20 ms` p50 / `0.34 ms` p99 (10k) |
| SQLite DB size (1,000 / 10,000 cards) | `page_count * page_size` with `contentless_delete=1` FTS5 | `3.20 MiB` (1k); `29.9 MiB` (10k); process RSS `30.7 MiB` |
| Integrity & `SIGKILL` crash recovery | 300-card rebuild + reopen (`eval`), plus 3 real `SIGKILL` kills during writes (`TestCrashKillLoop`) | `300/300` (`1.000`) post-rebuild; `120/120` committed cards intact after 3 kills |

Cold `webtile-track mcp` stdio initialize latency (`sh scripts/bench-mcp-init.sh 15`), measured pre-v0.1.2 at commit `a512db3` (before lazy daemon startup was introduced in v0.1.2): median `31.45 ms`, p90 `32.44 ms`, min `30.47 ms`, max `32.79 ms` over `n = 15` samples. The workload writes one JSON-RPC `initialize` request to `webtile-track mcp` stdin, and a sample ends when the first stdout line arrives. Each sample started with no daemon running and with fresh `HOME` and `XDG_*` directories, so those pre-v0.1.2 figures include detached daemon startup; v0.1.2 and later defer daemon connection to the first `tools/call`. The p90 is the nearest-rank value. The stripped binary built at `a512db3` with `CGO_ENABLED=0 go build -trimpath -ldflags "-s -w"` was `16,634,016` bytes (`15.86 MiB`). Machine: Intel Core i5-13500 (13th Gen, 20 logical CPUs), Nobara Linux 44, kernel `7.3.6`, `go1.27.4 linux/amd64`.

Microsecond latencies vary across runs with CPU frequency scaling and filesystem cache state. Reproduce these measurements on your machine with:

```sh
webtile-track eval
WEBTILE_TRACK_EVAL_SCALE=10000 webtile-track eval --json
go test ./internal/eval -run TestCrashKillLoop -count=1
```

## Architecture overview

```text
agent, hook, or CLI
  ├─ stdio MCP: webtile-track mcp ──┐   joins or starts shared daemon (auto-reconnects after idle)
  ├─ hook / CLI subcommands ────────┤   0600 Unix socket (Unix) / loopback TCP + Bearer token (Windows)
  └─ Streamable HTTP /mcp ──────────┘
                                    ▼
                         webtile-track serve (1 shared daemon)
                           ├─ LRU per-repo store pool (single-flight open + draining lease tracking)
                           ├─ Episode tracker (fail -> edit -> pass, flaky-run guard)
                           ├─ Signature extractor + AST fix classifier + git/session miners
                           ├─ Safety layer (secret scrubber + 7 injection detectors + caps)
                           └─ Pure-Go SQLite WAL + contentless FTS5 per repo (<userDataDir>/webtile/track/repos/)
```

## Security and contributing

- Website: [webtile.sh](https://webtile.sh) · [webtile.sh/track](https://webtile.sh/track/)
- Security model and vulnerability reporting: [`SECURITY.md`](SECURITY.md)
- Development workflow and MIT licensing policy: [`CONTRIBUTING.md`](CONTRIBUTING.md)
- Detailed design specification: [`docs/SPEC.md`](docs/SPEC.md)
- License: [`LICENSE`](LICENSE) (MIT)

<p>
  <a href="https://webtile.sh">
    <picture>
      <source media="(prefers-color-scheme: dark)" srcset="assets/studio-mark-dark.svg">
      <source media="(prefers-color-scheme: light)" srcset="assets/studio-mark-light.svg">
      <img alt="Webtile Studios" src="assets/studio-mark-light.svg" height="16" align="absmiddle">
    </picture>
    &nbsp;<strong>Webtile Studios</strong>
  </a>
</p>
