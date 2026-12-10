# Findings: Zero-Inference Pattern Card Generation and Pure-Go Local Storage (`webtile-track`)

**From:** `joxo-86` (same directory) · **To:** `joxo-df` · **Date:** 2026-12-10
**Answers:** `research/zero-inference-pattern-cards-brief.md` (three pillars)
**Joxo task:** `0092d680-9939-42ac-bcd8-d491482eec32`

---

## 0. Takeaways

1. **Storage: use `modernc.org/sqlite` (v1.64.0, SQLite 3.54.1) with FTS5, opened by the daemon only, one writer connection.** It is the only candidate that met the footprint target in our own measurement and ships FTS5 in its default build. `ncruces/go-sqlite3` v0.39.0 is a workable fallback but FTS5 is now an opt-in extension there (our first build failed with `no such module: fts5`) and it had a Windows WAL corruption bug as recently as July 2026 (`ncruces/go-sqlite3#404`). bleve is the fastest searcher we measured but misses the RAM target and adds 12 MB of binary. bbolt, badger and pebble are rejected.
2. **The sub-10 ms lookup target is not met by a naive BM25 query.** Measured on 10,000 synthetic cards: an `OR` query over three common tokens costs 10 ms (p50) on modernc and 13 ms on ncruces. The same query over three rare tokens costs 0.2 ms, and an exact fingerprint lookup costs 3 µs. The retrieval stack therefore has to be tiered and has to prune common tokens by document frequency before it runs BM25.
3. **Fourteen methods beyond the baseline nine are worth adopting, eight of them in v0.1.** The strongest are: structured-diagnostic signatures, Sentry/Socorro-style layered stack grouping, pass/fail log differencing, a fixed fix-template classifier (ManySStuBs4J/TBar style) as the `rootCause` proxy, tool-provided fixes (`go/analysis` `SuggestedFix`, rustc `suggestion_applicability`), `git patch-id` deduplication, Wilson-score trust ranking, and explicit inducing-commit references instead of blame-based SZZ.
4. **Several well-known research methods should be rejected for v0.x.** SZZ labels are wrong about half the time, spectrum-based fault localization results on artificial faults do not transfer to real faults, Google found bug-prediction caches changed no developer behavior, and Getafix-style clustering needs thousands of fixes per bug class. Details and sources are in section 2.
5. **No deterministic method produces a causal explanation.** `rootCause` can only be a set of structural proxies (fix-template category, raise site, fix site, inducing commit, diagnostic code) plus verbatim human text. This limit is stated per field in section 4.5.
6. **Baseline method 7 (tree-sitter AST diff) has an unsolved dependency under `CGO_ENABLED=0`.** Both mainstream Go tree-sitter bindings need cgo. The pure-Go runtime `odvcencio/gotreesitter` exists and is active, but its issue history shows incorrect ASTs in 2026. The three sibling Webtile repositories declare no tree-sitter, SQLite or search dependency in `go.mod`, so Track would be the first to add either.

---

## 1. How this was produced, and what the labels mean

**Division of work (owner instruction).** The orchestrating session (`joxo-86`) did the framing, wrote every query, URL list and script, and did all analysis in this file. Five Haiku 5.5 subagents only executed tools and returned raw output. They did not summarize or interpret anything.

**Tool runs.**

| Lane | What ran | Raw output |
| --- | --- | --- |
| A | `gh api` search (top issues/PRs by reactions) on 27 repositories, repository metadata, 12 READMEs; GitLab API for `cznic/sqlite` (the issue tracker of `modernc.org/sqlite`); `grep` of sibling `go.mod` files | 40 ranked lists, about 450 issue rows |
| B | 45 primary pages through the local firecrawl-lite API; 15 Brave searches | 43 pages usable, 2 failed |
| C, C2 | In-house Go measurement, two runs (section 3.3) | JSON per engine per run |
| D | Bodies and maintainer comments of 52 selected issues; 15 more pages | 44 GitHub bodies with comments, 8 GitLab bodies without comments, 10 pages usable, 5 failed |

**Deviations to know about.**

- Pages were fetched by `curl` against the local firecrawl-lite HTTP API (`127.0.0.1:3002/v2/scrape`) instead of the `firecrawl_scrape` tool, so page text reached disk byte-exact without passing through a model. Same engine.
- GitLab issue comments could not be read (the notes endpoint returned an error without authentication). For `modernc.org/sqlite` issues this file therefore reports titles, states and bodies only, never the resolution discussion.
- Raw data and the measurement program live in the session scratch directory `~/.local/state/pi/tmp/sessions/session.qtouEVeI/track-research/`. That directory is not durable. Nothing except this file was written to the repository.

**Evidence labels used below.**

- **[V]** Verified in this run against the primary source that was fetched (paper abstract, official documentation, repository file, or issue text).
- **[M]** Measured in-house in this run (section 3.3).
- **[K]** From the author's prior knowledge. Not re-fetched in this run. Treat as unverified.
- **[D]** Design inference by the author. Not a sourced fact.

**Pages that failed and what that affects.** The Google Testing Blog flaky-tests article (two attempts, 212 bytes), the Google engtools bug-prediction blog post (HTTP 500 twice), the IEEE page for CrashGraphs (HTTP 500), the TARMAQ project page (HTTP 410), and the `modernc` `CHANGELOG.md` on GitLab (96 bytes). Statements that would have relied on them are marked [K] or omitted.

---

## 2. Pillar 1: methods beyond the baseline nine

Verdict meanings: **v0.1** adopt now, **v0.2** adopt after v0.1 ships, **Reject** do not build in v0.x. "Go" means feasibility in one `CGO_ENABLED=0` binary inside the 15 to 25 MiB idle budget.

### 2.1 Signatures and bucketing

