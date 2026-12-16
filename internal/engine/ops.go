// Package engine implements the Webtile Track backend. This file serves the administrative operations: feedback,
// inspection, mining, JSONL export and import, and repository status.
package engine

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/webtile-oss/track/internal/miner"
	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/terr"
	"github.com/webtile-oss/track/internal/version"
)

// Inspection modes and list sizes.
const (
	inspectModeCard       = "card"
	inspectModeDrafts     = "drafts"
	inspectModeStats      = "stats"
	inspectModeQuarantine = "quarantine"
	defaultInspectLimit   = 20
	maxInspectLimit       = 100
	// maxQuarantinePayloadRunes bounds the quarantined payload that Inspect returns, so that a blocked
	// prompt-injection block is never replayed in full.
	maxQuarantinePayloadRunes = 240
)

// flattenPayload joins the whitespace-separated words of text into one line of at most maxQuarantinePayloadRunes
// runes.
func flattenPayload(text string) string {
	return truncateRunes(strings.Join(strings.Fields(text), " "), maxQuarantinePayloadRunes)
}

// Feedback records whether a retrieved card worked, failed, is stale, or did not apply. The response carries the
// updated trust counts, the Wilson lower bound, and the freshness. A stale outcome takes effect at once, so later
// lookups exclude the card.
func (s *Service) Feedback(ctx context.Context, req model.FeedbackRequest) (*model.FeedbackResponse, error) {
	cardID := strings.TrimSpace(req.CardID)
	if cardID == "" {
		return nil, terr.New(terr.CodeInvalidRequest, "feedback requires a card_id")
	}
	switch req.Result {
	case model.OutcomeWorked, model.OutcomeFailed, model.OutcomeStale, model.OutcomeDidNotApply:
	default:
		return nil, terr.New(terr.CodeInvalidRequest, "feedback result must be worked, failed, stale, or did_not_apply, got "+string(req.Result))
	}
	l, err := s.acquire(ctx, req.Workspace)
	if err != nil {
		return nil, err
	}
	defer l.release()
	card, err := l.st.RecordOutcome(ctx, cardID, req.Result, req.RunRef, req.Note)
	if err != nil {
		return nil, err
	}
	worked, failed := card.Provenance.WorkedCount, card.Provenance.FailedCount
	return &model.FeedbackResponse{
		CardID:      card.ID,
		WorkedCount: worked,
		FailedCount: failed,
		WilsonScore: model.WilsonLowerBound(worked, failed),
		Freshness:   card.Provenance.Freshness,
		Tier:        card.Tier,
	}, nil
}

