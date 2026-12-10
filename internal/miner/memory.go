// Package miner mines Pattern Cards deterministically from git history, local agent transcripts,
// and existing memory exports, and runs every candidate card through the shared ingest pipeline.
// This file reads docs/solutions markdown, .projectmem events, and .agent-memory records into candidate
// cards, validating every referenced repository file before it becomes an anchor.
package miner

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/signature"
	"github.com/webtile-oss/track/internal/terr"
)

// Memory-reader bounds.
const (
	maxSolutionFiles = 1000
	maxWalkDocs      = 20000
	solutionDateFmt  = "2006-01-02"
)

// reBacktickPath matches a backticked repository-relative file path such as `internal/x/y.go`.
var reBacktickPath = regexp.MustCompile("`([A-Za-z0-9_.][A-Za-z0-9_./-]*/[A-Za-z0-9_./-]+\\.[A-Za-z0-9]+)`")

// memoryIssue collects the events of one projectmem issue until it can become a card.
type memoryIssue struct {
	id          string
	title       string
	errorOutput string
	rootCause   string
	fixSummary  string
	files       []string
	deadEnds    []string
}

// importSolutions imports every markdown file in a docs/solutions directory (or a single file). Each file
// becomes one card from its YAML frontmatter and its headings: the title, symptoms, root cause, solution,
// and "what didn't work" bullets. Files in the body named in backticks are anchored only when they exist.
func importSolutions(ctx context.Context, repoRoot string, st model.Store, p string) (model.ImportStats, error) {
	files, err := solutionFiles(p)
	if err != nil {
		return model.ImportStats{}, err
	}
	var stats model.ImportStats
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return stats, err
		}
		data, err := os.ReadFile(f) //nolint:gosec // G304: solution files are read from an operator-named docs directory.
		if err != nil {
			stats.Skipped++
			continue
		}
		card, anchors, ok := solutionCard(repoRoot, f, string(data))
		if !ok {
			stats.Skipped++
			continue
		}
		outcome, err := Ingest(ctx, st, card, anchors)
		if err != nil {
			return stats, err
		}
		stats = recordOutcome(stats, outcome)
	}
	return stats, nil
}

// solutionFiles returns the markdown files to import: the file itself, or every *.md file beneath
// docs/solutions when p has that directory, otherwise beneath p. The walk is bounded.
func solutionFiles(p string) ([]string, error) {
	info, err := os.Stat(p)
	if err != nil {
		return nil, terr.Wrap(terr.CodeInvalidRequest, fmt.Sprintf("solutions path %s is not readable", p), err)
	}
	if info.Mode().IsRegular() {
		return []string{p}, nil
	}
	root := p
	if dir := filepath.Join(p, "docs", "solutions"); isDir(dir) {
		root = dir
	}
	var files []string
	visited := 0
	walkErr := filepath.WalkDir(root, func(name string, d fs.DirEntry, err error) error {
		visited++
		if visited > maxWalkDocs || len(files) >= maxSolutionFiles {
			return fs.SkipAll
		}
		if err != nil {
			return nil //nolint:nilerr // skip unreadable directory entries while walking docs/solutions
		}
		if d.Type().IsRegular() && strings.EqualFold(filepath.Ext(name), ".md") {
			files = append(files, name)
		}
		return nil
	})
	if walkErr != nil {
		return nil, terr.Wrap(terr.CodeInvalidRequest, fmt.Sprintf("walk solutions directory %s", root), walkErr)
	}
	return files, nil
}