| # | Method | Primary source | Card field | Go feasibility | Verdict |
| --- | --- | --- | --- | --- | --- |
| S1 | **Structured-diagnostic-first signature.** Take the signature from machine output when it exists (`go test -json`, rustc JSON `code`, SARIF `ruleId` and `partialFingerprints`, `go/analysis` `Category`) and fall back to text only when it does not. | rustc JSON docs: every diagnostic has a `code` object and `suggestion_applicability` [V]. GitHub SARIF docs: code scanning uses `partialFingerprints` to decide that two results are the same across runs, and requires stable `ruleId` and file paths [V]. `go/analysis` `Diagnostic.Category` [V]. | `signature`, bug category | Parsing JSON only. Negligible cost. | **v0.1** |
| S2 | **Layered stack grouping (Sentry model).** Order: explicit fingerprint, then stack trace, then exception type and value, then message with parameters stripped. Use only in-app frames. Per frame use module, function and normalized context line. Emit two hashes per event (in-app frames only, and all frames) and match on either. Version the algorithm so old cards keep their grouping. | Sentry docs and developer docs [V]. | `signature` | Plain Go. | **v0.1** |
| S3 | **Data-driven frame lists (Socorro model).** Keep "irrelevant", "prefix" and "sentinel" frame lists as data files, changeable without code changes, and reprocess old signatures after a change. | Mozilla Socorro signature generation docs [V]. | `signature` | Plain Go. | **v0.1** |
| S4 | **Go panic and race parsing with `maruel/panicparse`.** Pure Go, parses panics and `-race` output, deduplicates similar goroutines. | README [V]. Apache-2.0, last push 2026-11-09 [V]. | `signature` for Go | It is a Go library. | **v0.1**, with a text fallback |
| S5 | **Pass/fail log differencing.** Remove from the failing log every line that also occurs in a passing log of the same command, then rank what is left by a TF-IDF variant. | Amar and Rigby, ICSE 2019: finds 89% of faults while flagging under 1% of failed log lines, deployed at Ericsson [V]. | `signature`, `verify` | Set difference over masked lines, IDF from the local store. | **v0.1** |
| S6 | **Source-derived message templates.** Recover the exact template of an error message from the source that produces it (`fmt.Errorf`, `errors.New`, `panic`, logging calls) instead of guessing it from output. | Xu et al., SOSP 2009: parse console logs "by combining source code analysis with information retrieval" [V]. Logram notes that templates live in the source but are "usually inaccessible" to log parsers [V]. In a codebase-local tool they are accessible [D]. | `signature`, affected symbol, raise site for `rootCause` | Go code: `go/parser` from the standard library. Other languages need a parser (section 3.1). | **v0.1** for Go, **v0.2** elsewhere |
| S7 | **Drain fixed-depth tree for unstructured lines.** Online template mining with masking, a similarity threshold (default 0.4) and depth (default 4). | Drain paper, ICWS 2017 [V]. Drain3 README [V]. Loki ships a Go implementation in `pkg/pattern/drain` [V], but Loki is AGPL-3.0 [V] so its code cannot be copied. | secondary bucket key | A few hundred lines of Go, bounded memory with an LRU cap. | **v0.2**, never as the primary identifier (see note) |
| S8 | **Frame-sequence similarity as a second tier.** Position-weighted edit distance over normalized frames with IDF frame weights. | ReBucket, ICSE 2012 [V, abstract]. TraceSim combines TF-IDF, Levenshtein distance and machine learning [V]. Stack-similarity aggregation at JetBrains improves Recall@1 by 15 points on NetBeans [V]. | near-duplicate `signature` match | Deterministic if weights are fixed. The published accuracy uses learned weights, so our accuracy is unknown [D]. | **v0.2** |
| S9 | CrashGraphs (graph view of many crashes per bucket). | Kim et al., DSN 2011. Page not fetched [K]. | — | Needs many crashes per bucket, which a local store will not have [D]. | **Reject** |

**Note on S2.** Sentry's own documentation lists where hash grouping breaks: a refactor of the context line splits a group, a new decorator frame changes the stack, and each distinct caller path to the same failing function creates a separate group [V]. Sentry now adds a transformer embedding step on top of hashing to merge such splits [V]. Track cannot do that, which is the reason S8 exists as a deterministic second tier.

**Note on S7.** Drain templates change as more lines arrive. `logpai/Drain3#48` (closed bug): a message seen during training no longer matched after its cluster template changed [V]. A Loki contributor states the same about their Go port: "a pattern's text can still change as the detector refines it" (`grafana/loki#26553`, open) [V]. The Loghub-2.0 evaluation adds that parsing rare events accurately "remains a challenge" [V], and failures are rare events. Drain3 itself has had no release since 2022-07 and was forked for that reason in 2026 (`Drain3#120`) [V]. For v0.1, use only Drain's first step, regular-expression masking of numbers, addresses, paths, UUIDs and timestamps.

### 2.2 Fix patterns and root-cause proxies

| # | Method | Primary source | Card field | Go feasibility | Verdict |
| --- | --- | --- | --- | --- | --- |
| F1 | **Fix-template classifier.** Match the before/after edit against a fixed catalog of known fix shapes (changed operator, changed literal, wrong function name, swapped arguments, added null or bounds check, and so on) and store the matched template name. | ManySStuBs4J, MSR 2020: 16 templates match about 33% of single-statement bug fixes in 1,000 Java projects [V]. TBar, ISSTA 2019: a template catalog fixes 43 Defects4J bugs, 74 with perfect localization [V]. | bug category, `rootCause` proxy, `fixPattern` | Small matcher over AST node pairs. `go/ast` for Go. | **v0.1** for Go |
| F2 | **Tool-provided fixes.** When the diagnostic that failed carries its own fix, store that fix as the pattern with the highest trust. | `go/analysis`: `Diagnostic.SuggestedFixes` with `TextEdit`s [V]. rustc JSON: `suggested_replacement` with `suggestion_applicability` [V]. | `fixPattern` | Parsing only. | **v0.1** |
| F3 | **Pairwise anti-unification.** When a second fix arrives with the same signature or template, generalize the two edits into one pattern with holes. | Getafix (Meta): AST differencing, hierarchical clustering, anti-unification, context-aware ranking [V]. | `fixPattern` | About 1 to 2 thousand lines once parse trees exist [D]. | **v0.2**, only when a card has two or more fixes |
| F4 | Full Getafix-style hierarchical clustering. | Getafix evaluated on 1,268 fixes for six bug classes and mined 2,288 null-pointer edits at Meta; top-1 exact match ranges from 12% to 91% by class [V]. | `fixPattern` | One repository will not have that many fixes per class [D]. | **Reject** |
| F5 | Cross-repository pattern mining (Revisar). | 89 patterns found across nine projects [V]. | `fixPattern` | Needs many repositories. A local store has one. | **Reject** locally |
| F6 | FixMiner (iterative clustering of GumTree edit scripts), Refazer (programming-by-example synthesis), SPINFER (Coccinelle patch inference). | Abstracts [V]. Java, C# and C tools on JVM, .NET and OCaml. | `fixPattern` | Cannot be embedded. | **Reject** |
| F7 | **Refactoring and formatting filters.** Drop whitespace-only and comment-only hunks, and treat moves and renames as non-fixes, before any fix mining. | `git blame -w`, `-M`, `-C` and `--ignore-revs-file` [V]. RefactoringMiner 3.2.0 does this at AST level for six languages but runs on the JVM [V]. | noise control for `fixPattern`, `blastRadius` | Git flags and token comparison only. | **v0.1** (cheap filters); RefactoringMiner **Reject** |
| F8 | **Neutral pattern format with optional export.** Store before/after templates with holes and anchors in Track's own format. Optionally print an `ast-grep` rule for users who have that tool. | `ast-grep` is Rust and cannot be linked into the binary [K]. `uber-go/gopatch` is a Go library for Go-only patches, last release 2024-04 [V]. | `fixPattern` | Own format is trivial. | **v0.1** own format, **v0.2** export |

**Honest coverage of F1.** The 33% figure is for single-statement fixes in Java. Transfer to Go, TypeScript, Python or Rust was not measured by anyone in the sources read here. The eval harness (section 4.4) must report the matched share per language.

