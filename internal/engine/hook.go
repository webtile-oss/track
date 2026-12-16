// Package engine implements the Webtile Track backend. This file implements the silent-unless-hit hook protocol:
// pre-edit prechecks and snapshots, failure lookups that inject a card on a hit, fail-to-pass draft capture
// guarded against flaky runs, and edit tracking for each open episode.
package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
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

// hydrateEpisodes loads any unexpired persisted episodes for (l.ident.ID, sessionID) once per Service instance so
// fail->edit->pass workflows survive daemon restarts and standalone hook invocations.
func (s *Service) hydrateEpisodes(ctx context.Context, l *lease, sessionID string) {
	if !s.episodes.needsHydrate(l.ident.ID, sessionID) {
		return
	}
	recs, err := l.st.LoadEpisodes(ctx, sessionID, s.now().Add(-s.cfg.EpisodeTTL))
	if err != nil {
		s.logger.Debug("load persisted episodes", "repo_id", l.ident.ID, "error", err)
		return
	}
	s.episodes.markHydrated(l.ident.ID, sessionID, recs)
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
	s.hydrateEpisodes(ctx, l, req.SessionID)
	if s.episodes.hasOpenFor(l.ident.ID, req.SessionID) {
		for _, rec := range s.episodes.touch(l.ident.ID, req.SessionID, false, sampleFiles(l.ident.Root, files)) {
			if err := l.st.SaveEpisode(ctx, rec); err != nil {
				s.logger.Debug("persist pre-edit episode", "repo_id", l.ident.ID, "error", err)
			}
		}
	}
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

	l, err := s.leaseFor(ctx, ident)
	if err != nil {
		return nil, err
	}
	defer l.release()
	if command != "" {
		s.hydrateEpisodes(ctx, l, req.SessionID)
		var sigSamples []fileSample
		if sigFiles := repoPathsFor(ident, sig.Files); len(sigFiles) > 0 {
			sigSamples = sampleFiles(ident.Root, sigFiles)
		}
		rec, prune := s.episodes.failed(episodeKey{repoID: ident.ID, sessionID: req.SessionID, command: command}, sig, sigSamples)
		if err := l.st.SaveEpisode(ctx, rec); err != nil {
			s.logger.Debug("persist fail episode", "repo_id", ident.ID, "error", err)
		} else if prune {
			_ = l.st.PruneEpisodes(ctx, s.now().Add(-s.cfg.EpisodeTTL), maxEpisodes)
		}
	}

	resp, err := s.lookupWith(ctx, l, model.LookupRequest{ErrorOutput: req.Output}, sig, lookupObserved)
	if err != nil {
		return nil, err
	}
	if resp.Status != model.StatusFound || len(resp.Cards) == 0 {
		return silentResponse(), nil
	}
	top, ok := firstInjectable(resp.Cards, sig.FPApp)
	if !ok {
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
	top, ok := firstInjectable(cards, sig.FPApp)
	if !ok {
		return silentResponse(), nil
	}
	return &model.HookEventResponse{
		Action:  actionInjectCard,
		CardID:  top.Card.ID,
		Message: safety.FormatUntrustedCard(top),
		Cards:   []model.RetrievedCard{top},
	}, nil
}

// firstInjectable returns the highest-ranked card in cards that clears the injection trust and tier gate.
func firstInjectable(cards []model.RetrievedCard, fpApp string) (model.RetrievedCard, bool) {
	for _, c := range cards {
		if injectable(c, fpApp) {
			return c, true
		}
	}
	return model.RetrievedCard{}, false
}

// injectable reports whether the retrieved card may be injected into agent context: it must clear the trust floor,
// must not be stale, and must be either verified or a draft whose fingerprint equals the failing run's exactly.
func injectable(top model.RetrievedCard, fpApp string) bool {
	if top.Match.Freshness == model.FreshnessStale {
		return false
	}
	if !model.TrustedForInjection(top.Card.Provenance.WorkedCount, top.Card.Provenance.FailedCount) {
		return false
	}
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
// the flaky-run guard checks that a net substantive non-comment code diff exists before saving a draft card.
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

	l, err := s.leaseFor(ctx, ident)
	if err != nil {
		return nil, err
	}
	defer l.release()
	s.hydrateEpisodes(ctx, l, req.SessionID)

	ep, ok := s.episodes.take(episodeKey{repoID: ident.ID, sessionID: req.SessionID, command: command})
	if !ok {
		return silentResponse(), nil
	}
	if err := l.st.DeleteEpisode(ctx, req.SessionID, command); err != nil {
		s.logger.Debug("delete closed episode", "repo_id", ident.ID, "error", err)
	}
	if !ep.editedAfterFail || !ep.hasSubstantiveDiff(sampleFiles(ident.Root, ep.touched)) {
		return silentResponse(), nil
	}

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
	if len(files) == 0 {
		return silentResponse(), nil
	}
	l, err := s.leaseFor(ctx, ident)
	if err != nil {
		return nil, err
	}
	defer l.release()
	s.hydrateEpisodes(ctx, l, req.SessionID)
	if s.episodes.hasOpenFor(ident.ID, req.SessionID) {
		for _, rec := range s.episodes.touch(ident.ID, req.SessionID, true, sampleFiles(ident.Root, files)) {
			if err := l.st.SaveEpisode(ctx, rec); err != nil {
				s.logger.Debug("persist edit episode", "repo_id", ident.ID, "error", err)
			}
		}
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
		content, ok, missing := readBounded(dir, f)
		out = append(out, fileSample{path: f, content: content, readable: ok, missing: missing})
	}
	return out
}

// readBounded returns the content of the regular file rel under dir. It reports missing=true when rel does not exist
// yet, and readable=false when the file is missing, is not a regular file, or is larger than maxSnapshotBytes.
// Opening through os.Root keeps symbolic links from leaving the repository.
func readBounded(dir *os.Root, rel string) (content string, readable, missing bool) {
	f, err := dir.Open(filepath.FromSlash(rel))
	if err != nil {
		return "", false, errors.Is(err, fs.ErrNotExist)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxSnapshotBytes {
		return "", false, false
	}
	data, err := io.ReadAll(io.LimitReader(f, maxSnapshotBytes+1))
	if err != nil || len(data) > maxSnapshotBytes {
		return "", false, false
	}
	return string(data), true, false
}
