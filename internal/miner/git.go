// Package miner mines Pattern Cards deterministically from git history, local agent transcripts,
// and existing memory exports, and runs every candidate card through the shared ingest pipeline.
// This file reads recent non-merge commits and mines fix commits, revert dead ends, explicit
// inducing references, and code-maat style file co-change coupling. It never uses blame-based SZZ.
package miner

import (
	"cmp"
	"context"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/webtile-oss/track/internal/classifier"
	"github.com/webtile-oss/track/internal/config"
	"github.com/webtile-oss/track/internal/freshness"
	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/terr"
)

// Commit-log bounds and mining thresholds.
const (
	defaultMaxCommits     = 200
	maxMaxCommits         = 5000
	maxSinceRunes         = 64
	maxLogBytes           = 32 << 20
	maxPatchBytes         = 4 << 20
	maxGoFileBytes        = 1 << 20
	maxGoFilesPerCommit   = 4
	maxRevParseBytes      = 256
	maxSymbolsPerCard     = 16
	maxBlastRadius        = 8
	maxBlastRunes         = 200
	maxRootCauseParaRunes = 400
	// coupleMaxFiles is the largest changeset that contributes to co-change coupling.
	coupleMaxFiles = 30
	// coupleMinRevs is the code-maat minimum revision count RevCountA must reach.
	coupleMinRevs = 5
	// coupleMinConfidence is the code-maat minimum coupling, as a share of FileA's revisions.
	coupleMinConfidence = 0.30
	// coupledBlastMinConfidence selects the co-change partners listed as blast radius.
	coupledBlastMinConfidence = 0.30
	// goGeneralFix is the classifier category used when no fix template matched.
	goGeneralFix = classifier.CategoryGeneralFix
)

// Git log record separators. They never occur in commit subjects or bodies in practice.
const (
	recordSep = "\x1e"
	unitSep   = "\x1f"
	groupSep  = "\x1d"
)

// Commit-text patterns. Fix commits are selected by subject prefix or issue-closing trailer.
var (
	reFixSubject = regexp.MustCompile(`(?i)^(?:[a-z]+(?:\([^)]*\))?!?:\s*)?(?:fix|fixes|fixed|bug|hotfix|regression)\b`)
	reFixTrailer = regexp.MustCompile(`(?im)^\s*(?:fix(?:es|ed)?|close[sd]?|resolve[sd]?)\s*:?\s*(?:#\d+\b|[0-9a-f]{7,40}\b)`)
	reRevertSubj = regexp.MustCompile(`^Revert "(.+)"$`)
	// reInducing matches only explicit inducing references written in the commit text.
	reInducing = regexp.MustCompile(`(?i)\b(?:fixes|introduced\s+(?:in|by)|regression\s+from|regressed\s+(?:in|by)|caused\s+by)\s*:?\s+([0-9a-f]{7,40})\b`)
	reNumstat  = regexp.MustCompile(`^(?:-|\d+)\t(?:-|\d+)\t(.+)$`)
)

// GitOptions bounds one git history mining run.
type GitOptions struct {
	// MaxCommits caps how many non-merge commits are read, newest first. Zero selects 200; values above 5000 are capped.
	MaxCommits int
	// Since limits history to commits newer than this git date expression. Values starting with '-' are rejected.
	Since string
	// Timeout bounds each git subprocess. Zero selects config.DefaultGitTimeout.
	Timeout time.Duration
}

// GitResult summarizes one MineGit run.
type GitResult struct {
	// CommitsScanned is the number of non-merge commits read.
	CommitsScanned int
	// FixCommits is the number of fix commits that reached card construction.
	FixCommits int
	// CardsCreated is the number of new cards stored.
	CardsCreated int
	// CardsDeduped is the number of cards merged into an existing card.
	CardsDeduped int
	// Quarantined is the number of cards blocked by injection screening.
	Quarantined int
	// Skipped is the number of fix commits without a usable production or test change.
	Skipped int
	// CoChangeEdges is the number of co-change edges stored.
	CoChangeEdges int
}

// commit is one parsed non-merge commit from git log.
type commit struct {
	sha     string
	date    time.Time
	subject string
	body    string
	files   []string
}

