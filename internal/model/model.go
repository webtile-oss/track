// Package model defines the canonical Pattern Card, Episode, Anchor, Outcome, retrieval,
// storage, and backend contracts shared across all webtile-track packages.
package model

import (
	"context"
	"io"
	"math"
	"time"
)

// SignatureAlgoVersion is incremented whenever deterministic fingerprint normalization changes.
const SignatureAlgoVersion = 1

// Tier represents the trust tier of a stored Pattern Card.
type Tier string

const (
	// TierVerified marks cards written via agent/human record or confirmed by worked feedback.
	TierVerified Tier = "verified"
	// TierDraft marks cards auto-captured from a fail -> edit -> pass session episode.
	TierDraft Tier = "draft"
	// TierMined marks cards extracted deterministically from git history, transcripts, or docs.
	TierMined Tier = "mined"
)

// Source records how a Pattern Card was created.
type Source string

// Pattern Card creation sources.
const (
	SourceAgentRecord Source = "agent_record"
	SourceHookEpisode Source = "hook_episode"
	SourceGitMine     Source = "git_mine"
	SourceSessionMine Source = "session_mine"
	SourceImport      Source = "import"
	SourceCLI         Source = "cli"
)

// Freshness indicates whether the code anchored by a card has changed since fix_commit.
type Freshness string

// Git-anchored freshness states for Pattern Cards.
const (
	FreshnessFresh   Freshness = "fresh"
	FreshnessDrifted Freshness = "drifted"
	FreshnessStale   Freshness = "stale"
)

// LookupStatus is the honest 3-state verdict returned by Lookup and Precheck.
type LookupStatus string

// Three-state lookup verdict values.
const (
	StatusFound   LookupStatus = "found"
	StatusNone    LookupStatus = "none"
	StatusUnknown LookupStatus = "unknown"
)

// OutcomeResult records whether a retrieved Pattern Card helped solve a later failure.
type OutcomeResult string

// Verification outcome values recorded for retrieved cards.
const (
	OutcomeWorked      OutcomeResult = "worked"
	OutcomeFailed      OutcomeResult = "failed"
	OutcomeStale       OutcomeResult = "stale"
	OutcomeDidNotApply OutcomeResult = "did_not_apply"
)

// AnchorRole classifies how a file/symbol anchor relates to a Pattern Card.
type AnchorRole string

// Anchor roles linking a Pattern Card to repository files and symbols.
const (
	AnchorRaise   AnchorRole = "raise"
	AnchorFix     AnchorRole = "fix"
	AnchorCoupled AnchorRole = "coupled"
	AnchorTest    AnchorRole = "test"
)

// Signature holds the structured matching keys for a Pattern Card.
type Signature struct {
	AlgoVersion  int      `json:"algo_version"`
	FPApp        string   `json:"fp_app"`
	FPAll        string   `json:"fp_all"`
	DiagCode     string   `json:"diag_code,omitempty"`
	ErrorPattern string   `json:"error_pattern"`
	Category     string   `json:"category,omitempty"`
	Files        []string `json:"files,omitempty"`
	Symbols      []string `json:"symbols,omitempty"`
}

// Verify holds advisory reproduction and fix-confirmation commands (never executed by the server).
type Verify struct {
	Repro   string `json:"repro,omitempty"`
	Confirm string `json:"confirm,omitempty"`
}