// isDir reports whether p names an existing directory.
func isDir(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

// solutionFrontmatter holds the top-level keys of a markdown YAML frontmatter block. Scalars and lists are
// kept apart; keys are lowercased.
type solutionFrontmatter struct {
	scalars map[string]string
	lists   map[string][]string
}

// solutionCard builds the card for one solutions markdown file. ok is false when the document has neither
// a root cause nor a fix, because such a document teaches nothing a lookup could use.
func solutionCard(repoRoot, file, text string) (model.Card, []model.Anchor, bool) {
	fm, body := splitFrontmatter(text)
	sections, h1 := parseSections(body)

	title := fm.scalars["title"]
	if title == "" {
		title = h1
	}
	if title == "" {
		title = strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))
	}
	symptoms := fm.lists["symptoms"]
	if len(symptoms) == 0 {
		symptoms = bulletItems(sections["symptoms"])
	}
	rootCause := fm.scalars["root_cause"]
	if rootCause == "" {
		rootCause = sections["root cause"]
	}
	fixPattern := firstSection(sections, "solution", "fix", "resolution")
	if rootCause == "" && fixPattern == "" {
		return model.Card{}, nil, false
	}
	deadEnds := bulletItems(firstSection(sections, "what didn't work", "what did not work", "dead ends"))

	var errorPattern string
	if len(symptoms) > 0 {
		errorPattern = symptoms[0]
	}
	var mentioned []string
	for _, m := range reBacktickPath.FindAllStringSubmatch(body, -1) {
		mentioned = append(mentioned, m[1])
	}
	id := stableID("pat_", string(model.SourceImport), "solutions", displayPath(repoRoot, file))
	card, anchors := buildMemoryCard(repoRoot, id, memoryFields{
		title:        title,
		errorPattern: errorPattern,
		rootCause:    rootCause,
		fixPattern:   fixPattern,
		deadEnds:     deadEnds,
		files:        mentioned,
		createdAt:    parseDate(fm.scalars["date"]),
	})
	return card, anchors, true
}

// memoryFields are the text fields shared by every memory reader before a card is built.
type memoryFields struct {
	title        string
	errorOutput  string
	errorPattern string
	rootCause    string
	fixPattern   string
	deadEnds     []string
	files        []string
	createdAt    time.Time
}

// buildMemoryCard assembles a mined card and its fix anchors from memory fields. Files are kept only when
// they exist in the repository, and the error output, when present, supplies the fingerprint.
func buildMemoryCard(repoRoot, id string, f memoryFields) (model.Card, []model.Anchor) {
	sig := signature.Extract(signature.Input{RawOutput: f.errorOutput, RepoRoot: repoRoot})
	errorPattern := sig.ErrorPattern
	if errorPattern == "" {
		errorPattern = f.errorPattern
	}
	files := validRepoFiles(repoRoot, slices.Concat(f.files, sig.Files))
	raise, _, _ := strings.Cut(sig.RaiseSite, ":")
	raiseFile, raiseOK := existingFile(repoRoot, raise)

	card := model.Card{
		ID:     id,
		Tier:   model.TierMined,
		Source: model.SourceImport,
		Title:  f.title,
		Signature: model.Signature{
			AlgoVersion:  model.SignatureAlgoVersion,
			FPApp:        sig.FPApp,
			FPAll:        sig.FPAll,
			DiagCode:     sig.DiagCode,
			ErrorPattern: errorPattern,
			Category:     sig.Category,
			Files:        files,
			Symbols:      sig.Symbols,
		},
		RootCause:  f.rootCause,
		DeadEnds:   f.deadEnds,
		FixPattern: f.fixPattern,
		Provenance: model.Provenance{
			Freshness: model.FreshnessFresh,
			CreatedAt: f.createdAt,
			UpdatedAt: f.createdAt,
		},
	}
	anchors := make([]model.Anchor, 0, len(files)+1)
	for _, file := range files {
		anchors = append(anchors, model.Anchor{CardID: id, Role: model.AnchorFix, Path: file})
	}
	if raiseOK && !slices.Contains(files, raiseFile) {
		anchors = append(anchors, model.Anchor{CardID: id, Role: model.AnchorRaise, Path: raiseFile})
	}
	return card, anchors
}

// validRepoFiles returns the distinct entries of files that exist in the repository, as repository-relative
// paths.
func validRepoFiles(repoRoot string, files []string) []string {
	var out []string
	for _, f := range files {
		if rel, ok := existingFile(repoRoot, f); ok && !slices.Contains(out, rel) {
			out = append(out, rel)
		}
	}
	return out
}

// displayPath returns p relative to repoRoot when it lies inside, and its base name otherwise. It keeps
// stable IDs independent of where the repository is checked out.
func displayPath(repoRoot, p string) string {
	rel, err := filepath.Rel(repoRoot, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return filepath.Base(p)
	}
	return filepath.ToSlash(rel)
}