// MineGit reads up to opts.MaxCommits non-merge commits of the repository at repoRoot and mines them
// into the store: one mined Pattern Card per fix commit, dead ends from reverts that a later fix
// touched, explicit inducing references, and the file co-change coupling table. Commit text is
// screened for injection and secrets before storage. Work stops early when ctx is canceled.
func MineGit(ctx context.Context, repoRoot string, st model.Store, opts GitOptions) (GitResult, error) {
	opts, err := normalizeGitOptions(opts)
	if err != nil {
		return GitResult{}, err
	}
	commits, err := readHistory(ctx, repoRoot, opts)
	if err != nil {
		return GitResult{}, err
	}
	result := GitResult{CommitsScanned: len(commits)}

	edges, coupling := coChangeEdges(commits)
	if len(edges) > 0 {
		if err := st.UpsertCoChange(ctx, edges); err != nil {
			return result, fmt.Errorf("store co-change edges: %w", err)
		}
	}
	result.CoChangeEdges = len(edges)

	deadEnds := revertDeadEnds(commits)
	for _, c := range commits {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if !isFixCommit(c) {
			continue
		}
		if err := mineFixCommit(ctx, repoRoot, st, opts, c, deadEnds[c.sha], coupling, &result); err != nil {
			return result, err
		}
	}
	return result, nil
}

// normalizeGitOptions applies defaults and rejects unsafe values.
func normalizeGitOptions(opts GitOptions) (GitOptions, error) {
	switch {
	case opts.MaxCommits <= 0:
		opts.MaxCommits = defaultMaxCommits
	case opts.MaxCommits > maxMaxCommits:
		opts.MaxCommits = maxMaxCommits
	}
	if opts.Timeout <= 0 {
		opts.Timeout = config.DefaultGitTimeout
	}
	if opts.Since != "" && (strings.HasPrefix(opts.Since, "-") || len([]rune(opts.Since)) > maxSinceRunes || strings.ContainsFunc(opts.Since, isControl)) {
		return GitOptions{}, terr.New(terr.CodeInvalidRequest, fmt.Sprintf("git since value %q must not start with '-', contain control characters, or exceed %d characters", opts.Since, maxSinceRunes))
	}
	return opts, nil
}

// isControl reports whether r is a control character.
func isControl(r rune) bool {
	return r < ' ' || r == 0x7f
}

// readHistory runs one bounded git log and parses every non-merge commit with its numstat file list.
func readHistory(ctx context.Context, repoRoot string, opts GitOptions) ([]commit, error) {
	args := []string{"-c", "core.quotePath=false", "log", "--no-merges", "--no-color", "--no-ext-diff", "--no-textconv", "--no-renames",
		"--numstat", "-n", strconv.Itoa(opts.MaxCommits),
		"--format=" + recordSep + "%H" + unitSep + "%cI" + unitSep + "%s" + unitSep + "%b" + groupSep}
	if opts.Since != "" {
		args = append(args, "--since="+opts.Since)
	}
	out, err := freshness.RunGit(ctx, repoRoot, opts.Timeout, maxLogBytes, args...)
	if err != nil {
		return nil, fmt.Errorf("read git history of %s: %w", repoRoot, err)
	}
	var commits []commit
	for record := range strings.SplitSeq(string(out), recordSep) {
		header, numstat, ok := strings.Cut(record, groupSep)
		if !ok {
			continue
		}
		fields := strings.SplitN(header, unitSep, 4)
		if len(fields) != 4 {
			continue
		}
		date, err := time.Parse(time.RFC3339, fields[1])
		if err != nil {
			date = time.Time{}
		}
		commits = append(commits, commit{
			sha:     fields[0],
			date:    date.UTC(),
			subject: fields[2],
			body:    fields[3],
			files:   parseNumstat(numstat),
		})
	}
	return commits, nil
}

// parseNumstat returns the distinct paths named by numstat lines, in order.
func parseNumstat(text string) []string {
	var files []string
	for line := range strings.SplitSeq(text, "\n") {
		m := reNumstat.FindStringSubmatch(strings.TrimRight(line, "\r"))
		if m == nil {
			continue
		}
		p := unquoteGitPath(m[1])
		if p != "" && !slices.Contains(files, p) {
			files = append(files, p)
		}
	}
	return files
}

