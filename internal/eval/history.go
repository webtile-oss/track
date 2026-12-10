package eval

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/webtile-oss/track/internal/classifier"
	"github.com/webtile-oss/track/internal/freshness"
	"github.com/webtile-oss/track/internal/miner"
	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/repoid"
	"github.com/webtile-oss/track/internal/store"
)

// historyWindow is the number of non-merge commits the history suite reads, newest first.
const historyWindow = 200

// Output limits for the history suite's git commands. They match the limits the miner applies to the same reads.
const (
	historyLogLimit   = 32 << 20
	historyPatchLimit = 4 << 20
)

// History is suite (c): Pattern Card field coverage over the workspace's git history.
type History struct {
	NotMeasured string `json:"not_measured,omitempty"`
	Workload    string `json:"workload"`
	Method      string `json:"method"`
	// Window is the commit window the suite read.
	Window int `json:"window_commits"`
	// Commits is the number of non-merge commits in the window.
	Commits int `json:"commits_scanned"`
	// FixCommits is the number of fix commits that reached card construction.
	FixCommits int `json:"fix_commits_mined"`
	// Skipped counts fix commits without a usable production or test change.
	Skipped int `json:"fix_commits_skipped"`
	// Cards is the number of mined cards stored. Deduplicated counts commits merged into a card that already held their patch ID.
	Cards        int `json:"cards_stored"`
	Deduplicated int `json:"cards_deduplicated"`
	Quarantined  int `json:"cards_quarantined"`
	// FieldCoverage is computed over the stored cards.
	FieldCoverage Coverage           `json:"field_coverage"`
	ByLanguage    []LanguageCoverage `json:"by_language,omitempty"`
	// Repeats groups commits by patch identity, independently of the miner.
	Repeats Repeats `json:"repeated_patches"`
	// RepeatRetrieval states whether a repeated-patch retrieval case was measured, and why not when it was not.
	RepeatRetrieval string `json:"repeated_patch_retrieval"`
}

// Coverage holds the shares of stored cards that carry each field the history suite measures.
type Coverage struct {
	// FixTemplate is the share whose category names a classifier fix template: not general_fix and not test_only.
	FixTemplate Ratio `json:"matched_fix_template"`
	// DeadEnds is the share with at least one dead end.
	DeadEnds Ratio `json:"non_empty_dead_ends"`
	// Inducing is the share with an explicit inducing commit.
	Inducing Ratio `json:"explicit_inducing_commit"`
}

// LanguageCoverage is Coverage for the cards of one language. A card's language comes from the extension of its first
// anchored file.
type LanguageCoverage struct {
	Language string   `json:"language"`
	Cards    int      `json:"cards"`
	Coverage Coverage `json:"coverage"`
}

// Repeats describes the commits that share a patch identity in the window.
type Repeats struct {
	// Groups counts patch IDs carried by two or more commits that keep a production or test change.
	Groups int `json:"groups"`
	// Commits counts the commits in those groups.
	Commits int `json:"commits_in_groups"`
	// Collapsed counts groups in which exactly one stored card carries the patch ID.
	Collapsed int `json:"collapsed_to_one_card"`
	// NoCard counts groups with no stored card: none of their commits was mined as a fix.
	NoCard int `json:"no_card"`
	// Split counts groups with more than one stored card carrying the patch ID.
	Split int `json:"more_than_one_card"`
	// Unreadable counts commits whose diff git could not produce, so they joined no group.
	Unreadable int `json:"commits_unreadable"`
}

// runHistory mines the workspace's history into a temporary store and measures the cards it stores. A workspace
// outside git, or with no commits, reports that it was not measured.
func runHistory(ctx context.Context, ident repoid.Identity, scratch string) (*History, error) {
	h := &History{
		Workload: fmt.Sprintf("git history of %s: up to %d non-merge commits, newest first", ident.Root, historyWindow),
		Method: "miner.MineGit writes mined Pattern Cards into a temporary store, never the live database. Coverage counts " +
			"the stored cards: a matched fix template has a classifier category other than general_fix or test_only; dead " +
			"ends and the inducing commit are read from the card. Repeats are grouped independently of the miner: each " +
			"commit in the window is diffed with git show and classified with classifier.AnalyzeDiff, and commits that share " +
			"a patch ID with a kept production or test change form a group. A group collapses when exactly one stored card " +
			"carries its patch ID. Repeated-patch retrieval is not measured here: git history carries no failing output, and " +
			"the miner merges a repeated patch into the card it already has, so a held-out repeat cannot be built from it.",
		Window: historyWindow,
	}
	if !ident.IsGit {
		h.NotMeasured = "workspace is not inside a git work tree"
		return h, nil
	}
	shas, err := windowCommits(ctx, ident.Root)
	if err != nil {
		return nil, err
	}
	if len(shas) == 0 {
		h.NotMeasured = "the workspace has no non-merge commits"
		return h, nil
	}

	st, err := store.Open(ctx, filepath.Join(scratch, "history.db"), store.Options{})
	if err != nil {
		return nil, fmt.Errorf("open history store: %w", err)
	}
	res, mineErr := miner.MineGit(ctx, ident.Root, st, miner.GitOptions{MaxCommits: historyWindow})
	cards, listErr := st.ListCards(ctx, model.CardFilter{Limit: 1000, IncludeStale: true})
	if err := errors.Join(mineErr, listErr, st.Close()); err != nil {
		return nil, fmt.Errorf("mine history: %w", err)
	}

	h.Commits = res.CommitsScanned
	h.FixCommits = res.FixCommits
	h.Skipped = res.Skipped
	h.Cards = len(cards)
	h.Deduplicated = res.CardsDeduped
	h.Quarantined = res.Quarantined
	h.FieldCoverage = coverage(cards)
	h.ByLanguage = languageCoverage(cards)

	groups, unreadable, err := patchGroups(ctx, ident.Root, shas)
	if err != nil {
		return nil, err
	}
	h.Repeats = classifyRepeats(groups, cards)
	h.Repeats.Unreadable = unreadable
	if h.Repeats.Groups == 0 {
		h.RepeatRetrieval = "0 repeated patch IDs in this window, so no repeated-patch retrieval case exists"
	} else {
		h.RepeatRetrieval = "not measured: no failing output exists for the repeats in git history"
	}
	return h, nil
}

