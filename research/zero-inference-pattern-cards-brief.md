# Research Brief: Ironclad Zero-Inference Programmatic Pattern Card Generation & Fast Local Storage (`webtile-track`)

**From:** `joxo-df` (same directory, `webtile-track`)  
**To:** `joxo-86`  
**Output file to write:** `research/zero-inference-pattern-cards-findings.md`  
**Scope boundary:** Do not edit `AGENTS.md`, `GEMINI.md`, `CLAUDE.md`, `JOXO.md`, or `.directory`. Write findings only to `research/zero-inference-pattern-cards-findings.md`, then reply to `joxo-df` via `joxo_live_message`.

---

## 1. Product Context & Hard Constraints

We are exploring **`webtile-track`**, a new product in the Webtile suite (sibling repos in `../webtile-scrape`, `../webtile-focus`, `../webtile-search`):

- **Goal:** Save patterns of previously solved issues/bugs inside a codebase so when a new bug, defect, or failure arises, a coding agent queries it (via MCP tool call and/or silent-unless-hit hook) and immediately receives actionable guidance that stops it from spinning in circles.
- **Hard Webtile constraints (non-negotiable):**
  1. **Single static Go binary (`CGO_ENABLED=0`)** — zero Node.js, Python, Docker, JVM, or external database server required.
  2. **Unified Webtile install** — plugs into `https://webtile.sh/install` (`catalog.json`, `<binary> setup` / `setup --undo` for Claude Code, Codex, Cursor, Pi, opencode).
  3. **Very low resource cost** — target ~15–25 MiB idle RAM, sub-10ms warm lookups, shared local daemon over `0600` Unix socket + loopback HTTP, canonical git common-dir repo identity (so git worktrees share one store).
  4. **Zero repo pollution by default** — DB lives in `<userDataDir>/webtile/track/`, never auto-sprinkling `CLAUDE.md` or `data/` files into repos.
  5. **This research track is strictly ZERO-INFERENCE:** Assume **no LLM API calls and no generative neural models**. We want the strongest, most reliable, scientifically grounded, battle-tested **purely programmatic** pipelines for generating, deduplicating, ranking, and storing Pattern Cards locally at high speed.

---

## 2. Target Pattern Card Schema (What Needs to Be Populated)

Each compact retrieved Pattern Card (~150–350 tokens) targets these fields:

- `signature`: normalized error pattern / fingerprint, affected files, affected symbols, bug category.
- `rootCause`: structural/causal explanation of *why* the failure happens (not just the symptom) — **key challenge for zero-inference: what deterministic structural proxies actually work?**
- `deadEnds`: ruled-out hypotheses / previously failed approaches to skip (stopping circular debugging).
- `fixPattern`: generalized fix recipe / edit transformation anchored to live files/symbols (not brittle giant raw diffs).
- `verify`: exact reproduction command (`repro`) and fix-confirmation command (`confirm`).
- `blastRadius`: coupled files/symbols/invariants that break or must change together.
- `provenance`: `fixCommit`, `workedCount`/`failedCount` (statistical confidence), git-anchored freshness (`fresh | drifted | stale`).

---

## 3. Baseline Already Researched by `joxo-df` (Do Not Duplicate)

### 3.1 Competitive Landscape & GitHub Issue/PR Pain Points Already Mined
We already surveyed 31 OSS repos (`claude-mem`, `agentmemory`, `beads`, `engram`, `ai-memory`, `codebase-memory-mcp`, `compound-engineering-plugin`, `projectmem`, `CoMemor`, `cass_memory_system`, `memory-graph`, `mem0`, `hindsight`, `mempalace`, `cognee`, `graphiti`, `basic-memory`, `mcp-memory-service`, `episodic-memory`, `TencentDB-Agent-Memory`, `ruflo`, etc.) and proprietary systems (Unblocked, PlayerZero, Dosu, Sentry Seer, CodeRabbit, Devin Knowledge, Pieces).

