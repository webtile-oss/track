package mcpserver

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/terr"
)

// fieldNamePattern matches JSON field names that are safe to echo in INVALID_REQUEST messages.
var fieldNamePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// maxNameBytes bounds JSON field names echoed in INVALID_REQUEST messages.
const maxNameBytes = 64

// lookupArgs holds decoded lookup arguments. Limit is a pointer so an omitted limit is distinct from zero.
type lookupArgs struct {
	Workspace    string   `json:"workspace"`
	ErrorOutput  string   `json:"error_output"`
	Query        string   `json:"query"`
	DiagCode     string   `json:"diag_code"`
	Files        []string `json:"files"`
	Symbols      []string `json:"symbols"`
	IncludeStale bool     `json:"include_stale"`
	Limit        *int     `json:"limit"`
}

// validate checks lookup bounds and requires at least one query signal.
func (a lookupArgs) validate() error {
	if err := firstError(
		checkText("workspace", a.Workspace, maxWorkspaceRunes),
		checkText("error_output", a.ErrorOutput, maxErrorOutputRunes),
		checkText("query", a.Query, maxSymptomRunes),
		checkText("diag_code", a.DiagCode, maxIdentifierRunes),
		checkList("files", a.Files, maxLookupFiles, maxPathRunes),
		checkList("symbols", a.Symbols, maxLookupSymbols, maxSymbolRunes),
		checkLimit("limit", a.Limit, maxLookupLimit),
	); err != nil {
		return err
	}
	if strings.TrimSpace(a.ErrorOutput) == "" && strings.TrimSpace(a.Query) == "" &&
		strings.TrimSpace(a.DiagCode) == "" && len(a.Files) == 0 && len(a.Symbols) == 0 {
		return invalidRequest("lookup needs error_output, query, diag_code, files, or symbols")
	}
	return nil
}

// request converts validated lookup arguments into a model.LookupRequest.
func (a lookupArgs) request() model.LookupRequest {
	req := model.LookupRequest{
		Workspace:    a.Workspace,
		ErrorOutput:  a.ErrorOutput,
		Query:        a.Query,
		DiagCode:     strings.TrimSpace(a.DiagCode),
		Files:        a.Files,
		Symbols:      a.Symbols,
		IncludeStale: a.IncludeStale,
	}
	if a.Limit != nil {
		req.Limit = *a.Limit
	}
	return req
}

// recordArgs holds decoded record arguments. Every field mirrors one model.RecordRequest field.
type recordArgs struct {
	Workspace      string   `json:"workspace"`
	Title          string   `json:"title"`
	ErrorPattern   string   `json:"error_pattern"`
	ErrorOutput    string   `json:"error_output"`
	DiagCode       string   `json:"diag_code"`
	Category       string   `json:"category"`
	Files          []string `json:"files"`
	Symbols        []string `json:"symbols"`
	RootCause      string   `json:"root_cause"`
	DeadEnds       []string `json:"dead_ends"`
	FixPattern     string   `json:"fix_pattern"`
	VerifyRepro    string   `json:"verify_repro"`
	VerifyConfirm  string   `json:"verify_confirm"`
	BlastRadius    []string `json:"blast_radius"`
	FixCommit      string   `json:"fix_commit"`
	InducingCommit string   `json:"inducing_commit"`
	PatchID        string   `json:"patch_id"`
	Supersedes     string   `json:"supersedes"`
}

// validate checks every record field against its schema bound.
func (a recordArgs) validate() error {
	return firstError(
		checkText("workspace", a.Workspace, maxWorkspaceRunes),
		checkRequiredText("title", a.Title, maxTitleRunes),
		checkText("error_pattern", a.ErrorPattern, maxErrorPatternRunes),
		checkText("error_output", a.ErrorOutput, maxErrorOutputRunes),
		checkText("diag_code", a.DiagCode, maxIdentifierRunes),
		checkText("category", a.Category, maxIdentifierRunes),
		checkList("files", a.Files, maxRecordFiles, maxPathRunes),
		checkList("symbols", a.Symbols, maxRecordSymbols, maxSymbolRunes),
		checkText("root_cause", a.RootCause, maxRootCauseRunes),
		checkList("dead_ends", a.DeadEnds, maxDeadEnds, maxDeadEndRunes),
		checkText("fix_pattern", a.FixPattern, maxFixPatternRunes),
		checkText("verify_repro", a.VerifyRepro, maxVerifyRunes),
		checkText("verify_confirm", a.VerifyConfirm, maxVerifyRunes),
		checkList("blast_radius", a.BlastRadius, maxBlastRadius, maxBlastRadiusRunes),
		checkText("fix_commit", a.FixCommit, maxIdentifierRunes),
		checkText("inducing_commit", a.InducingCommit, maxIdentifierRunes),
		checkText("patch_id", a.PatchID, maxIdentifierRunes),
		checkText("supersedes", a.Supersedes, maxIdentifierRunes),
	)
}

