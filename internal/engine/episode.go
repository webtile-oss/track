// Package engine implements the Webtile Track backend. This file tracks open fail episodes per
// repository, session, and normalized command, the file snapshots that reveal undone edits, and the
// last passing output of each command for pass/fail differencing.
package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/signature"
)

// Episode bounds. Snapshots of edited files are the memory cost of undo detection, so every bound is
// per episode or per process and the total stays a few tens of mebibytes at most.
const (
	// maxEpisodes bounds the open fail episodes kept in memory; the least recently seen is evicted first.
	maxEpisodes = 64
	// maxTouchedFiles bounds the distinct files one episode records as edited.
	maxTouchedFiles = 12
	// maxDeadEnds bounds the undone attempts one episode keeps.
	maxDeadEnds = 6
	// maxDeadEndRunes bounds one dead end, matching the Pattern Card field cap.
	maxDeadEndRunes = 200
	// maxSnapshotBytes bounds the content of one file snapshot; larger files are not tracked.
	maxSnapshotBytes = 64 << 10
	// maxTrailSnapshots bounds the snapshots kept per file within one episode.
	maxTrailSnapshots = 8
	// maxTrailBytes bounds the snapshot content kept per episode across all of its files.
	maxTrailBytes = 256 << 10
	// maxPassEntries bounds the commands whose last passing output is cached.
	maxPassEntries = 128
	// maxPassOutputBytes bounds the cached passing output of one command.
	maxPassOutputBytes = 64 << 10
)

// episodeKey identifies one open fail episode: one normalized command failing within one agent session of one repository.
type episodeKey struct {
	repoID    string
	sessionID string
	command   string
}

// sessionRepoKey identifies the hydrated episodes of one session in one repository.
type sessionRepoKey struct {
	repoID    string
	sessionID string
}

// passKey identifies the last passing output of one normalized command in one repository.
type passKey struct {
	repoID  string
	command string
}

// snapshot is the content of one file at one observation during an episode.
type snapshot struct {
	Hash    string `json:"hash"`
	Content string `json:"content"`
}

// fileTrail is the ordered content history of one file within one episode. Consecutive snapshots never
// repeat content, so a return to an earlier snapshot is a revert.
type fileTrail struct {
	Snaps    []snapshot `json:"snaps,omitempty"`
	Disabled bool       `json:"disabled,omitempty"`
}

// fileBaseline records the earliest observed content of a file during an episode (empty when the file did not
// exist yet at pre-edit time), so hookPass can tell whether a net substantive code change remains.
type fileBaseline struct {
	Content string `json:"content"`
}

// episode is one open fail run and the edits made while it stayed open.
type episode struct {
	command         string
	sig             signature.Extracted
	touched         []string
	deadEnds        []string
	baselines       map[string]fileBaseline
	trails          map[string]*fileTrail
	trailBytes      int
	editedAfterFail bool
	lastSeen        time.Time
}

// persistedEpisode is the JSON form of an episode stored in SQLite so fail->edit->pass survives daemon restarts
// and standalone hook invocations.
type persistedEpisode struct {
	Command         string                  `json:"command"`
	Sig             signature.Extracted     `json:"sig"`
	Touched         []string                `json:"touched,omitempty"`
	DeadEnds        []string                `json:"dead_ends,omitempty"`
	Baselines       map[string]fileBaseline `json:"baselines,omitempty"`
	Trails          map[string]*fileTrail   `json:"trails,omitempty"`
	EditedAfterFail bool                    `json:"edited_after_fail,omitempty"`
}

// fileSample is the observed content of one repository-relative file. readable is false when the file is
// missing, not a regular file, or larger than maxSnapshotBytes.
type fileSample struct {
	path     string
	content  string
	readable bool
	missing  bool
}

// episodeTracker holds the open fail episodes. An episode expires after ttl without activity. It is safe for concurrent use.
type episodeTracker struct {
	mu       sync.Mutex
	ttl      time.Duration
	now      func() time.Time
	episodes map[episodeKey]*episode
	hydrated map[sessionRepoKey]bool
	saves    uint64
}

