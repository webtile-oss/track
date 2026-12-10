package eval

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/store"
)

// Environment variables that turn the test binary into the writer process of TestCrashKillLoop.
const (
	crashHelperEnv = "GO_WANT_CRASH_HELPER"
	crashStoreEnv  = "EVAL_CRASH_STORE"
	crashRunEnv    = "EVAL_CRASH_RUN"
)

// crashHelperCards bounds the writer loop, so that a helper whose parent never kills it still stops.
const crashHelperCards = 100000

// requireGit skips the test when no git binary is installed.
func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}
}

func TestFullScaleEnvironment(t *testing.T) {
	t.Parallel()
	cases := []struct {
		raw  string
		full bool
		err  bool
	}{
		{raw: "", full: false},
		{raw: "1000", full: false},
		{raw: "10000", full: true},
		{raw: "100000", err: true},
		{raw: "fast", err: true},
	}
	for _, tc := range cases {
		full, err := fullScale(tc.raw)
		if (err != nil) != tc.err {
			t.Fatalf("fullScale(%q) error = %v, want error %t", tc.raw, err, tc.err)
		}
		if full != tc.full {
			t.Fatalf("fullScale(%q) = %t, want %t", tc.raw, full, tc.full)
		}
	}
}

func TestDefaultPlanScales(t *testing.T) {
	t.Parallel()
	if got := defaultPlan(false).perfCards; len(got) != 1 || got[0] != 1000 {
		t.Fatalf("default plan cards = %v, want [1000]", got)
	}
	if got := defaultPlan(true).perfCards; len(got) != 2 || got[1] != 10000 {
		t.Fatalf("full plan cards = %v, want [1000 10000]", got)
	}
}

// TestRunSuiteReportsEverySuite runs every suite at reduced sizes over a repository with history and checks that each
// suite reports a measurement, and that the report renders and encodes.
func TestRunSuiteReportsEverySuite(t *testing.T) {
	ws := newHistoryRepo(t)
	p := plan{perfCards: []int{150}, perfSamples: 40, crashCards: 40}
	rep, err := runSuite(t.Context(), Options{Workspace: ws}, p)
	if err != nil {
		t.Fatalf("runSuite: %v", err)
	}
	if rep.Metamorphic == nil || rep.Retrieval == nil || rep.Silence == nil || rep.History == nil ||
		rep.Performance == nil || rep.Crash == nil {
		t.Fatalf("report misses a suite: %+v", rep)
	}
	if rep.History.NotMeasured != "" {
		t.Fatalf("history not measured: %s", rep.History.NotMeasured)
	}
	if len(rep.Performance.Runs) != 1 || rep.Performance.Runs[0].Cards != 150 {
		t.Fatalf("performance runs = %+v, want one run at 150 cards", rep.Performance.Runs)
	}
	if rep.Crash.CheckAfterRebuild != "ok" || rep.Crash.CardsAfterReopen != 40 {
		t.Fatalf("crash suite = %+v, want integrity ok and 40 cards after reopen", rep.Crash)
	}

	var text bytes.Buffer
	if err := Render(&text, rep); err != nil {
		t.Fatalf("Render: %v", err)
	}
	for _, heading := range []string{"(a)", "(b1)", "(b2)", "(c)", "(d)", "(e)"} {
		if !strings.Contains(text.String(), heading) {
			t.Fatalf("rendered report misses %s", heading)
		}
	}
	var encoded bytes.Buffer
	enc := json.NewEncoder(&encoded)
	if err := enc.Encode(rep); err != nil {
		t.Fatalf("encode report: %v", err)
	}
	var decoded Report
	if err := json.Unmarshal(encoded.Bytes(), &decoded); err != nil {
		t.Fatalf("decode report: %v", err)
	}
	if decoded.Retrieval == nil || decoded.Crash == nil {
		t.Fatal("JSON round trip dropped a suite")
	}
}

// TestRunSuiteCancelled checks that a canceled context stops the run and returns the cancellation.
func TestRunSuiteCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := runSuite(ctx, Options{Workspace: t.TempDir()}, defaultPlan(false))
	if err == nil {
		t.Fatal("runSuite with a canceled context returned no error")
	}
}

// TestRunRejectsUnknownScale checks that Run refuses an unknown WEBTILE_TRACK_EVAL_SCALE before it writes any output.
func TestRunRejectsUnknownScale(t *testing.T) {
	t.Setenv(scaleEnv, "5000")
	var out, progressOut bytes.Buffer
	err := Run(t.Context(), t.TempDir(), false, &out, &progressOut)
	if err == nil || !strings.Contains(err.Error(), "must be 1000 or 10000") {
		t.Fatalf("Run with scale 5000 error = %v, want the scale error", err)
	}
	if out.Len() != 0 {
		t.Fatalf("Run wrote output before the scale error: %q", out.String())
	}
}

