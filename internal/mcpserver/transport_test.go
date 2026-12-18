package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/webtile-oss/track/internal/model"
)

const (
	stdioInitialize  = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"stdio-test","version":"v0.0.1"}}}` + "\n"
	stdioInitialized = `{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n"
)

// syncBuffer is a concurrency-safe bytes.Buffer for stdio tests.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write appends p under the buffer lock.
func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// String returns the buffered contents under the buffer lock.
func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// signalEOFReader closes onEOF the first time the wrapped reader reports io.EOF.
type signalEOFReader struct {
	r     io.Reader
	onEOF chan struct{}
	once  sync.Once
}

// Read forwards to the wrapped reader and signals the first io.EOF.
func (s *signalEOFReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if errors.Is(err, io.EOF) {
		s.once.Do(func() { close(s.onEOF) })
	}
	return n, err
}

func TestStreamableHTTPRoundTrip(t *testing.T) {
	t.Parallel()

	be := okBackend()
	ts := httptest.NewServer(NewStreamableHTTPHandler(newTestServer(be)))
	t.Cleanup(ts.Close)

	client := mcp.NewClient(&mcp.Implementation{Name: "http-client", Version: "v0.0.1"}, nil)
	session, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: ts.URL}, nil)
	if err != nil {
		t.Fatalf("client.Connect over Streamable HTTP: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })

	list, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatalf("ListTools over Streamable HTTP: %v", err)
	}
	names := make([]string, 0, len(list.Tools))
	for _, tool := range list.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	if want := []string{"feedback", "inspect", "lookup", "precheck", "record"}; !slices.Equal(names, want) {
		t.Errorf("tool names over HTTP = %v, want %v", names, want)
	}

	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name:      toolPrecheck,
		Arguments: json.RawMessage(`{"files":["a.go"]}`),
	})
	if err != nil {
		t.Fatalf("CallTool precheck over HTTP: %v", err)
	}
	if result.IsError {
		t.Fatalf("precheck over HTTP IsError = true: %s", textOf(t, result))
	}
}

func TestServeStdioWritesOnlyJSONRPCFrames(t *testing.T) {
	t.Parallel()

	clientToServerR, clientToServerW := io.Pipe()
	serverToClientR, serverToClientW := io.Pipe()
	var frames syncBuffer

	server := newTestServer(okBackend())
	served := make(chan error, 1)
	go func() {
		served <- serveStdio(t.Context(), server, clientToServerR, io.MultiWriter(serverToClientW, &frames))
	}()

	client := mcp.NewClient(&mcp.Implementation{Name: "stdio-client", Version: "v0.0.1"}, nil)
	session, err := client.Connect(t.Context(), &mcp.IOTransport{Reader: serverToClientR, Writer: clientToServerW}, nil)
	if err != nil {
		t.Fatalf("client.Connect over stdio: %v", err)
	}
	list, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatalf("ListTools over stdio: %v", err)
	}
	if len(list.Tools) != 5 {
		t.Errorf("tools over stdio = %d, want 5", len(list.Tools))
	}

	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name:      toolLookup,
		Arguments: json.RawMessage(`{"query":"nil map"}`),
	})
	if err != nil {
		t.Fatalf("CallTool over stdio: %v", err)
	}
	if result.IsError {
		t.Fatalf("CallTool over stdio IsError = true, text %s", textOf(t, result))
	}

	_ = session.Close()
	if err := <-served; err != nil {
		t.Fatalf("serveStdio: %v", err)
	}

	raw := strings.TrimSuffix(frames.String(), "\n")
	if raw == "" {
		t.Fatal("server wrote no frames")
	}
	lines := strings.Split(raw, "\n")
	if len(lines) < 3 {
		t.Errorf("server wrote %d frames, want at least 3", len(lines))
	}
	for i, line := range lines {
		var frame map[string]any
		if err := json.Unmarshal([]byte(line), &frame); err != nil {
			t.Errorf("stdout line %d is not JSON: %v\n%s", i, err, line)
			continue
		}
		if frame["jsonrpc"] != "2.0" {
			t.Errorf("stdout line %d is not JSON-RPC 2.0: %s", i, line)
		}
	}
}