// newEpisodeTracker returns an empty tracker whose episodes expire after ttl of inactivity.
func newEpisodeTracker(ttl time.Duration, now func() time.Time) *episodeTracker {
	return &episodeTracker{
		ttl:      ttl,
		now:      now,
		episodes: make(map[episodeKey]*episode),
		hydrated: make(map[sessionRepoKey]bool),
	}
}

// needsHydrate reports whether sessionID in repoID has not yet been loaded from persistent storage in this process.
func (t *episodeTracker) needsHydrate(repoID, sessionID string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return !t.hydrated[sessionRepoKey{repoID: repoID, sessionID: sessionID}]
}

// markHydrated records that recs have been loaded from persistent storage for (repoID, sessionID), merging any
// unexpired persisted episodes that are not already present in memory.
func (t *episodeTracker) markHydrated(repoID, sessionID string, recs []model.EpisodeRecord) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	t.expireLocked(now)
	t.hydrated[sessionRepoKey{repoID: repoID, sessionID: sessionID}] = true
	for _, rec := range recs {
		if now.Sub(rec.UpdatedAt) > t.ttl {
			continue
		}
		key := episodeKey{repoID: repoID, sessionID: rec.SessionID, command: rec.Command}
		if _, exists := t.episodes[key]; exists {
			continue
		}
		ep, ok := decodeEpisodeRecord(rec)
		if !ok {
			continue
		}
		if len(t.episodes) >= maxEpisodes {
			t.evictLeastRecentLocked()
		}
		t.episodes[key] = ep
	}
}

// failed opens the episode for key, or refreshes its fingerprint when it is already open. Initial samples capture
// pre-fail baselines for files named in the failing output. It returns the updated record to persist and whether
// periodic pruning should run.
func (t *episodeTracker) failed(key episodeKey, sig signature.Extracted, samples []fileSample) (model.EpisodeRecord, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	t.expireLocked(now)
	ep, ok := t.episodes[key]
	if !ok {
		if len(t.episodes) >= maxEpisodes {
			t.evictLeastRecentLocked()
		}
		ep = &episode{
			command:   key.command,
			baselines: make(map[string]fileBaseline),
			trails:    make(map[string]*fileTrail),
		}
		t.episodes[key] = ep
	}
	ep.sig = sig
	ep.lastSeen = now
	for _, sample := range samples {
		ep.recordBaseline(sample)
		if sample.readable {
			ep.observe(sample.path, sample.content)
		}
	}
	t.saves++
	return encodeEpisodeRecord(key.sessionID, ep), t.saves%32 == 0
}

// take removes the episode for key and returns it. The returned value is a copy that the caller owns.
func (t *episodeTracker) take(key episodeKey) (episode, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.expireLocked(t.now())
	ep, ok := t.episodes[key]
	if !ok {
		return episode{}, false
	}
	delete(t.episodes, key)
	return *ep, true
}

// touch applies one file observation to every open episode of one session in one repository. An edit marks
// those episodes as edited after failure and attaches the touched files. Both kinds of observation capture the
// first-seen baseline and record readable file contents in the episode trails, so that no-op, comment-only, and
// reverted edits are recognized at pass time. It returns the updated records to persist.
func (t *episodeTracker) touch(repoID, sessionID string, edit bool, samples []fileSample) []model.EpisodeRecord {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	t.expireLocked(now)
	var updated []model.EpisodeRecord
	for key, ep := range t.episodes {
		if key.repoID != repoID || key.sessionID != sessionID {
			continue
		}
		ep.lastSeen = now
		for _, sample := range samples {
			if !edit {
				ep.recordBaseline(sample)
			} else {
				ep.attachTouched(sample.path)
			}
			if sample.readable {
				ep.observe(sample.path, sample.content)
			}
		}
		if edit {
			ep.editedAfterFail = true
		}
		updated = append(updated, encodeEpisodeRecord(key.sessionID, ep))
	}
	return updated
}

