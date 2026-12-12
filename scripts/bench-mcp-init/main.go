// Command bench-mcp-init measures cold stdio initialize latency of webtile-track mcp.
//
// Each sample starts in fresh HOME and XDG directories under -root, so no shared daemon is running when the sample
// begins. The mcp process starts the daemon, answers the initialize request, and the sample ends when the first
// stdout line arrives. After each sample the daemon is stopped by its PID; the program signals no process it did not
// start.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"time"
)

const (
	// maxSocketPath is the longest Unix socket path Linux accepts (sun_path holds 108 bytes including the NUL).
	maxSocketPath = 107
	// initializeRequest is the JSON-RPC initialize request written to mcp stdin, with a trailing newline.
	initializeRequest = `{"jsonrpc":"2.0","id":1,"method":"initialize",` +
		`"params":{"protocolVersion":"2025-06-18","capabilities":{},` +
		`"clientInfo":{"name":"bench-mcp-init","version":"0"}}}` + "\n"
	sampleTimeout = 90 * time.Second
	stopTimeout   = 10 * time.Second
	pollInterval  = 50 * time.Millisecond
	serviceName   = "webtile-track"
)

// sampleSubdirs are created empty before each sample; the daemon creates its own directories beneath them.
var sampleSubdirs = []string{"home", "config", "data", "cache", "state", "work"}

func main() {
	bin := flag.String("bin", "", "stripped webtile-track binary to measure")
	root := flag.String("root", "", "absolute scratch directory; one fresh sample directory per run is created under it")
	n := flag.Int("n", 15, "number of cold samples")
	flag.Parse()
	if *bin == "" || *root == "" || *n < 1 || !filepath.IsAbs(*root) {
		fmt.Fprintln(os.Stderr, "bench-mcp-init: need -bin, an absolute -root, and -n >= 1")
		os.Exit(2)
	}

	durations := make([]float64, 0, *n)
	for i := range *n {
		dir := filepath.Join(*root, fmt.Sprintf("s%02d", i+1))
		if err := prepareSampleDir(dir); err != nil {
			fmt.Fprintf(os.Stderr, "bench-mcp-init: sample %02d: %v\n", i+1, err)
			os.Exit(1)
		}
		d, err := measure(*bin, dir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "bench-mcp-init: sample %02d: %v\n", i+1, err)
			os.Exit(1)
		}
		ms := float64(d) / float64(time.Millisecond)
		durations = append(durations, ms)
		fmt.Printf("sample %02d: %.2f ms\n", i+1, ms)
	}

	lo, hi, median, p90 := summarize(durations)
	fmt.Printf("n=%d median=%.2f ms p90=%.2f ms min=%.2f ms max=%.2f ms\n", len(durations), median, p90, lo, hi)
}

// prepareSampleDir creates a new sample directory and its empty subdirectories. It fails when the directory exists,
// so a sample never reuses the state of an earlier run.
func prepareSampleDir(dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	for _, sub := range sampleSubdirs {
		if err := os.Mkdir(filepath.Join(dir, sub), 0o700); err != nil {
			return err
		}
	}
	return nil
}

// sampleEnv is the complete environment of one sample. It carries no WEBTILE_* variable and no owner setting; every
// state directory points into dir, and XDG_RUNTIME_DIR=dir places the daemon socket under dir.
func sampleEnv(dir string) []string {
	return []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + filepath.Join(dir, "home"),
		"XDG_CONFIG_HOME=" + filepath.Join(dir, "config"),
		"XDG_DATA_HOME=" + filepath.Join(dir, "data"),
		"XDG_CACHE_HOME=" + filepath.Join(dir, "cache"),
		"XDG_STATE_HOME=" + filepath.Join(dir, "state"),
		"XDG_RUNTIME_DIR=" + dir,
	}
}

