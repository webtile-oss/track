package mcpserver

import (
	"encoding/json"
	"fmt"
)

// Argument bounds shared by the closed JSON schemas and the strict argument validators. Text caps count
// runes and list caps count entries. The record caps mirror the Pattern Card field caps that internal/safety
// enforces (SPEC section 2), so an over-long agent submission is rejected instead of silently truncated.
const (
	minLimit = 1

	maxWorkspaceRunes    = 4096
	maxPathRunes         = 512
	maxSymbolRunes       = 200
	maxIdentifierRunes   = 64
	maxErrorOutputRunes  = 262144
	maxSymptomRunes      = 2000
	maxTitleRunes        = 120
	maxErrorPatternRunes = 400
	maxRootCauseRunes    = 600
	maxFixPatternRunes   = 800
	maxVerifyRunes       = 240
	maxDeadEndRunes      = 200
	maxBlastRadiusRunes  = 200
	maxRunRefRunes       = 256
	maxNoteRunes         = 400

	maxLookupFiles   = 64
	maxLookupSymbols = 64
	maxLookupLimit   = 10
	maxRecordFiles   = 12
	maxRecordSymbols = 16
	maxDeadEnds      = 6
	maxBlastRadius   = 8
	maxPrecheckFiles = 64
	maxPrecheckLimit = 50
	maxInspectLimit  = 100
)

// objectSchema returns a closed JSON Schema object that rejects unknown properties and lists required names.
func objectSchema(properties map[string]any, required ...string) json.RawMessage {
	schema := map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"properties":           properties,
	}
	if len(required) > 0 {
		schema["required"] = required
	}
	raw, err := json.Marshal(schema)
	if err != nil {
		panic(fmt.Sprintf("mcpserver: encode input schema: %v", err))
	}
	return raw
}

// textProp describes an optional string property capped at maxLength runes.
func textProp(description string, maxLength int) map[string]any {
	return map[string]any{"type": "string", "maxLength": maxLength, "description": description}
}

// requiredTextProp describes a non-blank string property capped at maxLength runes.
func requiredTextProp(description string, maxLength int) map[string]any {
	return map[string]any{"type": "string", "minLength": 1, "maxLength": maxLength, "description": description}
}

// listProp describes an array of non-empty strings with at most maxItems entries of maxLength runes each.
func listProp(description string, maxItems, maxLength int) map[string]any {
	return map[string]any{
		"type":        "array",
		"maxItems":    maxItems,
		"items":       map[string]any{"type": "string", "minLength": 1, "maxLength": maxLength},
		"description": description,
	}
}

// requiredListProp is listProp that must also contain at least one entry.
func requiredListProp(description string, maxItems, maxLength int) map[string]any {
	prop := listProp(description, maxItems, maxLength)
	prop["minItems"] = 1
	return prop
}

// limitProp describes an optional integer limit in [minLimit, maximum].
func limitProp(description string, maximum int) map[string]any {
	return map[string]any{"type": "integer", "minimum": minLimit, "maximum": maximum, "description": description}
}

// boolProp describes an optional boolean flag that defaults to false.
func boolProp(description string) map[string]any {
	return map[string]any{"type": "boolean", "default": false, "description": description}
}

// enumProp describes an optional string restricted to values.
func enumProp(description string, values ...string) map[string]any {
	return map[string]any{"type": "string", "enum": values, "description": description}
}

// workspaceProp describes the optional workspace selector shared by every tool.
func workspaceProp() map[string]any {
	return textProp("Absolute repo root (optional; defaults to server CWD).", maxWorkspaceRunes)
}

// lookupInputSchema is the strict JSON Schema for the lookup tool.
func lookupInputSchema() json.RawMessage {
	return objectSchema(map[string]any{
		"workspace":     workspaceProp(),
		"error_output":  textProp("Raw failing error output.", maxErrorOutputRunes),
		"query":         textProp("Symptom text (no 'kind' field).", maxSymptomRunes),
		"diag_code":     textProp("Compiler/linter code (e.g. TS6305, E0382).", maxIdentifierRunes),
		"files":         listProp("Repo-relative file paths.", maxLookupFiles, maxPathRunes),
		"symbols":       listProp("Function/type/method names.", maxLookupSymbols, maxSymbolRunes),
		"include_stale": boolProp("Include stale cards."),
		"limit":         limitProp("Max cards.", maxLookupLimit),
	})
}

