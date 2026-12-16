// Package engine implements the Webtile Track backend. This file implements the silent-unless-hit hook protocol:
// pre-edit prechecks and snapshots, failure lookups that inject a card on a hit, fail-to-pass draft capture
// guarded against flaky runs, and edit tracking for each open episode.
package engine

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/repoid"
	"github.com/webtile-oss/track/internal/safety"
	"github.com/webtile-oss/track/internal/terr"
)

// Hook actions returned to the CLI. The CLI emits nothing for silent.
const (
	actionSilent       = "silent"
	actionInjectCard   = "inject_card"
	actionNudgeRecord  = "nudge_record"
	actionPrecheckWarn = "precheck_warn"
)

// HandleHookEvent serves one normalized PreToolUse or PostToolUse event. A "pre" event with files runs a precheck and
// records the pre-edit content of open episodes. A "post" event with an exit code is a command: a failure opens an
// episode and may inject a card, and a pass may save a draft card. A "post" event marked lookup-only is a command whose
// exit code is unknown and is answered by a read-only lookup. Any other "post" event without an exit code is an edit,
// which is attached to the open episodes of the session. Every other event is silent.
func (s *Service) HandleHookEvent(ctx context.Context, req model.HookEventRequest) (*model.HookEventResponse, error) {
	switch req.Phase {
	case "pre":
		return s.hookPre(ctx, req)
	case "post":
		return s.hookPost(ctx, req)
	default:
		return nil, terr.New(terr.CodeInvalidRequest, fmt.Sprintf("hook phase must be pre or post, got %q", req.Phase))
	}
}

// silentResponse is the response for an event with nothing useful to say.
func silentResponse() *model.HookEventResponse {
	return &model.HookEventResponse{Action: actionSilent}
}

// hookPre runs the precheck for the files of a pre-edit event and records their content for open episodes.
func (s *Service) hookPre(ctx context.Context, req model.HookEventRequest) (*model.HookEventResponse, error) {
	if len(req.Files) == 0 {
		return silentResponse(), nil
	}
	l, err := s.acquire(ctx, req.Workspace)
	if err != nil {
		return nil, err
	}
	defer l.release()
	files := l.repoPaths(req.Files)
	if len(files) == 0 {
		return silentResponse(), nil
	}
	s.episodes.touch(l.ident.ID, req.SessionID, false, sampleFiles(l.ident.Root, files))
	warnings, err := s.precheckFiles(ctx, l, files, false, s.cfg.MaxLookupCards)
	if err != nil {
		return nil, err
	}
	if len(warnings) == 0 {
		return silentResponse(), nil
	}
	return &model.HookEventResponse{Action: actionPrecheckWarn, Message: precheckMessage(warnings)}, nil
}

// hookPost dispatches a post-tool event by its exit code and its files.
func (s *Service) hookPost(ctx context.Context, req model.HookEventRequest) (*model.HookEventResponse, error) {
	switch {
	case req.HasExit && req.ExitCode != 0:
		return s.hookFailure(ctx, req)
	case req.HasExit:
		return s.hookPass(ctx, req)
	case req.LookupOnly:
		return s.hookKnownFailure(ctx, req)
	case len(req.Files) > 0:
		return s.hookEdit(ctx, req)
	default:
		return silentResponse(), nil
	}
}