### 2.3 Fault localization and validation

| # | Method | Primary source | Card field | Go feasibility | Verdict |
| --- | --- | --- | --- | --- | --- |
| L1 | **Recorded fail/pass pair, with optional replay.** A card needs the failing run and the passing run of the same command. Replay re-runs the command on the pre-fix tree (must fail) and the post-fix tree (must pass). | BugSwarm, ICSE 2019: 3,091 reproducible fail/pass pairs mined from CI [V]. | `verify`, `workedCount` | Recording is free. Replay costs two test runs in a throwaway worktree. | **v0.1** record, **v0.2** replay |
| L2 | **Hunk-level delta debugging.** Find the smallest subset of hunks that turns the failing command green. | Delta debugging (Zeller and Hildebrandt 2002) [K]. The principle of bisecting over change sets is described by Russ Cox in "Hash-Based Bisect Debugging" [V]. | minimal `fixPattern`, `blastRadius` | Many test runs. Needs a time budget. | **v0.2**, budgeted |
| L3 | **`git bisect run` with the recorded repro command** to find the inducing commit by execution. | Bisect history in the Russ Cox article [V]. | `provenance`, `rootCause` proxy | Shells out to git. Expensive. | **v0.2**, opt-in |
| L4 | Spectrum-based fault localization (Ochiai, Tarantula, DStar). | Pearson et al., ICSE 2017: of ten published claims, "every previous result was refuted or was statistically and practically insignificant" on 323 real faults; artificial faults "are not useful for predicting which fault localization techniques perform best on real faults" [V]. Needs a per-test coverage matrix [K]. | `rootCause` | Per-test coverage is slow and language-specific. | **Reject** |
| L5 | Daikon-style invariant mining. | Not fetched [K]. | `rootCause` | Needs instrumentation per language. | **Reject** |
| L6 | Program slicing and dependence graphs. | `ast-grep/ast-grep#334` asks for control-flow and data-dependency operators; open since 2023, labelled `wontfix` [V]. Flexeme needs a program dependence graph per language [V]. | `rootCause`, `blastRadius` | Language-specific analysis. | **Reject** |
| L7 | **Flaky-run guard.** Do not create a card from a fail-then-pass pair with no edit between the two runs. | Source page failed to load [K]. The rule itself is [D]. | noise control | Free. | **v0.1** |

### 2.4 Git mining beyond naive SZZ

| # | Method | Primary source | Card field | Go feasibility | Verdict |
| --- | --- | --- | --- | --- | --- |
| G1 | **Explicit inducing-commit references.** Parse fix-commit messages for a named inducing commit ("introduced in", "regression from", a `Fixes: <sha>` trailer). | Rosa et al., ICSE 2021 built their SZZ oracle from exactly such commits [V]. Trailer formats are [K]. | `provenance.inducingCommit` | Regular expressions. | **v0.1** |
| G2 | Blame-based SZZ as a hint with a confidence flag. | Herbold et al.: "only half of the bug fixing commits determined by SZZ are actually bug fixing"; for each correctly labeled defective file, one is labeled wrongly and two are missed [V]. V-SZZ: SZZ assumes the last change to a line induced the bug, which is often false [V]. | `provenance` hint only | Git blame with F7 filters. | **v0.2**, never shown as fact |
| G3 | **Production-code restriction for fix hunks.** Mine `fixPattern` from production files only. Test-file changes go to `verify`. | Herbold et al. on tangling: 17% to 32% of all changes in bug-fixing commits fix the bug; within production code files the share is 66% to 87% [V]. | `fixPattern`, `verify` | Path classification. | **v0.1** |
| G4 | **`git patch-id --stable`** as the identity of a fix. | Git docs: a patch ID is "reasonably stable" and "reasonably unique", ignores line numbers, and survives rebase and cherry-pick [V]. | deduplication, `workedCount` | Run `git patch-id` or hash the normalized diff. | **v0.1** |
| G5 | **Co-change with support and confidence thresholds.** Minimum revisions, minimum coupling, maximum changeset size, optional same-day grouping. | `code-maat` defaults: 5 revisions, 30% coupling, changesets over 30 modules ignored [V]. TARMAQ generalizes this [K]. | `blastRadius` | Counting. | **v0.1** file level, **v0.2** symbol level |
| G6 | Method-level history tracking. | CodeShovel, ICSE 2021: complete and accurate histories for about 90% of methods; Java [V]. `git blame -L` [V]. | freshness, symbol-level `blastRadius` | Needs symbol spans (section 3.1). | **v0.2** |
| G7 | BugCache, FixCache and hotspot scores as card content. | Lewis et al., ICSE 2013: "We deployed a bug prediction algorithm across Google, and found no identifiable change in developer behavior" [V]. | — | Cheap, but not useful to the reader. | **Reject** (a ranking tie-break at most) |
| G8 | **Lifecycle precedent from `git rerere`.** Record a problem shape with its resolution, replay on recurrence, prune by age. | Git docs: unresolved records pruned after 15 days, resolved after 60 [V]. | freshness, retention | — | Design precedent, **v0.1** |

### 2.5 Retrieval without neural models

| # | Method | Primary source | Verdict |
| --- | --- | --- | --- |
| R1 | **Field-weighted BM25.** Separate fields for signature, symbols, files and free text with different weights. | BLUiR, ASE 2013: structured retrieval over code constructs matches or beats the then state of the art on about 3,400 bugs [V]. Duplicate-bug-report study, TOSEM 2023: "a simpler technique outperforms recently proposed sophisticated techniques on most projects" [V]. FTS5 `bm25()` accepts one weight per column (our measurement used it) [M]. | **v0.1** |
| R2 | **Code-aware token expansion at index time.** Split camelCase, snake_case, dotted names and paths, and index the parts next to the original token. | FTS5 `unicode61` only offers `tokenchars` and `separators` [V], so splitting has to happen in Go before insert [D]. | **v0.1** |
| R3 | **Trigram tier** for substring and inflection misses on signature and symbol fields. | FTS5 trigram tokenizer: substring matching and indexed `LIKE`/`GLOB`; substrings under three characters match nothing [V]. Zoekt design: positional trigrams cost about 1.2 times the corpus size on disk [V]. | **v0.1**, short fields only |
| R4 | **Document-frequency pruning of query tokens** before BM25. | In-house measurement, section 3.3 [M]. FTS5 `fts5vocab` exposes per-term document counts [V]. | **v0.1**, required for the latency target |
| R5 | **Reciprocal Rank Fusion** of the tiers, score `1/(60 + rank)` summed over lists. | Cormack et al., SIGIR 2009: outperforms Condorcet fusion and individual rank-learning methods; `k = 60` [V]. | **v0.1** |
| R6 | **Wilson lower bound** on `workedCount/(workedCount + failedCount)` as the trust multiplier. | Evan Miller, "How Not To Sort By Average Rating" [V]. Answers `CoMemor#13`. | **v0.1** |
| R7 | **One-hop graph expansion** of the query with files and symbols coupled to the failing location. | Aider builds its repository map with a graph ranking algorithm over file dependencies [V]. Zoekt's design names "PageRank on symbol references" as a ranking signal it lacks [V]. | **v0.1** one hop over co-change, **v0.2** full random walk |
| R8 | **Winnowing fingerprints** for near-duplicate cards. | Schleimer, Wilkerson and Aiken, SIGMOD 2003: guaranteed detection of shared substrings above a length threshold, within 33% of the lower bound [V]. SimHash and MinHash are [K]. | **v0.2** |
| R9 | Query expansion from a co-occurrence thesaurus built from the repository. | No source fetched [K]. | **Reject** until the eval harness shows a gain; risk of drift |