// unquoteGitPath returns the path of a numstat entry, decoding git's C-style quoting when present.
func unquoteGitPath(p string) string {
	if strings.HasPrefix(p, `"`) {
		if unquoted, err := strconv.Unquote(p); err == nil {
			return unquoted
		}
	}
	return p
}

// isRevert reports whether c reverts an earlier commit, using git's default revert subject.
func isRevert(c commit) bool {
	return reRevertSubj.MatchString(c.subject)
}

// isFixCommit reports whether c is a fix: a fix subject prefix or an issue-closing trailer. Reverts
// are never fix commits.
func isFixCommit(c commit) bool {
	if isRevert(c) {
		return false
	}
	return reFixSubject.MatchString(c.subject) || reFixTrailer.MatchString(c.body)
}

// coupledEdges indexes the co-change edges that pass the thresholds by their FileA path.
type coupledEdges map[string][]model.CoChangeEdge

// coChangeEdges counts file revisions and pairwise co-occurrence over commits that touch between one
// and coupleMaxFiles files. An edge a->b is kept when a has at least coupleMinRevs revisions and b
// changed in at least coupleMinConfidence of them. Both orientations of each pair are returned.
func coChangeEdges(commits []commit) ([]model.CoChangeEdge, coupledEdges) {
	revs := make(map[string]int)
	co := make(map[string]map[string]int)
	for _, c := range commits {
		n := len(c.files)
		if n == 0 || n > coupleMaxFiles {
			continue
		}
		for _, f := range c.files {
			revs[f]++
		}
		for i := range n {
			for j := i + 1; j < n; j++ {
				addPair(co, c.files[i], c.files[j])
				addPair(co, c.files[j], c.files[i])
			}
		}
	}

	var edges []model.CoChangeEdge
	for a, partners := range co {
		if revs[a] < coupleMinRevs {
			continue
		}
		for b, shared := range partners {
			confidence := float64(shared) / float64(revs[a])
			if confidence < coupleMinConfidence {
				continue
			}
			edges = append(edges, model.CoChangeEdge{FileA: a, FileB: b, CoCount: shared, RevCountA: revs[a], Confidence: confidence})
		}
	}
	slices.SortFunc(edges, func(x, y model.CoChangeEdge) int {
		return cmp.Or(cmp.Compare(x.FileA, y.FileA), cmp.Compare(x.FileB, y.FileB))
	})
	index := make(coupledEdges)
	for _, e := range edges {
		index[e.FileA] = append(index[e.FileA], e)
	}
	return edges, index
}

// addPair increments the co-occurrence count of b in a's partner map.
func addPair(co map[string]map[string]int, a, b string) {
	if co[a] == nil {
		co[a] = make(map[string]int)
	}
	co[a][b]++
}

// revertDeadEnds maps each fix commit to the reverts it inherits as dead ends. A revert attaches to the
// nearest newer fix commit that changes a file the revert also changed. The newest-first commit order
// means a newer commit has a smaller index, so the search walks toward index 0.
func revertDeadEnds(commits []commit) map[string][]string {
	out := make(map[string][]string)
	for r, rc := range commits {
		m := reRevertSubj.FindStringSubmatch(rc.subject)
		if m == nil {
			continue
		}
		text := fmt.Sprintf("reverted %q", m[1])
		if reason := revertReason(rc.body); reason != "" {
			text += ": " + reason
		}
		for j := r - 1; j >= 0; j-- {
			fc := commits[j]
			if !isFixCommit(fc) || !sharesFile(fc.files, rc.files) {
				continue
			}
			out[fc.sha] = append(out[fc.sha], text)
			break
		}
	}
	return out
}

// revertReason returns the first paragraph of a revert body without git's "This reverts commit" line.
func revertReason(body string) string {
	var lines []string
	for line := range strings.SplitSeq(body, "\n") {
		t := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(t, "This reverts commit"):
			continue
		case t == "":
			if len(lines) > 0 {
				return strings.Join(lines, " ")
			}
		default:
			lines = append(lines, t)
		}
	}
	return strings.Join(lines, " ")
}

// sharesFile reports whether a and b have a path in common.
func sharesFile(a, b []string) bool {
	for _, f := range a {
		if slices.Contains(b, f) {
			return true
		}
	}
	return false
}

