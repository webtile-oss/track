package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/webtile-oss/track/internal/brand"
	"github.com/webtile-oss/track/internal/config"
	"github.com/webtile-oss/track/internal/daemon"
	"github.com/webtile-oss/track/internal/harnesscan"
	"github.com/webtile-oss/track/internal/repoid"
	"github.com/webtile-oss/track/internal/selfupdate"
	"github.com/webtile-oss/track/internal/setup"
	"github.com/webtile-oss/track/internal/version"
)

// Doctor check states, in increasing severity.
const (
	checkOK   = "ok"
	checkWarn = "warn"
	checkFail = "fail"
)

// doctorCheck is one line of the text doctor report.
type doctorCheck struct {
	name   string
	state  string
	detail string
}

type doctorRuntimeInfo struct {
	Version   string `json:"version"`
	Info      string `json:"info"`
	GoVersion string `json:"goVersion"`
	GOOS      string `json:"goos"`
	GOARCH    string `json:"goarch"`
}

type doctorCheckInfo struct {
	State  string `json:"state"`
	Detail string `json:"detail"`
	Path   string `json:"path,omitempty"`
}

type doctorRepoInfo struct {
	State  string `json:"state"`
	Root   string `json:"root,omitempty"`
	ID     string `json:"repo_id,omitempty"`
	IsGit  bool   `json:"is_git"`
	Store  string `json:"store,omitempty"`
	Detail string `json:"detail"`
}

type doctorDaemonInfo struct {
	Running  bool   `json:"running"`
	Endpoint string `json:"endpoint,omitempty"`
	PID      int    `json:"pid,omitempty"`
	Version  string `json:"version,omitempty"`
	Detail   string `json:"detail"`
	Error    string `json:"error,omitempty"`
}

type doctorHarnessInfo struct {
	Name           string               `json:"name"`
	Label          string               `json:"label"`
	Installed      bool                 `json:"installed"`
	Connected      bool                 `json:"connected"`
	OtherScope     string               `json:"otherScope,omitempty"`
	Via            string               `json:"via,omitempty"`
	SkillInstalled bool                 `json:"skillInstalled"`
	Detail         string               `json:"detail"`
	Broken         bool                 `json:"broken,omitempty"`
	Findings       []harnesscan.Finding `json:"findings,omitempty"`
	Error          string               `json:"error,omitempty"`
}

type doctorReport struct {
	OK        bool                `json:"ok"`
	Runtime   doctorRuntimeInfo   `json:"runtime"`
	DataDir   doctorCheckInfo     `json:"data_dir"`
	Repo      doctorRepoInfo      `json:"repository"`
	Git       doctorCheckInfo     `json:"git"`
	Daemon    doctorDaemonInfo    `json:"daemon"`
	Harnesses []doctorHarnessInfo `json:"harnesses"`
	Release   doctorCheckInfo     `json:"release_check"`
	Scan      *harnesscan.Result  `json:"scan,omitempty"`
}

// runDoctor reports the runtime, data directory, repository identity, git, daemon health, agent harness
// registrations, and the update-check setting. It runs strictly read-only without spawning any harness CLI
// or daemon, and exits 1 only when a check fails outright.
func runDoctor(ctx context.Context, args []string, e runEnv) int {
	fs := newFlagSet("doctor", "doctor [flags]", e.stderr)
	cf := bindConnectFlags(fs, false)
	workspace := fs.String("workspace", "", "repository directory to identify (default: current directory)")
	asJSON := fs.Bool("json", false, "print structured JSON report")
	if code, done := parseFlags(fs, args); done {
		return code
	}
	cfg, code, ok := loadConfig(e, *asJSON)
	if !ok {
		return code
	}
	s := cf.resolve(fs, e.getenv)
	if s.socketExplicit {
		if err := daemon.CheckSocketPath(s.socket); err != nil {
			return usageFailure(e.stdout, e.stderr, *asJSON, err)
		}
	}
	report, checks, failed := buildDoctorReport(ctx, cfg, s, *workspace, e)
	if *asJSON {
		if err := writeJSON(e.stdout, report); err != nil {
			return reportError(e.stderr, err)
		}
		if failed {
			return exitFailure
		}
		return exitOK
	}
	for _, c := range checks {
		_, _ = fmt.Fprintf(e.stdout, "%-4s %-18s %s\n", c.state, c.name, c.detail)
	}
	if failed {
		return exitFailure
	}
	return exitOK
}