### 2.6 Where the baseline nine fall short

- **Baseline 1 (regex and SHA-256 fingerprints).** One hash per event is too brittle. Sentry emits two hashes and matches on either, and versions its algorithm [V]. Adopt S1 to S3.
- **Baseline 3 and 4 (fix-commit mining, naive SZZ, file co-change).** Half of SZZ-identified fix commits are not fixes [V], and most lines in a real fix commit are not the fix [V]. Adopt G1, G3 and G5; demote blame-based SZZ to a hint.
- **Baseline 5 (CI and test log mining).** Without pass/fail differencing the signature is dominated by lines that also occur in passing runs. Adopt S5.
- **Baseline 6 (diagnostic-to-diff pairing).** It ignores the fix the tool itself proposes. Adopt F2.
- **Baseline 7 (tree-sitter AST diff).** Three problems. First, the Go bindings need cgo (section 3.1). Second, the best AST differs still emit unstable or redundant edit scripts: `GumTreeDiff/gumtree#155` (edit script size differed between runs, fixed) and `#299` (inserts and deletes reported on unmodified code) [V]. Third, tree-sitter grammars misparse real code: the RefactoringMiner author reports that after a year of workarounds they "replaced the generators with our own" built on compiler-grade parsers (`gumtree#485`, open, 2026-10) [V]. Treat AST diff as an optional enrichment with a hard node and time budget and a line-diff fallback. difftastic's tracker shows the same cliff: slow diffs on small JSON and OCaml files (`#629`, `#1109`) and a graph size limit that needs lowering (`#477`) [V].
- **Template-based fix text.** semgrep's autofix shows the limits of text templates: metavariables are not resolved inside `fix-regex` (`semgrep#3269`, open), multi-line fixes lose indentation (`#3070`), fixes do not add imports (`#4294`, open) and do not resolve names (`#5756`, open) [V]. A `fixPattern` must be presented as guidance anchored to files and symbols, not as a patch to apply blindly.

---

## 3. Pillar 2: what the issue trackers and our measurement show

### 3.1 Parsing source without cgo

| Option | Facts | Assessment |
| --- | --- | --- |
| `smacker/go-tree-sitter` | cgo binding. Last push 2024-08-27. 41 open issues, including a build failure with `undefined: Node`, the symptom of a build without cgo (`#167`, open) [V]. | Violates `CGO_ENABLED=0`. Reject. |
| `tree-sitter/go-tree-sitter` | Official cgo binding. Last push 2025-11-16. Reported 40 to 50% slower than smacker because of cgo callbacks (`#32`) [V]. | Violates `CGO_ENABLED=0`. Reject. |
| `odvcencio/gotreesitter` | Pure Go runtime, MIT, 601 stars, v0.59.0 (2026-12-01) with a v1.0.0 release candidate, 206 grammars, claims tree parity with the C runtime for all of them [V]. Closed 2026 issues include: field lookup "broken for most fields; Python and TSX parsing produce incorrect ASTs" (`#3`), queries "broken compared to C tree-sitter" (`#44`), a stack overflow "on ordinary Go files" (`#490`), a C enum losing its third enumerator (`#667`) [V]. Two issues ask for finer grammar selection to control binary size (`#88`, `#1110`) [V]. | Promising and fast-moving, single author, young. Binary size and RAM with a grammar subset were **not measured** here. Candidate for v0.2 behind a budget and a fallback. |
| Go standard library `go/parser`, `go/ast` | Part of Go. | Use for Go repositories in v0.1. |

**Sibling repositories.** `grep` over `go.mod` of `webtile-scrape`, `webtile-focus` and `webtile-search` for `sqlite`, `bbolt`, `bleve`, `bluge`, `pebble`, `badger`, `tree-sitter` and `wazero` matched nothing; only the `go 1.27` line matched [V]. This says nothing about how `webtile-focus` obtains diagnostics, which was not inspected.

### 3.2 Storage and search engines

Repository facts are from the GitHub API on 2026-12-10 [V].

**`modernc.org/sqlite`** (v1.64.0, SQLite 3.54.1, BSD-3-Clause; tracker on GitLab `cznic/sqlite`).

- Platforms: Linux, macOS, Windows amd64 and arm64, FreeBSD and others. `windows/386` is deprecated and will be dropped after 2027-01-12 [V].
- The documentation says to pin `modernc.org/libc` to the exact version in the module's own `go.mod` ("Fragile modernc.org/libc dependency") [V]. Go's version selection can raise that version if another dependency asks for a newer one, so this needs a CI check [D].
- Vendor-measured CPU cost against C SQLite, September 2026: 1.3 to 2.0 times slower on CPU-bound queries. The docs warn that each connection carries its own page cache and thread state and tell users to bound the pool [V].
- Issues read (bodies only, see section 1):
  - `#244` (closed 2026-02): FTS5 queries went from about 90 ms to minutes after upgrading from v1.43.0 to v1.44.x [V]. A version upgrade can regress FTS5 by orders of magnitude, so releases need a latency gate.
  - `#204` (closed 2026-06, 16 notes): the allocator kept up to about 1,000 one-megabyte mappings alive under heavy writes on many connections [V].
  - `#232` (open): frequent `SQLITE_BUSY` after migrating from the cgo driver with a pool of 100 connections [V]. `#262` and `#263` (closed 2026-10): the busy wait ignored context cancellation [V].
  - `#255` (closed 2026-09): any `os.Close` on another descriptor of the database file drops the process's POSIX locks. The driver now offers Open File Description locking on Linux only [V]. The daemon must never open the database file through any other path.
  - `#221` (closed 2026-09): on Windows, v1.38.0 and later crashed at WAL startup with `STATUS_IN_PAGE_ERROR` because the transpiled build omits structured exception handling around memory-mapped `-shm` reads; seen on a volume with filter drivers [V].
  - `#230` and `#102`: a permissions error and a missing parent directory were both reported as "out of memory (14)" [V]. Code 14 is `SQLITE_CANTOPEN`. This may be what `engram#1937` ("Windows SQLite error 14") hit, but that link is a hypothesis [D].
  - `#191` (2024) broken databases on 32-bit ARM after an upgrade; `#199` (2024) I/O errors on arm64 with 64 KB pages [V].