// splitFrontmatter separates a leading YAML frontmatter block from the markdown body. Only top-level
// scalars, inline lists, and "- item" block lists are read; nested mappings are ignored.
func splitFrontmatter(text string) (solutionFrontmatter, string) {
	fm := solutionFrontmatter{scalars: make(map[string]string), lists: make(map[string][]string)}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if !strings.HasPrefix(text, "---\n") {
		return fm, text
	}
	rest := text[len("---\n"):]
	block, body, ok := strings.Cut(rest, "\n---")
	if !ok {
		return fm, text
	}
	if after, found := strings.CutPrefix(body, "\n"); found {
		body = after
	} else if after, found := strings.CutPrefix(body, "\r"); found {
		body = after
	}
	currentList := ""
	for line := range strings.SplitSeq(block, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if currentList != "" && (strings.HasPrefix(trimmed, "- ") || trimmed == "-") {
			fm.lists[currentList] = append(fm.lists[currentList], unquote(strings.TrimSpace(strings.TrimPrefix(trimmed, "-"))))
			continue
		}
		currentList = ""
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.ToLower(strings.TrimSpace(key))
		value = strings.TrimSpace(value)
		switch {
		case value == "":
			currentList = key
			if _, seen := fm.lists[key]; !seen {
				fm.lists[key] = nil
			}
		case strings.HasPrefix(value, "["):
			fm.lists[key] = inlineList(value)
		default:
			fm.scalars[key] = unquote(value)
		}
	}
	return fm, body
}

// inlineList parses a YAML flow sequence such as [a, "b", c] into its items.
func inlineList(value string) []string {
	inner := strings.TrimSuffix(strings.TrimPrefix(value, "["), "]")
	var items []string
	for part := range strings.SplitSeq(inner, ",") {
		if item := unquote(strings.TrimSpace(part)); item != "" {
			items = append(items, item)
		}
	}
	return items
}

// unquote removes one matching pair of surrounding quotes from a scalar.
func unquote(s string) string {
	if len(s) >= 2 && (s[0] == '"' && s[len(s)-1] == '"' || s[0] == '\'' && s[len(s)-1] == '\'') {
		return s[1 : len(s)-1]
	}
	return s
}

// parseSections splits a markdown body at "## " headings into lowercased section bodies. It also returns
// the first "# " heading, which serves as the title when the frontmatter has none.
func parseSections(body string) (map[string]string, string) {
	sections := make(map[string]string)
	var h1 string
	current := ""
	var lines []string
	flush := func() {
		if current != "" {
			sections[current] = strings.TrimSpace(strings.Join(lines, "\n"))
		}
		lines = nil
	}
	for line := range strings.SplitSeq(body, "\n") {
		switch {
		case strings.HasPrefix(line, "## "):
			flush()
			current = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(line, "## ")))
		case strings.HasPrefix(line, "# ") && h1 == "":
			h1 = strings.TrimSpace(strings.TrimPrefix(line, "# "))
		case current != "":
			lines = append(lines, line)
		}
	}
	flush()
	return sections, h1
}

// firstSection returns the first non-empty section among names.
func firstSection(sections map[string]string, names ...string) string {
	for _, n := range names {
		if s := sections[n]; s != "" {
			return s
		}
	}
	return ""
}

// bulletItems returns the non-empty items of a markdown bullet list: lines starting with "- " or "* ".
func bulletItems(text string) []string {
	var items []string
	for line := range strings.SplitSeq(text, "\n") {
		if item, ok := bulletText(strings.TrimSpace(line)); ok && item != "" {
			items = append(items, item)
		}
	}
	return items
}

// bulletText returns the text after a bullet marker and reports whether line starts with one.
func bulletText(line string) (string, bool) {
	for _, marker := range []string{"- ", "* "} {
		if item, found := strings.CutPrefix(line, marker); found {
			return strings.TrimSpace(item), true
		}
	}
	return "", false
}

// parseDate reads a YYYY-MM-DD frontmatter date, or returns the zero time.
func parseDate(s string) time.Time {
	d, err := time.Parse(solutionDateFmt, s)
	if err != nil {
		return time.Time{}
	}
	return d.UTC()
}

