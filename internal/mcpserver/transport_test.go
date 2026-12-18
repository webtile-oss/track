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
