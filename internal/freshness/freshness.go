// Package freshness computes git-anchored freshness for Pattern Cards and runs the bounded git
// subprocesses shared by the miner and the engine. This file checks whether a card's anchored files
// still match the code it was mined or recorded from, using a bounded per-repository HEAD cache.
package freshness

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/webtile-oss/track/internal/config"
	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/repoid"
)

// Bounds for the HEAD cache and the git calls made by CheckCard.
const (
	headCacheTTL   = 5 * time.Second
	maxHeadEntries = 64
	maxNameBytes   = 4 << 20
	maxHeadBytes   = 1 << 10
	// maxReasonPaths limits how many file names a drift reason lists.
	maxReasonPaths = 4
	// shortSHALen is the abbreviated commit length used in drift reasons.
	shortSHALen = 8
)

// gitRunner runs one git command in dir and returns its stdout. It is RunGit in production and a
// counting fake in tests.
type gitRunner func(ctx context.Context, dir string, maxBytes int64, args ...string) ([]byte, error)

// headEntry is one cached HEAD lookup. ok is false when repoRoot is not a git work tree with a commit.
type headEntry struct {
	sha string
	ok  bool
	at  time.Time
}

// Checker computes card freshness from git history and anchor content. It is safe for concurrent use.
// Resolved HEAD SHAs are cached per repository for a few seconds and the cache is bounded.
type Checker struct {
	gitTimeout time.Duration
	now        func() time.Time
	readHead   func(repoRoot string) (string, bool)
	run        gitRunner

	mu    sync.Mutex
	heads map[string]headEntry
}

// NewChecker returns a Checker whose git subprocesses run under cfg.GitTimeout.
func NewChecker(cfg config.Config) *Checker {
	timeout := cfg.GitTimeout
	return &Checker{
		gitTimeout: timeout,
		now:        time.Now,
		readHead:   readHeadFiles,
		run: func(ctx context.Context, dir string, maxBytes int64, args ...string) ([]byte, error) {
			return RunGit(ctx, dir, timeout, maxBytes, args...)
		},
		heads: make(map[string]headEntry),
	}
}

// anchorFile is one distinct watched repository path with the content hash recorded at record time.
type anchorFile struct {
	path     string
	lineHash string
}

// CheckCard returns the freshness of card and a short drift reason when it is not fresh. An explicitly
// stale card stays stale. A card without a fix commit, or in a directory that is not a git work tree
// with a commit, is judged by whether its raise and fix files still exist and still hold the content that was
// recorded. Otherwise the files changed by `git diff --name-only <fix>..HEAD` and the anchors whose content hash
// changed decide the result: no change is fresh, some change is drifted, and every watched file deleted is stale. The
// repoRoot must be the repository root that anchors are relative to.
func (c *Checker) CheckCard(ctx context.Context, repoRoot string, card model.Card, anchors []model.Anchor) (model.Freshness, string) {
	if verdict, reason, decided := markedStale(card); decided {
		return verdict, reason
	}
	if len(watchedFiles(anchors)) == 0 {
		return model.FreshnessFresh, ""
	}
	head, inGit := c.headSHA(ctx, repoRoot)
	return c.CheckCardAt(ctx, repoRoot, head, inGit, card, anchors)
}

// CheckCardAt is CheckCard for a caller that already knows the commit that HEAD names in repoRoot, so that no process is
// started to ask. inGit is false when repoRoot is not a git work tree with a commit, and head is ignored then.
func (c *Checker) CheckCardAt(ctx context.Context, repoRoot, head string, inGit bool, card model.Card, anchors []model.Anchor) (model.Freshness, string) {
	if verdict, reason, decided := markedStale(card); decided {
		return verdict, reason
	}
	watched := watchedFiles(anchors)
	if len(watched) == 0 {
		return model.FreshnessFresh, ""
	}
	fix := card.Provenance.FixCommit
	if !inGit || !validRevision(fix) {
		return existenceVerdict(repoRoot, watched)
	}
	if !sameCommit(head, fix) {
		changed, err := c.changedSince(ctx, repoRoot, fix)
		if err != nil {
			return existenceVerdict(repoRoot, watched)
		}
		return c.gitVerdict(repoRoot, watched, changed, fix)
	}
	return c.gitVerdict(repoRoot, watched, nil, fix)
}