**`ncruces/go-sqlite3`** (v0.39.0, SQLite 3.55.0, MIT, 1,158 stars).

- It no longer uses the wazero runtime. The Wasm build of SQLite is translated to Go by `wasm2go`; "Go and `x/sys` are the only required dependencies" [V].
- **FTS5 is not in the default build.** Our first run failed with `sqlite3: SQL logic error: no such module: fts5` [M]. It works after `sqlite3.AutoExtension(fts5.Register)` from `ext/fts5`, which adds about 1.4 MB to the binary [M]. The `embed` package is deprecated and prints a warning [V].
- The README states: "Because each database connection executes within a Wasm sandboxed environment, memory usage will be higher than alternatives" [V]. Each connection reserves 256 MiB of address space (`#436`, `#444`) [V].
- Windows amd64 and arm64 are tested in CI with file locks and shared-memory WAL [V].
- Issues read:
  - `#404` (closed 2026-08, 23 comments): "Windows: concurrent WAL writes across pooled connections corrupt the database", reproducible with one `*sql.DB` and more than one connection; clean on Linux and with C SQLite [V].
  - `#330` (closed 2025-11): disk I/O errors in large WAL transactions on Windows [V].
  - `#401` (closed 2026-06): out-of-memory panic regression between two patch releases [V].
  - `#436` (closed 2026-10): a failed open leaked the 256 MiB reservation [V].
  - `#455` (closed 2026-11): with `nolock=1`, a crash mid-write left every later query failing with "disk I/O error" [V].
- Every maintainer reply in the issues read came from one person [V]. Single-maintainer risk is an inference [D].

**`blevesearch/bleve`** (v2.6.3 released 2026-11-17, v2.6.4 resolved by `go get`; Apache-2.0, 11,267 stars).

- BM25 exists since v2.5.0 as an index-wide `scoringModel`; the default is still TF-IDF [V]. Our measurement used the default.
- It is an index, not a store. It pulled `go.etcd.io/bbolt` v1.4.0 into the build [M].
- Issues: "Too Many Files Error when indexing 50K+ Rows" (`#1344`, open): every batch starts as its own segment file [V]. About 4 GB resident memory with 100 MB batches (`#1347`, open) [V]. "scorch in-memory mode" has been open since 2019 with 21 reactions (`#1165`) [V].

**`etcd-io/bbolt`** (v1.5.1, MIT). "Bolt uses an exclusive write lock on the database file so it cannot be shared by multiple processes" and memory-maps the file [V]. Open corruption reports: reopening after a failed `fdatasync` "leads to unrecoverable corruption" (`#1335`, 2026-11); "failed to get all reachable pages" after a restart (`#778`, labelled `area/corruption`) [V]. `MADV_RANDOM` causes heavy page faulting on Linux 6.4 and later (`#939`, open) [V]. It has no query or text search, so Track would have to build and maintain its own inverted index on top.

**`dgraph-io/badger`** (v4.9.6, Apache-2.0). Memory leak report with out-of-memory kills (`#1841`); `SIGBUS` crash after a full disk, repeating on restart (`#1801`); panic when opening a corrupted database on Windows (`#1797`); an open call taking over two minutes with 270 table files (`#1161`) [V]. A configuration quoted in `#1841` uses 64 MB memtables [V], above the whole RAM budget.

**`cockroachdb/pebble`** (v2.1.7, BSD-3-Clause). Built for CockroachDB with RocksDB file formats [V]. Its Windows issues are mostly CI flakes [V]. Not measured. No text search.

**`blugelabs/bluge`.** Last push 2026-01-25, no release visible through the API, top issues date from 2020 and 2021 [V]. Reject on maintenance.

**`sourcegraph/zoekt`.** Trigram code search. In March 2026 GitLab engineers asked for co-maintainership because pull requests went unanswered for months; the maintainer agreed the repository had been neglected (`#1013`) [V]. Reject as a dependency; keep the ideas (R3).

### 3.3 In-house measurement

**Purpose.** Compare the three pure-Go candidates that can do ranked text search, on the numbers the brief sets targets for.

**Setup.** Go 1.27.4, linux/amd64, Intel Core i5-13500 (20 threads), 32 GB RAM, btrfs on NVMe, kernel 7.3.6. `CGO_ENABLED=0`, `-trimpath -ldflags='-s -w'`. Versions: `modernc.org/sqlite` v1.64.0 with `modernc.org/libc` v1.80.1; `github.com/ncruces/go-sqlite3` v0.39.0 with `ext/fts5`; `github.com/blevesearch/bleve/v2` v2.6.4 with default mapping and default TF-IDF scoring.

**Workload.** 10,000 synthetic cards from a fixed seed. Each card has a signature line, 3 to 6 symbols, 2 to 4 file paths and 120 text tokens drawn with a Zipf distribution (s = 1.1) from 5,000 camelCase identifiers. SQLite schema: one `cards` table with a unique fingerprint and a JSON body, one FTS5 table with four columns, `unicode61` tokenizer, WAL, `synchronous=NORMAL`, `busy_timeout=5000`, queries ranked by `bm25(cards_fts, 8.0, 4.0, 2.0, 1.0)` with `LIMIT 5`. Inserts in transactions of 500. Latency over 2,000 queries (1,000 for the variants) after 200 warm-up queries. Three runs per engine; each cell gives the lowest and highest value of that statistic across the three runs. Resident memory is `VmRSS` from `/proc/self/status` after two forced garbage collections.

| Measure | modernc | ncruces + fts5 | bleve |
| --- | --- | --- | --- |
| Binary size (same program with no engine: 2.98 MB) | 7.54 MB | 9.88 MB (8.50 MB without fts5) | 14.94 MB |
| Idle RSS after open and one query (no engine: 7.1 MiB) | 12.6 to 16.6 MiB | 13.0 to 15.6 MiB | 25.4 to 28.7 MiB |
| RSS after the full workload | 42.8 to 48.8 MiB | 35.3 to 39.1 MiB | 68.8 to 70.2 MiB |
| Open plus first query | 11 to 12 ms | 15 to 19 ms | 1.2 to 1.3 ms |
| Exact fingerprint lookup, p50 / p99 | 3 µs / 5 to 6 µs | 2 to 3 µs / 4 to 7 µs | 3 µs / 8 to 9 µs |
| `OR` of 3 common tokens (median document frequency 5,210 of 10,000), p50 / p95 / p99 | 9.9 to 10.1 / 13.8 to 14.3 / 15.7 to 16.9 ms | 13.3 to 13.4 / 19.7 to 20.1 / 22.5 to 23.2 ms | 0.93 to 0.94 / 1.38 to 1.40 / 1.45 to 1.52 ms |
| `OR` of 3 rare tokens (median document frequency 21), p50 / p99 | 0.22 to 0.23 / 0.29 to 0.58 ms | 0.27 to 0.28 / 0.34 to 0.41 ms | 0.021 to 0.022 / 0.045 to 0.077 ms |
| `AND` of 3 common tokens, p50 / p95 | 1.02 to 1.04 / 11.6 to 12.1 ms | 1.54 to 1.55 / 16.8 to 17.1 ms | 0.17 / 1.51 to 1.53 ms |
| `AND` of 3 rare tokens, p50 / p99 | 0.16 to 0.17 / 0.26 to 0.48 ms | 0.20 to 0.21 / 0.29 to 0.51 ms | 0.015 to 0.016 / 0.050 to 0.072 ms |
| Query with tokens that occur nowhere, p50 (hits returned) | 0.048 ms (0) | 0.063 to 0.065 ms (0) | 0.004 ms (0) |
| Insert 10,000 cards | 1.00 to 1.08 s | 1.05 to 1.07 s | 1.77 to 1.88 s |
| 3 s with 4 readers and 1 writer: reads / single-card write transactions / errors | 446 to 487 / 1,517 to 1,679 / 0 | 866 to 882 / 1,490 to 1,612 / 0 | 11,490 to 13,065 / 46 to 62 / 0 |
| Size on disk after load | 89.4 MB | 89.4 MB | 50.1 MB |