// TestCrashKillLoop is the real SIGKILL crash test. It starts the test binary in helper mode three times against one
// store. Each helper commits cards and prints one line per committed card. The parent kills each helper after it has
// seen a batch of acknowledgments, then reopens the store and checks that it is intact and that every acknowledged card
// is present with its contents.
func TestCrashKillLoop(t *testing.T) {
	const kills = 3
	const ackBatch = 40
	path := filepath.Join(t.TempDir(), "kill.db")
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("locate test binary: %v", err)
	}

	var acked []string
	for run := range kills {
		var stderr bytes.Buffer
		cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestCrashKillHelper$", "-test.count=1") //nolint:gosec // G204: the test re-executes its own binary with fixed arguments.
		cmd.Env = append(os.Environ(), crashHelperEnv+"=1", crashStoreEnv+"="+path, crashRunEnv+"="+strconv.Itoa(run))
		cmd.Stderr = &stderr
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatalf("stdout pipe: %v", err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatalf("start helper %d: %v", run, err)
		}
		lines := scanLines(stdout)

		seen := 0
		timeout := time.After(60 * time.Second)
		for seen < ackBatch {
			select {
			case line, ok := <-lines:
				if !ok {
					t.Fatalf("helper %d exited after %d acknowledgments: %v\n%s", run, seen, cmd.Wait(), stderr.String())
				}
				if id, found := strings.CutPrefix(line, "ack "); found {
					acked = append(acked, id)
					seen++
				}
			case <-timeout:
				if err := cmd.Process.Kill(); err != nil {
					t.Fatalf("kill helper %d after timeout: %v", run, err)
				}
				t.Fatalf("helper %d acknowledged %d cards within 60s", run, seen)
			}
		}

		if err := cmd.Process.Kill(); err != nil {
			t.Fatalf("SIGKILL helper %d: %v", run, err)
		}
		// Lines already in the pipe were printed after their commit returned, so they are committed cards too.
		for line := range lines {
			if id, found := strings.CutPrefix(line, "ack "); found {
				acked = append(acked, id)
			}
		}
		if err := cmd.Wait(); err == nil {
			t.Fatalf("helper %d exited without being killed", run)
		}
	}

	st, err := store.Open(t.Context(), path, store.Options{})
	if err != nil {
		t.Fatalf("reopen after %d SIGKILLs: %v", kills, err)
	}
	if err := st.CheckIntegrity(t.Context()); err != nil {
		t.Fatalf("CheckIntegrity after %d SIGKILLs: %v", kills, err)
	}
	for _, id := range acked {
		card, _, _, err := st.GetCard(t.Context(), id)
		if err != nil {
			t.Fatalf("acknowledged card %s missing after SIGKILL: %v", id, err)
		}
		if want := "kill failure " + id; card.Title != want {
			t.Fatalf("card %s title = %q, want %q", id, card.Title, want)
		}
	}
	stats, err := st.Stats(t.Context())
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if stats.TotalCards < len(acked) {
		t.Fatalf("store holds %d cards, want at least the %d acknowledged", stats.TotalCards, len(acked))
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	t.Logf("%d SIGKILLs left %d acknowledged cards, %d cards in the store, all intact", kills, len(acked), stats.TotalCards)
}

// TestCrashKillHelper is the writer process of TestCrashKillLoop. It runs only when GO_WANT_CRASH_HELPER is 1. It
// commits cards one transaction each and prints one ack line after each commit returns, until the parent kills it.
func TestCrashKillHelper(t *testing.T) {
	if os.Getenv(crashHelperEnv) != "1" {
		t.Skip("writer process of TestCrashKillLoop")
	}
	path := os.Getenv(crashStoreEnv)
	run := os.Getenv(crashRunEnv)
	st, err := store.Open(t.Context(), path, store.Options{})
	if err != nil {
		t.Fatalf("helper open store: %v", err)
	}
	defer func() {
		if err := st.Close(); err != nil {
			t.Errorf("helper close store: %v", err)
		}
	}()
	for i := range crashHelperCards {
		id := fmt.Sprintf("pat_kill_%s_%06d", run, i)
		card := model.Card{
			ID:     id,
			Tier:   model.TierVerified,
			Source: model.SourceAgentRecord,
			Title:  "kill failure " + id,
			Signature: model.Signature{
				AlgoVersion:  model.SignatureAlgoVersion,
				FPApp:        digest("kill-app", id),
				FPAll:        digest("kill-all", id),
				ErrorPattern: "kill fixture failure",
			},
			Provenance: model.Provenance{Freshness: model.FreshnessFresh},
		}
		doc := model.SearchDocument{Signature: "kill fixture failure", Text: "killtoken " + id}
		if _, _, err := st.UpsertCard(t.Context(), card, nil, doc); err != nil {
			t.Fatalf("helper commit %s: %v", id, err)
		}
		if _, err := fmt.Fprintf(os.Stdout, "ack %s\n", id); err != nil {
			t.Fatalf("helper acknowledge %s: %v", id, err)
		}
	}
}

// scanLines sends each line of r on the returned channel and closes it at end of input.
func scanLines(r io.Reader) <-chan string {
	lines := make(chan string)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(r)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()
	return lines
}
