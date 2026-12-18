package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// NewStreamableHTTPHandler returns the stateless Streamable HTTP endpoint for server, mounted at POST /mcp
// by the shared daemon. Each request is served independently without cross-request session state.
//
// Host header validation and Bearer authentication are enforced by the caller (the daemon HTTP middleware),
// so the SDK's localhost DNS-rebinding check is disabled here to avoid rejecting hosts the caller permits.
func NewStreamableHTTPHandler(server *mcp.Server) http.Handler {
	return mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: true, DisableLocalhostProtection: true},
	)
}

// ServeStdio serves server over newline-delimited JSON-RPC read from os.Stdin and written to os.Stdout.
// It returns when stdin reaches EOF or ctx is canceled. Stdout carries only JSON-RPC frames; logs go to slog.
//
// When stdin ends, ServeStdio waits up to stdinDrainTimeout for in-flight requests to be answered and written,
// so closing stdin does not abort active tool calls. Canceled requests are not waited for.
func ServeStdio(ctx context.Context, server *mcp.Server) error {
	return serveStdio(ctx, server, os.Stdin, os.Stdout)
}

// serveStdio is ServeStdio over explicit streams. The caller keeps ownership of in and out.
func serveStdio(ctx context.Context, server *mcp.Server, in io.Reader, out io.Writer) error {
	pending := newPendingRequests()
	replies := &responseWriter{out: out, pending: pending}
	transport := &mcp.IOTransport{
		Reader: io.NopCloser(&requestReader{ctx: ctx, in: in, pending: pending, replies: replies}),
		Writer: nopWriteCloser{Writer: replies},
	}
	if err := server.Run(ctx, transport); err != nil {
		return fmt.Errorf("serve mcp over stdio: %w", err)
	}
	return nil
}

// parseErrorFrame answers a stdin line that is not valid JSON. Its id is null because the request id is unknown.
const parseErrorFrame = `{"jsonrpc":"2.0","id":null,"error":{"code":-32700,"message":"Parse error"}}` + "\n"

// batchRefusedFrame answers a JSON-RPC batch on a session whose protocol version does not allow batches.
const batchRefusedFrame = `{"jsonrpc":"2.0","id":null,"error":{"code":-32600,"message":"batch requests are not supported"}}` + "\n"

// sdkMaxDepth is the deepest nesting of objects and arrays that the SDK decodes. It ends the session on a line that
// nests deeper, although encoding/json accepts up to 10000 levels.
const sdkMaxDepth = 1000

// rejectionFrame returns the JSON-RPC error frame that answers a malformed stdin line, or nil when the SDK may process
// the line. Only lines that would end the session are rejected: text that is not valid JSON gets a Parse error, and
// valid JSON that the SDK cannot decode as a message or batch gets an Invalid Request error that echoes the line's id
// when it has a usable one. version is the protocol version of the initialize result that the server has written, or
// "" before that; a batch is refused unless version allows batches (see batchesAllowed).
func rejectionFrame(line []byte, version string) []byte {
	if !json.Valid(line) {
		return []byte(parseErrorFrame)
	}
	if line[0] == '[' && !batchesAllowed(version) {
		return []byte(batchRefusedFrame)
	}
	if sdkDecodes(line) {
		return nil
	}
	return fmt.Appendf(nil, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32600,"message":"Invalid Request"}}`+"\n", requestID(line))
}

// batchesAllowed reports whether the SDK accepts a JSON-RPC batch on a session that negotiated version. The SDK ends
// the session on a batch in 2025-06-18 and later, and it learns the negotiated version from another goroutine when
// initialize completes, so whether a batch ends the session depends on timing. A batch therefore reaches the SDK only
// when the server has written an initialize result for a version that allows batches; "" means none has been written.
func batchesAllowed(version string) bool {
	return version == "2024-11-05" || version == "2025-03-26"
}

// sdkDecodes reports whether the SDK's stdio reader accepts line as one JSON-RPC message or as a non-empty batch of
// messages without ending the session. It uses the SDK's own message decoder, so field names match case-sensitively
// and each message is limited to the SDK's nesting depth. A batch is also refused when it nests deeper than the SDK
// allows as a whole, or when two of its requests have the same id, which the SDK treats as fatal.
func sdkDecodes(line []byte) bool {
	if nestedDeeperThan(line, sdkMaxDepth) {
		return false
	}
	var batch []json.RawMessage
	if json.Unmarshal(line, &batch) == nil {
		if len(batch) == 0 {
			return false
		}
		ids := make(map[jsonrpc.ID]bool, len(batch))
		for _, raw := range batch {
			msg, err := jsonrpc.DecodeMessage(raw)
			if err != nil {
				return false
			}
			if req, ok := msg.(*jsonrpc.Request); ok && req.IsCall() {
				if ids[req.ID] {
					return false
				}
				ids[req.ID] = true
			}
		}
		return true
	}
	_, err := jsonrpc.DecodeMessage(line)
	return err == nil
}

// nestedDeeperThan reports whether data, a valid JSON value, nests objects and arrays deeper than limit. It counts the
// brackets outside strings, as the SDK does.
func nestedDeeperThan(data []byte, limit int) bool {
	depth, inString, escaped := 0, false, false
	for _, b := range data {
		if inString {
			switch {
			case escaped:
				escaped = false
			case b == '\\':
				escaped = true
			case b == '"':
				inString = false
			}
			continue
		}
		switch b {
		case '"':
			inString = true
		case '{', '[':
			depth++
			if depth > limit {
				return true
			}
		case '}', ']':
			depth--
		}
	}
	return false
}

// requestID returns the id of a JSON object line when the SDK would read it as a request id, and null otherwise. The
// field is matched by its exact name, as the SDK does, so an "ID" field is no id.
func requestID(line []byte) []byte {
	var fields map[string]json.RawMessage
	if json.Unmarshal(line, &fields) != nil {
		return []byte("null")
	}
	id := fields["id"]
	if len(id) == 0 {
		return []byte("null")
	}
	dec := json.NewDecoder(bytes.NewReader(id))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return []byte("null")
	}
	switch v.(type) {
	case string, json.Number:
		if _, err := jsonrpc.MakeID(v); err == nil {
			return id
		}
	}
	return []byte("null")
}

// nopWriteCloser wraps an io.Writer with a no-op Close so the caller retains ownership of the stream.
type nopWriteCloser struct {
	io.Writer
}

// Close is a no-op.
func (nopWriteCloser) Close() error {
	return nil
}