// hasOpenFor reports whether (repoID, sessionID) currently has any unexpired open episodes in memory.
func (t *episodeTracker) hasOpenFor(repoID, sessionID string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.expireLocked(t.now())
	for key := range t.episodes {
		if key.repoID == repoID && key.sessionID == sessionID {
			return true
		}
	}
	return false
}

// count returns the number of open episodes of repoID after expiring idle ones.
func (t *episodeTracker) count(repoID string) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.expireLocked(t.now())
	n := 0
	for key := range t.episodes {
		if key.repoID == repoID {
			n++
		}
	}
	return n
}

// clear drops every episode and hydration marker.
func (t *episodeTracker) clear() {
	t.mu.Lock()
	defer t.mu.Unlock()
	clear(t.episodes)
	clear(t.hydrated)
}

// expireLocked removes the episodes idle for longer than the tracker's ttl. The caller holds t.mu.
func (t *episodeTracker) expireLocked(now time.Time) {
	for key, ep := range t.episodes {
		if now.Sub(ep.lastSeen) > t.ttl {
			delete(t.episodes, key)
		}
	}
}

// evictLeastRecentLocked removes the episode seen least recently to make room for a new one. The caller holds t.mu.
func (t *episodeTracker) evictLeastRecentLocked() {
	var oldestKey episodeKey
	var oldest *episode
	for key, ep := range t.episodes {
		if oldest == nil || ep.lastSeen.Before(oldest.lastSeen) {
			oldestKey, oldest = key, ep
		}
	}
	if oldest != nil {
		delete(t.episodes, oldestKey)
	}
}

// recordBaseline remembers the earliest observed content of sample.path within ep so pass-time diffing compares
// the final state against the pre-edit state. Missing files record an empty baseline (so creating a new source file
// counts as a real diff).
func (ep *episode) recordBaseline(sample fileSample) {
	if ep.baselines == nil {
		ep.baselines = make(map[string]fileBaseline)
	}
	if _, exists := ep.baselines[sample.path]; exists {
		return
	}
	switch {
	case sample.readable:
		ep.baselines[sample.path] = fileBaseline{Content: sample.content}
	case sample.missing:
		ep.baselines[sample.path] = fileBaseline{Content: ""}
	}
}

// hasSubstantiveDiff reports whether at least one touched non-documentation file (or a file named in the failing
// signature) carries a net non-comment, non-whitespace code change at pass time compared to its pre-edit baseline.
func (ep *episode) hasSubstantiveDiff(finalSamples []fileSample) bool {
	if !ep.editedAfterFail || len(ep.touched) == 0 {
		return false
	}
	byPath := make(map[string]fileSample, len(finalSamples))
	for _, s := range finalSamples {
		byPath[s.path] = s
	}
	for _, f := range ep.touched {
		if isDocOnlyFile(f) && !slices.Contains(ep.sig.Files, f) {
			continue
		}
		after := ""
		haveAfter := false
		if s, ok := byPath[f]; ok {
			switch {
			case s.readable:
				after, haveAfter = s.content, true
			case s.missing:
				after, haveAfter = "", true
			}
		}
		if !haveAfter {
			if tr := ep.trails[f]; tr != nil && len(tr.Snaps) > 0 {
				after, haveAfter = tr.Snaps[len(tr.Snaps)-1].Content, true
			}
		}
		if base, hasBase := ep.baselines[f]; hasBase {
			if !haveAfter {
				continue
			}
			if stripCommentsAndWhitespace(f, base.Content) != stripCommentsAndWhitespace(f, after) {
				return true
			}
			continue
		}
		// No pre-edit baseline was observed (for example, a harness that emits only post-edit events on a helper file
		// not named in the error output): accept non-empty code content when it was not reverted to its first snap.
		if haveAfter && stripCommentsAndWhitespace(f, after) != "" {
			return true
		}
	}
	return false
}