// hookFailure opens or refreshes the fail episode of the command and looks up a card for the failing output. The
// passing baseline of the same command, when one is cached, is subtracted before fingerprinting. A verified top card
// is injected, and so is a draft card whose fingerprint matches exactly. Every other outcome is silent.
func (s *Service) hookFailure(ctx context.Context, req model.HookEventRequest) (*model.HookEventResponse, error) {
	ident, err := repoid.Resolve(ctx, req.Workspace)
	if err != nil {
		return nil, err
	}
	command := normalizeCommand(req.Command)
	var baseline string
	if command != "" {
		baseline, _ = s.passes.get(passKey{repoID: ident.ID, command: command})
	}
	sig := extractSignature(req.Output, baseline, ident, true)
	if command != "" {
		s.episodes.failed(episodeKey{repoID: ident.ID, sessionID: req.SessionID, command: command}, sig)
	}

	l, err := s.leaseFor(ctx, ident)
	if err != nil {
		return nil, err
	}
	defer l.release()
	resp, err := s.lookupWith(ctx, l, model.LookupRequest{ErrorOutput: req.Output}, sig, lookupObserved)
	if err != nil {
		return nil, err
	}
	if resp.Status != model.StatusFound || len(resp.Cards) == 0 {
		return silentResponse(), nil
	}
	top := resp.Cards[0]
	if !injectable(top, sig.FPApp) {
		return silentResponse(), nil
	}
	return &model.HookEventResponse{
		Action:  actionInjectCard,
		CardID:  top.Card.ID,
		Message: safety.FormatUntrustedCard(top),
		Cards:   []model.RetrievedCard{top},
	}, nil
}

// hookKnownFailure answers a command result whose exit status is unknown. It changes nothing: it opens no episode and
// caches no baseline. Without an exit status the output may belong to a passing command, so a card is injected only
// when the output is exactly a failure that a card records, never for a looser lexical match.
func (s *Service) hookKnownFailure(ctx context.Context, req model.HookEventRequest) (*model.HookEventResponse, error) {
	ident, err := repoid.Resolve(ctx, req.Workspace)
	if err != nil {
		return nil, err
	}
	sig := extractSignature(req.Output, "", ident, true)
	if sig.FPApp == "" {
		return silentResponse(), nil
	}
	l, err := s.leaseFor(ctx, ident)
	if err != nil {
		return nil, err
	}
	defer l.release()
	exact, err := l.st.LookupExact(ctx, sig.FPApp, "", sig.AlgoVersion, s.cfg.MaxLookupCards*candidateFactor)
	if err != nil {
		return nil, err
	}
	cards, err := s.rankCandidates(ctx, l, scoredCandidates(exact), false, s.cfg.MaxLookupCards, nil)
	if err != nil {
		return nil, err
	}
	if len(cards) == 0 || !injectable(cards[0], sig.FPApp) {
		return silentResponse(), nil
	}
	top := cards[0]
	return &model.HookEventResponse{
		Action:  actionInjectCard,
		CardID:  top.Card.ID,
		Message: safety.FormatUntrustedCard(top),
		Cards:   []model.RetrievedCard{top},
	}, nil
}

// injectable reports whether the top retrieved card may be injected into agent context: a verified card, or a draft
// whose fingerprint equals the failing run's exactly.
func injectable(top model.RetrievedCard, fpApp string) bool {
	switch top.Card.Tier {
	case model.TierVerified:
		return true
	case model.TierDraft:
		return fpApp != "" && top.Card.Signature.FPApp == fpApp
	default:
		return false
	}
}

// hookPass caches the scrubbed output of the passing command. When an open fail episode of the same command exists,
// the flaky-run guard decides whether it becomes a draft: a pass with no intervening edit closes the episode and
// saves nothing. A pass after an edit saves a draft card and asks the agent to promote it.
func (s *Service) hookPass(ctx context.Context, req model.HookEventRequest) (*model.HookEventResponse, error) {
	ident, err := repoid.Resolve(ctx, req.Workspace)
	if err != nil {
		return nil, err
	}
	command := normalizeCommand(req.Command)
	if command == "" {
		return silentResponse(), nil
	}
	scrubbed, _ := safety.ScrubText(req.Output)
	s.passes.put(passKey{repoID: ident.ID, command: command}, scrubbed)

	ep, ok := s.episodes.take(episodeKey{repoID: ident.ID, sessionID: req.SessionID, command: command})
	if !ok || !ep.editedAfterFail {
		return silentResponse(), nil
	}

	l, err := s.leaseFor(ctx, ident)
	if err != nil {
		return nil, err
	}
	defer l.release()
	draft, err := s.record(ctx, l, draftRequest(ep), ep.sig)
	if err != nil {
		return nil, err
	}
	if draft.Quarantined || draft.ID == "" {
		return silentResponse(), nil
	}
	return &model.HookEventResponse{
		Action:  actionNudgeRecord,
		CardID:  draft.ID,
		Message: fmt.Sprintf("Webtile Track saved draft pattern %s from fail->pass. Call record with root_cause and dead_ends to promote it.", draft.ID),
	}, nil
}

