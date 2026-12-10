package mcpserver

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"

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
	transport := &mcp.IOTransport{
		Reader: io.NopCloser(&requestReader{ctx: ctx, in: in, pending: pending}),
		Writer: nopWriteCloser{Writer: &responseWriter{out: out, pending: pending}},
	}
	if err := server.Run(ctx, transport); err != nil {
		return fmt.Errorf("serve mcp over stdio: %w", err)
	}
	return nil
}

// nopWriteCloser wraps an io.Writer with a no-op Close so the caller retains ownership of the stream.
type nopWriteCloser struct {
	io.Writer
}

// Close is a no-op.
func (nopWriteCloser) Close() error {
	return nil
}
