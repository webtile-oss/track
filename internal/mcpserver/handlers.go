package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"runtime/debug"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/webtile-oss/track/internal/config"
	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/terr"
)

// toolTimeout bounds one backend call made on behalf of an MCP tool.
const toolTimeout = config.DefaultRequestTimeout

// internalMessage is the sanitized message returned for unexpected failures and recovered panics.
const internalMessage = "internal error"

// errNilBackend reports a server built without a backend. Tools fail closed instead of panicking.
var errNilBackend = errors.New("mcpserver: nil backend")

// toolFunc runs one MCP tool with its raw JSON arguments. It returns a JSON-serializable envelope sent
// as the tool's text content, or an error. Typed terr errors keep their code and message; any other
// error becomes INTERNAL_ERROR.
type toolFunc func(ctx context.Context, arguments json.RawMessage) (any, error)

// failureEnvelope is the minified JSON payload of an isError tool result.
type failureEnvelope struct {
	Success bool      `json:"success"`
	Code    terr.Code `json:"code"`
	Error   string    `json:"error"`
}

// lookupCall returns the toolFunc for lookup.
func lookupCall(backend model.Backend) toolFunc {
	return func(ctx context.Context, arguments json.RawMessage) (any, error) {
		var args lookupArgs
		if err := decodeArgs(arguments, &args); err != nil {
			return nil, err
		}
		if err := args.validate(); err != nil {
			return nil, err
		}
		if backend == nil {
			return nil, errNilBackend
		}
		ctx, cancel := context.WithTimeout(ctx, toolTimeout)
		defer cancel()
		res, err := backend.Lookup(ctx, args.request())
		return resultOrError(toolLookup, res, err)
	}
}

// recordCall returns the toolFunc for record.
func recordCall(backend model.Backend) toolFunc {
	return func(ctx context.Context, arguments json.RawMessage) (any, error) {
		var args recordArgs
		if err := decodeArgs(arguments, &args); err != nil {
			return nil, err
		}
		if err := args.validate(); err != nil {
			return nil, err
		}
		if backend == nil {
			return nil, errNilBackend
		}
		ctx, cancel := context.WithTimeout(ctx, toolTimeout)
		defer cancel()
		res, err := backend.Record(ctx, args.request())
		return resultOrError(toolRecord, res, err)
	}
}

// feedbackCall returns the toolFunc for feedback.
func feedbackCall(backend model.Backend) toolFunc {
	return func(ctx context.Context, arguments json.RawMessage) (any, error) {
		var args feedbackArgs
		if err := decodeArgs(arguments, &args); err != nil {
			return nil, err
		}
		if err := args.validate(); err != nil {
			return nil, err
		}
		if backend == nil {
			return nil, errNilBackend
		}
		ctx, cancel := context.WithTimeout(ctx, toolTimeout)
		defer cancel()
		res, err := backend.Feedback(ctx, args.request())
		return resultOrError(toolFeedback, res, err)
	}
}

// inspectEnvelope is the body of a successful inspect result. Every inspect result, including quarantined inputs that
// the server returns verbatim, is advisory data that the server never executes, so the flags are always present.
type inspectEnvelope struct {
	Advisory         bool `json:"advisory"`
	ExecutedByServer bool `json:"executed_by_server"`
	*model.InspectResponse
}

// inspectCall returns the toolFunc for inspect.
func inspectCall(backend model.Backend) toolFunc {
	return func(ctx context.Context, arguments json.RawMessage) (any, error) {
		var args inspectArgs
		if err := decodeArgs(arguments, &args); err != nil {
			return nil, err
		}
		if err := args.validate(); err != nil {
			return nil, err
		}
		if backend == nil {
			return nil, errNilBackend
		}
		ctx, cancel := context.WithTimeout(ctx, toolTimeout)
		defer cancel()
		res, err := backend.Inspect(ctx, args.request())
		if err != nil || res == nil {
			return resultOrError(toolInspect, res, err)
		}
		return inspectEnvelope{Advisory: true, ExecutedByServer: false, InspectResponse: res}, nil
	}
}

// precheckCall returns the toolFunc for precheck.
func precheckCall(backend model.Backend) toolFunc {
	return func(ctx context.Context, arguments json.RawMessage) (any, error) {
		var args precheckArgs
		if err := decodeArgs(arguments, &args); err != nil {
			return nil, err
		}
		if err := args.validate(); err != nil {
			return nil, err
		}
		if backend == nil {
			return nil, errNilBackend
		}
		ctx, cancel := context.WithTimeout(ctx, toolTimeout)
		defer cancel()
		res, err := backend.Precheck(ctx, args.request())
		return resultOrError(toolPrecheck, res, err)
	}
}