// markedStale reports the verdict of a card that a reporter marked stale, which no check overturns. The freshness that
// follows from the files of one checkout is never stored, so a stale card in the store is always such a report.
func markedStale(card model.Card) (model.Freshness, string, bool) {
	if card.Provenance.Freshness != model.FreshnessStale {
		return "", "", false
	}
	reason := card.Provenance.DriftReason
	if reason == "" {
		reason = "marked stale"
	}
	return model.FreshnessStale, reason, true
}

// watchedFiles returns the distinct raise and fix anchor paths in anchor order. The first anchor
// with a content hash for a path supplies the hash. Paths that are empty, absolute, or escape the
// repository are skipped.
func watchedFiles(anchors []model.Anchor) []anchorFile {
	var out []anchorFile
	for _, a := range anchors {
		if a.Role != model.AnchorRaise && a.Role != model.AnchorFix {
			continue
		}
		p, ok := cleanRelPath(a.Path)
		if !ok {
			continue
		}
		idx := slices.IndexFunc(out, func(f anchorFile) bool { return f.path == p })
		if idx < 0 {
			out = append(out, anchorFile{path: p, lineHash: a.LineHash})
			continue
		}
		if out[idx].lineHash == "" {
			out[idx].lineHash = a.LineHash
		}
	}
	return out
}

// cleanRelPath returns p as a slash-separated repository-relative path. It reports false for empty,
// absolute, or escaping paths.
func cleanRelPath(p string) (string, bool) {
	p = strings.TrimSpace(p)
	if p == "" || filepath.IsAbs(p) || strings.HasPrefix(p, "/") {
		return "", false
	}
	cleaned := path.Clean(filepath.ToSlash(p))
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", false
	}
	return cleaned, true
}

// existenceVerdict judges a card without git history: all watched files missing is stale, some missing is drifted, and a
// file that is present but no longer holds the content that was hashed when the card was recorded counts as changed,
// which makes the card drifted. A card whose files all exist and still match is fresh.
func existenceVerdict(repoRoot string, watched []anchorFile) (model.Freshness, string) {
	var missing, changed []string
	for _, f := range watched {
		abs := filepath.Join(repoRoot, filepath.FromSlash(f.path))
		if _, err := os.Stat(abs); errors.Is(err, fs.ErrNotExist) {
			missing = append(missing, f.path)
		} else if f.lineHash != "" && contentChanged(abs, f.lineHash) {
			changed = append(changed, f.path)
		}
	}
	switch {
	case len(missing) == 0 && len(changed) == 0:
		return model.FreshnessFresh, ""
	case len(missing) == len(watched):
		return model.FreshnessStale, fmt.Sprintf("all %d anchored file(s) missing: %s", len(watched), listPaths(missing))
	case len(changed) == 0:
		return model.FreshnessDrifted, fmt.Sprintf("%d of %d anchored file(s) missing: %s", len(missing), len(watched), listPaths(missing))
	default:
		gone := append(slices.Clone(changed), missing...)
		return model.FreshnessDrifted, fmt.Sprintf("%d of %d anchored file(s) changed since recorded: %s", len(gone), len(watched), listPaths(gone))
	}
}

// gitVerdict classifies the watched files against the git-changed set. A watched file that no longer
// exists is deleted. A file in changed, or whose content hash differs from its recorded hash, is
// modified. The verdict then follows the rules in CheckCard.
func (c *Checker) gitVerdict(repoRoot string, watched []anchorFile, changed []string, fix string) (model.Freshness, string) {
	var deleted, modified []string
	for _, f := range watched {
		abs := filepath.Join(repoRoot, filepath.FromSlash(f.path))
		_, err := os.Stat(abs)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			deleted = append(deleted, f.path)
		case err != nil:
			modified = append(modified, f.path)
		case slices.Contains(changed, f.path):
			modified = append(modified, f.path)
		case f.lineHash != "" && contentChanged(abs, f.lineHash):
			modified = append(modified, f.path)
		}
	}
	total := len(watched)
	switch {
	case len(deleted) == total:
		return model.FreshnessStale, fmt.Sprintf("all %d anchored file(s) deleted since %s: %s", total, shortSHA(fix), listPaths(deleted))
	case len(deleted)+len(modified) > 0:
		changedAll := append(slices.Clone(modified), deleted...)
		return model.FreshnessDrifted, fmt.Sprintf("%d of %d anchored file(s) changed since %s: %s", len(changedAll), total, shortSHA(fix), listPaths(changedAll))
	}
	return model.FreshnessFresh, ""
}