Top failure modes from high-reaction competitor issues that our design MUST NOT repeat:
- **Repo pollution:** `claude-mem#609` (👍16), `#632` (👍15), PR `#589` (∑29); `agentmemory#303` (👍4).
- **Heavy DB / CGO / native-binding failures:** `beads#2573` (👍37/∑38 Dolt unusable), `beads#1856` (👍15/∑18 `CGO_ENABLED=0` broke Dolt), `episodic-memory#4` (👍5 `sqlite-vec` missing) & `#105` (onnxruntime), `engram#1937` (👍3 Windows SQLite error 14 writes fail), `coding_agent_session_search#391` (SQLite btree corruption) & `#382` (44 comments, hung indexing).
- **Manual tool skip rate vs. bad hooks:** `projectmem#37` audited 8,355 edits across 800 transcripts: agents skipped manual `precheck_file` **89%** of the time, and **53%** of calls returned "No warnings". Meanwhile brittle hooks broke sessions (`engram#1624/#2231/#2396`, `claude-mem#2439`, `codebase-memory-mcp#188`).
- **Retrieval extremes:** `engram#233` (15 comments: FTS5 lexical-only silently returned 0 hits for paraphrased intent); `hindsight#5721` (no relevance cutoff returned every page on nonsense queries); `projectmem#29` (summary bloated to 12.6k–30k tokens); `CoMemor#13` (verification outcomes ignored in trust ranking).

### 3.2 The 9 Programmatic Generation Methods Already Listed by `joxo-df`
Your mission is to find **OTHER** programmatic methods **aside from** these 9 (and rigorously deepen/stress-test where these 9 fall short):
1. Live `fail → edit → pass` hook tracking + basic regex/SHA-256 stderr fingerprinting.
2. Local agent session-transcript mining (`fail → edit → fail → pass` + verbatim user-correction turns).
3. Basic git fix-commit & revert-chain mining (`fix:`, `Fixes #`, `Revert "..."`, hunk headers).
4. Basic file-level git co-change coupling & naive SZZ `git blame`.
5. Regression-test & CI log mining (`*_test.*`, JUnit / `go test -json`).
6. Compiler/LSP diagnostic-to-diff pairing (`webtile-focus` diagnostics cleared by edit).
7. Basic tree-sitter before/after AST diff capture.
8. Structured issue tracker / PR template & existing solution-doc ingestion.
9. Explicit human CLI / git commit-trailer entry.

---

## 4. Your Research Mandate (Three Required Pillars)

### Pillar 1: Other Proven & Scientific / Experimental Zero-Inference Programmatic Methods (Beyond the 9 Above)
Investigate software engineering research (MSR, Automated Program Repair / APR, program analysis, log/crash mining, information retrieval, fault localization) and industrial engineering systems for **deterministic, zero-LLM techniques** that generate, generalize, validate, or retrieve bug/fix Pattern Cards. Specifically explore (and uncover additional methods beyond these seeds):
- **Crash/Error/Log Template Mining & Bucketing:** e.g., Drain / Drain3, Spell, Logram, Sentry's grouping/stacktrace normalization algorithms, TraceSim / CrashGraphs / ReBucket — how to turn messy runtime errors/panics/stack traces into rock-solid canonical signatures with minimal false merges and false splits.
- **Automated Program Repair (APR) & AST Pattern Generalization (Anti-Unification):** e.g., Meta's **Getafix** (hierarchical clustering + AST anti-unification to auto-learn generalized fix templates from historical commits!), GumTree / GumTreeDiff edit scripts, ChangeDistiller, FixMiner, Revisar, Phoenix, Coccinelle / Spatch / `ast-grep` rule synthesis, **RefactoringMiner** (filtering out pure refactorings/formatting from true bug fixes).
- **Fault Localization, Slicing & Invariant Mining:** Spectrum-Based Fault Localization (SBFL: Ochiai/Tarantula from test pass/fail matrices), delta debugging (`ddmin` / minimal failing change isolation), static backward/forward slicing or PDG/CFG cues from crash/failing lines, lightweight dynamic invariant mining (Daikon-style precondition/postcondition diffs from passing vs. failing tests).
- **Hardened Evolutionary / Git Mining Beyond Naive SZZ:** SZZ evolution (B-SZZ, AG-SZZ, MA-SZZ, V-SZZ, Neural-free noise filters for tangled commits — e.g., untangling commits via AST/def-use graph before mining fixes!), Google's BugCache / FixCache, symbol-level (not file-level) co-change graphs, temporal survival / decay curves for fix validity.
- **Zero-Inference Retrieval Beyond Raw FTS5 (Solving `engram#233` Without Neural Models):** Code-aware tokenization (camelCase/snake_case/path/error-code splitting), BM25F (multi-field weighted BM25), character n-gram / trigram + symbol-graph Personalized PageRank / random walk expansion, MinHash/SimHash/Winnowing on normalized stack frames & AST shingles, query expansion from local code synonyms (LSP/symbol co-occurrence thesaurus built purely from the repo itself!).

