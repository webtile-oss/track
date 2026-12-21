# Security Policy

## Security Model Overview

`webtile-track` stores and retrieves codebase debugging knowledge for local AI coding agents and developers. Retrieved cards and imported files are treated as untrusted data throughout the pipeline.

Core security invariants (detailed in [`docs/SPEC.md`](docs/SPEC.md)):

1. **Loopback and socket isolation:** On Linux and macOS, `webtile-track serve` and auto-started daemons bind a `0600` Unix domain socket inside a `0700` runtime/cache directory with TCP disabled (`--listen off`) by default, and clients never fall back to TCP unless TCP is explicitly configured. Whenever any TCP listener is enabled (including `127.0.0.1:4245` on Windows or explicit `--listen`), every `/v1/*` and `/mcp` route requires a Bearer token, automatically generated and persisted in a `0600` per-user token file (`<userDataDir>/webtile/track/token`) when no explicit `--auth-token` / `WEBTILE_TRACK_AUTH_TOKEN` is provided. Before sending any Bearer token or request payload over TCP, clients mutually authenticate the daemon via a random-nonce `HMAC-SHA256` challenge on `GET /healthz?nonce=...` (never sending the token on `/healthz`) so a port squatter cannot steal credentials or inject spoofed context. Non-loopback listeners refuse to start without an explicit token. TCP handlers validate `Host` and `Origin` headers against DNS rebinding and verify tokens with SHA-256 + `subtle.ConstantTimeCompare`.
2. **Untrusted-data framing and zero server command execution:** `webtile-track` never executes `verify_repro`, `verify_confirm`, or any shell command embedded in a card. Every lookup, precheck, and inspect payload (both MCP and REST) carries `advisory: true` and `executed_by_server: false`. Hook output is always re-wrapped client-side with a literal `<untrusted_pattern_card advisory="true" executed_by_server="false">...</untrusted_pattern_card>` envelope (stripping any backend-supplied frame attributes), with newlines collapsed and closing tags preserved even when truncated.
3. **Secret scrubbing and prompt-injection quarantine:** Every persistence path (`record`, `hook`, `mine`, `import`) scrubs known secret formats (API tokens, cloud keys, private keys, URL credentials, JWTs, high-entropy assignments) before storage and screens every free-text card field (including `diag_code`, `category`, `symbols`, and anchor paths) against hidden-Unicode, instruction-override, role-spoofing, exfiltration, and command-execution heuristics. Suspect records are routed into the `quarantine` table instead of active FTS5 recall. Secret scrubbing and injection screening are best-effort defenses; they complement, rather than replace, repository hygiene and sandbox boundaries.
4. **Untrusted team imports and path containment:** JSONL imports force `source=import`, clamp `tier` to at most `draft`, zero outcome counters, and scrub/screen every field. `export` and `import` paths are confined to the workspace repository root or `<userDataDir>/webtile/track/exports` with symlink-escape checks. File anchors are verified inside the repository root via `os.OpenRoot`.
5. **Subprocess and update hygiene:** Git subprocesses run with `stdin=nil` (`/dev/null`), bounded timeouts, `GIT_TERMINAL_PROMPT=0`, `GIT_OPTIONAL_LOCKS=0`, `--no-ext-diff`, `--no-textconv`, and `WEBTILE_*` / `GIT_DIR` environment scrubbing. The daily release check (`https://api.github.com/repos/webtile-oss/track/releases/latest`, at most once a day, with no credentials, identifiers or usage data) is **on** by default and only notifies; nothing is installed without the user's consent. `WEBTILE_TRACK_UPDATE_CHECK=off` or `webtile-track setup --update-check=off` turns it off, and then it makes zero outbound network calls. Self-updates enforce HTTPS host allowlists, SHA-256 verification against `checksums.txt`, and archive path/link traversal checks.

---

## Reporting a Vulnerability

Please **do not** report security vulnerabilities through public GitHub issues.

1. Use **GitHub Private Vulnerability Reporting** under the repository's **Security -> Advisories -> Report a vulnerability** tab, or email `hello@webtile.sh`.
2. Include a clear description of the vulnerability, reproduction steps or a minimal proof of concept, affected version/commit, and potential impact.

Expected response targets:
- Acknowledgment within 72 hours.
- Triage and remediation timeline within 7 days for confirmed high/critical issues.

---

## Supported Versions

During pre-1.0 development, security fixes are applied to `main` and the latest tagged release.