// isDocOnlyFile reports whether rel is a plain documentation file whose edits do not fix code failures unless the
// failure itself named that file.
func isDocOnlyFile(rel string) bool {
	switch strings.ToLower(filepath.Ext(rel)) {
	case ".md", ".markdown", ".txt", ".rst", ".adoc":
		return true
	}
	return false
}

// stripCommentsAndWhitespace normalizes source text by removing comments (respecting string literals) and collapsing
// blank lines and leading/trailing whitespace on every line, so comment-only and formatting-only edits compare equal.
func stripCommentsAndWhitespace(rel, src string) string {
	hashComments := usesHashComments(rel)
	dashComments := usesDashComments(rel)
	var b strings.Builder
	b.Grow(len(src))
	var quote byte
	inBlock := false
	inLine := false
	for i := 0; i < len(src); i++ {
		c := src[i]
		next := byte(0)
		if i+1 < len(src) {
			next = src[i+1]
		}
		switch {
		case inLine:
			if c == '\n' {
				inLine = false
				b.WriteByte('\n')
			}
		case inBlock:
			if c == '*' && next == '/' {
				inBlock = false
				i++
			}
		case quote != 0:
			b.WriteByte(c)
			if c == '\\' && quote != '`' && i+1 < len(src) {
				i++
				b.WriteByte(src[i])
			} else if c == quote {
				quote = 0
			}
		default:
			if c == '"' || c == '\'' || c == '`' {
				quote = c
				b.WriteByte(c)
				continue
			}
			if !hashComments && c == '/' && next == '/' {
				inLine = true
				i++
				continue
			}
			if !hashComments && c == '/' && next == '*' {
				inBlock = true
				i++
				continue
			}
			if hashComments && c == '#' {
				inLine = true
				continue
			}
			if dashComments && c == '-' && next == '-' {
				inLine = true
				i++
				continue
			}
			b.WriteByte(c)
		}
	}
	var lines []string
	for line := range strings.SplitSeq(b.String(), "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			lines = append(lines, trimmed)
		}
	}
	return strings.Join(lines, "\n")
}

// usesHashComments reports whether rel uses '#' for line comments.
func usesHashComments(rel string) bool {
	base := strings.ToLower(filepath.Base(rel))
	if base == "makefile" || base == "dockerfile" {
		return true
	}
	switch strings.ToLower(filepath.Ext(rel)) {
	case ".py", ".sh", ".bash", ".zsh", ".rb", ".pl", ".yaml", ".yml", ".toml", ".r", ".mk", ".conf", ".ini", ".tf":
		return true
	}
	return false
}

// usesDashComments reports whether rel uses '--' for line comments.
func usesDashComments(rel string) bool {
	switch strings.ToLower(filepath.Ext(rel)) {
	case ".sql", ".lua", ".hs", ".elm":
		return true
	}
	return false
}

// encodeEpisodeRecord marshals ep into a store.EpisodeRecord for SQLite persistence.
func encodeEpisodeRecord(sessionID string, ep *episode) model.EpisodeRecord {
	body, _ := json.Marshal(persistedEpisode{
		Command:         ep.command,
		Sig:             ep.sig,
		Touched:         ep.touched,
		DeadEnds:        ep.deadEnds,
		Baselines:       ep.baselines,
		Trails:          ep.trails,
		EditedAfterFail: ep.editedAfterFail,
	})
	return model.EpisodeRecord{
		SessionID: sessionID,
		Command:   ep.command,
		UpdatedAt: ep.lastSeen.UTC(),
		Body:      body,
	}
}