For **each** method found, evaluate:
1. Primary source (paper / venue / industrial blog / OSS repo).
2. Exact Pattern Card field(s) it populates or strengthens.
3. Feasibility in a single **`CGO_ENABLED=0` Go binary** with ~15–25 MiB idle RAM.
4. Verdict: **Adopt in v0.1**, **Adopt in v0.2**, or **Reject / Too heavy or noisy** (with concrete technical justification).

### Pillar 2: Practical Side — Real GitHub Issues & PRs on Adjacent Deterministic Tooling & Go Local Storage
Inspect actual GitHub issues and PRs (prioritizing high-reaction issues/PRs via `gh api`) across practical open-source projects in **two critical domains**:
1. **Deterministic code/error pattern & diff tooling:** e.g., `ast-grep/ast-grep`, `semgrep/semgrep` (rule/autofix matching), `Wilfred/difftastic`, `GumTreeDiff/gumtree`, `getsentry/sentry` (grouping/fingerprinting issues) or `getsentry/symbolic`, `logpai/Drain3`, `tsantalis/RefactoringMiner` — what edge cases, false positives, performance cliffs, and reliability bugs actually bite teams in production?
2. **Fast, rock-solid pure-Go (`CGO_ENABLED=0`) local storage & search engines:** Inspect high-reaction issues/PRs and benchmarks on:
   - `modernc.org/sqlite` (FTS5 quirks, Windows locking / `SQLITE_BUSY` / Error 14, memory usage, performance, WAL concurrency)
   - `ncruces/go-sqlite3` (WASM/wazero pure-Go SQLite — binary size, RAM, FTS5, Windows reliability vs `modernc`)
   - `blevesearch/bleve` or `blugelabs/bluge` (pure-Go full-text search / BM25)
   - `cockroachdb/pebble`, `etcd-io/bbolt`, `dgraph-io/badger` (embedded KV stores if pairing with custom inverted index/graph)
   - Any other proven pure-Go embedded storage/search option.

Goal: Identify every real-world footgun (Windows file locks, WAL checkpoint stalls, FTS5 query syntax panics, corrupted indexes on crash, binary bloat, idle RAM leaks) and produce an **ironclad storage + indexing recommendation**.

### Pillar 3: Concrete Ironclad Zero-Inference Architecture Blueprint
Synthesize Pillars 1 & 2 into a concrete, opinionated technical recommendation:
1. **Exact deterministic generation pipeline** (which methods compose cleanly in Go without overlapping or creating noise, and how they fill each Pattern Card field — including honest limits on what *still* cannot be generated deterministically without inference).
2. **Exact retrieval & ranking stack** (how to combine exact fingerprint + Drain/stacktrace bucketing + BM25F + symbol/co-change graph expansion + strict relevance cutoff so retrieval is fast, deterministic, and resistant to lexical misses).
3. **Exact fast local storage engine & schema design** for `CGO_ENABLED=0` Go (crash-safe, concurrent multi-session daemon, Windows/macOS/Linux verified, low RAM, zero repo pollution).
4. **Verification / evaluation harness design** for measuring zero-inference card quality and repeat-bug retrieval precision/recall objectively (avoiding fake benchmark claims).

---

## 5. Evidence & Quality Standards
- Ground all claims in primary sources: use Brave `search` for discovery, `firecrawl_scrape` for primary papers/docs/engineering blogs, and `gh api` for exact GitHub issue/PR numbers, states, and reaction counts.
- Clearly distinguish verified facts from hypotheses; explicitly note anything that could not be verified.
- Write `research/zero-inference-pattern-cards-findings.md` in plain, complete, precise prose.
