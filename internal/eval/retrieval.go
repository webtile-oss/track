package eval

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"path/filepath"
	"slices"

	"github.com/webtile-oss/track/internal/config"
	"github.com/webtile-oss/track/internal/engine"
	"github.com/webtile-oss/track/internal/model"
)

// distractorCount is the number of generated cards recorded beside the seeded families.
const distractorCount = 30

// retrievalLimit is the number of cards requested per repeat, so that Recall@3 and the reciprocal rank can be read.
const retrievalLimit = 10

// Retrieval is suite (b): retrieval of the recorded card for a repeat of its failure.
type Retrieval struct {
	NotMeasured string `json:"not_measured,omitempty"`
	Workload    string `json:"workload"`
	Method      string `json:"method"`
	// SeededFamilies counts the recorded families whose card is the ground truth for their repeats.
	SeededFamilies int `json:"seeded_families"`
	// Distractors counts the generated cards that share the store and rank against the families.
	Distractors int `json:"distractor_cards"`
	// StoreCards is the active card count before the queries.
	StoreCards int `json:"store_active_cards"`
	// StoreUnchanged reports that the active card count was the same after every query.
	StoreUnchanged bool `json:"store_unchanged_by_queries"`
	// IdenticalToRecorded counts repeats whose rendering equals the recorded rendering. It must stay zero.
	IdenticalToRecorded int `json:"repeats_identical_to_recorded"`
	// Excluded names the families left out of the queries, with the reason.
	Excluded []string `json:"excluded_at_seed,omitempty"`
	Queries  int      `json:"repeats"`
	// AnsweredNone counts repeats for which the lookup returned status none.
	AnsweredNone Ratio        `json:"answered_none"`
	RecallAt1    Ratio        `json:"recall_at_1"`
	RecallAt3    Ratio        `json:"recall_at_3"`
	MRR          float64      `json:"mrr"`
	Occurrences  []Occurrence `json:"occurrences"`
}

// Occurrence is the retrieval result for one kind of repeat.
type Occurrence struct {
	Kind      string  `json:"kind"`
	Queries   int     `json:"repeats"`
	RecallAt1 Ratio   `json:"recall_at_1"`
	RecallAt3 Ratio   `json:"recall_at_3"`
	MRR       float64 `json:"mrr"`
}

// Silence is suite (b) on the hook side: whether failures that no card describes return anything.
type Silence struct {
	NotMeasured string `json:"not_measured,omitempty"`
	Workload    string `json:"workload"`
	Method      string `json:"method"`
	// Silent counts unseen failures that returned status none with zero cards. The UnseenSilenceRate is its value.
	Silent Ratio `json:"silent"`
	// Found lists the unseen failures that returned at least one card, with the first card's title.
	Found []FoundCase `json:"found_cases,omitempty"`
}

// FoundCase is one unseen failure that returned cards.
type FoundCase struct {
	Case     string `json:"case"`
	Status   string `json:"status"`
	Cards    int    `json:"cards"`
	TopTitle string `json:"top_title"`
}

// occurrence is one way a recorded failure repeats: the checkout the query runs in, and the rendering.
type occurrence struct {
	name string
	ws   string
	v    variant
}

// occurrences returns the three kinds of repeat, all queried from fx. Every repeat differs from the recorded rendering
// in its timestamp, line number, address, and goroutine. The linked worktree repeats also have a different path.
func occurrences(fx fixture) []occurrence {
	return []occurrence{
		{
			name: "same checkout, new run", ws: fx.checkout,
			v: variant{root: fx.checkout, line: 77, stamp: "2026-03-15T08:20:11.004Z", addr: "c00004f2a0", gid: 23},
		},
		{
			name: "linked worktree, new run", ws: fx.worktree,
			v: variant{root: fx.worktree, line: 58, stamp: "2026-03-16T17:45:03.310Z", addr: "c0000a1b40", gid: 33},
		},
		{
			name: "linked worktree, reworded", ws: fx.worktree,
			v: variant{root: fx.worktree, line: 58, stamp: "2026-03-16T17:45:03.310Z", addr: "c0000a1b40", gid: 33, wording: 1},
		},
	}
}

// unseenVariant returns the rendering of an unseen failure printed under root.
func unseenVariant(root string) variant {
	v := baseVariant(root)
	v.stamp = "2026-03-17T06:12:40.771Z"
	v.line = 88
	v.addr = "c00007a9f0"
	v.gid = 23
	return v
}

