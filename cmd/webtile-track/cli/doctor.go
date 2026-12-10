package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/webtile-oss/track/internal/config"
	"github.com/webtile-oss/track/internal/daemon"
	"github.com/webtile-oss/track/internal/repoid"
	"github.com/webtile-oss/track/internal/selfupdate"
	"github.com/webtile-oss/track/internal/setup"
	"github.com/webtile-oss/track/internal/version"
)

// harnessCheckTimeout bounds the harness registration reads that doctor performs.
const harnessCheckTimeout = 30 * time.Second

// Doctor check states, in increasing severity.
const (
	checkOK   = "ok"
	checkWarn = "warn"
	checkFail = "fail"
)

// doctorCheck is one line of the doctor report.
type doctorCheck struct {
	name   string
	state  string
	detail string
}

// runDoctor reports the runtime, data directory, repository identity, git, daemon health, agent harness
// registrations, and the update-check setting. It exits 1 only when a check fails outright.
func runDoctor(ctx context.Context, args []string, e runEnv) int {
	fs := newFlagSet("doctor", "doctor [flags]", e.stderr)
	cf := bindConnectFlags(fs, false)
	workspace := fs.String("workspace", "", "repository directory to identify (default: current directory)")
	if code, done := parseFlags(fs, args); done {
		return code
	}
	cfg, code, ok := loadConfig(e)
	if !ok {
		return code
	}
	checks := collectDoctorChecks(ctx, cfg, cf.resolve(fs, e.getenv), *workspace, e)
	failed := false
	for _, c := range checks {
		_, _ = fmt.Fprintf(e.stdout, "%-4s %-18s %s\n", c.state, c.name, c.detail)
		if c.state == checkFail {
			failed = true
		}
	}
	if failed {
		return exitFailure
	}
	return exitOK
}

// collectDoctorChecks runs every doctor check in report order.
func collectDoctorChecks(ctx context.Context, cfg config.Config, s connectSettings, workspace string, e runEnv) []doctorCheck {
	checks := []doctorCheck{{name: "runtime", state: checkOK, detail: version.Current().String()}}

	dataDir, err := cfg.ResolveDataDir(e.getenv)
	if err != nil {
		checks = append(checks, doctorCheck{name: "data directory", state: checkFail, detail: err.Error()})
	} else {
		checks = append(checks, checkDataDir(dataDir))
	}

	ws, err := resolveWorkspace(workspace)
	if err != nil {
		checks = append(checks, doctorCheck{name: "repository", state: checkFail, detail: err.Error()})
	} else {
		checks = append(checks, checkRepository(ctx, ws, dataDir))
	}

	s.dataDir = dataDir
	checks = append(checks, checkGit(), checkDaemon(ctx, s))
	checks = append(checks, checkHarnesses(ctx)...)
	checks = append(checks, checkUpdateCheck(cfg))
	return checks
}

// checkDataDir verifies that the data directory, or its nearest existing ancestor, is on a local filesystem.
func checkDataDir(dir string) doctorCheck {
	existing := dir
	for {
		if _, err := os.Stat(existing); err == nil {
			break
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			return doctorCheck{name: "data directory", state: checkFail, detail: "no existing ancestor of " + dir}
		}
		existing = parent
	}
	if err := repoid.CheckLocalFS(existing); err != nil {
		return doctorCheck{name: "data directory", state: checkFail, detail: err.Error()}
	}
	state := "exists"
	if existing != dir {
		state = "will be created"
	}
	return doctorCheck{name: "data directory", state: checkOK, detail: dir + " (" + state + ")"}
}

// checkRepository reports the repository identity of ws and the store file that identity keys.
func checkRepository(ctx context.Context, ws, dataDir string) doctorCheck {
	id, err := repoid.Resolve(ctx, ws)
	if err != nil {
		return doctorCheck{name: "repository", state: checkFail, detail: err.Error()}
	}
	kind := "not a git work tree"
	if id.IsGit {
		kind = "git work tree"
	}
	detail := fmt.Sprintf("%s (%s, %s)", id.Root, id.ID, kind)
	if dataDir != "" {
		detail += "; store " + config.RepoDBPath(dataDir, id.ID)
	}
	return doctorCheck{name: "repository", state: checkOK, detail: detail}
}

// checkGit reports whether git is available for mining and freshness checks.
func checkGit() doctorCheck {
	if _, err := exec.LookPath("git"); err != nil {
		return doctorCheck{name: "git", state: checkWarn, detail: "not found; mining and freshness checks need git"}
	}
	return doctorCheck{name: "git", state: checkOK, detail: "found"}
}

// checkDaemon probes the shared daemon without starting one.
func checkDaemon(ctx context.Context, s connectSettings) doctorCheck {
	probeCtx, cancel := context.WithTimeout(ctx, daemonProbeTimeout)
	defer cancel()
	c, h, endpoint, err := probeDaemon(probeCtx, s)
	if errors.Is(err, daemon.ErrDaemonUnreachable) {
		return doctorCheck{name: "daemon", state: checkWarn, detail: "not running (starts on first use)"}
	}
	if err != nil {
		return doctorCheck{name: "daemon", state: checkWarn, detail: err.Error()}
	}
	defer func() { _ = c.Close() }()
	return doctorCheck{name: "daemon", state: checkOK, detail: fmt.Sprintf("running at %s (pid %d, version %s)", endpoint, h.PID, h.Version)}
}

// checkHarnesses reads the webtile-track registration of every supported agent harness without changing any.
func checkHarnesses(ctx context.Context) []doctorCheck {
	hctx, cancel := context.WithTimeout(ctx, harnessCheckTimeout)
	defer cancel()
	var checks []doctorCheck
	for _, st := range setup.CheckHarnesses(hctx, setupEnvFactory()) {
		state := checkOK
		if st.Err != nil {
			state = checkWarn
		}
		checks = append(checks, doctorCheck{name: "harness " + st.Name, state: state, detail: st.Label + ": " + st.Detail})
	}
	return checks
}

// checkUpdateCheck reports the effective state of the opt-in daily release check.
func checkUpdateCheck(cfg config.Config) doctorCheck {
	setting, _, err := releaseCheckPaths()
	if err != nil {
		return doctorCheck{name: "release check", state: checkWarn, detail: err.Error()}
	}
	state, err := selfupdate.Resolve(cfg.UpdateCheck, setting)
	if err != nil {
		return doctorCheck{name: "release check", state: checkWarn, detail: err.Error()}
	}
	word := "off"
	if state.On {
		word = "on"
	}
	return doctorCheck{name: "release check", state: checkOK, detail: word + " (" + state.DescribeSource() + ")"}
}