// request converts validated record arguments into a model.RecordRequest. The record tool is the
// agent_record path, so the card is always requested as a verified agent record.
func (a recordArgs) request() model.RecordRequest {
	return model.RecordRequest{
		Workspace:      a.Workspace,
		Title:          strings.TrimSpace(a.Title),
		ErrorPattern:   a.ErrorPattern,
		ErrorOutput:    a.ErrorOutput,
		DiagCode:       strings.TrimSpace(a.DiagCode),
		Category:       strings.TrimSpace(a.Category),
		Files:          a.Files,
		Symbols:        a.Symbols,
		RootCause:      a.RootCause,
		DeadEnds:       a.DeadEnds,
		FixPattern:     a.FixPattern,
		VerifyRepro:    a.VerifyRepro,
		VerifyConfirm:  a.VerifyConfirm,
		BlastRadius:    a.BlastRadius,
		FixCommit:      strings.TrimSpace(a.FixCommit),
		InducingCommit: strings.TrimSpace(a.InducingCommit),
		PatchID:        strings.TrimSpace(a.PatchID),
		Supersedes:     strings.TrimSpace(a.Supersedes),
		Source:         model.SourceAgentRecord,
		Tier:           model.TierVerified,
	}
}

// feedbackArgs holds decoded feedback arguments. Result is validated against outcomeValues.
type feedbackArgs struct {
	Workspace string `json:"workspace"`
	CardID    string `json:"card_id"`
	Result    string `json:"result"`
	RunRef    string `json:"run_ref"`
	Note      string `json:"note"`
}

// validate checks feedback bounds and the closed result enumeration.
func (a feedbackArgs) validate() error {
	return firstError(
		checkText("workspace", a.Workspace, maxWorkspaceRunes),
		checkRequiredText("card_id", a.CardID, maxIdentifierRunes),
		checkRequiredOneOf("result", a.Result, outcomeValues),
		checkText("run_ref", a.RunRef, maxRunRefRunes),
		checkText("note", a.Note, maxNoteRunes),
	)
}

// request converts validated feedback arguments into a model.FeedbackRequest.
func (a feedbackArgs) request() model.FeedbackRequest {
	return model.FeedbackRequest{
		Workspace: a.Workspace,
		CardID:    strings.TrimSpace(a.CardID),
		Result:    model.OutcomeResult(a.Result),
		RunRef:    a.RunRef,
		Note:      a.Note,
	}
}

// inspectArgs holds decoded inspect arguments. Mode is validated against inspectModes when set.
type inspectArgs struct {
	Workspace string `json:"workspace"`
	ID        string `json:"id"`
	Mode      string `json:"mode"`
	Limit     *int   `json:"limit"`
}

// validate checks inspect bounds and requires an id for card mode.
func (a inspectArgs) validate() error {
	if err := firstError(
		checkText("workspace", a.Workspace, maxWorkspaceRunes),
		checkText("id", a.ID, maxIdentifierRunes),
		checkOptionalOneOf("mode", a.Mode, inspectModes),
		checkLimit("limit", a.Limit, maxInspectLimit),
	); err != nil {
		return err
	}
	if a.Mode == "card" && strings.TrimSpace(a.ID) == "" {
		return invalidRequest("id is required for mode card")
	}
	return nil
}

// request converts validated inspect arguments into a model.InspectRequest.
func (a inspectArgs) request() model.InspectRequest {
	req := model.InspectRequest{
		Workspace: a.Workspace,
		ID:        strings.TrimSpace(a.ID),
		Mode:      a.Mode,
	}
	if a.Limit != nil {
		req.Limit = *a.Limit
	}
	return req
}

// precheckArgs holds decoded precheck arguments. Files is required and non-empty.
type precheckArgs struct {
	Workspace    string   `json:"workspace"`
	Files        []string `json:"files"`
	IncludeStale bool     `json:"include_stale"`
	Limit        *int     `json:"limit"`
}

// validate checks precheck bounds and requires at least one file.
func (a precheckArgs) validate() error {
	if len(a.Files) == 0 {
		return invalidRequest("files is required")
	}
	return firstError(
		checkText("workspace", a.Workspace, maxWorkspaceRunes),
		checkList("files", a.Files, maxPrecheckFiles, maxPathRunes),
		checkLimit("limit", a.Limit, maxPrecheckLimit),
	)
}