// decodeEpisodeRecord unmarshals a persisted EpisodeRecord back into a live episode.
func decodeEpisodeRecord(rec model.EpisodeRecord) (*episode, bool) {
	var p persistedEpisode
	if err := json.Unmarshal(rec.Body, &p); err != nil || p.Command == "" {
		return nil, false
	}
	baselines := p.Baselines
	if baselines == nil {
		baselines = make(map[string]fileBaseline)
	}
	trails := p.Trails
	if trails == nil {
		trails = make(map[string]*fileTrail)
	}
	trailBytes := 0
	for _, tr := range trails {
		if tr == nil {
			continue
		}
		for _, snap := range tr.Snaps {
			trailBytes += len(snap.Content)
		}
	}
	return &episode{
		command:         p.Command,
		sig:             p.Sig,
		touched:         p.Touched,
		deadEnds:        p.DeadEnds,
		baselines:       baselines,
		trails:          trails,
		trailBytes:      trailBytes,
		editedAfterFail: p.EditedAfterFail,
		lastSeen:        rec.UpdatedAt,
	}, true
}

// attachTouched records file as touched by an edit, keeping the first maxTouchedFiles distinct paths.
func (ep *episode) attachTouched(file string) {
	if len(ep.touched) >= maxTouchedFiles || slices.Contains(ep.touched, file) {
		return
	}
	ep.touched = append(ep.touched, file)
}

// observe records content as the newest state of file. When content equals an earlier snapshot of the file,
// the edits made since that snapshot were undone, and the undone hunk becomes a dead end.
func (ep *episode) observe(file, content string) {
	tr, ok := ep.trails[file]
	if !ok {
		tr = &fileTrail{}
		ep.trails[file] = tr
	}
	if tr.Disabled {
		return
	}
	if len(content) > maxSnapshotBytes {
		ep.disable(tr)
		return
	}
	hash := contentHash(content)
	if n := len(tr.Snaps); n > 0 {
		if tr.Snaps[n-1].Hash == hash {
			return
		}
		for i := n - 2; i >= 0; i-- {
			if tr.Snaps[i].Hash != hash {
				continue
			}
			ep.addDeadEnd(undoneHunk(file, tr.Snaps[i].Content, tr.Snaps[n-1].Content))
			ep.releaseSnapshots(tr, i+1)
			return
		}
	}
	ep.pushSnapshot(tr, snapshot{Hash: hash, Content: content})
}

// pushSnapshot appends snap to tr. The oldest snapshots of tr are dropped first to respect the per-file and
// per-episode budgets. A snapshot that still cannot fit disables the trail.
func (ep *episode) pushSnapshot(tr *fileTrail, snap snapshot) {
	size := len(snap.Content)
	for len(tr.Snaps) > 0 && (len(tr.Snaps) >= maxTrailSnapshots || ep.trailBytes+size > maxTrailBytes) {
		ep.trailBytes -= len(tr.Snaps[0].Content)
		tr.Snaps = tr.Snaps[1:]
	}
	if ep.trailBytes+size > maxTrailBytes {
		ep.disable(tr)
		return
	}
	tr.Snaps = append(tr.Snaps, snap)
	ep.trailBytes += size
}

// releaseSnapshots keeps the first keep snapshots of tr and releases the rest from the episode budget.
func (ep *episode) releaseSnapshots(tr *fileTrail, keep int) {
	for _, s := range tr.Snaps[keep:] {
		ep.trailBytes -= len(s.Content)
	}
	tr.Snaps = tr.Snaps[:keep]
}

// disable stops tracking a file in this episode and releases its snapshots.
func (ep *episode) disable(tr *fileTrail) {
	ep.releaseSnapshots(tr, 0)
	tr.Disabled = true
}

// addDeadEnd records one undone attempt, keeping the first maxDeadEnds distinct entries.
func (ep *episode) addDeadEnd(text string) {
	if text == "" || len(ep.deadEnds) >= maxDeadEnds || slices.Contains(ep.deadEnds, text) {
		return
	}
	ep.deadEnds = append(ep.deadEnds, text)
}

