// Package engine implements the Webtile Track backend. This file runs the Programmatic Grounding Gate for
// Pattern Cards: source and tier resolution, file anchor verification, secret scrubbing, prompt-injection
// quarantine, field caps, deduplication, and supersession.
package engine

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/webtile-oss/track/internal/freshness"
	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/safety"
	"github.com/webtile-oss/track/internal/signature"
	"github.com/webtile-oss/track/internal/terr"
)

// idHexLen is the number of hexadecimal characters that follow the prefix of a generated ID.
const idHexLen = 24

// anchorFile is one verified repository file that a card anchors, with its content hash at record time.
type anchorFile struct {
	path string
	hash string
}

// Record saves a Pattern Card after the grounding gate. The title is required. The signature comes from the error
// output, or from the error pattern when no output is given. Explicit request fields win over extracted ones.
// Prompt-injection hits quarantine the card instead of indexing it. Duplicates merge into the existing card, and
// req.Supersedes names a card that the new card replaces.
func (s *Service) Record(ctx context.Context, req model.RecordRequest) (*model.RecordResponse, error) {
	if strings.TrimSpace(req.Title) == "" {
		return nil, terr.New(terr.CodeInvalidRequest, "record title is required")
	}
	l, err := s.acquire(ctx, req.Workspace)
	if err != nil {
		return nil, err
	}
	defer l.release()
	text := req.ErrorOutput
	if strings.TrimSpace(text) == "" {
		text = req.ErrorPattern
	}
	return s.record(ctx, l, req, extractSignature(text, "", l.ident.Root))
}

// record runs the grounding gate for req with sig already extracted. The hook path reuses it with the signature of
// the failing run, so the draft card carries the same fingerprint that the lookup matched.
func (s *Service) record(ctx context.Context, l *lease, req model.RecordRequest, sig signature.Extracted) (*model.RecordResponse, error) {
	source, tier, err := recordSourceTier(req)
	if err != nil {
		return nil, err
	}
	supersedes := strings.TrimSpace(req.Supersedes)
	if supersedes != "" {
		if _, _, _, err := l.st.GetCard(ctx, supersedes); err != nil {
			return nil, err
		}
	}
	id, err := newCardID()
	if err != nil {
		return nil, err
	}

	kept, dropped, redactions := verifyFiles(l.ident.Root, firstNonEmpty(req.Files, sig.Files))
	files := make([]string, 0, len(kept))
	anchors := make([]model.Anchor, 0, len(kept))
	for _, f := range kept {
		files = append(files, f.path)
		anchors = append(anchors, model.Anchor{CardID: id, Role: model.AnchorFix, Path: f.path, LineHash: f.hash})
	}

	card := model.Card{
		ID:     id,
		Tier:   tier,
		Source: source,
		Title:  strings.TrimSpace(req.Title),
		Signature: model.Signature{
			AlgoVersion:  model.SignatureAlgoVersion,
			FPApp:        sig.FPApp,
			FPAll:        sig.FPAll,
			DiagCode:     firstNonEmptyString(strings.TrimSpace(req.DiagCode), sig.DiagCode),
			ErrorPattern: firstNonEmptyString(strings.TrimSpace(req.ErrorPattern), sig.ErrorPattern),
			Category:     firstNonEmptyString(strings.TrimSpace(req.Category), sig.Category),
			Files:        files,
			Symbols:      firstNonEmpty(req.Symbols, sig.Symbols),
		},
		RootCause:   req.RootCause,
		DeadEnds:    req.DeadEnds,
		FixPattern:  req.FixPattern,
		Verify:      model.Verify{Repro: req.VerifyRepro, Confirm: req.VerifyConfirm},
		BlastRadius: req.BlastRadius,
		Provenance: model.Provenance{
			FixCommit:      strings.TrimSpace(req.FixCommit),
			InducingCommit: strings.TrimSpace(req.InducingCommit),
			PatchID:        strings.TrimSpace(req.PatchID),
			Freshness:      model.FreshnessFresh,
		},
	}

	redactions += safety.ScrubCard(&card)
	if reasons := safety.DetectInjection(cardTexts(card)...); len(reasons) > 0 {
		qid, scrubbed, err := s.quarantine(ctx, l, card, reasons)
		if err != nil {
			return nil, err
		}
		return &model.RecordResponse{
			ID:           qid,
			Quarantined:  true,
			Reasons:      reasons,
			Redactions:   redactions + scrubbed,
			DroppedPaths: dropped,
		}, nil
	}

	safety.EnforceCaps(&card)
	storedID, deduplicated, err := l.st.UpsertCard(ctx, card, anchors, signature.BuildSearchDoc(card))
	if err != nil {
		return nil, err
	}
	if supersedes != "" && supersedes != storedID {
		if err := l.st.SupersedeCard(ctx, supersedes, storedID); err != nil {
			return nil, err
		}
	}
	return &model.RecordResponse{
		ID:           storedID,
		Tier:         card.Tier,
		Deduplicated: deduplicated,
		Redactions:   redactions,
		DroppedPaths: dropped,
	}, nil
}