func TestServeStdioDrainsInFlightCallAfterEOF(t *testing.T) {
	t.Parallel()

	started := make(chan struct{})
	release := make(chan struct{})
	eofSeen := make(chan struct{})

	be := okBackend()
	be.lookupFn = func(context.Context, model.LookupRequest) (*model.LookupResponse, error) {
		close(started)
		<-release
		return &model.LookupResponse{Status: model.StatusNone}, nil
	}

	call := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"lookup","arguments":{"query":"nil map"}}}` + "\n"
	reader := &signalEOFReader{
		r:     strings.NewReader(stdioInitialize + stdioInitialized + call),
		onEOF: eofSeen,
	}
	var out syncBuffer
	done := make(chan error, 1)
	go func() {
		done <- serveStdio(t.Context(), newTestServer(be), reader, &out)
	}()

	<-started
	<-eofSeen
	close(release)

	if err := <-done; err != nil {
		t.Fatalf("serveStdio after EOF: %v", err)
	}
	if !strings.Contains(out.String(), `"id":2`) {
		t.Errorf("in-flight call response was not written before stdin EOF completed:\n%s", out.String())
	}
}

// stdioFrames decodes each newline-terminated frame in out as a JSON object.
func stdioFrames(t *testing.T, out string) []map[string]any {
	t.Helper()
	var frames []map[string]any
	for line := range strings.SplitSeq(strings.TrimSuffix(out, "\n"), "\n") {
		if line == "" {
			continue
		}
		var frame map[string]any
		if err := json.Unmarshal([]byte(line), &frame); err != nil {
			t.Fatalf("stdout frame is not JSON: %v\n%s", err, line)
		}
		frames = append(frames, frame)
	}
	return frames
}

// frameID returns the id of frame as its JSON text, or "null" when the frame has no id.
func frameID(frame map[string]any) string {
	id, err := json.Marshal(frame["id"])
	if err != nil {
		return ""
	}
	return string(id)
}

func TestServeStdioSurvivesMalformedLines(t *testing.T) {
	t.Parallel()

	// The second request carries an invalid escape (\U), so it is not JSON and must get a Parse error, not end the session.
	input := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"x","version":"0"}}}
{"jsonrpc":"2.0","method":"notifications/initialized"}
{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{"p":"C:\Users"}}
{"jsonrpc":"2.0","id":3,"method":"tools/list"}
not json at all
{"jsonrpc":"2.0","id":4,"method":"tools/list"}
`
	var out syncBuffer
	if err := serveStdio(t.Context(), newTestServer(okBackend()), strings.NewReader(input), &out); err != nil {
		t.Fatalf("serveStdio returned %v at EOF, want nil", err)
	}

	answered := map[string]bool{}
	parseErrors := 0
	for _, frame := range stdioFrames(t, out.String()) {
		if frame["error"] != nil && frameID(frame) == "null" {
			errObj, _ := frame["error"].(map[string]any)
			if errObj["code"] == float64(-32700) {
				parseErrors++
			}
			continue
		}
		answered[frameID(frame)] = true
	}
	for _, id := range []string{"1", "3", "4"} {
		if !answered[id] {
			t.Errorf("no response for id %s; output:\n%s", id, out.String())
		}
	}
	if parseErrors != 2 {
		t.Errorf("parse errors = %d, want 2; output:\n%s", parseErrors, out.String())
	}
}

func TestServeStdioAnswersInvalidRequestsWithoutEndingSession(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		line string
		id   string
	}{
		{"number", `123`, "null"},
		{"string", `"x"`, "null"},
		{"true", `true`, "null"},
		{"null", `null`, "null"},
		{"empty object", `{}`, "null"},
		{"no method or id", `{"jsonrpc":"2.0"}`, "null"},
		{"empty batch", `[]`, "null"},
		{"batch of a number", `[1]`, "null"},
		{"wrong version", `{"jsonrpc":"1.0","id":5,"method":"tools/list"}`, "5"},
		{"object id", `{"jsonrpc":"2.0","id":{},"method":"tools/list"}`, "null"},
		{"numeric method", `{"jsonrpc":"2.0","id":6,"method":5}`, "6"},
		{"response with null id", `{"jsonrpc":"2.0","id":null,"result":{}}`, "null"},
		{"response with string error", `{"jsonrpc":"2.0","id":9,"error":"x"}`, "9"},
		{"other-case version key", `{"JSONRPC":"2.0","id":8,"method":"tools/list"}`, "8"},
		{"other-case id key", `{"jsonrpc":"1.0","ID":5,"method":"tools/list"}`, "null"},
		{"id beyond float64", `{"jsonrpc":"1.0","id":1e999,"method":"tools/list"}`, "null"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			input := stdioInitialize + stdioInitialized + tc.line + "\n" + `{"jsonrpc":"2.0","id":3,"method":"tools/list"}` + "\n"
			var out syncBuffer
			if err := serveStdio(t.Context(), newTestServer(okBackend()), strings.NewReader(input), &out); err != nil {
				t.Fatalf("serveStdio returned %v, want nil: the session must survive %s", err, tc.line)
			}

			var rejected, answeredTools bool
			for _, frame := range stdioFrames(t, out.String()) {
				errObj, _ := frame["error"].(map[string]any)
				switch {
				case errObj != nil && errObj["code"] == float64(-32600):
					rejected = true
					if got := frameID(frame); got != tc.id {
						t.Errorf("Invalid Request id = %s, want %s", got, tc.id)
					}
				case frameID(frame) == "3" && frame["result"] != nil:
					answeredTools = true
				}
			}
			if !rejected {
				t.Errorf("no Invalid Request (-32600) reply for %s; output:\n%s", tc.line, out.String())
			}
			if !answeredTools {
				t.Errorf("tools/list (id 3) after %s was not answered; output:\n%s", tc.line, out.String())
			}
		})
	}
}