// mineFixCommit builds and ingests the mined card for one fix commit. A commit whose patch cannot be
// read, or whose diff keeps no production or test hunk, is counted as skipped.
func mineFixCommit(ctx context.Context, repoRoot string, st model.Store, opts GitOptions, c commit, deadEnds []string, coupling coupledEdges, result *GitResult) error {
	patch, err := freshness.RunGit(ctx, repoRoot, opts.Timeout, maxPatchBytes, "show", "--format=", "--no-color", "--no-ext-diff", "--no-textconv", "--no-renames", "-p", c.sha)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		result.Skipped++
		return nil
	}
	analysis := classifier.AnalyzeDiff(string(patch))
	if analysis.PatchID == "" || (len(analysis.ProdFiles) == 0 && len(analysis.TestFiles) == 0) {
		result.Skipped++
		return nil
	}
	result.FixCommits++

	category, symbols := analysis.Category, analysis.Symbols
	if goCategory, goSymbols := classifyGoFix(ctx, repoRoot, opts, c.sha, analysis.ProdFiles); goCategory != "" {
		category = goCategory
		symbols = appendUniqueLimited(symbols, goSymbols)
	}
	inducing := explicitInducing(ctx, repoRoot, opts, c)
	card, anchors := buildFixCard(c, analysis, category, symbols, inducing, deadEnds, coupling)

	outcome, err := Ingest(ctx, st, card, anchors)
	if err != nil {
		return err
	}
	switch {
	case outcome.Quarantined:
		result.Quarantined++
	case outcome.Deduplicated:
		result.CardsDeduped++
	default:
		result.CardsCreated++
	}
	return nil
}

// classifyGoFix compares the Go production files of one commit with their parents and returns the first
// non-generic fix template and the functions it changed. It reads at most maxGoFilesPerCommit files.
func classifyGoFix(ctx context.Context, repoRoot string, opts GitOptions, sha string, prodFiles []string) (string, []string) {
	var category string
	var symbols []string
	checked := 0
	for _, f := range prodFiles {
		if path.Ext(f) != ".go" || checked == maxGoFilesPerCommit {
			continue
		}
		checked++
		before := gitShow(ctx, repoRoot, opts, sha+"^:"+f)
		after := gitShow(ctx, repoRoot, opts, sha+":"+f)
		cat, syms := classifier.ClassifyGoEdit(before, after)
		symbols = appendUniqueLimited(symbols, syms)
		if category == "" && cat != "" && cat != goGeneralFix {
			category = cat
		}
	}
	return category, symbols
}

// gitShow returns the content of a revision path, or "" when git cannot produce it (for example a file
// added by the commit has no parent version).
func gitShow(ctx context.Context, repoRoot string, opts GitOptions, spec string) string {
	out, err := freshness.RunGit(ctx, repoRoot, opts.Timeout, maxGoFileBytes, "show", spec)
	if err != nil {
		return ""
	}
	return string(out)
}