// hasGit reports whether a git binary is on PATH.
func hasGit() bool {
	_, err := exec.LookPath("git")
	return err == nil
}

// runRetrieval builds the fixture under dir and measures repeat retrieval and unseen silence. Without git on PATH
// both results report that they were not measured.
func runRetrieval(ctx context.Context, dir string) (*Retrieval, *Silence, error) {
	ret := &Retrieval{
		Workload: fmt.Sprintf("%d failure families recorded as Pattern Cards, plus %d generated distractor cards, "+
			"in a fixture checkout with one linked worktree. Repeats: each family in %d kinds. Unseen: 10 failures from "+
			"packages, files, and messages that no card describes.", len(seededFamilies()), distractorCount, len(occurrences(fixture{}))),
		Method: "The engine records each family from its recorded rendering in the checkout (engine.Service.Record, so the " +
			"grounding gate runs). Each repeat is rendered with another timestamp, line, address, and goroutine, and the linked " +
			"worktree repeats also have another checkout path. Some repeats are reworded: their values change. Each repeat is " +
			"queried with engine.Service.Lookup at limit 10. A repeat is never recorded, so the card a hit returns was created " +
			"from the recorded rendering only. Recall@1 and Recall@3 are the shares whose card ranks first or within the top " +
			"three. MRR is the mean reciprocal rank, zero where the card is absent. The repeats are generated by this harness " +
			"and are not captured failures.",
	}
	sil := &Silence{
		Workload: fmt.Sprintf("%d unseen failures from packages, files, and messages that no card describes: Go runtime panic, "+
			"go test -json, go build, Go compiler line, rustc JSON, SARIF, TypeScript, Python traceback, Node.js stack, and "+
			"unstructured make output", len(unseenFamilies())),
		Method: "Each unseen failure is queried with engine.Service.Lookup at the default card limit, as the hook does. " +
			"Silent means status none with zero cards. Found lists the unseen failures that returned cards, with the first card's title. " +
			"The unseen failures are generated by this harness and are not captured failures.",
	}

	if !hasGit() {
		msg := "git is not on PATH, so the fixture checkout and its linked worktree cannot be built"
		ret.NotMeasured, sil.NotMeasured = msg, msg
		return ret, sil, nil
	}

	measured := seededFamilies()
	distractors := distractorFamilies(distractorCount)
	unseen := unseenFamilies()
	fx, err := buildFixture(ctx, dir, fixtureFiles(slices.Concat(measured, distractors)))
	if err != nil {
		return nil, nil, fmt.Errorf("build fixture: %w", err)
	}

	svc := engine.NewService(config.Default(),
		engine.WithDataDir(filepath.Join(dir, "data")),
		engine.WithLogger(slog.New(slog.DiscardHandler)))
	evalErr := evaluateRetrieval(ctx, svc, fx, measured, distractors, unseen, ret, sil)
	if err := errors.Join(evalErr, svc.Close()); err != nil {
		return nil, nil, err
	}
	return ret, sil, nil
}