// undoneHunk describes an undone attempt. It lists the lines of the reverted content that the restored content
// lacks (added by the attempt) and the lines of the restored content that the reverted content lacks (removed
// by the attempt). It returns "" when only whitespace differs.
func undoneHunk(file, restored, reverted string) string {
	added := lineDiff(reverted, restored)
	removed := lineDiff(restored, reverted)
	if len(added) == 0 && len(removed) == 0 {
		return ""
	}
	text := fmt.Sprintf("%s undone attempt: added %s; removed %s", file, joinHunkLines(added), joinHunkLines(removed))
	return truncateRunes(text, maxDeadEndRunes)
}

// lineDiff returns the distinct non-blank trimmed lines of from that do not occur in against, in order.
func lineDiff(from, against string) []string {
	have := make(map[string]struct{})
	for line := range strings.SplitSeq(against, "\n") {
		have[strings.TrimSpace(line)] = struct{}{}
	}
	seen := make(map[string]struct{})
	var out []string
	for line := range strings.SplitSeq(from, "\n") {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		if _, ok := have[t]; ok {
			continue
		}
		if _, dup := seen[t]; dup {
			continue
		}
		seen[t] = struct{}{}
		out = append(out, t)
	}
	return out
}

// joinHunkLines joins the first two lines, each cut to 80 runes, or reports that nothing remains.
func joinHunkLines(lines []string) string {
	if len(lines) == 0 {
		return "nothing"
	}
	parts := make([]string, 0, 2)
	for _, line := range lines[:min(len(lines), 2)] {
		parts = append(parts, truncateRunes(line, 80))
	}
	return strings.Join(parts, " | ")
}

// contentHash returns a short digest of content for snapshot comparison.
func contentHash(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:8])
}

// passCache keeps the scrubbed, bounded output of the last passing run of each normalized command. It is safe
// for concurrent use.
type passCache struct {
	mu      sync.Mutex
	ttl     time.Duration
	now     func() time.Time
	entries map[passKey]passEntry
}

// passEntry is one cached passing output and the time it was recorded.
type passEntry struct {
	output string
	at     time.Time
}

// newPassCache returns an empty pass cache whose entries expire after ttl.
func newPassCache(ttl time.Duration, now func() time.Time) *passCache {
	return &passCache{ttl: ttl, now: now, entries: make(map[passKey]passEntry)}
}

// put stores output as the last passing run of key. When the cache is full and key is new, the oldest entry is evicted.
func (c *passCache) put(key passKey, output string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	c.expireLocked(now)
	if _, ok := c.entries[key]; !ok && len(c.entries) >= maxPassEntries {
		c.evictOldestLocked()
	}
	c.entries[key] = passEntry{output: boundOutput(output), at: now}
}

// get returns the last passing output of key when it is cached and not expired.
func (c *passCache) get(key passKey) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.expireLocked(c.now())
	e, ok := c.entries[key]
	return e.output, ok
}

// clear drops every entry.
func (c *passCache) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.entries)
}

// expireLocked removes the entries older than the cache's ttl. The caller holds c.mu.
func (c *passCache) expireLocked(now time.Time) {
	for key, e := range c.entries {
		if now.Sub(e.at) > c.ttl {
			delete(c.entries, key)
		}
	}
}

// evictOldestLocked removes the entry recorded earliest. The caller holds c.mu.
func (c *passCache) evictOldestLocked() {
	var oldestKey passKey
	var oldest time.Time
	first := true
	for key, e := range c.entries {
		if first || e.at.Before(oldest) {
			oldestKey, oldest, first = key, e.at, false
		}
	}
	if !first {
		delete(c.entries, oldestKey)
	}
}

// boundOutput returns the whole leading lines of text that fit in maxPassOutputBytes.
func boundOutput(text string) string {
	if len(text) <= maxPassOutputBytes {
		return text
	}
	cut := strings.LastIndexByte(text[:maxPassOutputBytes], '\n')
	if cut < 0 {
		return ""
	}
	return text[:cut]
}