// initializedWriter records every frame and closes initialized once the initialize result (id 1) has been written.
type initializedWriter struct {
	out         syncBuffer
	once        sync.Once
	initialized chan struct{}
}

// Write records p and signals the initialize result.
func (w *initializedWriter) Write(p []byte) (int, error) {
	n, err := w.out.Write(p)
	if bytes.Contains(p, []byte(`"id":1,"result"`)) {
		w.once.Do(func() { close(w.initialized) })
	}
	return n, err
}

// serveAfterInitialize runs serveStdio for a session that negotiates version. It sends initialize, waits until the
// initialize result has been written, then sends the initialized notification, line, and a tools/list request with
// id 3, and ends the input. It returns the output and the error of serveStdio.
func serveAfterInitialize(t *testing.T, version, line string) (string, error) {
	t.Helper()

	in, client := io.Pipe()
	out := &initializedWriter{initialized: make(chan struct{})}
	done := make(chan error, 1)
	go func() { done <- serveStdio(t.Context(), newTestServer(okBackend()), in, out) }()

	initialize := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"` + version +
		`","capabilities":{},"clientInfo":{"name":"batch-test","version":"0"}}}` + "\n"
	if _, err := io.WriteString(client, initialize); err != nil {
		t.Fatalf("write initialize: %v", err)
	}
	select {
	case <-out.initialized:
	case err := <-done:
		t.Fatalf("serveStdio returned %v before the initialize result", err)
	case <-t.Context().Done():
		t.Fatal("no initialize result")
	}
	rest := stdioInitialized + line + "\n" + `{"jsonrpc":"2.0","id":3,"method":"tools/list"}` + "\n"
	if _, err := io.WriteString(client, rest); err != nil {
		t.Fatalf("write the rest of the input: %v", err)
	}
	_ = client.Close()
	err := <-done
	return out.out.String(), err
}

// batchRefusal reports whether out holds the -32600 answer to a refused batch, and whether id 3 was answered.
func batchRefusal(t *testing.T, out string) (refused, answered bool) {
	t.Helper()
	for _, frame := range stdioFrames(t, out) {
		errObj, _ := frame["error"].(map[string]any)
		switch {
		case errObj != nil && errObj["code"] == float64(-32600) && frameID(frame) == "null" &&
			errObj["message"] == "batch requests are not supported":
			refused = true
		case frameID(frame) == "3" && frame["result"] != nil:
			answered = true
		}
	}
	return refused, answered
}

const validBatch = `[{"jsonrpc":"2.0","id":10,"method":"tools/list"},{"jsonrpc":"2.0","id":11,"method":"tools/list"}]`

// TestServeStdioRefusesBatchOnSessionsWithoutBatching checks that a valid JSON-RPC batch on a 2025-06-18 or 2025-11-25
// session is answered with -32600 and the session goes on. The SDK ends the session on such a batch, depending on
// whether another goroutine has stored the negotiated version yet, so the test runs 50 times per version.
func TestServeStdioRefusesBatchOnSessionsWithoutBatching(t *testing.T) {
	t.Parallel()

	for _, version := range []string{"2025-06-18", "2025-11-25"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			for run := range 50 {
				out, err := serveAfterInitialize(t, version, validBatch)
				if err != nil {
					t.Fatalf("run %d: serveStdio returned %v, want nil; output:\n%s", run, err, out)
				}
				refused, answered := batchRefusal(t, out)
				if !refused || !answered {
					t.Fatalf("run %d: batch refused = %v, tools/list answered = %v; output:\n%s", run, refused, answered, out)
				}
			}
		})
	}
}

// TestServeStdioRefusesBatchBeforeTheInitializeResult checks that a batch read before the server has written its
// initialize result is refused, because the negotiated version is not known yet. The batch comes first in the input,
// so it is always read before the result, even for a version that allows batches.
func TestServeStdioRefusesBatchBeforeTheInitializeResult(t *testing.T) {
	t.Parallel()

	oldInitialize := strings.Replace(stdioInitialize, "2025-06-18", "2024-11-05", 1)
	input := validBatch + "\n" + oldInitialize + stdioInitialized + `{"jsonrpc":"2.0","id":3,"method":"tools/list"}` + "\n"
	var out syncBuffer
	if err := serveStdio(t.Context(), newTestServer(okBackend()), strings.NewReader(input), &out); err != nil {
		t.Fatalf("serveStdio returned %v, want nil; output:\n%s", err, out.String())
	}
	if refused, answered := batchRefusal(t, out.String()); !refused || !answered {
		t.Fatalf("batch refused = %v, tools/list answered = %v; output:\n%s", refused, answered, out.String())
	}
}