// contentChanged reports whether the file at abs now hashes to something other than want. A file whose
// hash cannot be computed, for example because it is too large, counts as unchanged.
func contentChanged(abs, want string) bool {
	current := ContentHash(abs)
	return current != "" && current != want
}

// changedSince returns the repository-relative paths that differ between fix and HEAD.
func (c *Checker) changedSince(ctx context.Context, repoRoot, fix string) ([]string, error) {
	out, err := c.run(ctx, repoRoot, maxNameBytes, "diff", "--name-only", "--no-renames", "-z", fix+"..HEAD", "--")
	if err != nil {
		return nil, err
	}
	var names []string
	for name := range strings.SplitSeq(string(out), "\x00") {
		if name != "" {
			names = append(names, name)
		}
	}
	return names, nil
}

// headSHA returns the commit HEAD points to in repoRoot. ok is false when repoRoot is not a git work
// tree with a commit. Results are cached for headCacheTTL; a canceled context is not cached.
func (c *Checker) headSHA(ctx context.Context, repoRoot string) (string, bool) {
	now := c.now()
	c.mu.Lock()
	if e, found := c.heads[repoRoot]; found && now.Sub(e.at) < headCacheTTL {
		c.mu.Unlock()
		return e.sha, e.ok
	}
	c.mu.Unlock()

	entry := headEntry{at: now}
	if c.readHead != nil {
		if sha, ok := c.readHead(repoRoot); ok {
			entry.sha, entry.ok = sha, true
		}
	}
	if !entry.ok {
		out, err := c.run(ctx, repoRoot, maxHeadBytes, "rev-parse", "--verify", "--quiet", "HEAD")
		if err != nil && ctx.Err() != nil {
			return "", false
		}
		if err == nil {
			entry.sha = strings.TrimSpace(string(out))
			entry.ok = entry.sha != ""
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	c.evictHeadsLocked(repoRoot)
	c.heads[repoRoot] = entry
	return entry.sha, entry.ok
}

// readHeadFiles reads the commit that HEAD names from the git files of the work tree at repoRoot, without starting git. It
// reports false when repoRoot has no plain .git directory, or its refs need git to read.
func readHeadFiles(repoRoot string) (string, bool) {
	gitDir := filepath.Join(repoRoot, ".git")
	if info, err := os.Stat(gitDir); err != nil || !info.IsDir() {
		return "", false
	}
	return repoid.ReadHead(gitDir, gitDir)
}

// evictHeadsLocked makes room for one more entry under maxHeadEntries by dropping the oldest entries.
// The caller holds c.mu. key is never evicted, so a refresh of an existing entry does not evict.
func (c *Checker) evictHeadsLocked(key string) {
	if _, exists := c.heads[key]; exists {
		return
	}
	for len(c.heads) >= maxHeadEntries {
		oldestKey := ""
		var oldest time.Time
		for k, e := range c.heads {
			if oldestKey == "" || e.at.Before(oldest) {
				oldestKey, oldest = k, e.at
			}
		}
		delete(c.heads, oldestKey)
	}
}

// sameCommit reports whether fix names head, allowing an abbreviated fix SHA of at least seven characters.
func sameCommit(head, fix string) bool {
	if head == "" || fix == "" {
		return false
	}
	return head == fix || (len(fix) >= 7 && strings.HasPrefix(head, fix))
}

// validRevision reports whether rev can be passed to git as a commit name without option injection.
func validRevision(rev string) bool {
	if rev == "" || len(rev) > 255 || strings.HasPrefix(rev, "-") {
		return false
	}
	for _, r := range rev {
		if r <= ' ' || r == 0x7f {
			return false
		}
	}
	return true
}

// listPaths joins up to maxReasonPaths file names and summarizes the rest.
func listPaths(paths []string) string {
	if len(paths) <= maxReasonPaths {
		return strings.Join(paths, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(paths[:maxReasonPaths], ", "), len(paths)-maxReasonPaths)
}

// shortSHA returns the first shortSHALen characters of sha, or sha itself when it is shorter.
func shortSHA(sha string) string {
	return sha[:min(len(sha), shortSHALen)]
}