// buildDoctorReport runs every doctor check in report order without spawning harness subprocesses or daemons.
func buildDoctorReport(ctx context.Context, cfg config.Config, s connectSettings, workspace string, e runEnv) (doctorReport, []doctorCheck, bool) {
	info := version.Current()
	report := doctorReport{
		OK: true,
		Runtime: doctorRuntimeInfo{
			Version:   info.Version,
			Info:      info.String(),
			GoVersion: runtime.Version(),
			GOOS:      runtime.GOOS,
			GOARCH:    runtime.GOARCH,
		},
	}
	checks := []doctorCheck{{name: "runtime", state: checkOK, detail: info.String()}}
	failed := false

	dataDir, err := cfg.ResolveDataDir(e.getenv)
	if err != nil {
		failed = true
		report.DataDir = doctorCheckInfo{State: checkFail, Detail: err.Error()}
		checks = append(checks, doctorCheck{name: "data directory", state: checkFail, detail: err.Error()})
	} else {
		dc := checkDataDir(dataDir)
		if dc.state == checkFail {
			failed = true
		}
		report.DataDir = doctorCheckInfo{State: dc.state, Detail: dc.detail, Path: dataDir}
		checks = append(checks, dc)
	}

	ws, err := resolveWorkspace(workspace)
	if err != nil {
		failed = true
		report.Repo = doctorRepoInfo{State: checkFail, Detail: err.Error()}
		checks = append(checks, doctorCheck{name: "repository", state: checkFail, detail: err.Error()})
	} else {
		rc, ri := checkRepository(ctx, ws, dataDir)
		if rc.state == checkFail {
			failed = true
		}
		report.Repo = ri
		checks = append(checks, rc)
	}

	gc := checkGit()
	report.Git = doctorCheckInfo{State: gc.state, Detail: gc.detail}
	checks = append(checks, gc)

	s.dataDir = dataDir
	dc, di := checkDaemon(ctx, s)
	report.Daemon = di
	checks = append(checks, dc)

	scan, hChecks, hInfos, hFailed := checkHarnesses()
	if hFailed {
		failed = true
	}
	report.Scan = &scan
	report.Harnesses = hInfos
	checks = append(checks, hChecks...)

	uc := checkUpdateCheck(cfg)
	report.Release = doctorCheckInfo{State: uc.state, Detail: uc.detail}
	checks = append(checks, uc)

	report.OK = !failed
	return report, checks, failed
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
func checkRepository(ctx context.Context, ws, dataDir string) (doctorCheck, doctorRepoInfo) {
	id, err := repoid.Resolve(ctx, ws)
	if err != nil {
		return doctorCheck{name: "repository", state: checkFail, detail: err.Error()}, doctorRepoInfo{State: checkFail, Detail: err.Error()}
	}
	kind := "not a git work tree"
	if id.IsGit {
		kind = "git work tree"
	}
	detail := fmt.Sprintf("%s (%s, %s)", id.Root, id.ID, kind)
	storePath := ""
	if dataDir != "" {
		storePath = config.RepoDBPath(dataDir, id.ID)
		detail += "; store " + storePath
	}
	return doctorCheck{name: "repository", state: checkOK, detail: detail}, doctorRepoInfo{
		State:  checkOK,
		Root:   id.Root,
		ID:     id.ID,
		IsGit:  id.IsGit,
		Store:  storePath,
		Detail: detail,
	}
}

// checkGit reports whether git is available for mining and history diff freshness checks.
func checkGit() doctorCheck {
	if _, err := exec.LookPath("git"); err != nil {
		return doctorCheck{name: "git", state: checkWarn, detail: "not found; git-history mining needs git (pure-Go repo identity works without it)"}
	}
	return doctorCheck{name: "git", state: checkOK, detail: "found"}
}

// checkDaemon probes the shared daemon without starting one.
func checkDaemon(ctx context.Context, s connectSettings) (doctorCheck, doctorDaemonInfo) {
	probeCtx, cancel := context.WithTimeout(ctx, daemonProbeTimeout)
	defer cancel()
	c, h, endpoint, err := probeDaemon(probeCtx, s)
	if errors.Is(err, daemon.ErrDaemonUnreachable) {
		detail := "not running (starts on first use)"
		return doctorCheck{name: "daemon", state: checkWarn, detail: detail}, doctorDaemonInfo{
			Running:  false,
			Endpoint: endpoint,
			Detail:   detail,
		}
	}
	if err != nil {
		return doctorCheck{name: "daemon", state: checkWarn, detail: err.Error()}, doctorDaemonInfo{
			Running:  false,
			Endpoint: endpoint,
			Detail:   err.Error(),
			Error:    err.Error(),
		}
	}
	defer func() { _ = c.Close() }()
	detail := fmt.Sprintf("running at %s (pid %d, version %s)", endpoint, h.PID, h.Version)
	return doctorCheck{name: "daemon", state: checkOK, detail: detail}, doctorDaemonInfo{
		Running:  true,
		Endpoint: endpoint,
		PID:      h.PID,
		Version:  h.Version,
		Detail:   detail,
	}
}

// checkHarnesses reads the webtile-track registration of every supported agent harness without running
// any subprocess or modifying any file.
func checkHarnesses() (harnesscan.Result, []doctorCheck, []doctorHarnessInfo, bool) {
	scan, statuses := setup.InspectHarnesses(setupEnvFactory())
	checks := make([]doctorCheck, 0, len(statuses))
	infos := make([]doctorHarnessInfo, 0, len(statuses))
	failed := false
	for _, st := range statuses {
		state := checkOK
		switch {
		case st.Broken:
			state = checkFail
			failed = true
		case st.Err != nil:
			state = checkWarn
		}
		skillNote := ""
		if st.Installed {
			if st.SkillInstalled {
				skillNote = ", skill installed"
			} else {
				skillNote = ", skill not installed"
			}
		}
		checks = append(checks, doctorCheck{
			name:   "harness " + st.Name,
			state:  state,
			detail: st.Label + ": " + st.Detail + skillNote,
		})
		for _, f := range st.Findings {
			fState := checkWarn
			if f.Severity == harnesscan.SeverityError {
				fState = checkFail
				failed = true
			}
			checks = append(checks, doctorCheck{
				name:   "harness " + st.Name,
				state:  fState,
				detail: f.Message,
			})
		}
		hi := doctorHarnessInfo{
			Name:           st.Name,
			Label:          st.Label,
			Installed:      st.Installed,
			Connected:      st.Connected,
			OtherScope:     st.OtherScope,
			Via:            st.Via,
			SkillInstalled: st.SkillInstalled,
			Detail:         st.Detail,
			Broken:         st.Broken,
			Findings:       st.Findings,
		}
		if st.Err != nil {
			hi.Error = st.Err.Error()
		}
		infos = append(infos, hi)
	}
	return scan, checks, infos, failed
}

// checkUpdateCheck reports the effective state of the daily release check, which is on by default, and
// warns while the cache names a release newer than this build.
func checkUpdateCheck(cfg config.Config) doctorCheck {
	setting, cachePath, err := releaseCheckPaths()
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
	check := doctorCheck{name: "release check", state: checkOK, detail: word + " (" + state.DescribeSource() + ")"}
	if cache, found, err := selfupdate.ReadCache(cachePath); err == nil && found && selfupdate.UpdateAvailable(doctorVersion, cache.Latest) {
		check.state = checkWarn
		check.detail += "; an update with bug fixes and new features is available: run " + brand.BinaryName + " update"
	}
	return check
}

// doctorVersion is the version that checkUpdateCheck compares with the latest release. A test replaces it.
var doctorVersion = version.Version