// importProjectMem imports .projectmem/events.jsonl. Events are joined by issue ID: issue events give the
// title and the error output, attempt events that did not succeed become dead ends, and fix events give
// the fix summary, the root cause, and the files. An issue becomes a card once it has a fix. The event
// schema is read tolerantly across the key spellings the format has used, and unknown event kinds are
// counted as skipped.
func importProjectMem(ctx context.Context, repoRoot string, st model.Store, p string) (model.ImportStats, error) {
	file, err := memoryFile(p, "events.jsonl", ".projectmem")
	if err != nil {
		return model.ImportStats{}, err
	}
	objs, stats, err := readMemoryObjects(ctx, file)
	if err != nil {
		return stats, err
	}

	issues := make(map[string]*memoryIssue)
	var order []string
	ensure := func(id string) *memoryIssue {
		if issue, ok := issues[id]; ok {
			return issue
		}
		issue := &memoryIssue{id: id}
		issues[id] = issue
		order = append(order, id)
		return issue
	}
	for _, obj := range objs {
		kind := strings.ToLower(obj.str("type", "kind", "event", "event_type"))
		key := obj.str("issue_id", "issueId", "issue")
		switch {
		case strings.Contains(kind, "attempt") || strings.Contains(kind, "hypothesis"):
			if key == "" {
				stats.Skipped++
				continue
			}
			if attemptFailed(obj) {
				if summary := obj.str("summary", "description", "note", "hypothesis", "attempt"); summary != "" {
					issue := ensure(key)
					issue.deadEnds = append(issue.deadEnds, summary)
				}
			}
		case strings.Contains(kind, "fix") || strings.Contains(kind, "resolution"):
			if key == "" {
				stats.Skipped++
				continue
			}
			issue := ensure(key)
			issue.fixSummary = obj.str("fix_summary", "fix", "summary", "resolution", "description")
			if rc := obj.str("root_cause", "rootCause", "cause"); rc != "" {
				issue.rootCause = rc
			}
			issue.files = append(issue.files, obj.strs("files", "paths", "file")...)
		case strings.Contains(kind, "issue") || strings.Contains(kind, "bug") || strings.Contains(kind, "problem"):
			id := key
			if id == "" {
				id = obj.str("id")
			}
			if id == "" {
				stats.Skipped++
				continue
			}
			issue := ensure(id)
			issue.title = obj.str("title", "summary", "description", "message")
			issue.errorOutput = obj.str("error", "error_output", "errorOutput", "output", "stderr")
			issue.files = append(issue.files, obj.strs("files", "paths", "file")...)
		default:
			stats.Skipped++
		}
	}

	for _, id := range order {
		issue := issues[id]
		if issue.fixSummary == "" {
			continue
		}
		title := issue.title
		if title == "" {
			title = issue.fixSummary
		}
		cardID := stableID("pat_", string(model.SourceImport), "projectmem", displayPath(repoRoot, file), issue.id)
		card, anchors := buildMemoryCard(repoRoot, cardID, memoryFields{
			title:       title,
			errorOutput: issue.errorOutput,
			rootCause:   issue.rootCause,
			fixPattern:  issue.fixSummary,
			deadEnds:    issue.deadEnds,
			files:       issue.files,
		})
		outcome, err := Ingest(ctx, st, card, anchors)
		if err != nil {
			return stats, err
		}
		stats = recordOutcome(stats, outcome)
	}
	return stats, nil
}

// attemptFailed reports whether an attempt event records a hypothesis that did not solve the issue. An
// explicit boolean "failed" wins; otherwise a success result is the only non-failure.
func attemptFailed(obj jsonObject) bool {
	if failed, ok := obj["failed"].(bool); ok {
		return failed
	}
	switch strings.ToLower(obj.str("result", "status", "outcome")) {
	case "passed", "pass", "succeeded", "success", "worked", "fixed", "ok":
		return false
	}
	return true
}

