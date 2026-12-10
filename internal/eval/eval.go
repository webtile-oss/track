// Package eval runs the reproducible evaluation harness for Webtile Track. It measures signature stability and
// collisions under metamorphic rewrites, repeat-failure retrieval and unseen-failure silence on a synthetic fixture
// repository, Pattern Card field coverage on the workspace's git history, contentless FTS5 latency and size at 1,000
// and optionally 10,000 cards, and store integrity after a rebuild and a reopen. Every suite reports the numbers it
// measured with the workload and method that produced them. No suite sets a pass threshold.
package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/webtile-oss/track/internal/brand"
	"github.com/webtile-oss/track/internal/repoid"
	"github.com/webtile-oss/track/internal/version"
)

// scaleEnv names the environment variable that selects the 10,000-card performance run.
var scaleEnv = brand.EnvVar("EVAL_SCALE")

// Options selects the workspace and the scale of one evaluation run.
type Options struct {
	// Workspace is the directory whose git history the history suite reads. Empty selects the current directory.
	Workspace string
	// FullScale adds the 10,000-card performance run to the default 1,000-card run.
	FullScale bool
	// Progress receives one line as each suite starts. Nil discards progress.
	Progress io.Writer
}

// Report is the result of one evaluation run. Each suite reports its own workload, method, and measured values.
type Report struct {
	Version     string       `json:"version"`
	GeneratedAt time.Time    `json:"generated_at"`
	GoVersion   string       `json:"go_version"`
	Platform    string       `json:"platform"`
	CPUs        int          `json:"cpus"`
	Workspace   string       `json:"workspace"`
	Metamorphic *Metamorphic `json:"metamorphic"`
	Retrieval   *Retrieval   `json:"retrieval"`
	Silence     *Silence     `json:"silence"`
	History     *History     `json:"history"`
	Performance *Performance `json:"performance"`
	Crash       *Crash       `json:"crash"`
}

// plan sets the sizes of the runs that depend on scale.
type plan struct {
	// perfCards lists the store sizes of the performance suite, one fresh store each.
	perfCards []int
	// perfSamples is the number of timed lookups per case.
	perfSamples int
	// crashCards is the number of cards committed before the integrity checks.
	crashCards int
}

// defaultPlan returns the plan for the default run, or for the full run when full is set.
func defaultPlan(full bool) plan {
	cards := []int{1000}
	if full {
		cards = append(cards, 10000)
	}
	return plan{perfCards: cards, perfSamples: 1000, crashCards: 300}
}

// Run executes every suite over workspace and writes the report to stdout, as a table or as JSON when jsonOut is set.
// Progress lines go to stderr. WEBTILE_TRACK_EVAL_SCALE selects the performance scale: empty or 1000 runs 1,000 cards
// and 10000 also runs 10,000 cards. Any other value is an error.
func Run(ctx context.Context, workspace string, jsonOut bool, stdout, stderr io.Writer) error {
	full, err := fullScale(os.Getenv(scaleEnv))
	if err != nil {
		return err
	}
	report, err := RunSuite(ctx, Options{Workspace: workspace, FullScale: full, Progress: stderr})
	if err != nil {
		return err
	}
	if jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(report)
	}
	return Render(stdout, report)
}

// fullScale reads the performance scale from its environment value.
func fullScale(raw string) (bool, error) {
	switch raw {
	case "", "1000":
		return false, nil
	case "10000":
		return true, nil
	}
	return false, fmt.Errorf("%s must be 1000 or 10000, got %q", scaleEnv, raw)
}

// RunSuite runs every suite and returns the measured report. It returns an error only when a suite cannot run at all:
// the workspace does not resolve, a scratch directory cannot be created, or a store operation fails. Missing
// prerequisites such as git or history are reported as not measured in the affected suite.
func RunSuite(ctx context.Context, opts Options) (*Report, error) {
	return runSuite(ctx, opts, defaultPlan(opts.FullScale))
}

// runSuite runs every suite with the sizes in p.
func runSuite(ctx context.Context, opts Options, p plan) (*Report, error) {
	ident, err := repoid.Resolve(ctx, opts.Workspace)
	if err != nil {
		return nil, fmt.Errorf("resolve workspace: %w", err)
	}
	scratch, err := os.MkdirTemp("", "webtile-track-eval-*")
	if err != nil {
		return nil, fmt.Errorf("create scratch directory: %w", err)
	}
	defer removeScratch(opts.Progress, scratch)
	scratch, err = filepath.EvalSymlinks(scratch)
	if err != nil {
		return nil, fmt.Errorf("resolve scratch directory: %w", err)
	}

	pr := progress{w: opts.Progress}
	report := &Report{
		Version:     version.Version,
		GeneratedAt: time.Now().UTC(),
		GoVersion:   runtime.Version(),
		Platform:    runtime.GOOS + "/" + runtime.GOARCH,
		CPUs:        runtime.NumCPU(),
		Workspace:   ident.Root,
	}

	pr.line("suite (a): metamorphic signature stability and collisions")
	report.Metamorphic = runMetamorphic()

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	pr.line("suite (b): repeat-failure retrieval and unseen-failure silence")
	report.Retrieval, report.Silence, err = runRetrieval(ctx, filepath.Join(scratch, "retrieval"))
	if err != nil {
		return nil, fmt.Errorf("retrieval suite: %w", err)
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	pr.line("suite (c): Pattern Card field coverage over the history of %s", ident.Root)
	report.History, err = runHistory(ctx, ident, filepath.Join(scratch, "history"))
	if err != nil {
		return nil, fmt.Errorf("history suite: %w", err)
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	pr.line("suite (d): contentless FTS5 latency, size, and memory at %s cards", cardList(p.perfCards))
	report.Performance, err = runPerformance(ctx, filepath.Join(scratch, "performance"), p)
	if err != nil {
		return nil, fmt.Errorf("performance suite: %w", err)
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	pr.line("suite (e): committed-card integrity, index rebuild, and reopen")
	report.Crash, err = runCrash(ctx, filepath.Join(scratch, "crash"), p.crashCards)
	if err != nil {
		return nil, fmt.Errorf("crash suite: %w", err)
	}
	return report, nil
}

// removeScratch deletes the scratch directory that runSuite created. Every suite closes its stores before it returns,
// so the directory holds no open files when it is removed.
func removeScratch(w io.Writer, dir string) {
	if err := os.RemoveAll(dir); err != nil {
		progress{w: w}.line("remove scratch directory %s: %v", dir, err)
	}
}

// progress writes suite progress lines when a writer is set.
type progress struct {
	w io.Writer
}

// line writes one progress line.
func (p progress) line(format string, args ...any) {
	if p.w == nil {
		return
	}
	_, _ = fmt.Fprintf(p.w, "eval: "+format+"\n", args...)
}
