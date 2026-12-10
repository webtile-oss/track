package eval

import (
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"
)

// Render writes the report as aligned tables. Each suite shows its workload and method, the values it measured, and
// the reason for any suite that was not measured.
func Render(w io.Writer, r *Report) error {
	ew := &errWriter{w: w}
	ew.printf("Webtile Track evaluation (version %s)\n", r.Version)
	ew.printf("  platform   %s, %s, %d CPUs\n", r.GoVersion, r.Platform, r.CPUs)
	ew.printf("  generated  %s\n", r.GeneratedAt.Format(time.RFC3339))
	ew.printf("  workspace  %s\n", r.Workspace)
	ew.printf("  reporting  measured values only; no suite sets a pass threshold\n\n")

	renderMetamorphic(ew, r.Metamorphic)
	renderRetrieval(ew, r.Retrieval)
	renderSilence(ew, r.Silence)
	renderHistory(ew, r.History)
	renderPerformance(ew, r.Performance)
	renderCrash(ew, r.Crash)
	return ew.err
}

// errWriter writes formatted text and keeps the first write error, so that renderers stay linear.
type errWriter struct {
	w   io.Writer
	err error
}

// printf writes formatted text unless an earlier write failed.
func (ew *errWriter) printf(format string, args ...any) {
	if ew.err == nil {
		_, ew.err = fmt.Fprintf(ew.w, format, args...)
	}
}

// table writes rows as left-aligned columns separated by two spaces. The first row is the header. Columns are aligned to
// the widest cell of each column, counted in runes.
func (ew *errWriter) table(rows [][]string) {
	if len(rows) == 0 {
		return
	}
	cols := 0
	for _, row := range rows {
		cols = max(cols, len(row))
	}
	widths := make([]int, cols)
	for _, row := range rows {
		for i, cell := range row {
			widths[i] = max(widths[i], utf8.RuneCountInString(cell))
		}
	}
	for _, row := range rows {
		var b strings.Builder
		b.WriteString("  ")
		for i, cell := range row {
			if i > 0 {
				b.WriteString("  ")
			}
			b.WriteString(cell)
			if i < len(row)-1 {
				b.WriteString(strings.Repeat(" ", widths[i]-utf8.RuneCountInString(cell)))
			}
		}
		b.WriteString("\n")
		ew.printf("%s", b.String())
	}
	ew.printf("\n")
}

// fmtRatio formats a ratio as hits/total = value, or as not applicable when no case was measured.
func fmtRatio(r Ratio) string {
	if r.Total == 0 {
		return "n/a (0 cases)"
	}
	return fmt.Sprintf("%d/%d = %.3f", r.Hits, r.Total, r.Value)
}

// renderMetamorphic writes suite (a).
func renderMetamorphic(ew *errWriter, m *Metamorphic) {
	if m == nil {
		return
	}
	ew.printf("(a) Signature stability and collisions (metamorphic)\n")
	ew.printf("  workload  %s\n", m.Workload)
	ew.printf("  method    %s\n\n", m.Method)

	rows := [][]string{{"perturbation", "applicable", "fp_app unchanged", "fp_all unchanged", "both unchanged"}}
	for _, p := range m.Perturbations {
		rows = append(rows, []string{
			p.Name, fmt.Sprint(p.Applicable), fmt.Sprint(p.FPAppSame), fmt.Sprint(p.FPAllSame), fmt.Sprint(p.BothSame),
		})
	}
	ew.table(rows)
	ew.printf("  StabilityRate (both fingerprints, applicable pairs): %s\n", fmtRatio(m.StableBoth))
	ew.printf("  fp_app unchanged: %s   fp_all unchanged: %s\n", fmtRatio(m.StableApp), fmtRatio(m.StableAll))
	ew.printf("  CollisionRate fp_app over %d distinct pairs: %s\n", m.PairsChecked, fmtRatio(m.CollisionsApp))
	ew.printf("  CollisionRate fp_all over %d distinct pairs: %s\n", m.PairsChecked, fmtRatio(m.CollisionsAll))
	for _, c := range m.Colliding {
		ew.printf("  collision  %s\n", c)
	}
	for _, u := range m.Unstable {
		ew.printf("  unstable   %s\n", u)
	}
	ew.printf("\n")
}

// renderRetrieval writes suite (b1).
func renderRetrieval(ew *errWriter, r *Retrieval) {
	if r == nil {
		return
	}
	ew.printf("(b1) Repeat-failure retrieval\n")
	if r.NotMeasured != "" {
		ew.printf("  not measured: %s\n\n", r.NotMeasured)
		return
	}
	ew.printf("  workload  %s\n", r.Workload)
	ew.printf("  method    %s\n", r.Method)
	ew.printf("  seeded families %d, distractor cards %d, active cards before queries %d\n",
		r.SeededFamilies, r.Distractors, r.StoreCards)
	ew.printf("  store unchanged by queries: %t, repeats identical to the recorded rendering: %d\n",
		r.StoreUnchanged, r.IdenticalToRecorded)
	for _, e := range r.Excluded {
		ew.printf("  excluded at seed: %s\n", e)
	}
	rows := [][]string{{"repeat kind", "repeats", "Recall@1", "Recall@3", "MRR"}}
	for _, o := range r.Occurrences {
		rows = append(rows, []string{o.Kind, fmt.Sprint(o.Queries), fmtRatio(o.RecallAt1), fmtRatio(o.RecallAt3), fmt.Sprintf("%.3f", o.MRR)})
	}
	rows = append(rows, []string{"all repeats", fmt.Sprint(r.Queries), fmtRatio(r.RecallAt1), fmtRatio(r.RecallAt3), fmt.Sprintf("%.3f", r.MRR)})
	ew.table(rows)
	ew.printf("  answered none: %s\n\n", fmtRatio(r.AnsweredNone))
}

