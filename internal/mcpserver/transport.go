package mcpserver

import (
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

// rejectionFrame returns the JSON-RPC error frame that answers a malformed stdin line, or nil when the SDK may process
// the line. Only lines that would end the session are rejected: text that is not valid JSON gets a Parse error, and
// valid JSON that the SDK cannot decode as a message or batch gets an Invalid Request error that echoes the line's id
// when it has a usable one.
func rejectionFrame(line []byte) []byte {
	if !json.Valid(line) {
		return []byte(parseErrorFrame)
	}
	if sdkDecodes(line) {
		return nil
	}
	return fmt.Appendf(nil, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32600,"message":"Invalid Request"}}`+"\n", requestID(line))
}

// sdkDecodes reports whether the SDK's stdio reader decodes line as one JSON-RPC message or as a non-empty batch of
// messages. It uses the same decoder, so the verdict matches the decision that would end the session.
func sdkDecodes(line []byte) bool {
	var batch []json.RawMessage
	if json.Unmarshal(line, &batch) == nil {
		if len(batch) == 0 {
			return false
		}
		for _, raw := range batch {
			if _, err := jsonrpc.DecodeMessage(raw); err != nil {
				return false
			}
		}
		return true
	}
	_, err := jsonrpc.DecodeMessage(line)
	return err == nil
}

// requestID returns the id of a JSON object line when it is a string or a number, and null otherwise.
func requestID(line []byte) []byte {
	var msg struct {
		ID json.RawMessage `json:"id"`
	}
	if json.Unmarshal(line, &msg) != nil || len(msg.ID) == 0 {
		return []byte("null")
	}
	switch msg.ID[0] {
	case '"', '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		return msg.ID
	default:
		return []byte("null")
	}
}

// nopWriteCloser wraps an io.Writer with a no-op Close so the caller retains ownership of the stream.
type nopWriteCloser struct {
	io.Writer
}

// Close is a no-op.
func (nopWriteCloser) Close() error {
	return nil
}
