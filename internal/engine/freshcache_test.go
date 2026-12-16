package engine

import (
	"fmt"
	"testing"
	"time"

	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/repoid"
)

func TestVerdictCacheExpiresEntriesAfterTheTTL(t *testing.T) {
	cache := newVerdictCache()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	key := verdictKey{root: "/repo", head: "h1", fix: "f1", inputs: "i1"}
	cache.put(key, cachedVerdict{fresh: model.FreshnessDrifted, reason: "changed", at: now})

	if v, ok := cache.get(key, now.Add(time.Second)); !ok || v.fresh != model.FreshnessDrifted || v.reason != "changed" {
		t.Fatalf("lookup inside the TTL = %+v, %v, want the drifted verdict", v, ok)
	}
	if _, ok := cache.get(key, now.Add(freshnessTTL)); ok {
		t.Fatal("verdict still served at the TTL boundary")
	}
}

func TestVerdictCacheKeysSeparateHeadFixAndInputs(t *testing.T) {
	cache := newVerdictCache()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	base := verdictKey{root: "/repo", head: "h1", fix: "f1", inputs: "i1"}
	cache.put(base, cachedVerdict{fresh: model.FreshnessFresh, at: now})

	others := []verdictKey{
		{root: "/repo", head: "h2", fix: "f1", inputs: "i1"},
		{root: "/repo", head: "h1", fix: "f2", inputs: "i1"},
		{root: "/repo", head: "h1", fix: "f1", inputs: "i2"},
		{root: "/other", head: "h1", fix: "f1", inputs: "i1"},
	}
	for _, other := range others {
		if _, ok := cache.get(other, now); ok {
			t.Fatalf("verdict for %+v served from a different key", other)
		}
	}
}

func TestVerdictCacheStaysBoundedAndKeepsNewestEntries(t *testing.T) {
	cache := newVerdictCache()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range freshnessCacheMax + 50 {
		cache.put(verdictKey{root: "/repo", inputs: fmt.Sprint(i)}, cachedVerdict{fresh: model.FreshnessFresh, at: now.Add(time.Duration(i) * time.Millisecond)})
	}
	if n := len(cache.items); n > freshnessCacheMax {
		t.Fatalf("cache holds %d verdicts, want at most %d", n, freshnessCacheMax)
	}
	newest := verdictKey{root: "/repo", inputs: fmt.Sprint(freshnessCacheMax + 49)}
	if _, ok := cache.get(newest, now.Add(time.Second)); !ok {
		t.Fatal("newest verdict was evicted while older ones were kept")
	}
}

func TestFreshnessInputsDependOnAnchorsAndFreshness(t *testing.T) {
	card := model.Card{Provenance: model.Provenance{Freshness: model.FreshnessFresh}}
	anchors := []model.Anchor{{Role: model.AnchorFix, Path: "pkg/a.go", LineHash: "h"}}
	base := freshnessInputs(card, anchors)
	if base != freshnessInputs(card, anchors) {
		t.Fatal("freshnessInputs is not deterministic")
	}
	if base == freshnessInputs(card, []model.Anchor{{Role: model.AnchorFix, Path: "pkg/b.go", LineHash: "h"}}) {
		t.Fatal("different anchor paths share a freshness input digest")
	}
	stale := card
	stale.Provenance.Freshness = model.FreshnessStale
	if base == freshnessInputs(stale, anchors) {
		t.Fatal("different freshness states share a freshness input digest")
	}
}

func TestRepoHeadNamesTheCommitInAGitRepository(t *testing.T) {
	ws := newGitWorkspace(t)
	writeFile(t, ws, "pkg/head.go", "package pkg\n")
	head := commitAll(t, ws, "head commit")
	ident, err := repoid.Resolve(t.Context(), ws)
	if err != nil {
		t.Fatalf("repoid.Resolve: %v", err)
	}
	svc := newTestService(t)
	if got := svc.repoHead(t.Context(), ident); got != head {
		t.Fatalf("repoHead = %q, want %q", got, head)
	}
}