// measure runs one cold sample: it spawns mcp, writes initialize, times the first stdout line, checks that the line
// is the initialize result of webtile-track, closes stdin so mcp exits, and stops the daemon that the sample started.
func measure(bin, dir string) (time.Duration, error) {
	socket := filepath.Join(dir, "webtile", "track", "daemon.sock")
	if len(socket) > maxSocketPath {
		return 0, fmt.Errorf("socket path is %d bytes, limit %d; use a shorter -root", len(socket), maxSocketPath)
	}

	ctx, cancel := context.WithTimeout(context.Background(), sampleTimeout)
	defer cancel()
	defer stopDaemonIfRunning(socket)

	stderr, err := os.Create(filepath.Join(dir, "mcp-stderr.log")) //nolint:gosec // G304: dir is a sample directory this program created with prepareSampleDir.
	if err != nil {
		return 0, err
	}
	defer func() { _ = stderr.Close() }()

	cmd := exec.CommandContext(ctx, bin, "mcp")
	cmd.Dir = filepath.Join(dir, "work")
	cmd.Env = sampleEnv(dir)
	cmd.Stderr = stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return 0, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return 0, err
	}

	start := time.Now()
	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("start mcp: %w", err)
	}
	if _, err := io.WriteString(stdin, initializeRequest); err != nil {
		return 0, fmt.Errorf("write initialize: %w", err)
	}
	line, err := bufio.NewReader(stdout).ReadBytes('\n')
	elapsed := time.Since(start)
	if err != nil {
		return 0, fmt.Errorf("read initialize response: %w", err)
	}
	if err := checkInitializeResponse(line); err != nil {
		return 0, err
	}

	if err := stdin.Close(); err != nil {
		return 0, fmt.Errorf("close mcp stdin: %w", err)
	}
	if err := cmd.Wait(); err != nil {
		return 0, fmt.Errorf("mcp exit: %w", err)
	}
	return elapsed, nil
}

// checkInitializeResponse accepts only a JSON-RPC result for id 1 whose serverInfo names webtile-track.
func checkInitializeResponse(line []byte) error {
	var resp struct {
		ID     int `json:"id"`
		Error  json.RawMessage
		Result struct {
			ServerInfo struct {
				Name string `json:"name"`
			} `json:"serverInfo"`
		} `json:"result"`
	}
	if err := json.Unmarshal(line, &resp); err != nil {
		return fmt.Errorf("initialize response is not JSON: %w", err)
	}
	if len(resp.Error) > 0 {
		return fmt.Errorf("initialize returned an error: %s", resp.Error)
	}
	if resp.ID != 1 || resp.Result.ServerInfo.Name != serviceName {
		return fmt.Errorf("unexpected initialize response: %s", line)
	}
	return nil
}

// healthPID asks the daemon on socket for its health document and returns the daemon's PID.
func healthPID(ctx context.Context, socket string) (int, error) {
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+serviceName+"/healthz", nil)
	if err != nil {
		return 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	var health struct {
		OK      bool   `json:"ok"`
		Service string `json:"service"`
		PID     int    `json:"pid"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&health); err != nil {
		return 0, err
	}
	if !health.OK || health.Service != serviceName || health.PID <= 0 {
		return 0, errors.New("socket does not answer as a webtile-track daemon")
	}
	return health.PID, nil
}

// stopDaemonIfRunning sends SIGTERM to the daemon answering on socket, waits for it to stop answering, and sends
// SIGKILL when it does not stop within stopTimeout. It does nothing when no daemon answers.
func stopDaemonIfRunning(socket string) {
	ctx, cancel := context.WithTimeout(context.Background(), stopTimeout)
	defer cancel()
	pid, err := healthPID(ctx, socket)
	if err != nil {
		return
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bench-mcp-init: find daemon pid %d: %v\n", pid, err)
		return
	}
	if err := proc.Signal(syscall.SIGTERM); err != nil {
		fmt.Fprintf(os.Stderr, "bench-mcp-init: SIGTERM daemon pid %d: %v\n", pid, err)
	}
	if waitGone(socket, stopTimeout) {
		return
	}
	if err := proc.Kill(); err != nil {
		fmt.Fprintf(os.Stderr, "bench-mcp-init: SIGKILL daemon pid %d: %v\n", pid, err)
	}
	if !waitGone(socket, stopTimeout) {
		fmt.Fprintf(os.Stderr, "bench-mcp-init: daemon pid %d still answers on %s\n", pid, socket)
	}
}

// waitGone polls the socket until no daemon answers or the timeout expires.
func waitGone(socket string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), pollInterval)
		_, err := healthPID(ctx, socket)
		cancel()
		if err != nil {
			return true
		}
		time.Sleep(pollInterval)
	}
	return false
}

// summarize returns the minimum, maximum, median and nearest-rank 90th percentile of ms (sorted in place).
func summarize(ms []float64) (lo, hi, median, p90 float64) {
	slices.Sort(ms)
	sorted := ms
	n := len(sorted)
	lo, hi = sorted[0], sorted[n-1]
	median = (sorted[(n-1)/2] + sorted[n/2]) / 2
	p90 = sorted[int(math.Ceil(0.9*float64(n)))-1]
	return lo, hi, median, p90
}
