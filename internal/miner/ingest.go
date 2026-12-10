// Package miner mines Pattern Cards deterministically from git history, local agent transcripts,
// and existing memory exports, and runs every candidate card through the shared ingest pipeline.
// This file screens candidates for prompt injection, scrubs secrets, enforces caps, and upserts them.
package miner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/safety"
	"github.com/webtile-oss/track/internal/signature"
	"github.com/webtile-oss/track/internal/terr"
)

// stableIDHexLen is the number of hexadecimal characters kept from the digest of a stable card ID.
const stableIDHexLen = 24

// Outcome reports what Ingest did with one candidate card.
type Outcome struct {
	// ID is the stored card's ID, or empty when the candidate was quarantined.
	ID string
	// Deduplicated reports that the candidate was merged into an existing card.
	Deduplicated bool
	// Quarantined reports that prompt-injection heuristics blocked the candidate from active recall.
	Quarantined bool
	// Reasons names the injection heuristics that fired when Quarantined is set.
	Reasons []string
	// Redactions counts secrets replaced by safety.ScrubCard and the anchor scrubber.
	Redactions int
}

// Ingest runs one candidate Pattern Card through the grounding pipeline. Injection heuristics screen
// the raw free text first; a hit stores the scrubbed card in the quarantine table and stores nothing
// in active recall. Otherwise secrets are scrubbed from the card and its anchors, the field caps are
// enforced, the search document is derived, and the card is upserted with its anchors. The card needs
// a non-empty ID.
func Ingest(ctx context.Context, st model.Store, card model.Card, anchors []model.Anchor) (Outcome, error) {
	if strings.TrimSpace(card.ID) == "" {
		return Outcome{}, terr.New(terr.CodeInvalidRequest, "card id is required")
	}
	if reasons := safety.DetectInjection(cardTexts(card)...); len(reasons) > 0 {
		return quarantine(ctx, st, card, reasons)
	}

	redactions := safety.ScrubCard(&card)
	scrubbed := make([]model.Anchor, 0, len(anchors))
	for _, a := range anchors {
		var n1, n2 int
		a.Path, n1 = safety.ScrubText(a.Path)
		a.Symbol, n2 = safety.ScrubText(a.Symbol)
		redactions += n1 + n2
		scrubbed = append(scrubbed, a)
	}
	safety.EnforceCaps(&card)

	id, deduplicated, err := st.UpsertCard(ctx, card, scrubbed, signature.BuildSearchDoc(card))
	if err != nil {
		return Outcome{}, fmt.Errorf("store card %s: %w", card.ID, err)
	}
	return Outcome{ID: id, Deduplicated: deduplicated, Redactions: redactions}, nil
}

// quarantine stores a blocked candidate in the quarantine table and reports it as quarantined. The
// payload is the JSON of the card after secret scrubbing, so the quarantine table never keeps a raw secret.
func quarantine(ctx context.Context, st model.Store, card model.Card, reasons []string) (Outcome, error) {
	raw, err := json.Marshal(card)
	if err != nil {
		return Outcome{}, terr.Wrap(terr.CodeInternal, fmt.Sprintf("encode quarantined card %s", card.ID), err)
	}
	payload, redactions := safety.ScrubText(string(raw))
	hint, hintRedactions := safety.ScrubText(card.Title)
	item := model.QuarantineItem{
		ID:        stableID("qtn_", string(card.Source), payload),
		At:        time.Now().UTC(),
		Source:    card.Source,
		Reasons:   reasons,
		Payload:   payload,
		TitleHint: hint,
	}
	if err := st.SaveQuarantine(ctx, item); err != nil {
		return Outcome{}, fmt.Errorf("quarantine card %s: %w", card.ID, err)
	}
	return Outcome{Quarantined: true, Reasons: reasons, Redactions: redactions + hintRedactions}, nil
}

// cardTexts returns the free-text fields that injection heuristics screen.
func cardTexts(card model.Card) []string {
	texts := []string{
		card.Title,
		card.Signature.ErrorPattern,
		card.RootCause,
		card.FixPattern,
		card.Verify.Repro,
		card.Verify.Confirm,
	}
	texts = append(texts, card.DeadEnds...)
	return append(texts, card.BlastRadius...)
}

// stableID returns prefix followed by the first stableIDHexLen hexadecimal characters of the SHA-256
// digest of parts. Equal parts always produce the same ID, so re-mining the same history reproduces
// the same card IDs instead of duplicating cards.
func stableID(prefix string, parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return prefix + hex.EncodeToString(sum[:])[:stableIDHexLen]
}
