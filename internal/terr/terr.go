// Package terr defines typed machine-readable error codes shared across the webtile-track
// storage, engine, miner, daemon, HTTP, MCP, and CLI layers.
package terr

import "errors"

// Code is a stable upper-snake-case wire error identifier.
type Code string

const (
	// CodeInvalidRequest indicates malformed or out-of-range user or tool arguments.
	CodeInvalidRequest Code = "INVALID_REQUEST"
	// CodeNotFound indicates a requested pattern card, repository, or resource does not exist.
	CodeNotFound Code = "NOT_FOUND"
	// CodeQuarantined indicates input was blocked from active recall by prompt-injection heuristics.
	CodeQuarantined Code = "QUARANTINED"
	// CodeStoreUnavailable indicates the local SQLite database could not be opened or is on an unsupported filesystem.
	CodeStoreUnavailable Code = "STORE_UNAVAILABLE"
	// CodeConflict indicates an update or supersession conflict.
	CodeConflict Code = "CONFLICT"
	// CodeTimeout indicates an operation exceeded its deadline.
	CodeTimeout Code = "TIMEOUT"
	// CodeDaemonUnavailable indicates the shared local daemon could not be reached or started.
	CodeDaemonUnavailable Code = "DAEMON_UNAVAILABLE"
	// CodeUnauthorized indicates a missing or invalid bearer token on a TCP daemon listener.
	CodeUnauthorized Code = "UNAUTHORIZED"
	// CodeInternal indicates an unexpected internal failure.
	CodeInternal Code = "INTERNAL_ERROR"
)

// Error is a typed webtile-track error carrying a Code, message, and optional wrapped cause.
type Error struct {
	Code    Code
	Message string
	Err     error
}

// New returns an Error with code and message and no wrapped cause.
func New(code Code, msg string) *Error {
	return &Error{Code: code, Message: msg}
}

// Wrap returns an Error with code and message wrapping err.
func Wrap(code Code, msg string, err error) *Error {
	return &Error{Code: code, Message: msg, Err: err}
}

// Error formats the error as "CODE: Message" (plus ": cause" when wrapped).
func (e *Error) Error() string {
	if e.Err != nil {
		return string(e.Code) + ": " + e.Message + ": " + e.Err.Error()
	}
	return string(e.Code) + ": " + e.Message
}

// Unwrap returns the underlying error cause, if any.
func (e *Error) Unwrap() error {
	return e.Err
}

// CodeOf extracts the Code of the first *Error in err's chain.
func CodeOf(err error) (Code, bool) {
	if te, ok := errors.AsType[*Error](err); ok {
		return te.Code, true
	}
	return "", false
}