// windowCommits returns the SHAs of the non-merge commits in the window, newest first. A repository with no commits
// has none.
func windowCommits(ctx context.Context, root string) ([]string, error) {
	if _, err := freshness.RunGit(ctx, root, 0, historyLogLimit, "rev-parse", "--verify", "--quiet", "HEAD"); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, nil
	}
	out, err := freshness.RunGit(ctx, root, 0, historyLogLimit,
		"log", "--no-merges", "-n", strconv.Itoa(historyWindow), "--format=%H")
	if err != nil {
		return nil, fmt.Errorf("list commits: %w", err)
	}
	return strings.Fields(string(out)), nil
}

// patchGroups returns the commits of shas that keep a production or test change, grouped by patch ID. A commit that git
// cannot show is counted in unreadable and joins no group. Other commits without a patch ID or without kept files are not
// counted.
func patchGroups(ctx context.Context, root string, shas []string) (map[string][]string, int, error) {
	groups := make(map[string][]string)
	unreadable := 0
	for _, sha := range shas {
		out, err := freshness.RunGit(ctx, root, 0, historyPatchLimit,
			"show", "--format=", "--no-color", "--no-ext-diff", "--no-renames", "-p", sha)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, 0, ctxErr
			}
			unreadable++
			continue
		}
		a := classifier.AnalyzeDiff(string(out))
		if a.PatchID == "" || (len(a.ProdFiles) == 0 && len(a.TestFiles) == 0) {
			continue
		}
		groups[a.PatchID] = append(groups[a.PatchID], sha)
	}
	return groups, unreadable, nil
}

// classifyRepeats counts the groups of commits that share a patch ID, and how the stored cards hold them.
func classifyRepeats(groups map[string][]string, cards []model.Card) Repeats {
	byPatch := make(map[string]int)
	for _, c := range cards {
		if c.Provenance.PatchID != "" {
			byPatch[c.Provenance.PatchID]++
		}
	}
	var r Repeats
	for _, patchID := range slices.Sorted(maps.Keys(groups)) {
		shas := groups[patchID]
		if len(shas) < 2 {
			continue
		}
		r.Groups++
		r.Commits += len(shas)
		switch n := byPatch[patchID]; n {
		case 0:
			r.NoCard++
		case 1:
			r.Collapsed++
		default:
			r.Split++
		}
	}
	return r
}

// coverage returns the field coverage of cards.
func coverage(cards []model.Card) Coverage {
	var template, deadEnds, inducing int
	for _, c := range cards {
		if isFixTemplate(c.Signature.Category) {
			template++
		}
		if len(c.DeadEnds) > 0 {
			deadEnds++
		}
		if c.Provenance.InducingCommit != "" {
			inducing++
		}
	}
	return Coverage{
		FixTemplate: newRatio(template, len(cards)),
		DeadEnds:    newRatio(deadEnds, len(cards)),
		Inducing:    newRatio(inducing, len(cards)),
	}
}

// isFixTemplate reports whether category names a fix template of the classifier catalog.
func isFixTemplate(category string) bool {
	return category != "" && category != classifier.CategoryGeneralFix && category != classifier.CategoryTestOnly
}

// languageCoverage returns the coverage of cards grouped by language, in language order.
func languageCoverage(cards []model.Card) []LanguageCoverage {
	byLang := make(map[string][]model.Card)
	for _, c := range cards {
		lang := languageOf(c)
		byLang[lang] = append(byLang[lang], c)
	}
	out := make([]LanguageCoverage, 0, len(byLang))
	for _, lang := range slices.Sorted(maps.Keys(byLang)) {
		group := byLang[lang]
		out = append(out, LanguageCoverage{Language: lang, Cards: len(group), Coverage: coverage(group)})
	}
	return out
}

// languageOf returns the language of a card from the extension of its first anchored file.
func languageOf(c model.Card) string {
	if len(c.Signature.Files) == 0 {
		return "none"
	}
	switch path.Ext(c.Signature.Files[0]) {
	case ".go":
		return "go"
	case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs":
		return "typescript/javascript"
	case ".py":
		return "python"
	case ".rs":
		return "rust"
	}
	return "other"
}