// evaluateRetrieval records the seeded families and the distractors, queries every repeat, and then queries the unseen
// failures. It fills ret and sil in place.
func evaluateRetrieval(ctx context.Context, svc *engine.Service, fx fixture,
	measured, distractors, unseen []family, ret *Retrieval, sil *Silence,
) error {
	truth := make(map[string]string, len(measured))
	recorded := make(map[string]string, len(measured))
	seed := baseVariant(fx.checkout)
	for _, f := range measured {
		text := f.render(seed)
		recorded[f.label] = text
		resp, err := svc.Record(ctx, model.RecordRequest{
			Workspace:   fx.checkout,
			Title:       f.title,
			ErrorOutput: text,
			RootCause:   f.cause,
			FixPattern:  f.fix,
		})
		if err != nil {
			return fmt.Errorf("record %s: %w", f.label, err)
		}
		switch {
		case resp.Quarantined:
			ret.Excluded = append(ret.Excluded, f.label+": quarantined by injection screening")
		case resp.Deduplicated:
			ret.Excluded = append(ret.Excluded, f.label+": merged into an existing card")
		default:
			truth[f.label] = resp.ID
		}
	}
	for _, f := range distractors {
		resp, err := svc.Record(ctx, model.RecordRequest{
			Workspace:   fx.checkout,
			Title:       f.title,
			ErrorOutput: f.render(seed),
			RootCause:   f.cause,
			FixPattern:  f.fix,
		})
		if err != nil {
			return fmt.Errorf("record %s: %w", f.label, err)
		}
		if !resp.Quarantined && !resp.Deduplicated {
			ret.Distractors++
		}
	}

	before, err := activeCards(ctx, svc, fx.checkout)
	if err != nil {
		return err
	}
	ret.SeededFamilies = len(truth)
	ret.StoreCards = before

	var ranks []int
	var none int
	byKind := make(map[string][]int)
	kinds := occurrences(fx)
	for _, f := range measured {
		id, ok := truth[f.label]
		if !ok {
			continue
		}
		for _, o := range kinds {
			text := f.render(o.v)
			if text == recorded[f.label] {
				ret.IdenticalToRecorded++
			}
			resp, err := svc.Lookup(ctx, model.LookupRequest{Workspace: o.ws, ErrorOutput: text, Limit: retrievalLimit})
			if err != nil {
				return fmt.Errorf("lookup %s (%s): %w", f.label, o.name, err)
			}
			if resp.Status == model.StatusNone {
				none++
			}
			rank := rankOf(resp.Cards, id)
			ranks = append(ranks, rank)
			byKind[o.name] = append(byKind[o.name], rank)
		}
	}

	after, err := activeCards(ctx, svc, fx.checkout)
	if err != nil {
		return err
	}
	ret.StoreUnchanged = before == after
	ret.Queries = len(ranks)
	ret.AnsweredNone = newRatio(none, len(ranks))
	ret.RecallAt1, ret.RecallAt3, ret.MRR = recallAndMRR(ranks)
	for _, o := range kinds {
		r1, r3, mrr := recallAndMRR(byKind[o.name])
		ret.Occurrences = append(ret.Occurrences, Occurrence{
			Kind:      o.name,
			Queries:   len(byKind[o.name]),
			RecallAt1: r1,
			RecallAt3: r3,
			MRR:       mrr,
		})
	}

	return evaluateSilence(ctx, svc, fx, unseen, sil)
}

// evaluateSilence queries each unseen failure at the default card limit and counts the silent answers.
func evaluateSilence(ctx context.Context, svc *engine.Service, fx fixture, unseen []family, sil *Silence) error {
	var silent int
	for _, f := range unseen {
		resp, err := svc.Lookup(ctx, model.LookupRequest{Workspace: fx.worktree, ErrorOutput: f.render(unseenVariant(fx.worktree))})
		if err != nil {
			return fmt.Errorf("lookup unseen %s: %w", f.label, err)
		}
		if resp.Status == model.StatusNone && len(resp.Cards) == 0 {
			silent++
			continue
		}
		fc := FoundCase{Case: f.label, Status: string(resp.Status), Cards: len(resp.Cards)}
		if len(resp.Cards) > 0 {
			fc.TopTitle = resp.Cards[0].Card.Title
		}
		sil.Found = append(sil.Found, fc)
	}
	sil.Silent = newRatio(silent, len(unseen))
	return nil
}

// activeCards returns the active card count of the store that workspace resolves to.
func activeCards(ctx context.Context, svc *engine.Service, workspace string) (int, error) {
	resp, err := svc.Inspect(ctx, model.InspectRequest{Workspace: workspace, Mode: "stats"})
	if err != nil {
		return 0, fmt.Errorf("read store stats: %w", err)
	}
	if resp.Stats == nil {
		return 0, errors.New("store stats response carried no stats")
	}
	return resp.Stats.TotalCards, nil
}

// rankOf returns the one-based rank of the card with id among cards, or zero when it is absent.
func rankOf(cards []model.RetrievedCard, id string) int {
	for i, rc := range cards {
		if rc.Card.ID == id {
			return i + 1
		}
	}
	return 0
}

// recallAndMRR returns Recall@1, Recall@3, and the mean reciprocal rank of ranks. A rank of zero is a miss.
func recallAndMRR(ranks []int) (r1, r3 Ratio, mrr float64) {
	var hit1, hit3 int
	var sum float64
	for _, rank := range ranks {
		if rank == 1 {
			hit1++
		}
		if rank >= 1 && rank <= 3 {
			hit3++
		}
		if rank >= 1 {
			sum += 1 / float64(rank)
		}
	}
	if len(ranks) > 0 {
		mrr = sum / float64(len(ranks))
	}
	return newRatio(hit1, len(ranks)), newRatio(hit3, len(ranks)), mrr
}