// draftRequest builds the record request of the draft card for a fail-to-pass episode. The verify commands are the
// command itself, and the dead ends are the undone attempts that the episode observed.
func draftRequest(ep episode) model.RecordRequest {
	fixPattern := ""
	if len(ep.touched) > 0 {
		fixPattern = "edited " + strings.Join(ep.touched, ", ") + " between the failing and the passing run"
	}
	return model.RecordRequest{
		Title:         "Fail to pass: " + truncateRunes(ep.command, draftTitleRunes),
		Files:         ep.touched,
		DeadEnds:      ep.deadEnds,
		FixPattern:    fixPattern,
		VerifyRepro:   ep.command,
		VerifyConfirm: ep.command,
		Source:        model.SourceHookEpisode,
		Tier:          model.TierDraft,
	}
}

// draftTitleRunes bounds the command part of a draft title, so that the whole title fits the title cap.
const draftTitleRunes = 100

// hookEdit attaches the edited files to the open fail episodes of the session and snapshots their content after the
// edit. It never returns advice.
func (s *Service) hookEdit(ctx context.Context, req model.HookEventRequest) (*model.HookEventResponse, error) {
	ident, err := repoid.Resolve(ctx, req.Workspace)
	if err != nil {
		return nil, err
	}
	files := repoPathsFor(ident, req.Files)
	if len(files) > 0 {
		s.episodes.touch(ident.ID, req.SessionID, true, sampleFiles(ident.Root, files))
	}
	return silentResponse(), nil
}

// normalizeCommand returns the comparison key of a shell command: whitespace collapsed, and a leading "cd <dir> &&"
// removed, so that the same check run from another directory is one command.
func normalizeCommand(command string) string {
	c := strings.TrimSpace(command)
	if strings.HasPrefix(c, "cd ") {
		if _, rest, ok := strings.Cut(c, "&&"); ok {
			c = rest
		}
	}
	return strings.Join(strings.Fields(c), " ")
}

// sampleFiles reads the current content of each repository-relative file for the episode trails. A file that cannot
// be read is still sampled, with readable false, so that an edit to it is attached to the episode.
func sampleFiles(root string, files []string) []fileSample {
	out := make([]fileSample, 0, len(files))
	dir, err := os.OpenRoot(root)
	if err != nil {
		for _, f := range files {
			out = append(out, fileSample{path: f})
		}
		return out
	}
	defer func() { _ = dir.Close() }()
	for _, f := range files {
		content, ok := readBounded(dir, f)
		out = append(out, fileSample{path: f, content: content, readable: ok})
	}
	return out
}

// readBounded returns the content of the regular file rel under dir. It reports false when the file is missing, is
// not a regular file, or is larger than maxSnapshotBytes. Opening through os.Root keeps symbolic links from leaving
// the repository.
func readBounded(dir *os.Root, rel string) (string, bool) {
	f, err := dir.Open(filepath.FromSlash(rel))
	if err != nil {
		return "", false
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxSnapshotBytes {
		return "", false
	}
	data, err := io.ReadAll(io.LimitReader(f, maxSnapshotBytes+1))
	if err != nil || len(data) > maxSnapshotBytes {
		return "", false
	}
	return string(data), true
}