// request converts validated precheck arguments into a model.PrecheckRequest.
func (a precheckArgs) request() model.PrecheckRequest {
	req := model.PrecheckRequest{
		Workspace:    a.Workspace,
		Files:        a.Files,
		IncludeStale: a.IncludeStale,
	}
	if a.Limit != nil {
		req.Limit = *a.Limit
	}
	return req
}

// firstError returns the first non-nil error, so validators can list their checks in schema order.
func firstError(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// checkText rejects a value longer than maxRunes characters.
func checkText(name, value string, maxRunes int) error {
	if utf8.RuneCountInString(value) > maxRunes {
		return invalidRequest(fmt.Sprintf("%s must be at most %d characters", name, maxRunes))
	}
	return nil
}

// checkRequiredText rejects a blank value and a value longer than maxRunes characters.
func checkRequiredText(name, value string, maxRunes int) error {
	if strings.TrimSpace(value) == "" {
		return invalidRequest(name + " is required")
	}
	return checkText(name, value, maxRunes)
}

// checkList rejects more than maxItems entries, blank entries, and entries longer than maxRunes characters.
func checkList(name string, items []string, maxItems, maxRunes int) error {
	if len(items) > maxItems {
		return invalidRequest(fmt.Sprintf("%s must contain at most %d entries", name, maxItems))
	}
	for _, item := range items {
		if strings.TrimSpace(item) == "" {
			return invalidRequest(name + " entries must not be empty")
		}
		if err := checkText(name+" entries", item, maxRunes); err != nil {
			return err
		}
	}
	return nil
}

// checkLimit rejects a supplied limit outside [minLimit, maxLimit]. A nil limit is always valid.
func checkLimit(name string, limit *int, maxLimit int) error {
	if limit == nil {
		return nil
	}
	if *limit < minLimit || *limit > maxLimit {
		return invalidRequest(fmt.Sprintf("%s must be between %d and %d", name, minLimit, maxLimit))
	}
	return nil
}

// checkRequiredOneOf requires value to be one of allowed.
func checkRequiredOneOf(name, value string, allowed []string) error {
	if strings.TrimSpace(value) == "" {
		return invalidRequest(name + " is required")
	}
	return checkOptionalOneOf(name, value, allowed)
}

// checkOptionalOneOf accepts an empty value and otherwise requires one of allowed.
func checkOptionalOneOf(name, value string, allowed []string) error {
	if value == "" {
		return nil
	}
	if slices.Contains(allowed, value) {
		return nil
	}
	return invalidRequest(fmt.Sprintf("%s must be one of %s", name, strings.Join(allowed, ", ")))
}

// invalidRequest returns a typed INVALID_REQUEST error with a sanitized message.
func invalidRequest(msg string) error {
	return terr.New(terr.CodeInvalidRequest, msg)
}

// decodeArgs strictly decodes raw JSON tool arguments into dst. Empty or null arguments leave dst
// unchanged. Unknown fields, wrong types, non-object JSON, and trailing data fail with INVALID_REQUEST.
func decodeArgs(arguments json.RawMessage, dst any) error {
	trimmed := bytes.TrimSpace(arguments)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return invalidRequest(argumentsMessage(err))
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return invalidRequest("arguments must contain a single JSON object")
	}
	return nil
}

// argumentsMessage formats a sanitized, field-only message for JSON argument decode failures.
func argumentsMessage(err error) string {
	if typeErr, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
		if typeErr.Field == "" {
			return "arguments have the wrong JSON type"
		}
		if !echoableName(typeErr.Field) {
			return "a field has the wrong JSON type"
		}
		return "field " + typeErr.Field + " has the wrong JSON type"
	}
	if name, ok := unknownFieldName(err); ok {
		if !echoableName(name) {
			return "unknown field"
		}
		return "unknown field " + name
	}
	return "arguments are not valid JSON"
}

// unknownFieldName extracts the field name from encoding/json's unknown-field error.
func unknownFieldName(err error) (string, bool) {
	rest, ok := strings.CutPrefix(err.Error(), "json: unknown field ")
	if !ok {
		return "", false
	}
	name, err := strconv.Unquote(rest)
	if err != nil {
		return "", false
	}
	return name, true
}

// echoableName reports whether name is safe to include in an INVALID_REQUEST error message.
func echoableName(name string) bool {
	return len(name) <= maxNameBytes && fieldNamePattern.MatchString(name)
}
