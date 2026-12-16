package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/webtile-oss/track/internal/brand"
	"github.com/webtile-oss/track/internal/daemon"
)

const (
	agyPendingLockTimeout = 2 * time.Second
	// agyPendingMaxLines bounds combined staged output drained on one Antigravity PreInvocation while keeping
	// parallel same-conversation cards intact.
	agyPendingMaxLines = 80
)

// agyPreToolOutput matches Antigravity PreToolUse hook stdout. Decision is always "allow" so
// advisory memory hooks never block a tool call.
type agyPreToolOutput struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason,omitempty"`
}

// agyPreInvocationEnvelope matches Antigravity PreInvocation hook stdout.
type agyPreInvocationEnvelope struct {
	InjectSteps []agyInjectStep `json:"injectSteps"`
}

type agyInjectStep struct {
	SystemMessage agySystemMessage `json:"systemMessage"`
}

type agySystemMessage struct {
	SystemMessage string           `json:"systemMessage"`
	Metadata      *agyStepMetadata `json:"metadata,omitempty"`
}

type agyStepMetadata struct {
	UserMarkdown string `json:"user_markdown,omitempty"`
}

// agyPendingState is the lock-protected per-conversation staging record written by Antigravity hooks and drained
// on PreInvocation.
type agyPendingState struct {
	UpdatedAt time.Time `json:"updatedAt"`
	Messages  []string  `json:"messages,omitempty"`
}

func writeAgyPreInvocation(w io.Writer, text string) error {
	return writeCompactJSON(w, agyPreInvocationEnvelope{
		InjectSteps: []agyInjectStep{{
			SystemMessage: agySystemMessage{
				SystemMessage: text,
				Metadata: &agyStepMetadata{
					UserMarkdown: formatAgyUserMarkdown(text),
				},
			},
		}},
	})
}

func formatAgyUserMarkdown(text string) string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return ""
	}
	return fmt.Sprintf("**%s**\n\n```text\n%s\n```", brand.BinaryName, trimmed)
}

func agyPendingPaths(getenv func(string) string, conversationID string) (dataPath, lockPath, legacyPath string, ok bool) {
	id := strings.TrimSpace(conversationID)
	if id == "" {
		return "", "", "", false
	}
	base := ""
	if getenv != nil {
		base = strings.TrimSpace(getenv("XDG_RUNTIME_DIR"))
		if base == "" {
			base = strings.TrimSpace(getenv("XDG_CACHE_HOME"))
		}
	}
	if base == "" {
		if dir, err := os.UserCacheDir(); err == nil {
			base = dir
		}
	}
	if base == "" {
		return "", "", "", false
	}
	sum := sha256.Sum256([]byte(id))
	stem := hex.EncodeToString(sum[:16])
	dir := filepath.Join(base, "webtile", "track", "agy-pending")
	return filepath.Join(dir, stem+".json"), filepath.Join(dir, stem+".lock"), filepath.Join(dir, stem+".txt"), true
}

func withAgyPendingLock(lockPath string, fn func() error) error {
	dir := filepath.Dir(lockPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	deadline := time.Now().Add(agyPendingLockTimeout)
	backoff := 2 * time.Millisecond
	for {
		release, err := daemon.AcquireLock(lockPath)
		if err == nil {
			defer func() { _ = release() }()
			return fn()
		}
		if !errors.Is(err, daemon.ErrLocked) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(backoff)
		if backoff < 20*time.Millisecond {
			backoff *= 2
		}
	}
}

func loadAgyPendingStateLocked(dataPath, legacyPath string) agyPendingState {
	if info, err := os.Stat(dataPath); err == nil && info.Mode().IsRegular() {
		if raw, err := os.ReadFile(dataPath); err == nil { //nolint:gosec // G304: hashed path under user runtime/cache dir.
			var state agyPendingState
			if json.Unmarshal(raw, &state) == nil && time.Since(state.UpdatedAt) <= agyPendingTTL {
				return state
			}
		}
	}
	if info, err := os.Stat(legacyPath); err == nil && info.Mode().IsRegular() && time.Since(info.ModTime()) <= agyPendingTTL {
		if raw, err := os.ReadFile(legacyPath); err == nil { //nolint:gosec // G304: hashed path under user runtime/cache dir.
			if prev := strings.TrimSpace(string(raw)); prev != "" {
				return agyPendingState{
					UpdatedAt: info.ModTime().UTC(),
					Messages:  []string{prev},
				}
			}
		}
	}
	return agyPendingState{}
}

func saveAgyPendingStateLocked(dataPath, legacyPath string, state agyPendingState) error {
	_ = os.Remove(legacyPath)
	if len(state.Messages) == 0 {
		if err := os.Remove(dataPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	state.UpdatedAt = time.Now().UTC()
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	dir := filepath.Dir(dataPath)
	tmp, err := os.CreateTemp(dir, ".pending-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, dataPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

// stageAgyPending atomically appends msg to the conversation's lock-protected staging file so parallel
// PostToolUse/PreToolUse hooks for the same conversation never lose updates.
func stageAgyPending(getenv func(string) string, conversationID, msg string) error {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return nil
	}
	dataPath, lockPath, legacyPath, ok := agyPendingPaths(getenv, conversationID)
	if !ok {
		return nil
	}
	return withAgyPendingLock(lockPath, func() error {
		state := loadAgyPendingStateLocked(dataPath, legacyPath)
		if !slices.Contains(state.Messages, msg) {
			state.Messages = append(state.Messages, msg)
		}
		return saveAgyPendingStateLocked(dataPath, legacyPath, state)
	})
}

// drainAgyPending atomically reads and clears all unexpired staged messages for conversationID under the
// conversation lock, capping total output to agyPendingMaxLines lines.
func drainAgyPending(getenv func(string) string, conversationID string) string {
	dataPath, lockPath, legacyPath, ok := agyPendingPaths(getenv, conversationID)
	if !ok {
		return ""
	}
	var messages []string
	err := withAgyPendingLock(lockPath, func() error {
		state := loadAgyPendingStateLocked(dataPath, legacyPath)
		_ = os.Remove(dataPath)
		_ = os.Remove(legacyPath)
		if len(state.Messages) == 0 {
			return nil
		}
		if !state.UpdatedAt.IsZero() && time.Since(state.UpdatedAt) > agyPendingTTL {
			return nil
		}
		messages = state.Messages
		return nil
	})
	if err != nil || len(messages) == 0 {
		return ""
	}
	return joinBoundedPendingMessages(messages, agyPendingMaxLines)
}

func joinBoundedPendingMessages(messages []string, maxLines int) string {
	var kept []string
	used := 0
	for _, m := range messages {
		m = strings.TrimSpace(m)
		if m == "" {
			continue
		}
		lines := strings.Count(m, "\n") + 1
		if used+lines > maxLines {
			if len(kept) == 0 {
				kept = append(kept, capCard(m, maxLines))
			}
			break
		}
		kept = append(kept, m)
		used += lines
	}
	return strings.Join(kept, "\n")
}