// importComemor imports .agent-memory/records.jsonl. Each record with a title and a root cause or fix
// becomes one card; its "attempts" or "dead_ends" list supplies the dead ends. Records are read without
// joins, and records missing those fields are counted as skipped.
func importComemor(ctx context.Context, repoRoot string, st model.Store, p string) (model.ImportStats, error) {
	file, err := memoryFile(p, "records.jsonl", ".agent-memory")
	if err != nil {
		return model.ImportStats{}, err
	}
	objs, stats, err := readMemoryObjects(ctx, file)
	if err != nil {
		return stats, err
	}
	for _, obj := range objs {
		title := obj.str("title", "summary", "problem", "issue")
		rootCause := obj.str("root_cause", "rootCause", "cause", "diagnosis")
		fix := obj.str("fix", "fix_summary", "resolution", "solution", "outcome")
		if title == "" || (rootCause == "" && fix == "") {
			stats.Skipped++
			continue
		}
		cardID := stableID("pat_", string(model.SourceImport), "comemor", displayPath(repoRoot, file), title, fix)
		card, anchors := buildMemoryCard(repoRoot, cardID, memoryFields{
			title:       title,
			errorOutput: obj.str("error", "error_output", "errorOutput"),
			rootCause:   rootCause,
			fixPattern:  fix,
			deadEnds:    obj.strs("attempts", "dead_ends", "failed_attempts"),
			files:       obj.strs("files", "paths"),
		})
		outcome, err := Ingest(ctx, st, card, anchors)
		if err != nil {
			return stats, err
		}
		stats = recordOutcome(stats, outcome)
	}
	return stats, nil
}

// memoryFile resolves an events or records file. A file path is used as given; a directory is searched
// for name directly and then inside the memory directory dirName.
func memoryFile(p, name, dirName string) (string, error) {
	if !isDir(p) {
		return p, nil
	}
	for _, candidate := range []string{filepath.Join(p, name), filepath.Join(p, dirName, name)} {
		if fileExists(candidate) {
			return candidate, nil
		}
	}
	return "", terr.New(terr.CodeInvalidRequest, fmt.Sprintf("no %s found under %s", name, p))
}

// readMemoryObjects decodes one JSON object per line. Blank lines are ignored; malformed lines are counted
// as skipped and never fail the import.
func readMemoryObjects(ctx context.Context, file string) ([]jsonObject, model.ImportStats, error) {
	f, err := os.Open(file) //nolint:gosec // G304: the operator names the memory file to import.
	if err != nil {
		return nil, model.ImportStats{}, terr.Wrap(terr.CodeInvalidRequest, fmt.Sprintf("open memory file %s", file), err)
	}
	defer func() { _ = f.Close() }()

	var objs []jsonObject
	var stats model.ImportStats
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64<<10), maxJSONLLine)
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return nil, stats, err
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var obj jsonObject
		if err := json.Unmarshal([]byte(line), &obj); err != nil || obj == nil {
			stats.Skipped++
			continue
		}
		objs = append(objs, obj)
	}
	if err := scanner.Err(); err != nil {
		return nil, stats, terr.Wrap(terr.CodeInvalidRequest, fmt.Sprintf("read memory file %s (each line is limited to 8 MiB)", file), err)
	}
	return objs, stats, nil
}

// jsonObject is one decoded memory record with tolerant accessors over the key spellings the formats use.
type jsonObject map[string]any

// str returns the first non-empty string value among keys, trimmed.
func (o jsonObject) str(keys ...string) string {
	for _, k := range keys {
		if s, ok := o[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

// strs returns the non-empty string values of keys in order. A value may be a string or an array whose
// items are strings or objects carrying a summary, text, description, path, or file field.
func (o jsonObject) strs(keys ...string) []string {
	var out []string
	for _, k := range keys {
		switch v := o[k].(type) {
		case string:
			if s := strings.TrimSpace(v); s != "" {
				out = append(out, s)
			}
		case []any:
			for _, item := range v {
				switch it := item.(type) {
				case string:
					if s := strings.TrimSpace(it); s != "" {
						out = append(out, s)
					}
				case map[string]any:
					if s := jsonObject(it).str("summary", "text", "description", "path", "file"); s != "" {
						out = append(out, s)
					}
				}
			}
		}
	}
	return out
}
