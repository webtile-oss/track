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
	return textProp("Repository or workspace root. Optional; defaults to the repository containing the server's working directory.", maxWorkspaceRunes)
}

// lookupInputSchema is the strict JSON Schema for the lookup tool.
func lookupInputSchema() json.RawMessage {
	return objectSchema(map[string]any{
		"workspace":     workspaceProp(),
		"error_output":  textProp("Raw failing command output or error text. Masked and fingerprinted server-side.", maxErrorOutputRunes),
		"query":         textProp("Free-text symptom description when no error output is available.", maxSymptomRunes),
		"diag_code":     textProp("Structured compiler, linter, or SARIF diagnostic code such as TS6305 or E0382.", maxIdentifierRunes),
		"files":         listProp("Repository-relative file paths the failure touches.", maxLookupFiles, maxPathRunes),
		"symbols":       listProp("Function, type, or method names the failure touches.", maxLookupSymbols, maxSymbolRunes),
		"include_stale": boolProp("Include cards whose anchored code has changed since their fix commit."),
		"limit":         limitProp("Maximum cards returned. Omit for the server default.", maxLookupLimit),
	})
}

// recordInputSchema is the strict JSON Schema for the record tool.
func recordInputSchema() json.RawMessage {
	return objectSchema(map[string]any{
		"workspace":       workspaceProp(),
		"title":           requiredTextProp("Concise identifier for the solved bug, at most 120 characters.", maxTitleRunes),
		"error_pattern":   textProp("Masked canonical error line, at most 400 characters.", maxErrorPatternRunes),
		"error_output":    textProp("Raw failing output the fingerprint is derived from.", maxErrorOutputRunes),
		"diag_code":       textProp("Structured diagnostic code when the failure has one.", maxIdentifierRunes),
		"category":        textProp("Fix-template category such as nil_check_added or build_order.", maxIdentifierRunes),
		"files":           listProp("Repository-relative files anchoring the fix, at most 12.", maxRecordFiles, maxPathRunes),
		"symbols":         listProp("Function, type, or method names anchoring the fix, at most 16.", maxRecordSymbols, maxSymbolRunes),
		"root_cause":      textProp("Causal explanation of the bug, at most 600 characters.", maxRootCauseRunes),
		"dead_ends":       listProp("Hypotheses or edits that were tried and ruled out, at most 6 entries of 200 characters.", maxDeadEnds, maxDeadEndRunes),
		"fix_pattern":     textProp("Generalized fix recipe, at most 800 characters.", maxFixPatternRunes),
		"verify_repro":    textProp("Advisory reproduction command. Never executed by the server.", maxVerifyRunes),
		"verify_confirm":  textProp("Advisory fix-verification command. Never executed by the server.", maxVerifyRunes),
		"blast_radius":    listProp("Coupled files, test files, or side-effect warnings, at most 8 entries of 200 characters.", maxBlastRadius, maxBlastRadiusRunes),
		"fix_commit":      textProp("Git commit SHA that fixed the bug, when known.", maxIdentifierRunes),
		"inducing_commit": textProp("Explicit commit that introduced the bug (Fixes: or regression-from reference), when known.", maxIdentifierRunes),
		"patch_id":        textProp("git patch-id --stable value used for deduplication across rebases.", maxIdentifierRunes),
		"supersedes":      textProp("Identifier of an outdated Pattern Card this card replaces.", maxIdentifierRunes),
	}, "title")
}

// feedbackInputSchema is the strict JSON Schema for the feedback tool.
func feedbackInputSchema() json.RawMessage {
	return objectSchema(map[string]any{
		"workspace": workspaceProp(),
		"card_id":   requiredTextProp("Identifier of the Pattern Card the outcome applies to.", maxIdentifierRunes),
		"result":    enumProp("Outcome of applying the card.", outcomeValues...),
		"run_ref":   textProp("Optional reference to the verification run, such as a CI job or command transcript id.", maxRunRefRunes),
		"note":      textProp("Optional short note about the outcome.", maxNoteRunes),
	}, "card_id", "result")
}

// inspectInputSchema is the strict JSON Schema for the inspect tool.
func inspectInputSchema() json.RawMessage {
	return objectSchema(map[string]any{
		"workspace": workspaceProp(),
		"id":        textProp("Pattern Card identifier to inspect. Required for mode card.", maxIdentifierRunes),
		"mode":      enumProp("card returns one card by id, drafts lists unrefined drafts, stats reports store statistics, quarantine lists blocked inputs.", inspectModes...),
		"limit":     limitProp("Maximum items returned for list modes. Omit for the server default.", maxInspectLimit),
	})
}

// precheckInputSchema is the strict JSON Schema for the precheck tool.
func precheckInputSchema() json.RawMessage {
	return objectSchema(map[string]any{
		"workspace":     workspaceProp(),
		"files":         requiredListProp("Repository-relative files about to be edited.", maxPrecheckFiles, maxPathRunes),
		"include_stale": boolProp("Include warnings from cards whose anchored code has changed since their fix commit."),
		"limit":         limitProp("Maximum warnings returned. Omit for the server default.", maxPrecheckLimit),
	}, "files")
}

// outcomeValues lists the feedback result values accepted by the feedback tool.
var outcomeValues = []string{"worked", "failed", "stale", "did_not_apply"}

// inspectModes lists the inspect mode values accepted by the inspect tool.
var inspectModes = []string{"card", "drafts", "stats", "quarantine"}