// Inspect serves one of four views. Mode "card" returns one card with its anchors and outcomes, "drafts" lists
// unrefined draft cards, "stats" reports store statistics, and "quarantine" lists blocked inputs. An empty mode is
// "card" when an ID is given and "stats" otherwise. The response is always advisory. Quarantined payloads are
// flattened to one line of at most maxQuarantinePayloadRunes runes, so a blocked injection is never replayed whole.
func (s *Service) Inspect(ctx context.Context, req model.InspectRequest) (*model.InspectResponse, error) {
	id := strings.TrimSpace(req.ID)
	mode := strings.TrimSpace(req.Mode)
	if mode == "" {
		mode = inspectModeStats
		if id != "" {
			mode = inspectModeCard
		}
	}
	limit := req.Limit
	if limit <= 0 {
		limit = defaultInspectLimit
	}
	limit = min(limit, maxInspectLimit)

	l, err := s.acquire(ctx, req.Workspace)
	if err != nil {
		return nil, err
	}
	defer l.release()
	res := &model.InspectResponse{RepoID: l.ident.ID, Advisory: true}
	switch mode {
	case inspectModeCard:
		if id == "" {
			return nil, terr.New(terr.CodeInvalidRequest, "inspect mode card requires an id")
		}
		card, anchors, outcomes, err := l.st.GetCard(ctx, id)
		if err != nil {
			return nil, err
		}
		head := s.repoHead(ctx, l.ident)
		fresh, drift := s.freshnessOf(ctx, l.ident, head, *card, anchors)
		card.Provenance.Freshness = fresh
		card.Provenance.DriftReason = drift
		res.Card, res.Anchors, res.Outcomes = card, anchors, outcomes
	case inspectModeDrafts:
		drafts, err := l.st.ListCards(ctx, model.CardFilter{Tier: model.TierDraft, Limit: limit})
		if err != nil {
			return nil, err
		}
		res.Drafts = drafts
	case inspectModeStats:
		stats, err := l.st.Stats(ctx)
		if err != nil {
			return nil, err
		}
		res.Stats = &stats
	case inspectModeQuarantine:
		items, err := l.st.ListQuarantine(ctx, limit)
		if err != nil {
			return nil, err
		}
		for i := range items {
			items[i].TitleHint = flattenPayload(items[i].TitleHint)
			items[i].Payload = flattenPayload(items[i].Payload)
		}
		res.Quarantine = items
	default:
		return nil, terr.New(terr.CodeInvalidRequest, fmt.Sprintf("inspect mode must be card, drafts, stats, or quarantine, got %q", mode))
	}
	return res, nil
}

// Mine runs the deterministic miners over git history, transcripts, or both. Mode "git" is the default and reads
// fix commits. Mode "sessions" reads the transcripts in SessionPaths and requires at least one path. Mode "all" runs
// git mining, and runs session mining only when SessionPaths is given.
func (s *Service) Mine(ctx context.Context, req model.MineRequest) (*model.MineResponse, error) {
	mode := strings.TrimSpace(req.Mode)
	if mode == "" {
		mode = "git"
	}
	switch mode {
	case "git", "all":
	case "sessions":
		if len(req.SessionPaths) == 0 {
			return nil, terr.New(terr.CodeInvalidRequest, "mine mode sessions requires session_paths")
		}
	default:
		return nil, terr.New(terr.CodeInvalidRequest, fmt.Sprintf("mine mode must be git, sessions, or all, got %q", mode))
	}
	l, err := s.acquire(ctx, req.Workspace)
	if err != nil {
		return nil, err
	}
	defer l.release()

	res := &model.MineResponse{RepoID: l.ident.ID}
	if mode == "git" || mode == "all" {
		git, err := miner.MineGit(ctx, l.ident.Root, l.st, miner.GitOptions{
			MaxCommits: req.MaxCommits,
			Since:      req.Since,
			Timeout:    s.cfg.GitTimeout,
		})
		if err != nil {
			return nil, err
		}
		res.CommitsScanned = git.CommitsScanned
		res.CardsCreated += git.CardsCreated
		res.CardsDeduped += git.CardsDeduped
		res.CoChangeEdges = git.CoChangeEdges
	}
	if mode == "sessions" || (mode == "all" && len(req.SessionPaths) > 0) {
		sessions, err := miner.MineSessions(ctx, l.ident.Root, l.st, req.SessionPaths)
		if err != nil {
			return nil, err
		}
		res.SessionsScanned = sessions.FilesScanned
		res.CardsCreated += sessions.CardsCreated
		res.CardsDeduped += sessions.CardsDeduped
	}
	return res, nil
}