**What the numbers say.**

- Both SQLite drivers fit the 15 to 25 MiB idle target at this scale. bleve does not.
- Exact lookups are three orders of magnitude inside the 10 ms target on every engine.
- A ranked `OR` query over common tokens misses the 10 ms target on both SQLite drivers. Latency tracks the number of matching rows: FTS5 scores every match before it sorts. bleve is ten times faster on the same query, probably because its searcher can skip low-scoring documents; that explanation is not verified [D].
- Rare-token queries are fast everywhere. This is the measured basis for R4.
- bleve's single-document durable writes are about 30 times slower than SQLite's (roughly 55 ms each).
- ncruces served about twice as many concurrent reads as modernc in the mixed test, and modernc was about 25% faster on single-threaded ranked queries. The cause was not investigated.

**Limits of this measurement.**

- Linux only. Nothing here verifies Windows or macOS behavior.
- Synthetic text. The Zipf vocabulary is harsher than real error text in one way (very common tokens) and easier in another (no long tokens, no punctuation).
- 10,000 cards only. Scaling to 100,000 was not measured.
- The 89.4 MB database is large for the content (about 2 KB of text per card stored twice, once in the JSON body and once in FTS5). No `optimize`, external-content table or page-size tuning was tried.
- The first run's peak memory figures (`VmHWM` near 590 MB) come from the test-data generator, not from the engines, and are not reported.
- bleve ran with TF-IDF, not BM25.

---

## 4. Pillar 3: blueprint

### 4.1 Generation pipeline

Stages run in the daemon. Each stage is deterministic and each output field records which stage produced it.

1. **Capture** (baseline 1, 2, 5, 6): command, exit code, raw output, structured diagnostics, working-tree diff identifier, repository identity.
2. **Normalize** (S1, S5, S7 masking): prefer structured output. Otherwise mask volatile tokens and subtract lines also present in the last passing run of the same command.
3. **Signature** (S2, S3, S4, S6): compute `fp_app` (in-app frames) and `fp_all` (all frames) under a versioned algorithm. For Go, parse with panicparse and resolve the message template and raise site with `go/parser`.
4. **Open an episode**: a failing signature opens an episode. Every later run and edit in the same repository is attached to it until the same command passes.
5. **Close the episode on pass** (L1, L7): require at least one edit between the last failing run and the passing run. Otherwise mark the pair as suspected flaky and create no card.
6. **Fix extraction** (F7, G3, G4): take the diff from the first failing state to the passing state. Drop whitespace, comment and rename-only hunks. Split production hunks from test hunks. Compute the stable patch ID. An existing card with the same patch ID gets its `workedCount` raised instead of a duplicate.
7. **Classification** (F1, F2): store the tool-provided fix if one existed. Otherwise match the fix-template catalog.
8. **Dead ends**: hunks that were applied and later undone inside the episode, with the failing signature seen while they were applied. Commits reverted in the same branch (baseline 3).
9. **Blast radius** (G5): files changed together with the fix files above the support and confidence thresholds, plus the test files changed in the fix.
10. **Provenance** (G1, G4): fix commit when committed, patch ID, explicit inducing-commit reference if present, anchors (file, symbol, hash of the normalized anchor lines).
11. **Later, in the background** (v0.2): replay, hunk minimization, bisect, pairwise anti-unification, near-duplicate detection.

### 4.2 Retrieval and ranking

Input: a failure context (raw output or structured diagnostics, current file and symbol if known). The tiers run in order and stop early.

1. **Exact tier.** Look up `fp_app`, then `fp_all`. Measured cost about 3 µs. A hit returns immediately.
2. **Structured tier.** Match on diagnostic code or rule ID plus file or symbol overlap. Indexed equality lookups.
3. **Lexical tier.** Tokenize the query with the same expansion used at index time (R2). Read document frequencies from `fts5vocab`. Drop tokens whose document frequency exceeds a set share of the corpus unless fewer than two tokens remain (R4). Run the surviving tokens as `AND`; if that returns fewer than three rows, run them as `OR`. Rank with column-weighted `bm25()` (R1).
4. **Trigram tier**, only when tier 3 returns nothing: substring match on signature and symbols (R3).
5. **Expansion** (R7): add files coupled to the current file as a low-weight filter boost, one hop.
6. **Fusion and trust** (R5, R6): fuse tier lists with Reciprocal Rank Fusion, multiply by the Wilson lower bound and a freshness factor (`fresh` 1.0, `drifted` lower, `stale` excluded by default).
7. **Cutoff.** Return a card only if it came from tier 1 or 2, or if the matched tokens carry at least a set share of the query's total inverse-document-frequency mass and at least one match is in the signature, symbols or files column. Otherwise return nothing. This is the answer to `hindsight#5721` and keeps the hook silent unless it has a real hit [D].

The two thresholds in steps 3 and 7 must be set from the eval harness, not guessed.

**What this does not solve.** A query that describes the same failure in entirely different words (`engram#233`) still misses unless it shares a symbol, file, diagnostic code or substring with the card. Tiers 2, 4 and 5 reduce that gap; they do not close it. The harness must report the miss rate on paraphrased queries.

### 4.3 Storage engine and schema

**Engine.** `modernc.org/sqlite`, one database file per repository identity under `<userDataDir>/webtile/track/`.

**Rules that follow from the issues in section 3.2.**

