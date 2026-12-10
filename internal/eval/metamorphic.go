package eval

import (
	"fmt"

	"github.com/webtile-oss/track/internal/safety"
	"github.com/webtile-oss/track/internal/signature"
)

// Metamorphic is suite (a): fingerprint stability under rewrites that must not change a failure's identity, and
// collisions between distinct failures.
type Metamorphic struct {
	Workload      string               `json:"workload"`
	Method        string               `json:"method"`
	Families      int                  `json:"failure_families"`
	Perturbations []PerturbationResult `json:"perturbations"`
	StableBoth    Ratio                `json:"stability_rate_both_fingerprints"`
	StableApp     Ratio                `json:"fp_app_stable"`
	StableAll     Ratio                `json:"fp_all_stable"`
	Unstable      []string             `json:"unstable_cases,omitempty"`
	PairsChecked  int                  `json:"distinct_pairs"`
	CollisionsApp Ratio                `json:"fp_app_collisions"`
	CollisionsAll Ratio                `json:"fp_all_collisions"`
	Colliding     []string             `json:"colliding_pairs,omitempty"`
}

// PerturbationResult counts stability for one rewrite over the families whose output carries the rewritten value.
type PerturbationResult struct {
	Name       string `json:"name"`
	Applicable int    `json:"applicable_families"`
	FPAppSame  int    `json:"fp_app_unchanged"`
	FPAllSame  int    `json:"fp_all_unchanged"`
	BothSame   int    `json:"both_unchanged"`
}

// perturbation rewrites one volatile value of a base rendering. applies reports whether a family's output carries
// that value. A family without the value is not counted, because a rewrite it cannot show is not a test of it.
type perturbation struct {
	name    string
	applies func(f family) bool
	apply   func(v variant) variant
}

// perturbations returns the six rewrites of the metamorphic suite: checkout directory, worktree path, line numbers,
// timestamp, hexadecimal address, and goroutine or process number.
func perturbations() []perturbation {
	everywhere := func(family) bool { return true }
	return []perturbation{
		{
			name:    "checkout directory renamed",
			applies: func(f family) bool { return f.rootSlot },
			apply: func(v variant) variant {
				v.root = "/home/dev/worktrees/app-renamed"
				return v
			},
		},
		{
			name:    "linked worktree path",
			applies: func(f family) bool { return f.rootSlot },
			apply: func(v variant) variant {
				v.root = "/srv/ci/work/feature-x"
				return v
			},
		},
		{
			name:    "line numbers shifted",
			applies: everywhere,
			apply: func(v variant) variant {
				v.line += 137
				return v
			},
		},
		{
			name:    "timestamp changed",
			applies: everywhere,
			apply: func(v variant) variant {
				v.stamp = "2026-05-01T12:00:00.123456Z"
				return v
			},
		},
		{
			name:    "hex address changed",
			applies: func(f family) bool { return f.addrSlot },
			apply: func(v variant) variant {
				v.addr = "c0000fff00"
				return v
			},
		},
		{
			name:    "goroutine or process number changed",
			applies: func(f family) bool { return f.gidSlot },
			apply: func(v variant) variant {
				v.gid = 91
				return v
			},
		},
	}
}

// fingerprints runs the production signature path on one rendering: the secret scrub that the engine applies, then
// signature.Extract with the rendering's checkout root.
func fingerprints(text, root string) (app, all string) {
	scrubbed, _ := safety.ScrubText(text)
	ex := signature.Extract(signature.Input{RawOutput: scrubbed, RepoRoot: root})
	return ex.FPApp, ex.FPAll
}

// runMetamorphic measures stability over the seeded families and collisions between their recorded renderings.
// It reads no files and runs no git.
func runMetamorphic() *Metamorphic {
	families := seededFamilies()
	base := baseVariant(recordedRoot)
	perts := perturbations()

	out := &Metamorphic{
		Workload: fmt.Sprintf("%d failure families (Go runtime panics and data race, go test -json, go build, rustc JSON, "+
			"SARIF, Go and TypeScript compiler lines, Python tracebacks, Node.js stacks), one recorded rendering each", len(families)),
		Method: "each rewrite changes one value in the recorded rendering. A family counts for a rewrite only where its output " +
			"prints that value. The fingerprints come from signature.Extract after safety.ScrubText, with RepoRoot set to the " +
			"rendering's checkout. Stability compares each rewritten rendering with its recorded rendering. Collisions compare " +
			"the recorded renderings of every pair of distinct families.",
		Families: len(families),
	}

	counts := make([]PerturbationResult, len(perts))
	for i, p := range perts {
		counts[i].Name = p.name
	}
	baseApp := make([]string, len(families))
	baseAll := make([]string, len(families))
	for fi, f := range families {
		app, all := fingerprints(f.render(base), base.root)
		baseApp[fi], baseAll[fi] = app, all
		if app == "" || all == "" {
			out.Unstable = append(out.Unstable, f.label+": recorded rendering produced an empty fingerprint")
			continue
		}
		for pi, p := range perts {
			if !p.applies(f) {
				continue
			}
			pv := p.apply(base)
			gotApp, gotAll := fingerprints(f.render(pv), pv.root)
			counts[pi].Applicable++
			appSame, allSame := gotApp == app, gotAll == all
			if appSame {
				counts[pi].FPAppSame++
			}
			if allSame {
				counts[pi].FPAllSame++
			}
			if appSame && allSame {
				counts[pi].BothSame++
			} else {
				out.Unstable = append(out.Unstable, fmt.Sprintf("%s under %q", f.label, p.name))
			}
		}
	}

	var applicable, bothSame, appSame, allSame int
	for _, c := range counts {
		applicable += c.Applicable
		bothSame += c.BothSame
		appSame += c.FPAppSame
		allSame += c.FPAllSame
	}
	out.Perturbations = counts
	out.StableBoth = newRatio(bothSame, applicable)
	out.StableApp = newRatio(appSame, applicable)
	out.StableAll = newRatio(allSame, applicable)

	var collideApp, collideAll int
	for i := range families {
		for j := i + 1; j < len(families); j++ {
			out.PairsChecked++
			pair := families[i].label + " / " + families[j].label
			if baseApp[i] == baseApp[j] {
				collideApp++
				out.Colliding = append(out.Colliding, "fp_app: "+pair)
			}
			if baseAll[i] == baseAll[j] {
				collideAll++
				out.Colliding = append(out.Colliding, "fp_all: "+pair)
			}
		}
	}
	out.CollisionsApp = newRatio(collideApp, out.PairsChecked)
	out.CollisionsAll = newRatio(collideAll, out.PairsChecked)
	return out
}