// Export writes every card as JSON Lines. Without a path the lines are returned inline in Data. With a path they are
// written atomically to that file, where a relative path resolves against the repository root and parent directories
// must already exist. The file must lie inside the repository root or the exports directory under the data root, and
// a path with ".." segments, a symbolic link, or a directory is refused. An existing regular file is replaced.
func (s *Service) Export(ctx context.Context, req model.ExportRequest) (*model.ExportResponse, error) {
	rawPath := strings.TrimSpace(req.Path)
	l, err := s.acquire(ctx, req.Workspace)
	if err != nil {
		return nil, err
	}
	defer l.release()

	if rawPath == "" {
		var buf bytes.Buffer
		count, err := l.st.ExportJSONL(ctx, &buf)
		if err != nil {
			return nil, err
		}
		return &model.ExportResponse{RepoID: l.ident.ID, Count: count, Data: buf.String()}, nil
	}
	target, err := s.resolveExportPath(l.ident.Root, rawPath)
	if err != nil {
		return nil, err
	}
	count, err := writeExportFile(ctx, target, func(w io.Writer) (int, error) {
		return l.st.ExportJSONL(ctx, w)
	})
	if err != nil {
		return nil, err
	}
	return &model.ExportResponse{RepoID: l.ident.ID, Count: count, Path: target}, nil
}

// writeExportFile writes the export produced by write to a temporary file beside target and renames it into place,
// so that a failed export never leaves a partial file. It returns the count that write reports.
func writeExportFile(ctx context.Context, target string, write func(io.Writer) (int, error)) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), ".webtile-track-export-*.jsonl")
	if err != nil {
		return 0, terr.Wrap(terr.CodeInternal, "create export file", err)
	}
	tmpName := tmp.Name()
	w := bufio.NewWriter(tmp)
	count, err := write(w)
	if err == nil {
		err = w.Flush()
	}
	closeErr := tmp.Close()
	if err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmpName, target)
	}
	if err != nil {
		_ = os.Remove(tmpName)
		return 0, err
	}
	return count, nil
}

// Import reads cards from a file or directory in one of the accepted formats and stores them through the ingest
// pipeline. The path is required. A relative path resolves against the repository root. The source must lie inside
// the repository root or the exports directory under the data root, and the format defaults to auto.
func (s *Service) Import(ctx context.Context, req model.ImportRequest) (*model.ImportResponse, error) {
	path := strings.TrimSpace(req.Path)
	if path == "" {
		return nil, terr.New(terr.CodeInvalidRequest, "import requires a path")
	}
	if strings.ContainsRune(path, 0) {
		return nil, terr.New(terr.CodeInvalidRequest, "import path must not contain NUL")
	}
	format := strings.TrimSpace(req.Format)
	if format == "" {
		format = miner.FormatAuto
	}
	switch format {
	case miner.FormatAuto, miner.FormatJSONL, miner.FormatSolutions, miner.FormatProjectMem, miner.FormatComemor:
	default:
		return nil, terr.New(terr.CodeInvalidRequest, fmt.Sprintf("import format must be auto, jsonl, solutions, projectmem, or comemor, got %q", format))
	}
	l, err := s.acquire(ctx, req.Workspace)
	if err != nil {
		return nil, err
	}
	defer l.release()
	source, err := s.resolveImportSource(l.ident.Root, path)
	if err != nil {
		return nil, err
	}
	stats, err := miner.ImportFiles(ctx, l.ident.Root, l.st, format, source)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, terr.Wrap(terr.CodeNotFound, fmt.Sprintf("import path %s does not exist", path), err)
		}
		return nil, err
	}
	return &model.ImportResponse{RepoID: l.ident.ID, Stats: stats}, nil
}

// Status reports the version, the repository identity, its store path, its open episodes, and its store statistics.
func (s *Service) Status(ctx context.Context, req model.StatusRequest) (*model.StatusResponse, error) {
	l, err := s.acquire(ctx, req.Workspace)
	if err != nil {
		return nil, err
	}
	defer l.release()
	stats, err := l.st.Stats(ctx)
	if err != nil {
		return nil, err
	}
	return &model.StatusResponse{
		Version:        version.Current().Version,
		RepoID:         l.ident.ID,
		RepoRoot:       l.ident.Root,
		DBPath:         l.dbPath,
		ActiveEpisodes: s.episodes.count(l.ident.ID),
		Stats:          &stats,
	}, nil
}