// explicitInducing returns the full SHA of the first explicit inducing reference in the commit text that
// resolves to a commit other than c itself. Git must resolve the reference; no blame data is consulted.
func explicitInducing(ctx context.Context, repoRoot string, opts GitOptions, c commit) string {
	for _, m := range reInducing.FindAllStringSubmatch(c.subject+"\n"+c.body, -1) {
		ref := m[1]
		if strings.HasPrefix(c.sha, ref) {
			continue
		}
		out, err := freshness.RunGit(ctx, repoRoot, opts.Timeout, maxRevParseBytes, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
		if err != nil {
			continue
		}
		return strings.TrimSpace(string(out))
	}
	return ""
}

// buildFixCard assembles the mined card and its anchors for one fix commit. Every field is derived
// from the commit text and diff; nothing is inferred by a model.
func buildFixCard(c commit, analysis classifier.DiffAnalysis, category string, symbols []string, inducing string, deadEnds []string, coupling coupledEdges) (model.Card, []model.Anchor) {
	files := slices.Concat(analysis.ProdFiles, analysis.TestFiles)
	id := stableID("pat_", string(model.SourceGitMine), c.sha)

	fixPattern := fmt.Sprintf("%s: %s", category, analysis.ProdSummary)
	if len(analysis.Symbols) > 0 {
		fixPattern += "; in " + strings.Join(analysis.Symbols, ", ")
	}

	rootCause := fmt.Sprintf("Fix commit %s (%s); fix site %s", shortSHA(c.sha), category, strings.Join(analysis.ProdFiles, ", "))
	if para := firstParagraph(c.body); para != "" {
		rootCause += "; commit text: " + truncateText(para, maxRootCauseParaRunes)
	}
	if inducing != "" {
		rootCause += "; inducing commit " + inducing + " (explicit reference in commit text)"
	}

	card := model.Card{
		ID:     id,
		Tier:   model.TierMined,
		Source: model.SourceGitMine,
		Title:  c.subject,
		Signature: model.Signature{
			AlgoVersion: model.SignatureAlgoVersion,
			Category:    category,
			Files:       files,
			Symbols:     symbols,
		},
		RootCause:   rootCause,
		DeadEnds:    deadEnds,
		FixPattern:  fixPattern,
		Verify:      model.Verify{Confirm: testCommand(analysis.TestFiles)},
		BlastRadius: blastRadius(coupling, files),
		Provenance: model.Provenance{
			FixCommit:      c.sha,
			InducingCommit: inducing,
			PatchID:        analysis.PatchID,
			Freshness:      model.FreshnessFresh,
			CreatedAt:      c.date,
			UpdatedAt:      c.date,
		},
	}

	anchors := make([]model.Anchor, 0, len(files))
	for _, f := range analysis.ProdFiles {
		anchors = append(anchors, model.Anchor{CardID: id, Role: model.AnchorFix, Path: f})
	}
	for _, f := range analysis.TestFiles {
		anchors = append(anchors, model.Anchor{CardID: id, Role: model.AnchorTest, Path: f})
	}
	return card, anchors
}

// blastRadius lists up to maxBlastRadius co-change partners of files that the fix did not touch,
// strongest coupling first. Each entry names the partner and its coupling share.
func blastRadius(coupling coupledEdges, files []string) []string {
	touched := make(map[string]bool, len(files))
	for _, f := range files {
		touched[f] = true
	}
	var partners []model.CoChangeEdge
	seen := make(map[string]bool)
	for _, f := range files {
		for _, e := range coupling[f] {
			if touched[e.FileB] || seen[e.FileB] || e.Confidence < coupledBlastMinConfidence {
				continue
			}
			seen[e.FileB] = true
			partners = append(partners, e)
		}
	}
	slices.SortFunc(partners, func(x, y model.CoChangeEdge) int {
		return cmp.Or(cmp.Compare(y.Confidence, x.Confidence), cmp.Compare(y.CoCount, x.CoCount), cmp.Compare(x.FileB, y.FileB))
	})
	var out []string
	for _, e := range partners[:min(len(partners), maxBlastRadius)] {
		out = append(out, truncateText(fmt.Sprintf("%s (co-change %.2f)", e.FileB, e.Confidence), maxBlastRunes))
	}
	return out
}

// testCommand returns an advisory Go test command for the first Go test file in testFiles, or "".
func testCommand(testFiles []string) string {
	for _, f := range testFiles {
		if !strings.HasSuffix(f, "_test.go") {
			continue
		}
		dir := path.Dir(f)
		if dir == "." {
			return "go test ."
		}
		return "go test ./" + dir
	}
	return ""
}

// appendUniqueLimited appends the items of extra that are not already in list, capping the result at
// maxSymbolsPerCard entries.
func appendUniqueLimited(list, extra []string) []string {
	for _, s := range extra {
		if s == "" || slices.Contains(list, s) || len(list) >= maxSymbolsPerCard {
			continue
		}
		list = append(list, s)
	}
	return list
}

// firstParagraph returns the first non-empty paragraph of a commit body, joined onto one line.
func firstParagraph(body string) string {
	var lines []string
	for line := range strings.SplitSeq(body, "\n") {
		t := strings.TrimSpace(line)
		if t == "" {
			if len(lines) > 0 {
				break
			}
			continue
		}
		lines = append(lines, t)
	}
	return strings.Join(lines, " ")
}

// truncateText cuts s to at most limit runes, adding "..." when it is shortened.
func truncateText(s string, limit int) string {
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	return string(runes[:limit-3]) + "..."
}

// shortSHA returns the first twelve characters of sha, or sha when it is shorter.
func shortSHA(sha string) string {
	return sha[:min(len(sha), 12)]
}