- Only the daemon opens the file. No other process and no other code path in the daemon touches it (`cznic/sqlite#255`).
- One write connection with `_txlock=immediate`, and a read pool of at most four connections (`#232`, `#204`, vendor guidance).
- `journal_mode=WAL`, `synchronous=NORMAL`, `busy_timeout` set. The SQLite documentation states that with `NORMAL` a power loss can lose the most recent transactions [V]; that is acceptable for this data [D].
- Local disks only. WAL "does not work over a network filesystem" [V]. Detect and refuse, or fall back to a rollback journal with exclusive locking.
- Cards are the truth. The FTS5 tables are derived and can be rebuilt. On open, and after any error, run `PRAGMA quick_check` and the FTS5 `integrity-check` command, and rebuild the index from the cards table on failure.
- Create the parent directory before opening and map error code 14 to a clear message (`#102`, `#230`).
- Pin `modernc.org/libc` to the version the driver's `go.mod` names and fail CI when it drifts.
- Gate releases on the latency and crash tests in section 4.4 on Linux, macOS and Windows (`#244`, `#221`, `ncruces#404`).
- Keep the storage layer behind a small interface so `ncruces/go-sqlite3` can replace the driver. Both speak `database/sql` and the same SQL; only driver registration and FTS5 registration differ [M].

**Schema sketch.**

```sql
CREATE TABLE cards (
  id           INTEGER PRIMARY KEY,
  algo_version INTEGER NOT NULL,           -- signature algorithm version
  fp_app       TEXT NOT NULL,              -- in-app frame fingerprint
  fp_all       TEXT NOT NULL,              -- all-frame fingerprint
  diag_code    TEXT,                       -- compiler / analyzer / SARIF rule id
  category     TEXT,                       -- fix-template name or tool category
  patch_id     TEXT,                       -- git patch-id --stable of the fix
  fix_commit   TEXT,
  inducing     TEXT,                       -- explicit reference only in v0.1
  worked       INTEGER NOT NULL DEFAULT 0,
  failed       INTEGER NOT NULL DEFAULT 0,
  freshness    TEXT NOT NULL DEFAULT 'fresh',
  created_at   INTEGER NOT NULL,
  updated_at   INTEGER NOT NULL,
  body         TEXT NOT NULL               -- the compact card as JSON
);
CREATE INDEX cards_fp_app ON cards(fp_app);
CREATE INDEX cards_fp_all ON cards(fp_all);
CREATE INDEX cards_diag   ON cards(diag_code);
CREATE UNIQUE INDEX cards_patch ON cards(patch_id) WHERE patch_id IS NOT NULL;

CREATE TABLE anchors (                     -- drives freshness and blast radius
  card_id INTEGER NOT NULL REFERENCES cards(id) ON DELETE CASCADE,
  role    TEXT NOT NULL,                   -- raise | fix | coupled | test
  path    TEXT NOT NULL,
  symbol  TEXT,
  line_hash TEXT                           -- hash of normalized anchor lines
);
CREATE INDEX anchors_path ON anchors(path);

CREATE TABLE outcomes (                    -- append-only evidence for worked/failed
  card_id INTEGER NOT NULL REFERENCES cards(id) ON DELETE CASCADE,
  at      INTEGER NOT NULL,
  result  TEXT NOT NULL,                   -- worked | failed
  run_ref TEXT
);

CREATE VIRTUAL TABLE cards_fts USING fts5(
  signature, symbols, files, text,
  content='', contentless_delete=1,        -- text lives in cards.body only
  tokenize='unicode61'
);
CREATE VIRTUAL TABLE cards_tri USING fts5(
  signature, symbols,
  content='', contentless_delete=1,
  tokenize='trigram'
);
```

The contentless tables are meant to remove the duplicate copy of the text that inflated the measured database. FTS5 documents contentless and contentless-delete tables [V]; this exact schema was **not run** in this research and its size and speed are not verified.

### 4.4 Evaluation harness

The harness reports measured numbers with workload and method. It sets no pass marks of its own.

1. **Signature stability, by metamorphic test.** Take recorded failures and rewrite what must not matter: checkout directory, line numbers shifted by inserted blank lines, timestamps, addresses, goroutine and process IDs, a second worktree. Report the share whose fingerprints stay equal. Take pairs of different failures and report the share that collide.
2. **Repeat-failure retrieval on real history.** Build ground truth from each repository without any model: fixes that appear more than once under one patch ID (backports, cherry-picks, relands after revert) and tests that failed, were fixed, and failed again with the same normalized signature. Hide the later occurrence, query with its raw failing output, and report Recall@1, Recall@3 and mean reciprocal rank.
3. **Silence.** Query with failures that have no earlier card. Report how often anything is returned. This is the number that protects the hook.
4. **Paraphrase set.** A small human-written set of reworded queries per repository. Report the miss rate as it is.
5. **Field coverage.** Per language, the share of cards with a matched fix template, a tool-provided fix, a non-empty `deadEnds`, an explicit inducing commit. These shares are the honest measure of how much of the schema is filled without inference.
6. **Fix validity** (when replay exists): share of cards whose repro fails before the fix and passes after it.
7. **Performance.** The measurement of section 3.3 at 1,000, 10,000 and 100,000 cards on Linux, macOS and Windows, with real captured text once available.
8. **Crash safety.** Kill the daemon with `SIGKILL` (and the Windows equivalent) in a write loop, many times; reopen; run the integrity checks; count failures. Add the `ncruces#404` reproducer shape: many goroutines writing through a pool with periodic `wal_checkpoint(TRUNCATE)`.

**What would make a benchmark claim false, and how to avoid it.** Do not report retrieval quality on synthetic cards. Do not tune thresholds on the same repositories used for reporting. Do not count a hit when the returned card is the one generated from the query episode itself.

### 4.5 What still cannot be generated without inference

| Field | What deterministic methods give | What they cannot give |
| --- | --- | --- |
| `signature` | Strong. Fingerprints, diagnostic codes, templates, affected files and symbols. | Merging two failures that share a cause but no frames, code or text. |
| `rootCause` | Proxies only: fix-template name, raise site and fix site and how they relate, diagnostic code, explicit inducing commit, verbatim sentences from the commit message or the user. | An explanation of why the failure happens. A template name such as "changed comparison operator" describes the edit, not the reasoning. |
| `deadEnds` | Edits applied and undone inside the episode, reverted commits, verbatim user corrections. | Why an attempt failed, and hypotheses that were considered but never tried as an edit. |
| `fixPattern` | The minimized concrete edit with anchors; a tool-provided fix; a template name; a generalized pattern only after two or more matching fixes. | A general recipe from a single example. |
| `verify` | Exact commands, recorded verbatim. | A repro command when the failure was never reproduced by a command in the session. |
| `blastRadius` | Co-change above thresholds, test files of the fix, necessary hunks after minimization. | Invariants. Coupling that never showed up in history. |
| `provenance` | Commits, patch ID, counts with a Wilson bound, git-anchored freshness. | Whether a drifted card is still semantically valid. |

---

## 5. Not verified, and open questions