// TestServeStdioPassesBatchOnSessionsWithBatching checks that a batch on a 2024-11-05 or 2025-03-26 session reaches the
// SDK, which answers it with a batch response, and that batches the SDK would end the session on are still refused.
func TestServeStdioPassesBatchOnSessionsWithBatching(t *testing.T) {
	t.Parallel()

	for _, version := range []string{"2024-11-05", "2025-03-26"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			out, err := serveAfterInitialize(t, version, validBatch)
			if err != nil {
				t.Fatalf("serveStdio returned %v, want nil; output:\n%s", err, out)
			}
			var batchAnswered bool
			for line := range strings.SplitSeq(out, "\n") {
				var replies []map[string]any
				if json.Unmarshal([]byte(line), &replies) == nil && len(replies) == 2 {
					batchAnswered = true
				}
			}
			if !batchAnswered {
				t.Fatalf("no batch response with two replies; output:\n%s", out)
			}
		})
	}

	fatal := map[string]string{
		"a repeated id": `[{"jsonrpc":"2.0","id":7,"method":"tools/list"},{"jsonrpc":"2.0","id":7.0,"method":"tools/list"}]`,
		// The batch nests 1001 levels and its request 1000, so only the depth of the whole batch is over the SDK limit.
		"nesting over 1000 levels": `[{"jsonrpc":"2.0","id":8,"method":"tools/list","params":{"p":` + strings.Repeat("[", 998) + strings.Repeat("]", 998) + `}}]`,
	}
	for name, line := range fatal {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			out, err := serveAfterInitialize(t, "2025-03-26", line)
			if err != nil {
				t.Fatalf("serveStdio returned %v, want nil; output:\n%s", err, out)
			}
			var rejected, answered bool
			for _, frame := range stdioFrames(t, out) {
				errObj, _ := frame["error"].(map[string]any)
				switch {
				case errObj != nil && errObj["code"] == float64(-32600) && frameID(frame) == "null":
					rejected = true
				case frameID(frame) == "3" && frame["result"] != nil:
					answered = true
				}
			}
			if !rejected || !answered {
				t.Fatalf("Invalid Request = %v, tools/list answered = %v; output:\n%s", rejected, answered, out)
			}
		})
	}
}

// TestServeStdioLeavesOverlongLinesToTheSDK checks that a line longer than the SDK's frame limit reaches the SDK
// unchanged, so the session ends with the SDK's own error as it did before the line filter, and the filter does not
// buffer such a line in full.
func TestServeStdioLeavesOverlongLinesToTheSDK(t *testing.T) {
	t.Parallel()

	long := `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{"p":"` + strings.Repeat("x", mcp.DefaultMaxLineLength) + `"}}`
	input := stdioInitialize + stdioInitialized + long + "\n" + `{"jsonrpc":"2.0","id":3,"method":"tools/list"}` + "\n"
	var out syncBuffer
	err := serveStdio(t.Context(), newTestServer(okBackend()), strings.NewReader(input), &out)
	if err == nil {
		t.Fatalf("serveStdio returned nil, want the SDK's error for a line over %d bytes", mcp.DefaultMaxLineLength)
	}
	if !strings.Contains(out.String(), `"id":1`) {
		t.Fatalf("initialize was not answered; output:\n%s", out.String())
	}
}

// TestRequestReaderPassesAnOverlongLineOnWithoutBufferingIt checks that requestReader hands a line that outgrows the
// SDK's frame limit to the SDK while the line is still arriving, instead of holding the whole line in memory.
func TestRequestReaderPassesAnOverlongLineOnWithoutBufferingIt(t *testing.T) {
	t.Parallel()

	input := strings.NewReader(strings.Repeat("x", 2*mcp.DefaultMaxLineLength))
	pending := newPendingRequests()
	reader := &requestReader{ctx: t.Context(), in: input, pending: pending, replies: &responseWriter{out: io.Discard, pending: pending}}
	buf := make([]byte, 32<<10)
	n, err := reader.Read(buf)
	if err != nil || n == 0 || buf[0] != 'x' {
		t.Fatalf("first Read = %d, %v; want the line's first bytes", n, err)
	}
	if consumed := 2*mcp.DefaultMaxLineLength - input.Len(); consumed > mcp.DefaultMaxLineLength+len(buf) {
		t.Fatalf("requestReader consumed %d bytes before passing the line on, want at most %d", consumed, mcp.DefaultMaxLineLength+len(buf))
	}
}