// Provenance tracks commit lineage, deduplication identity, and verified reuse counts.
type Provenance struct {
	FixCommit      string    `json:"fix_commit,omitempty"`
	InducingCommit string    `json:"inducing_commit,omitempty"`
	PatchID        string    `json:"patch_id,omitempty"`
	SupersededBy   string    `json:"superseded_by,omitempty"`
	WorkedCount    int       `json:"worked_count"`
	FailedCount    int       `json:"failed_count"`
	Freshness      Freshness `json:"freshness"`
	DriftReason    string    `json:"drift_reason,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	LastVerifiedAt time.Time `json:"last_verified_at,omitzero"`
}

// Card is a compact, strictly budgeted Pattern Card (~150-350 tokens serialized).
type Card struct {
	ID          string     `json:"id"`
	Tier        Tier       `json:"tier"`
	Source      Source     `json:"source"`
	Title       string     `json:"title"`
	Signature   Signature  `json:"signature"`
	RootCause   string     `json:"root_cause,omitempty"`
	DeadEnds    []string   `json:"dead_ends,omitempty"`
	FixPattern  string     `json:"fix_pattern,omitempty"`
	Verify      Verify     `json:"verify,omitzero"`
	BlastRadius []string   `json:"blast_radius,omitempty"`
	Provenance  Provenance `json:"provenance"`
}

// Anchor binds a Pattern Card to a concrete repository file, symbol, and optional anchor line hash.
type Anchor struct {
	CardID   string     `json:"card_id"`
	Role     AnchorRole `json:"role"`
	Path     string     `json:"path"`
	Symbol   string     `json:"symbol,omitempty"`
	LineHash string     `json:"line_hash,omitempty"`
}

// Outcome is an append-only verification event linked to a Pattern Card. Note is the short free-text remark that
// the reporter attached, scrubbed and capped before it is stored.
type Outcome struct {
	CardID string        `json:"card_id"`
	At     time.Time     `json:"at"`
	Result OutcomeResult `json:"result"`
	RunRef string        `json:"run_ref,omitempty"`
	Note   string        `json:"note,omitempty"`
}

// CoChangeEdge stores statistical git co-change coupling between two repository files.
type CoChangeEdge struct {
	FileA      string  `json:"file_a"`
	FileB      string  `json:"file_b"`
	CoCount    int     `json:"co_count"`
	RevCountA  int     `json:"rev_count_a"`
	Confidence float64 `json:"confidence"`
}

// QuarantineItem records an input blocked by prompt-injection heuristics.
type QuarantineItem struct {
	ID        string    `json:"id"`
	At        time.Time `json:"at"`
	Source    Source    `json:"source"`
	Reasons   []string  `json:"reasons"`
	Payload   string    `json:"payload"`
	TitleHint string    `json:"title_hint,omitempty"`
}

// MatchInfo explains why and how confidently a Pattern Card matched a query.
type MatchInfo struct {
	Basis         string    `json:"basis"`
	Score         float64   `json:"score"`
	WilsonScore   float64   `json:"wilson_score"`
	Freshness     Freshness `json:"freshness"`
	DriftReason   string    `json:"drift_reason,omitempty"`
	MatchedTokens []string  `json:"matched_tokens,omitempty"`
}

// RetrievedCard wraps a Pattern Card with match diagnostics and explicit untrusted-data framing.
type RetrievedCard struct {
	Card             Card      `json:"card"`
	Match            MatchInfo `json:"match"`
	Advisory         bool      `json:"advisory"`
	ExecutedByServer bool      `json:"executed_by_server"`
}

// SearchDocument holds pre-tokenized index fields stored in contentless FTS5/trigram tables.
type SearchDocument struct {
	Signature string
	Symbols   string
	Files     string
	Text      string
}

// ScoredCard pairs a Card with a raw tier score and matched token diagnostics. MatchedIDFMass is the IDF
// mass of the matched tokens, set by lexical lookups only, so that the relevance cutoff can judge each card.
type ScoredCard struct {
	Card           Card
	Score          float64
	Basis          string
	MatchedTokens  []string
	MatchedIDFMass float64
}

// LexicalMode selects how LookupLexical combines the query terms that survive document-frequency pruning.
type LexicalMode int

const (
	// LexicalAndThenOr requires every surviving term, and also accepts any of them when fewer than three cards
	// contain them all. It suits free-text exploration.
	LexicalAndThenOr LexicalMode = iota
	// LexicalAndOnly requires every surviving term and never widens to any of them. It suits matching an observed
	// failure, where a card that shares only some terms describes another failure.
	LexicalAndOnly
)

// QueryStats summarizes DF-pruning and IDF mass for strict relevance cutoff decisions. The IDF masses cover the
// surviving terms only, so a term that was pruned as too common neither adds to the mass a card must cover nor
// counts toward the mass a card matched.
type QueryStats struct {
	TotalDocs       int
	SurvivingTokens []string
	PrunedTokens    []string
	// NovelTokens are the surviving terms that no indexed card contains, and NovelIDFMass is their IDF mass.
	NovelTokens    []string
	NovelIDFMass   float64
	TotalIDFMass   float64
	MatchedIDFMass float64
	UsedOrFallback bool
}

// CardFilter narrows ListCards queries.
type CardFilter struct {
	Tier         Tier
	IncludeStale bool
	Limit        int
	Offset       int
}

// StoreStats reports per-repository SQLite database counts and health.
type StoreStats struct {
	TotalCards      int   `json:"total_cards"`
	VerifiedCards   int   `json:"verified_cards"`
	DraftCards      int   `json:"draft_cards"`
	MinedCards      int   `json:"mined_cards"`
	StaleCards      int   `json:"stale_cards"`
	QuarantineCount int   `json:"quarantine_count"`
	CoChangeEdges   int   `json:"cochange_edges"`
	DBBytes         int64 `json:"db_bytes"`
	SchemaVersion   int   `json:"schema_version"`
}

// ImportStats summarizes a JSONL or adapter import operation.
type ImportStats struct {
	Imported     int `json:"imported"`
	Deduplicated int `json:"deduplicated"`
	Quarantined  int `json:"quarantined"`
	Skipped      int `json:"skipped"`
}

// LookupRequest queries solved-issue Pattern Cards for a failure context.
type LookupRequest struct {
	Workspace    string   `json:"workspace,omitempty"`
	ErrorOutput  string   `json:"error_output,omitempty"`
	Query        string   `json:"query,omitempty"`
	DiagCode     string   `json:"diag_code,omitempty"`
	Files        []string `json:"files,omitempty"`
	Symbols      []string `json:"symbols,omitempty"`
	IncludeStale bool     `json:"include_stale,omitempty"`
	Limit        int      `json:"limit,omitempty"`
}

// LookupResponse carries an honest 3-state verdict and matched Pattern Cards.
type LookupResponse struct {
	Status           LookupStatus    `json:"status"`
	RepoID           string          `json:"repo_id,omitempty"`
	Cards            []RetrievedCard `json:"cards,omitempty"`
	Reason           string          `json:"reason,omitempty"`
	Advisory         bool            `json:"advisory"`
	ExecutedByServer bool            `json:"executed_by_server"`
}

// RecordRequest creates, deduplicates, or supersedes a Pattern Card.
type RecordRequest struct {
	Workspace      string   `json:"workspace,omitempty"`
	Title          string   `json:"title"`
	ErrorPattern   string   `json:"error_pattern,omitempty"`
	ErrorOutput    string   `json:"error_output,omitempty"`
	DiagCode       string   `json:"diag_code,omitempty"`
	Category       string   `json:"category,omitempty"`
	Files          []string `json:"files,omitempty"`
	Symbols        []string `json:"symbols,omitempty"`
	RootCause      string   `json:"root_cause,omitempty"`
	DeadEnds       []string `json:"dead_ends,omitempty"`
	FixPattern     string   `json:"fix_pattern,omitempty"`
	VerifyRepro    string   `json:"verify_repro,omitempty"`
	VerifyConfirm  string   `json:"verify_confirm,omitempty"`
	BlastRadius    []string `json:"blast_radius,omitempty"`
	FixCommit      string   `json:"fix_commit,omitempty"`
	InducingCommit string   `json:"inducing_commit,omitempty"`
	PatchID        string   `json:"patch_id,omitempty"`
	Supersedes     string   `json:"supersedes,omitempty"`
	Source         Source   `json:"source,omitempty"`
	Tier           Tier     `json:"tier,omitempty"`
}

// RecordResponse reports the saved or quarantined card outcome.
type RecordResponse struct {
	ID           string   `json:"id"`
	Tier         Tier     `json:"tier"`
	Deduplicated bool     `json:"deduplicated"`
	Quarantined  bool     `json:"quarantined,omitempty"`
	Redactions   int      `json:"redactions,omitempty"`
	DroppedPaths []string `json:"dropped_paths,omitempty"`
	Reasons      []string `json:"reasons,omitempty"`
}

// FeedbackRequest logs whether a retrieved card worked, failed, was stale, or did not apply.
type FeedbackRequest struct {
	Workspace string        `json:"workspace,omitempty"`
	CardID    string        `json:"card_id"`
	Result    OutcomeResult `json:"result"`
	RunRef    string        `json:"run_ref,omitempty"`
	Note      string        `json:"note,omitempty"`
}

// FeedbackResponse returns updated trust counts and freshness after recording feedback.
type FeedbackResponse struct {
	CardID      string    `json:"card_id"`
	WorkedCount int       `json:"worked_count"`
	FailedCount int       `json:"failed_count"`
	WilsonScore float64   `json:"wilson_score"`
	Freshness   Freshness `json:"freshness"`
	Tier        Tier      `json:"tier"`
}

// InspectRequest inspects one card by ID, lists unrefined drafts, or reports store stats/quarantine.
type InspectRequest struct {
	Workspace string `json:"workspace,omitempty"`
	ID        string `json:"id,omitempty"`
	Mode      string `json:"mode,omitempty"` // "card", "drafts", "stats", "quarantine"
	Limit     int    `json:"limit,omitempty"`
}

// InspectResponse carries the requested card detail, draft list, quarantine list, or store stats. Advisory is
// always true and ExecutedByServer is always false: nothing in the response is executed by the server, and
// quarantined payloads are untrusted.
type InspectResponse struct {
	RepoID           string           `json:"repo_id,omitempty"`
	Advisory         bool             `json:"advisory"`
	ExecutedByServer bool             `json:"executed_by_server"`
	Card             *Card            `json:"card,omitempty"`
	Anchors          []Anchor         `json:"anchors,omitempty"`
	Outcomes         []Outcome        `json:"outcomes,omitempty"`
	Drafts           []Card           `json:"drafts,omitempty"`
	Quarantine       []QuarantineItem `json:"quarantine,omitempty"`
	Stats            *StoreStats      `json:"stats,omitempty"`
}

// PrecheckRequest requests file-scoped dead ends and blast-radius scars before editing files.
type PrecheckRequest struct {
	Workspace    string   `json:"workspace,omitempty"`
	Files        []string `json:"files"`
	IncludeStale bool     `json:"include_stale,omitempty"`
	Limit        int      `json:"limit,omitempty"`
}

// PrecheckWarning summarizes scars for one target file.
type PrecheckWarning struct {
	File        string    `json:"file"`
	CardID      string    `json:"card_id"`
	Title       string    `json:"title"`
	Tier        Tier      `json:"tier"`
	Freshness   Freshness `json:"freshness"`
	DeadEnds    []string  `json:"dead_ends,omitempty"`
	BlastRadius []string  `json:"blast_radius,omitempty"`
	Coupled     []string  `json:"coupled,omitempty"`
}

// PrecheckResponse carries an honest 3-state verdict and advisory pre-edit warnings.
type PrecheckResponse struct {
	Status           LookupStatus      `json:"status"`
	RepoID           string            `json:"repo_id,omitempty"`
	Warnings         []PrecheckWarning `json:"warnings,omitempty"`
	Advisory         bool              `json:"advisory"`
	ExecutedByServer bool              `json:"executed_by_server"`
}

// HookEventRequest carries a normalized PreToolUse or PostToolUse event from a coding-agent hook.
type HookEventRequest struct {
	Workspace string   `json:"workspace,omitempty"`
	SessionID string   `json:"session_id,omitempty"`
	Phase     string   `json:"phase"` // "pre" or "post"
	ToolName  string   `json:"tool_name,omitempty"`
	Command   string   `json:"command,omitempty"`
	ExitCode  int      `json:"exit_code"`
	HasExit   bool     `json:"has_exit,omitempty"`
	Output    string   `json:"output,omitempty"`
	Files     []string `json:"files,omitempty"`
	// LookupOnly marks a command result whose exit status could not be recovered. It is answered with a read-only
	// lookup of the output: no episode, pass baseline, or draft is created from it.
	LookupOnly bool `json:"lookup_only,omitempty"`
}

// HookEventResponse tells the CLI hook whether to stay silent or emit compact additionalContext.
type HookEventResponse struct {
	Action  string          `json:"action"` // "silent", "inject_card", "nudge_record", "precheck_warn"
	Message string          `json:"message,omitempty"`
	CardID  string          `json:"card_id,omitempty"`
	Cards   []RetrievedCard `json:"cards,omitempty"`
}

// MineRequest invokes deterministic cold-start mining over git history and/or session transcripts.
type MineRequest struct {
	Workspace    string   `json:"workspace,omitempty"`
	Mode         string   `json:"mode,omitempty"` // "git", "sessions", "all"
	MaxCommits   int      `json:"max_commits,omitempty"`
	Since        string   `json:"since,omitempty"`
	SessionPaths []string `json:"session_paths,omitempty"`
}

// MineResponse summarizes cards and co-change edges extracted by Mine.
type MineResponse struct {
	RepoID          string `json:"repo_id"`
	CommitsScanned  int    `json:"commits_scanned"`
	SessionsScanned int    `json:"sessions_scanned"`
	CardsCreated    int    `json:"cards_created"`
	CardsDeduped    int    `json:"cards_deduped"`
	CoChangeEdges   int    `json:"cochange_edges"`
}

// ExportRequest exports cards to a JSONL file path or inline string.
type ExportRequest struct {
	Workspace string `json:"workspace,omitempty"`
	Path      string `json:"path,omitempty"`
}

// ExportResponse reports how many cards were exported.
type ExportResponse struct {
	RepoID string `json:"repo_id"`
	Count  int    `json:"count"`
	Path   string `json:"path,omitempty"`
	Data   string `json:"data,omitempty"`
}

// ImportRequest imports cards from JSONL, docs/solutions/, .projectmem/, or .agent-memory/.
type ImportRequest struct {
	Workspace string `json:"workspace,omitempty"`
	Format    string `json:"format,omitempty"` // "auto", "jsonl", "solutions", "projectmem", "comemor"
	Path      string `json:"path"`
}

// ImportResponse reports import counts.
type ImportResponse struct {
	RepoID string      `json:"repo_id"`
	Stats  ImportStats `json:"stats"`
}

// StatusRequest queries daemon and repository store health.
type StatusRequest struct {
	Workspace string `json:"workspace,omitempty"`
}

// StatusResponse reports daemon and store telemetry.
type StatusResponse struct {
	Version        string      `json:"version"`
	RepoID         string      `json:"repo_id,omitempty"`
	RepoRoot       string      `json:"repo_root,omitempty"`
	DBPath         string      `json:"db_path,omitempty"`
	DaemonPID      int         `json:"daemon_pid,omitempty"`
	ActiveEpisodes int         `json:"active_episodes"`
	Stats          *StoreStats `json:"stats,omitempty"`
}

// ManualStaleReason is the drift reason that feedback records when a reporter marks a card stale. A stale card in the
// store is always the result of such a report: freshness that follows from the files of one checkout is computed when
// a card is retrieved and never written back, because one store serves every worktree of a repository.
const ManualStaleReason = "reported stale via feedback"

// MinInjectTrust is the lowest Wilson lower bound at which a card may be put into agent context without being asked
// for. A card without any outcome scores about 0.28, and a card that failed twice without ever working scores about
// 0.18, so a card that was downvoted more than once stays out of hooks until a worked report lifts it again.
const MinInjectTrust = 0.18

// TrustedForInjection reports whether a card with the given outcome counts may be injected unprompted by a hook.
func TrustedForInjection(worked, failed int) bool {
	return WilsonLowerBound(worked, failed) >= MinInjectTrust
}

// Wilson score parameters. Each outcome count gets wilsonPseudoCount pseudo-observations, a Laplace prior
// that makes the bound of a card with no outcomes a neutral, non-zero trust. The z value is 1.0, which gives
// the one-sided 84% lower bound, and that keeps the bound strictly increasing in worked and decreasing in failed.
const (
	wilsonPseudoCount = 2.0
	wilsonZ           = 1.0
)

// WilsonLowerBound returns the lower bound of the Wilson score interval for worked successes out of
// worked+failed observations. Both counts are smoothed by wilsonPseudoCount, so the bound is strictly
// increasing in worked, strictly decreasing in failed, and always strictly between 0 and 1. Negative
// counts count as zero.
func WilsonLowerBound(worked, failed int) float64 {
	w := max(float64(worked), 0) + wilsonPseudoCount
	f := max(float64(failed), 0) + wilsonPseudoCount
	n := w + f
	p := w / n
	z2 := wilsonZ * wilsonZ
	denom := 1.0 + z2/n
	center := p + z2/(2.0*n)
	margin := wilsonZ * math.Sqrt(p*(1.0-p)/n+z2/(4.0*n*n))
	score := (center - margin) / denom
	return min(max(score, 0), 1)
}

// TierPrior returns the trust prior weight for a Pattern Card tier.
func TierPrior(t Tier) float64 {
	switch t {
	case TierVerified:
		return 1.0
	case TierDraft:
		return 0.75
	case TierMined:
		return 0.55
	default:
		return 0.5
	}
}

// FreshnessWeight returns the ranking multiplier for a card's git-anchored freshness state.
func FreshnessWeight(f Freshness) float64 {
	switch f {
	case FreshnessFresh, "":
		return 1.0
	case FreshnessDrifted:
		return 0.65
	case FreshnessStale:
		return 0.0
	default:
		return 0.5
	}
}

// LookupOptions tunes one store lookup. The zero value returns active cards that were not reported stale.
type LookupOptions struct {
	// IncludeStale also returns cards that were reported stale.
	IncludeStale bool
}

// LookupOption changes the LookupOptions of one store lookup.
type LookupOption func(*LookupOptions)

// WithStaleCards makes a lookup return cards that were reported stale as well.
func WithStaleCards(include bool) LookupOption {
	return func(o *LookupOptions) { o.IncludeStale = include }
}

// ResolveLookupOptions applies opts in order to the zero LookupOptions.
func ResolveLookupOptions(opts []LookupOption) LookupOptions {
	var o LookupOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	return o
}

// EpisodeRecord is the persisted state of one open fail episode: the failing command of one agent session and what the
// episode observed since. Body is the JSON the engine stores and reads back; the store never interprets it.
type EpisodeRecord struct {
	SessionID string
	Command   string
	UpdatedAt time.Time
	Body      []byte
}

// Store defines the per-repository persistence and tiered-index contract implemented by internal/store.
type Store interface {
	UpsertCard(ctx context.Context, card Card, anchors []Anchor, doc SearchDocument) (id string, deduped bool, err error)
	GetCard(ctx context.Context, id string) (*Card, []Anchor, []Outcome, error)
	SupersedeCard(ctx context.Context, oldID, newID string) error
	RecordOutcome(ctx context.Context, cardID string, result OutcomeResult, runRef, note string) (*Card, error)
	UpdateFreshness(ctx context.Context, cardID string, freshness Freshness, driftReason string) error
	ListCards(ctx context.Context, filter CardFilter) ([]Card, error)
	LookupExact(ctx context.Context, fpApp, fpAll string, algoVersion, limit int, opts ...LookupOption) ([]ScoredCard, error)
	LookupDiagnostic(ctx context.Context, diagCode string, files, symbols []string, limit int, opts ...LookupOption) ([]ScoredCard, error)
	LookupLexical(ctx context.Context, tokens []string, limit int, dfMaxRatio float64, mode LexicalMode, opts ...LookupOption) ([]ScoredCard, QueryStats, error)
	LookupTrigram(ctx context.Context, query string, limit int, opts ...LookupOption) ([]ScoredCard, error)
	QueryDocFreq(ctx context.Context, tokens []string) (map[string]int, int, error)
	UpsertCoChange(ctx context.Context, edges []CoChangeEdge) error
	CoupledFiles(ctx context.Context, files []string, minConfidence float64, limit int) ([]CoChangeEdge, error)
	CardsByFile(ctx context.Context, files []string, includeStale bool, limit int) ([]Card, error)
	ScarCardsByFile(ctx context.Context, files []string, includeStale bool, limit int) ([]Card, error)
	SaveEpisode(ctx context.Context, rec EpisodeRecord) error
	LoadEpisodes(ctx context.Context, sessionID string, notBefore time.Time) ([]EpisodeRecord, error)
	DeleteEpisode(ctx context.Context, sessionID, command string) error
	PruneEpisodes(ctx context.Context, notBefore time.Time, keep int) error
	SaveQuarantine(ctx context.Context, item QuarantineItem) error
	ListQuarantine(ctx context.Context, limit int) ([]QuarantineItem, error)
	Stats(ctx context.Context) (StoreStats, error)
	CheckIntegrity(ctx context.Context) error
	RebuildIndexes(ctx context.Context) error
	ExportJSONL(ctx context.Context, w io.Writer) (int, error)
	ImportJSONL(ctx context.Context, r io.Reader) (ImportStats, error)
	Close() error
}

// Backend defines the high-level Webtile Track operations served locally by internal/engine
// and remotely over the shared local daemon by internal/daemon.Client.
type Backend interface {
	Lookup(ctx context.Context, req LookupRequest) (*LookupResponse, error)
	Record(ctx context.Context, req RecordRequest) (*RecordResponse, error)
	Feedback(ctx context.Context, req FeedbackRequest) (*FeedbackResponse, error)
	Inspect(ctx context.Context, req InspectRequest) (*InspectResponse, error)
	Precheck(ctx context.Context, req PrecheckRequest) (*PrecheckResponse, error)
	HandleHookEvent(ctx context.Context, req HookEventRequest) (*HookEventResponse, error)
	Mine(ctx context.Context, req MineRequest) (*MineResponse, error)
	Export(ctx context.Context, req ExportRequest) (*ExportResponse, error)
	Import(ctx context.Context, req ImportRequest) (*ImportResponse, error)
	Status(ctx context.Context, req StatusRequest) (*StatusResponse, error)
	Close() error
}
