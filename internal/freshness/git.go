// Package freshness computes git-anchored freshness for Pattern Cards and runs the bounded git
// subprocesses shared by the miner and the engine. This file runs git with stdin on the null
// device, scrubbed webtile and git-redirection variables, a deadline, and a stdout cap.
package freshness

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/webtile-oss/track/internal/brand"
	"github.com/webtile-oss/track/internal/config"
	"github.com/webtile-oss/track/internal/terr"
	"github.com/webtile-oss/track/internal/workdir"
)

// gitWaitDelay bounds how long RunGit waits for git's output pipes to close after git exits.
const gitWaitDelay = time.Second

// gitStderrLimit caps how much git error text is kept in an error message.
const gitStderrLimit = 512

// gitRedirectVars are git environment variables that move repository discovery away from the
// working directory, so RunGit removes them before starting git.
var gitRedirectVars = []string{"GIT_DIR", "GIT_COMMON_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY"}

// ErrOutputTooLarge reports that git wrote more stdout than RunGit allows. The process is stopped.
var ErrOutputTooLarge = errors.New("git output exceeds the byte limit")

// RunGit runs git with args in dir and returns its standard output. Git reads from the null device,
// runs under timeout (config.DefaultGitTimeout when timeout is not positive), and receives an
// environment without WEBTILE_* and git directory-redirection variables. Stdout larger than maxBytes
// stops the process and returns ErrOutputTooLarge. A deadline returns terr.CodeTimeout; a canceled
// caller context returns the context error. A non-zero exit returns an error carrying git's stderr.
func RunGit(ctx context.Context, dir string, timeout time.Duration, maxBytes int64, args ...string) ([]byte, error) {
	if timeout <= 0 {
		timeout = config.DefaultGitTimeout
	}
	gitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	workDir, err := workdir.Resolve("git", dir)
	if err != nil {
		return nil, err
	}

	stdout := &capBuffer{limit: maxBytes, cancel: cancel}
	var stderr bytes.Buffer
	cmd := exec.CommandContext(gitCtx, "git", args...) //nolint:gosec // G204: fixed binary name; arguments are built by package callers from validated values.
	cmd.Dir = workDir
	cmd.Env = gitEnv(os.Environ())
	cmd.Stdin = nil
	cmd.Stdout = stdout
	cmd.Stderr = &stderr
	cmd.WaitDelay = gitWaitDelay
	err = cmd.Run()

	sub := subcommand(args)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, fmt.Errorf("run git %s: %w", sub, ctxErr)
	}
	if stdout.overflowed {
		return nil, ErrOutputTooLarge
	}
	if gitCtx.Err() != nil {
		return nil, terr.Wrap(terr.CodeTimeout, fmt.Sprintf("git %s exceeded its %s deadline", sub, timeout), gitCtx.Err())
	}
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > gitStderrLimit {
			msg = msg[:gitStderrLimit]
		}
		return nil, fmt.Errorf("git %s failed: %w: %s", sub, err, msg)
	}
	return stdout.buf.Bytes(), nil
}

// subcommand returns the git subcommand in args, skipping leading "-c name=value" configuration pairs.
func subcommand(args []string) string {
	for i := 0; i < len(args); i++ {
		if args[i] == "-c" {
			i++
			continue
		}
		return args[i]
	}
	return ""
}

// gitEnv returns environ without WEBTILE_* variables and without git directory-redirection variables,
// with terminal prompts and optional index locks disabled. Keys are matched case-insensitively because
// Windows environment names are.
func gitEnv(environ []string) []string {
	prefix := brand.ScrubEnvPrefix()
	kept := make([]string, 0, len(environ)+2)
	for _, kv := range environ {
		key, _, _ := strings.Cut(kv, "=")
		if len(key) >= len(prefix) && strings.EqualFold(key[:len(prefix)], prefix) {
			continue
		}
		if slices.ContainsFunc(gitRedirectVars, func(name string) bool { return strings.EqualFold(key, name) }) {
			continue
		}
		kept = append(kept, kv)
	}
	return append(kept, "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0")
}

// capBuffer collects stdout up to limit bytes. Writing past the limit marks the buffer overflowed and
// cancels the git process, so a runaway command cannot grow memory without bound.
type capBuffer struct {
	buf        bytes.Buffer
	limit      int64
	overflowed bool
	cancel     context.CancelFunc
	mu         sync.Mutex
}

// Write appends p, or cancels the process and reports the overflow when the limit would be exceeded.
func (c *capBuffer) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.overflowed {
		return len(p), nil
	}
	if int64(c.buf.Len())+int64(len(p)) > c.limit {
		c.overflowed = true
		c.cancel()
		return len(p), nil
	}
	c.buf.Write(p)
	return len(p), nil
}
