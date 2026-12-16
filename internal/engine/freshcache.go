// Package engine implements the Webtile Track backend. This file caches the freshness verdicts of
// retrieved cards for a few seconds, so that one lookup over several candidates does not repeat the git
// subprocesses of the same card, and it reads the HEAD commit that keys those verdicts.
package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"sync"
	"time"

	"github.com/webtile-oss/track/internal/freshness"
	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/repoid"
)

// Freshness cache bounds. A verdict stays valid for freshnessTTL, so an uncommitted edit can take up to that long
// to change a verdict. A new commit does not wait: it changes the HEAD that keys every verdict.
const (
	freshnessTTL      = 10 * time.Second
	freshnessCacheMax = 256
	// headOutputBytes bounds the output of the HEAD lookup, which is one commit name.
	headOutputBytes = 1 << 10
)

// verdictKey identifies one freshness verdict. The verdict depends on the repository root, the commit HEAD names, the
// card's fix commit, and the card fields and anchors that freshness reads (inputs). Two cards share a verdict only when
// all of these are equal.
type verdictKey struct {
	root   string
	head   string
	fix    string
	inputs string
}

// cachedVerdict is one freshness verdict and the time it was computed.
type cachedVerdict struct {
	fresh  model.Freshness
	reason string
	at     time.Time
}

// verdictCache is a bounded map of freshness verdicts that expire after freshnessTTL. It is safe for concurrent use.
type verdictCache struct {
	mu    sync.Mutex
	items map[verdictKey]cachedVerdict
}

// newVerdictCache returns an empty verdict cache.
func newVerdictCache() *verdictCache {
	return &verdictCache{items: make(map[verdictKey]cachedVerdict)}
}

// get returns the verdict for key when one was computed less than freshnessTTL before now.
func (c *verdictCache) get(key verdictKey, now time.Time) (cachedVerdict, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.items[key]
	if !ok || now.Sub(v.at) >= freshnessTTL {
		return cachedVerdict{}, false
	}
	return v, true
}

// put stores the verdict for key, computed at now. When the cache is full it first drops expired verdicts and then
// the oldest ones.
func (c *verdictCache) put(key verdictKey, v cachedVerdict) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.items[key]; !exists && len(c.items) >= freshnessCacheMax {
		c.makeRoomLocked(v.at)
	}
	c.items[key] = v
}

// makeRoomLocked drops the verdicts that expired by now, then the oldest verdicts, until one more entry fits under
// freshnessCacheMax. The caller holds c.mu.
func (c *verdictCache) makeRoomLocked(now time.Time) {
	for key, v := range c.items {
		if now.Sub(v.at) >= freshnessTTL {
			delete(c.items, key)
		}
	}
	for len(c.items) >= freshnessCacheMax {
		var oldest verdictKey
		var oldestAt time.Time
		first := true
		for key, v := range c.items {
			if first || v.at.Before(oldestAt) {
				oldest, oldestAt, first = key, v.at, false
			}
		}
		delete(c.items, oldest)
	}
}

// repoHead returns the commit that HEAD names in ident, or "" when ident is not a git work tree with a commit.
// It reads .git/HEAD and ref files directly in Go first so hook calls never pay a git subprocess fork, falling back
// to git rev-parse only for layouts the file reader does not handle.
func (s *Service) repoHead(ctx context.Context, ident repoid.Identity) string {
	if !ident.IsGit {
		return ""
	}
	if ident.GitDir != "" && ident.CommonDir != "" {
		if sha, ok := repoid.ReadHead(ident.GitDir, ident.CommonDir); ok {
			return sha
		}
	}
	out, err := freshness.RunGit(ctx, ident.Root, s.cfg.GitTimeout, headOutputBytes, "rev-parse", "--verify", "--quiet", "HEAD")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// freshnessOf returns the freshness verdict of card for ident, reusing a cached verdict for the same repository root,
// head, fix commit, and inputs. Passing head directly to CheckCardAt avoids spawning git rev-parse.
func (s *Service) freshnessOf(ctx context.Context, ident repoid.Identity, head string, card model.Card, anchors []model.Anchor) (model.Freshness, string) {
	key := verdictKey{root: ident.Root, head: head, fix: card.Provenance.FixCommit, inputs: freshnessInputs(card, anchors)}
	now := s.now()
	if v, ok := s.verdicts.get(key, now); ok {
		return v.fresh, v.reason
	}
	fresh, reason := s.checker.CheckCardAt(ctx, ident.Root, head, ident.IsGit && head != "", card, anchors)
	if ctx.Err() == nil {
		s.verdicts.put(key, cachedVerdict{fresh: fresh, reason: reason, at: now})
	}
	return fresh, reason
}

// freshnessInputs digests the card fields and anchors that a freshness verdict reads. Hashing keeps the cache key
// small whatever the anchor count.
func freshnessInputs(card model.Card, anchors []model.Anchor) string {
	var b strings.Builder
	b.WriteString(string(card.Provenance.Freshness))
	b.WriteByte(0)
	b.WriteString(card.Provenance.DriftReason)
	for _, a := range anchors {
		b.WriteByte(0)
		b.WriteString(string(a.Role))
		b.WriteByte(0)
		b.WriteString(a.Path)
		b.WriteByte(0)
		b.WriteString(a.LineHash)
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}