// resultOrError passes a backend error through and rejects a nil result from a successful call.
func resultOrError[T any](tool string, res *T, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	if res == nil {
		return nil, fmt.Errorf("mcpserver: backend returned nil %s result", tool)
	}
	return res, nil
}

// toolHandler adapts run to an mcp.ToolHandler. Every failure, including a recovered panic, becomes an
// isError result rather than a JSON-RPC protocol error. The first successful result also carries the
// session notice when notice produces one.
func toolHandler(tool string, run toolFunc, logger *slog.Logger, notice *sessionNotice) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		result := invoke(ctx, logger, tool, run, req.Params.Arguments)
		if !result.IsError {
			if text := notice.take(); text != "" {
				result.Content = append(result.Content, &mcp.TextContent{Text: text})
			}
		}
		return result, nil
	}
}

// invoke runs one toolFunc with panic recovery, error mapping, and minified JSON encoding.
func invoke(ctx context.Context, logger *slog.Logger, tool string, run toolFunc, arguments json.RawMessage) (result *mcp.CallToolResult) {
	defer func() {
		if r := recover(); r != nil {
			logger.ErrorContext(ctx, "mcp tool panicked", "tool", tool, "panic", r, "stack", string(debug.Stack()))
			result = failure(terr.CodeInternal, internalMessage)
		}
	}()
	envelope, err := run(ctx, arguments)
	if err != nil {
		code, msg := toolError(ctx, logger, tool, err)
		return failure(code, msg)
	}
	body, err := marshalText(envelope)
	if err != nil {
		logger.ErrorContext(ctx, "mcp tool failed to marshal result", "tool", tool, "err", err)
		return failure(terr.CodeInternal, internalMessage)
	}
	res := &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: string(body)}},
	}
	if len(body) > 0 && body[0] == '{' {
		res.StructuredContent = envelope
	}
	return res
}

// toolError maps err to a wire code and a client-safe message. Typed terr errors keep their code and
// message, except INTERNAL_ERROR, which is sanitized. Deadlines map to TIMEOUT. Everything else, including
// client cancellation, maps to INTERNAL_ERROR and is logged for operators.
func toolError(ctx context.Context, logger *slog.Logger, tool string, err error) (terr.Code, string) {
	if errors.Is(ctx.Err(), context.Canceled) {
		logger.DebugContext(ctx, "mcp tool call canceled", "tool", tool, "cause", context.Cause(ctx), "error", err)
		return terr.CodeInternal, internalMessage
	}
	if te, ok := errors.AsType[*terr.Error](err); ok {
		if te.Code == terr.CodeInternal {
			logger.ErrorContext(ctx, "mcp tool internal error", "tool", tool, "err", err)
			return terr.CodeInternal, internalMessage
		}
		return te.Code, clientMessage(te)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return terr.CodeTimeout, "request timed out"
	}
	logger.ErrorContext(ctx, "mcp tool failed", "tool", tool, "err", err)
	return terr.CodeInternal, internalMessage
}

// clientMessage returns the message sent for a typed error. A store or daemon failure caused by a filesystem error
// keeps that error's reason, for example "read-only file system", because the caller must act on it. Every other
// cause stays hidden, since it may contain internal detail.
func clientMessage(te *terr.Error) string {
	if te.Code != terr.CodeStoreUnavailable && te.Code != terr.CodeDaemonUnavailable {
		return te.Message
	}
	pathErr, ok := errors.AsType[*fs.PathError](te)
	if !ok {
		return te.Message
	}
	return te.Message + ": " + pathErr.Err.Error()
}

// failure formats code and msg as an isError CallToolResult with the Webtile failure envelope.
func failure(code terr.Code, msg string) *mcp.CallToolResult {
	body, err := marshalText(failureEnvelope{Success: false, Code: code, Error: msg})
	if err != nil {
		body = []byte(`{"success":false,"code":"INTERNAL_ERROR","error":"internal error"}`)
	}
	return &mcp.CallToolResult{
		IsError: true,
		Content: []mcp.Content{&mcp.TextContent{Text: string(body)}},
	}
}

// marshalText encodes v as minified JSON with HTML escaping enabled so "<", ">", and "&" in untrusted card
// text are encoded as \u003c, \u003e, and \u0026 and cannot break out of surrounding tool-result envelopes.
func marshalText(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}