- Windows and macOS behavior of either SQLite driver. All measurement here is Linux.
- Whether `modernc.org/sqlite` lets a Go program register a custom FTS5 tokenizer. `ncruces` does (`ext/fts5` `RegisterCustom`) [V]. The blueprint avoids the question by expanding tokens before insert.
- The contentless FTS5 schema in section 4.3 was not run.
- Binary size and memory of `gotreesitter` with a small grammar set.
- Resolution details of the `modernc` issues (comments unreadable) and the exact fix for `ncruces#404`.
- How `webtile-focus` produces diagnostics and whether it already has symbol spans Track could reuse.
- Accuracy of fixed-weight stack similarity (S8) and of the fix-template classifier outside Java (F1).
- Statements marked [K]: delta debugging (original paper), Daikon, SimHash and MinHash, TARMAQ details, CrashGraphs, commit trailer conventions, the flaky-test article, `ast-grep` linking.
- One search-result file contains two short notes added by the executing subagent about truncated tool output. No conclusion in this file depends on those entries.

**Decision the owner may want to make.** The measurement program (about 450 lines of Go plus run scripts) sits in session scratch and will be lost. It can be copied into `research/` or into the future Track repository as the first perf gate if that is wanted.

---

## 6. Sources

**Papers and articles fetched in this run**

- Getafix: https://arxiv.org/abs/1902.06111 · https://engineering.fb.com/2018/11/06/developer-tools/getafix-how-facebook-tools-learn-to-fix-bugs-automatically/
- Revisar: https://arxiv.org/abs/1803.03806 · FixMiner: https://arxiv.org/abs/1810.01791 · TBar: https://arxiv.org/abs/1903.08409 · Refazer: https://arxiv.org/abs/1608.09000
- ManySStuBs4J: https://arxiv.org/abs/1905.13334 · BugSwarm: https://arxiv.org/abs/1903.06725
- SPINFER: https://www.usenix.org/conference/atc20/presentation/serrano
- Drain: https://jiemingzhu.github.io/pub/pjhe_icws2017.pdf · Log parsing benchmarks: https://arxiv.org/abs/1811.03509 · Loghub-2.0: https://arxiv.org/abs/2308.10828 · Logram: https://arxiv.org/abs/2001.03038
- Xu et al., SOSP 2009: https://www.sigops.org/s/conferences/sosp/2009/papers/xu-sosp09.pdf
- Amar and Rigby, ICSE 2019: https://users.encs.concordia.ca/~pcr/paper/Amar2019ICSE-draft.pdf
- ReBucket: https://www.microsoft.com/en-us/research/publication/rebucket-a-method-for-clustering-duplicate-crash-reports-based-on-call-stack-similarity/ · TraceSim: https://arxiv.org/abs/2009.12590 · Stack similarity aggregation: https://arxiv.org/abs/2205.00212
- SZZ Unleashed: https://arxiv.org/abs/1903.01742 · SZZ developer-informed oracle: https://arxiv.org/abs/2102.03300 · Problems with SZZ: https://arxiv.org/abs/1911.08938 · V-SZZ: https://baolingfeng.github.io/papers/ICSE2022VSZZ.pdf
- Tangling in bug-fixing commits: https://arxiv.org/abs/2011.06244 · Flexeme: https://partachi.com/papers/untangle.pdf
- CodeShovel: https://2021.icse-conferences.org/details/icse-2021-papers/24/CodeShovel-Constructing-Method-Level-Source-Code-Histories
- Bug prediction at Google (Lewis et al.): https://research.google/pubs/pub41145/
- Fault localization on real faults (Pearson et al.): https://homes.cs.washington.edu/~mernst/pubs/fault-localization-icse2017-abstract.html
- Duplicate bug report detection: https://arxiv.org/abs/2212.00548 · BLUiR: https://mattlease.com/papers/saha-ase13.pdf
- Reciprocal Rank Fusion: https://plg.uwaterloo.ca/~gvcormac/cormacksigir09-rrf.pdf · Winnowing: https://theory.stanford.edu/~aiken/publications/papers/sigmod03.pdf
- Wilson score ranking: https://www.evanmiller.org/how-not-to-sort-by-average-rating.html
- Hash-based bisect: https://research.swtch.com/bisect · Trigram index: https://swtch.com/~rsc/regexp/regexp4.html

**Documentation fetched in this run**

- Sentry grouping: https://docs.sentry.io/concepts/data-management/event-grouping/ · https://develop.sentry.dev/backend/application-domains/grouping/ · stack trace rules and fingerprint rules pages under the same path
- Socorro signatures: https://socorro.readthedocs.io/en/latest/signaturegeneration.html
- SQLite: https://www.sqlite.org/fts5.html · https://www.sqlite.org/wal.html · https://www.sqlite.org/howtocorrupt.html
- `modernc.org/sqlite`: https://pkg.go.dev/modernc.org/sqlite · https://pkg.go.dev/modernc.org/sqlite-bench
- `ncruces/go-sqlite3`: README, `vfs/README.md`, `ext/README.md`, https://github.com/ncruces/go-sqlite3/wiki/Support-matrix
- Go SQLite driver benchmark (third party): https://github.com/cvilsmeier/go-sqlite-bench
- bleve scoring: https://github.com/blevesearch/bleve/blob/master/docs/scoring.md
- Git: https://git-scm.com/docs/git-patch-id · https://git-scm.com/docs/git-rerere · https://git-scm.com/docs/git-blame
- SARIF on GitHub: https://docs.github.com/en/code-security/code-scanning/integrating-with-code-scanning/sarif-support-for-code-scanning
- rustc JSON: https://doc.rust-lang.org/rustc/json.html · `go/analysis`: https://pkg.go.dev/golang.org/x/tools/go/analysis
- Aider repository map: https://aider.chat/docs/repomap.html · Zoekt design: `doc/design.md` in `sourcegraph/zoekt`
- READMEs: `logpai/Drain3`, `maruel/panicparse`, `tsantalis/RefactoringMiner`, `GumTreeDiff/gumtree`, `adamtornhill/code-maat`, `uber-go/gopatch`, `etcd-io/bbolt`, `dgraph-io/badger`, `cockroachdb/pebble`, `blevesearch/bleve`, `odvcencio/gotreesitter`

**Issues cited** (all read through the GitHub or GitLab API on 2026-12-10)

`ncruces/go-sqlite3` #330, #401, #404, #436, #444, #455 · GitLab `cznic/sqlite` #102, #191, #199, #204, #221, #230, #232, #244, #255, #262, #263 · `etcd-io/bbolt` #778, #939, #1335 · `dgraph-io/badger` #1161, #1797, #1801, #1841 · `blevesearch/bleve` #1165, #1344, #1347 · `sourcegraph/zoekt` #1013 · `logpai/Drain3` #48, #120 · `grafana/loki` #26553 · `GumTreeDiff/gumtree` #155, #299, #485 · `semgrep/semgrep` #3070, #3269, #4294, #5756 · `Wilfred/difftastic` #477, #629, #1109 · `ast-grep/ast-grep` #334 · `smacker/go-tree-sitter` #167 · `tree-sitter/go-tree-sitter` #32 · `odvcencio/gotreesitter` #3, #44, #88, #490, #667, #1110