// renderSilence writes suite (b2).
func renderSilence(ew *errWriter, s *Silence) {
	if s == nil {
		return
	}
	ew.printf("(b2) Unseen-failure silence\n")
	if s.NotMeasured != "" {
		ew.printf("  not measured: %s\n\n", s.NotMeasured)
		return
	}
	ew.printf("  workload  %s\n", s.Workload)
	ew.printf("  method    %s\n", s.Method)
	ew.printf("  UnseenSilenceRate (status none, zero cards): %s\n", fmtRatio(s.Silent))
	if len(s.Found) > 0 {
		rows := [][]string{{"unseen case", "status", "cards", "top card title"}}
		for _, f := range s.Found {
			rows = append(rows, []string{f.Case, f.Status, fmt.Sprint(f.Cards), f.TopTitle})
		}
		ew.table(rows)
	}
	ew.printf("\n")
}

// renderHistory writes suite (c).
func renderHistory(ew *errWriter, h *History) {
	if h == nil {
		return
	}
	ew.printf("(c) Pattern Card field coverage over git history\n")
	if h.NotMeasured != "" {
		ew.printf("  not measured: %s\n\n", h.NotMeasured)
		return
	}
	ew.printf("  workload  %s\n", h.Workload)
	ew.printf("  method    %s\n", h.Method)
	ew.printf("  commits scanned %d (window %d): fix commits mined %d, skipped %d\n", h.Commits, h.Window, h.FixCommits, h.Skipped)
	ew.printf("  cards stored %d (deduplicated %d, quarantined %d)\n", h.Cards, h.Deduplicated, h.Quarantined)
	ew.printf("  matched fix template: %s\n", fmtRatio(h.FieldCoverage.FixTemplate))
	ew.printf("  non-empty dead ends:  %s\n", fmtRatio(h.FieldCoverage.DeadEnds))
	ew.printf("  explicit inducing commit: %s\n", fmtRatio(h.FieldCoverage.Inducing))
	if len(h.ByLanguage) > 0 {
		rows := [][]string{{"language", "cards", "fix template", "dead ends", "inducing commit"}}
		for _, l := range h.ByLanguage {
			rows = append(rows, []string{
				l.Language, fmt.Sprint(l.Cards), fmtRatio(l.Coverage.FixTemplate), fmtRatio(l.Coverage.DeadEnds), fmtRatio(l.Coverage.Inducing),
			})
		}
		ew.table(rows)
	}
	ew.printf("  repeated patch IDs: groups %d (commits %d): collapsed to one card %d, no card %d, more than one card %d, unreadable commits %d\n",
		h.Repeats.Groups, h.Repeats.Commits, h.Repeats.Collapsed, h.Repeats.NoCard, h.Repeats.Split, h.Repeats.Unreadable)
	ew.printf("  repeated-patch retrieval: %s\n\n", h.RepeatRetrieval)
}

// renderPerformance writes suite (d).
func renderPerformance(ew *errWriter, p *Performance) {
	if p == nil {
		return
	}
	ew.printf("(d) Contentless FTS5 latency, size, and memory\n")
	ew.printf("  workload  %s\n", p.Workload)
	ew.printf("  method    %s\n\n", p.Method)
	for _, run := range p.Runs {
		rss := "not measured"
		if run.RSSMeasured {
			rss = fmt.Sprintf("%d KiB", run.RSSKiB)
		}
		ew.printf("  %d cards: seed %.2f s, db_bytes %d, file_bytes %d, rss %s\n",
			run.Cards, run.SeedSeconds, run.DBBytes, run.FileBytes, rss)
		ew.printf("  rss note: %s\n", run.RSSNote)
		rows := [][]string{{"lookup", "query", "samples", "p50 us", "p99 us", "expected result"}}
		for _, c := range run.Cases {
			rows = append(rows, []string{
				c.Name, c.Query, fmt.Sprint(c.Samples), fmt.Sprintf("%.2f", c.P50us), fmt.Sprintf("%.2f", c.P99us), fmtRatio(c.Expected),
			})
		}
		ew.table(rows)
	}
}

// renderCrash writes suite (e).
func renderCrash(ew *errWriter, c *Crash) {
	if c == nil {
		return
	}
	ew.printf("(e) Crash-recovery integrity\n")
	ew.printf("  workload  %s\n", c.Workload)
	ew.printf("  method    %s\n\n", c.Method)
	rows := [][]string{
		{"measure", "result"},
		{"integrity check after commits", c.CheckBeforeRebuild},
		{"rebuild derived indexes", c.Rebuild},
		{"integrity check after rebuild", c.CheckAfterRebuild},
		{"active cards after rebuild", fmt.Sprint(c.CardsAfterRebuild)},
		{"exact lookups returning their card", fmtRatio(c.LookupsReturningCard)},
		{"rebuilt on reopen", fmt.Sprint(c.RebuiltOnReopen)},
		{"integrity check after reopen", c.CheckAfterReopen},
		{"active cards after reopen", fmt.Sprint(c.CardsAfterReopen)},
		{"SIGKILL loop", c.SIGKILLLoop},
	}
	ew.table(rows)
}