// recordInputSchema is the strict JSON Schema for the record tool.
func recordInputSchema() json.RawMessage {
	return objectSchema(map[string]any{
		"workspace":       workspaceProp(),
		"title":           requiredTextProp("Short bug title.", maxTitleRunes),
		"error_pattern":   textProp("Canonical masked error line.", maxErrorPatternRunes),
		"error_output":    textProp("Raw failing output for fingerprinting.", maxErrorOutputRunes),
		"diag_code":       textProp("Structured diagnostic code.", maxIdentifierRunes),
		"category":        textProp("Fix category (e.g. nil_check_added).", maxIdentifierRunes),
		"files":           listProp("Repo-relative anchored files.", maxRecordFiles, maxPathRunes),
		"symbols":         listProp("Anchored symbol names.", maxRecordSymbols, maxSymbolRunes),
		"root_cause":      textProp("Causal explanation.", maxRootCauseRunes),
		"dead_ends":       listProp("Ruled-out hypotheses/edits.", maxDeadEnds, maxDeadEndRunes),
		"fix_pattern":     textProp("Generalized fix recipe.", maxFixPatternRunes),
		"verify_repro":    textProp("Advisory repro command (never auto-run).", maxVerifyRunes),
		"verify_confirm":  textProp("Advisory verify command (never auto-run).", maxVerifyRunes),
		"blast_radius":    listProp("Coupled files or side-effect warnings.", maxBlastRadius, maxBlastRadiusRunes),
		"fix_commit":      textProp("Fix commit SHA.", maxIdentifierRunes),
		"inducing_commit": textProp("Bug-introducing commit SHA.", maxIdentifierRunes),
		"patch_id":        textProp("git patch-id --stable value.", maxIdentifierRunes),
		"supersedes":      textProp("Replaced card ID.", maxIdentifierRunes),
	}, "title")
}

// feedbackInputSchema is the strict JSON Schema for the feedback tool.
func feedbackInputSchema() json.RawMessage {
	return objectSchema(map[string]any{
		"workspace": workspaceProp(),
		"card_id":   requiredTextProp("Target Pattern Card ID.", maxIdentifierRunes),
		"result":    enumProp("Outcome: worked, failed, stale, or did_not_apply.", outcomeValues...),
		"run_ref":   textProp("Verification run/CI reference.", maxRunRefRunes),
		"note":      textProp("Short outcome note.", maxNoteRunes),
	}, "card_id", "result")
}

// inspectInputSchema is the strict JSON Schema for the inspect tool.
func inspectInputSchema() json.RawMessage {
	return objectSchema(map[string]any{
		"workspace": workspaceProp(),
		"id":        textProp("Card ID (required when mode='card').", maxIdentifierRunes),
		"mode":      enumProp("card, drafts, stats, or quarantine.", inspectModes...),
		"limit":     limitProp("Max list items.", maxInspectLimit),
	})
}

// precheckInputSchema is the strict JSON Schema for the precheck tool.
func precheckInputSchema() json.RawMessage {
	return objectSchema(map[string]any{
		"workspace":     workspaceProp(),
		"files":         requiredListProp("Repo-relative files to check before editing.", maxPrecheckFiles, maxPathRunes),
		"include_stale": boolProp("Include stale warnings."),
		"limit":         limitProp("Max warnings.", maxPrecheckLimit),
	}, "files")
}

// outcomeValues lists the feedback result values accepted by the feedback tool.
var outcomeValues = []string{"worked", "failed", "stale", "did_not_apply"}

// inspectModes lists the inspect mode values accepted by the inspect tool.
var inspectModes = []string{"card", "drafts", "stats", "quarantine"}