// recordSourceTier resolves the source and trust tier of a record. The source defaults to agent_record. The tier
// defaults from the source: agent_record and cli are verified, hook_episode is draft, and git_mine and session_mine
// are mined. Any other source defaults to draft.
func recordSourceTier(req model.RecordRequest) (model.Source, model.Tier, error) {
	source := req.Source
	if source == "" {
		source = model.SourceAgentRecord
	}
	switch source {
	case model.SourceAgentRecord, model.SourceHookEpisode, model.SourceGitMine,
		model.SourceSessionMine, model.SourceImport, model.SourceCLI:
	default:
		return "", "", terr.New(terr.CodeInvalidRequest, "unknown record source "+string(source))
	}
	tier := req.Tier
	if tier == "" {
		tier = defaultTier(source)
	}
	switch tier {
	case model.TierVerified, model.TierDraft, model.TierMined:
	default:
		return "", "", terr.New(terr.CodeInvalidRequest, "unknown record tier "+string(tier))
	}
	return source, tier, nil
}

// defaultTier returns the trust tier that a record from source receives when the request names none.
func defaultTier(source model.Source) model.Tier {
	switch source {
	case model.SourceAgentRecord, model.SourceCLI:
		return model.TierVerified
	case model.SourceGitMine, model.SourceSessionMine:
		return model.TierMined
	default:
		return model.TierDraft
	}
}

// verifyFiles keeps the files that name existing regular files inside root and drops the rest. Each kept file gets
// its content hash at record time. Paths that contain secrets are dropped rather than rewritten, because a rewritten
// path would name no file. Duplicates are merged silently.
func verifyFiles(root string, files []string) ([]anchorFile, []string, int) {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, files, 0
	}
	defer func() { _ = dir.Close() }()

	var kept []anchorFile
	var dropped []string
	redactions := 0
	seen := make(map[string]struct{})
	for _, raw := range files {
		rel, ok := repoRelative(root, raw)
		if !ok {
			dropped = append(dropped, raw)
			continue
		}
		if _, n := safety.ScrubText(rel); n > 0 {
			redactions += n
			dropped = append(dropped, raw)
			continue
		}
		if _, dup := seen[rel]; dup {
			continue
		}
		seen[rel] = struct{}{}
		info, err := dir.Stat(filepath.FromSlash(rel))
		if err != nil || !info.Mode().IsRegular() {
			dropped = append(dropped, raw)
			continue
		}
		kept = append(kept, anchorFile{
			path: rel,
			hash: freshness.ContentHash(filepath.Join(root, filepath.FromSlash(rel))),
		})
	}
	return kept, dropped, redactions
}

// quarantine stores the scrubbed card as a blocked input and returns its quarantine ID together with the number of
// secrets that were scrubbed from the stored payload. Nothing enters active recall.
func (s *Service) quarantine(ctx context.Context, l *lease, card model.Card, reasons []string) (string, int, error) {
	raw, err := json.Marshal(card)
	if err != nil {
		return "", 0, terr.Wrap(terr.CodeInternal, "encode quarantined card", err)
	}
	payload, n := safety.ScrubText(string(raw))
	hint, m := safety.ScrubText(card.Title)
	id := hashedID("qtn_", string(card.Source), payload)
	if err := l.st.SaveQuarantine(ctx, model.QuarantineItem{
		ID:        id,
		At:        s.now().UTC(),
		Source:    card.Source,
		Reasons:   reasons,
		Payload:   payload,
		TitleHint: hint,
	}); err != nil {
		return "", 0, err
	}
	return id, n + m, nil
}

// cardTexts returns the free-text fields that prompt-injection screening reads.
func cardTexts(card model.Card) []string {
	texts := []string{
		card.Title,
		card.Signature.ErrorPattern,
		card.RootCause,
		card.FixPattern,
		card.Verify.Repro,
		card.Verify.Confirm,
	}
	texts = append(texts, card.Signature.Symbols...)
	texts = append(texts, card.DeadEnds...)
	return append(texts, card.BlastRadius...)
}

// newCardID returns a new random card ID.
func newCardID() (string, error) {
	var b [idHexLen / 2]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", terr.Wrap(terr.CodeInternal, "generate card id", err)
	}
	return "pat_" + hex.EncodeToString(b[:]), nil
}

// hashedID returns prefix followed by a digest of parts, so that equal parts always yield the same ID.
func hashedID(prefix string, parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return prefix + hex.EncodeToString(sum[:])[:idHexLen]
}

// firstNonEmptyString returns preferred when it is non-empty, and fallback otherwise.
func firstNonEmptyString(preferred, fallback string) string {
	if preferred != "" {
		return preferred
	}
	return fallback
}
