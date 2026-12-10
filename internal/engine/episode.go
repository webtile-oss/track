// Package engine implements the Webtile Track backend. This file tracks open fail episodes per
// repository, session, and normalized command, the file snapshots that reveal undone edits, and the
// last passing output of each command for pass/fail differencing.
package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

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

// passKey identifies the last passing output of one normalized command in one repository.
type passKey struct {
	repoID  string
	command string
}

// snapshot is the content of one file at one observation during an episode.
type snapshot struct {
	hash    string
	content string
}

// fileTrail is the ordered content history of one file within one episode. Consecutive snapshots never
// repeat content, so a return to an earlier snapshot is a revert.
type fileTrail struct {
	snaps    []snapshot
	disabled bool
}

// episode is one open fail run and the edits made while it stayed open.
type episode struct {
	command         string
	sig             signature.Extracted
	touched         []string
	deadEnds        []string
	trails          map[string]*fileTrail
	trailBytes      int
	editedAfterFail bool
	lastSeen        time.Time
}

// fileSample is the observed content of one repository-relative file. readable is false when the file is
// missing, not a regular file, or larger than maxSnapshotBytes.
type fileSample struct {
	path     string
	content  string
	readable bool
}

// episodeTracker holds the open fail episodes. An episode expires after ttl without activity. It is safe for concurrent use.
type episodeTracker struct {
	mu       sync.Mutex
	ttl      time.Duration
	now      func() time.Time
	episodes map[episodeKey]*episode
}

// newEpisodeTracker returns an empty tracker whose episodes expire after ttl of inactivity.
func newEpisodeTracker(ttl time.Duration, now func() time.Time) *episodeTracker {
	return &episodeTracker{ttl: ttl, now: now, episodes: make(map[episodeKey]*episode)}
}

// failed opens the episode for key, or refreshes its fingerprint when it is already open. The latest failing
// run is the one that a later passing run must match.
func (t *episodeTracker) failed(key episodeKey, sig signature.Extracted) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	t.expireLocked(now)
	ep, ok := t.episodes[key]
	if !ok {
		if len(t.episodes) >= maxEpisodes {
			t.evictLeastRecentLocked()
		}
		ep = &episode{command: key.command, trails: make(map[string]*fileTrail)}
		t.episodes[key] = ep
	}
	ep.sig = sig
	ep.lastSeen = now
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
// those episodes as edited after failure and attaches the touched files. Both kinds of observation record the
// readable file contents in the episode trails, so that a later revert can be recognized.
func (t *episodeTracker) touch(repoID, sessionID string, edit bool, samples []fileSample) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	t.expireLocked(now)
	for key, ep := range t.episodes {
		if key.repoID != repoID || key.sessionID != sessionID {
			continue
		}
		ep.lastSeen = now
		for _, sample := range samples {
			if edit {
				ep.attachTouched(sample.path)
			}
			if sample.readable {
				ep.observe(sample.path, sample.content)
			}
		}
		if edit {
			ep.editedAfterFail = true
		}
	}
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

// clear drops every episode.
func (t *episodeTracker) clear() {
	t.mu.Lock()
	defer t.mu.Unlock()
	clear(t.episodes)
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
	if tr.disabled {
		return
	}
	if len(content) > maxSnapshotBytes {
		ep.disable(tr)
		return
	}
	hash := contentHash(content)
	if n := len(tr.snaps); n > 0 {
		if tr.snaps[n-1].hash == hash {
			return
		}
		for i := n - 2; i >= 0; i-- {
			if tr.snaps[i].hash != hash {
				continue
			}
			ep.addDeadEnd(undoneHunk(file, tr.snaps[i].content, tr.snaps[n-1].content))
			ep.releaseSnapshots(tr, i+1)
			return
		}
	}
	ep.pushSnapshot(tr, snapshot{hash: hash, content: content})
}

// pushSnapshot appends snap to tr. The oldest snapshots of tr are dropped first to respect the per-file and
// per-episode budgets. A snapshot that still cannot fit disables the trail.
func (ep *episode) pushSnapshot(tr *fileTrail, snap snapshot) {
	size := len(snap.content)
	for len(tr.snaps) > 0 && (len(tr.snaps) >= maxTrailSnapshots || ep.trailBytes+size > maxTrailBytes) {
		ep.trailBytes -= len(tr.snaps[0].content)
		tr.snaps = tr.snaps[1:]
	}
	if ep.trailBytes+size > maxTrailBytes {
		ep.disable(tr)
		return
	}
	tr.snaps = append(tr.snaps, snap)
	ep.trailBytes += size
}

// releaseSnapshots keeps the first keep snapshots of tr and releases the rest from the episode budget.
func (ep *episode) releaseSnapshots(tr *fileTrail, keep int) {
	for _, s := range tr.snaps[keep:] {
		ep.trailBytes -= len(s.content)
	}
	tr.snaps = tr.snaps[:keep]
}

// disable stops tracking a file in this episode and releases its snapshots.
func (ep *episode) disable(tr *fileTrail) {
	ep.releaseSnapshots(tr, 0)
	tr.disabled = true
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
