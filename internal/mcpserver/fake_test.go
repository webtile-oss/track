package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"reflect"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/webtile-oss/track/internal/model"
)

// fakeBackend implements model.Backend for MCP tests. Each method records its last request and runs an
// optional override, so tests can assert argument mapping and inject failures.
type fakeBackend struct {
	mu           sync.Mutex
	lastLookup   model.LookupRequest
	lastRecord   model.RecordRequest
	lastFeedback model.FeedbackRequest
	lastInspect  model.InspectRequest
	lastPrecheck model.PrecheckRequest
	lookupFn     func(context.Context, model.LookupRequest) (*model.LookupResponse, error)
	recordFn     func(context.Context, model.RecordRequest) (*model.RecordResponse, error)
	feedbackFn   func(context.Context, model.FeedbackRequest) (*model.FeedbackResponse, error)
	inspectFn    func(context.Context, model.InspectRequest) (*model.InspectResponse, error)
	precheckFn   func(context.Context, model.PrecheckRequest) (*model.PrecheckResponse, error)
}

// okBackend returns a fakeBackend whose default responses are successful and advisory.
func okBackend() *fakeBackend {
	return &fakeBackend{}
}

// Lookup records req and returns a found response with one advisory card.
func (f *fakeBackend) Lookup(ctx context.Context, req model.LookupRequest) (*model.LookupResponse, error) {
	f.mu.Lock()
	f.lastLookup = req
	fn := f.lookupFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	return &model.LookupResponse{
		Status:           model.StatusFound,
		RepoID:           "repo-test",
		Cards:            []model.RetrievedCard{{Card: model.Card{ID: "pat_1", Title: "Nil map write"}, Advisory: true}},
		Advisory:         true,
		ExecutedByServer: false,
	}, nil
}

// Record records req and returns a verified card id.
func (f *fakeBackend) Record(ctx context.Context, req model.RecordRequest) (*model.RecordResponse, error) {
	f.mu.Lock()
	f.lastRecord = req
	fn := f.recordFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	return &model.RecordResponse{ID: "pat_2", Tier: model.TierVerified}, nil
}

// Feedback records req and returns updated trust counts.
func (f *fakeBackend) Feedback(ctx context.Context, req model.FeedbackRequest) (*model.FeedbackResponse, error) {
	f.mu.Lock()
	f.lastFeedback = req
	fn := f.feedbackFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	return &model.FeedbackResponse{CardID: req.CardID, WorkedCount: 1, Freshness: model.FreshnessFresh, Tier: model.TierVerified}, nil
}

// Inspect records req and returns an empty stats response.
func (f *fakeBackend) Inspect(ctx context.Context, req model.InspectRequest) (*model.InspectResponse, error) {
	f.mu.Lock()
	f.lastInspect = req
	fn := f.inspectFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	return &model.InspectResponse{RepoID: "repo-test", Stats: &model.StoreStats{TotalCards: 3}}, nil
}

// Precheck records req and returns one advisory warning.
func (f *fakeBackend) Precheck(ctx context.Context, req model.PrecheckRequest) (*model.PrecheckResponse, error) {
	f.mu.Lock()
	f.lastPrecheck = req
	fn := f.precheckFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	return &model.PrecheckResponse{
		Status:           model.StatusFound,
		Warnings:         []model.PrecheckWarning{{File: "a.go", CardID: "pat_1", Title: "Nil map write"}},
		Advisory:         true,
		ExecutedByServer: false,
	}, nil
}

// HandleHookEvent is unused by the MCP server.
func (f *fakeBackend) HandleHookEvent(context.Context, model.HookEventRequest) (*model.HookEventResponse, error) {
	return &model.HookEventResponse{Action: "silent"}, nil
}

// Mine is unused by the MCP server.
func (f *fakeBackend) Mine(context.Context, model.MineRequest) (*model.MineResponse, error) {
	return &model.MineResponse{}, nil
}

// Export is unused by the MCP server.
func (f *fakeBackend) Export(context.Context, model.ExportRequest) (*model.ExportResponse, error) {
	return &model.ExportResponse{}, nil
}

// Import is unused by the MCP server.
func (f *fakeBackend) Import(context.Context, model.ImportRequest) (*model.ImportResponse, error) {
	return &model.ImportResponse{}, nil
}

// Status is unused by the MCP server.
func (f *fakeBackend) Status(context.Context, model.StatusRequest) (*model.StatusResponse, error) {
	return &model.StatusResponse{Version: "test"}, nil
}

// Close is a no-op.
func (f *fakeBackend) Close() error {
	return nil
}

var _ model.Backend = (*fakeBackend)(nil)

// discardLogger returns a logger that drops every record.
func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// connect starts server on an in-memory transport and returns the connected client session.
func connect(t *testing.T, server *mcp.Server) *mcp.ClientSession {
	t.Helper()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(t.Context(), serverTransport, nil)
	if err != nil {
		t.Fatalf("server.Connect: %v", err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v0.0.1"}, nil)
	clientSession, err := client.Connect(t.Context(), clientTransport, nil)
	if err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	t.Cleanup(func() { _ = clientSession.Close() })
	return clientSession
}

// callTool invokes name with arguments on session and fails the test on a protocol error.
func callTool(t *testing.T, session *mcp.ClientSession, name, arguments string) *mcp.CallToolResult {
	t.Helper()
	params := &mcp.CallToolParams{Name: name}
	if arguments != "" {
		params.Arguments = json.RawMessage(arguments)
	}
	result, err := session.CallTool(t.Context(), params)
	if err != nil {
		t.Fatalf("CallTool(%s): protocol error %v, want isError result", name, err)
	}
	return result
}

// textOf returns the single text content item of result and checks that structured content is populated on
// success and absent on errors.
func textOf(t *testing.T, result *mcp.CallToolResult) string {
	t.Helper()
	if result.IsError {
		if result.StructuredContent != nil {
			t.Errorf("error StructuredContent = %v, want nil", result.StructuredContent)
		}
	} else if result.StructuredContent == nil {
		t.Errorf("success StructuredContent = nil, want populated object")
	}
	if len(result.Content) != 1 {
		t.Fatalf("len(Content) = %d, want 1", len(result.Content))
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("Content[0] is %T, want *mcp.TextContent", result.Content[0])
	}
	return text.Text
}

// requireMinified fails unless text is exactly its own compacted JSON.
func requireMinified(t *testing.T, text string) {
	t.Helper()
	var compacted bytes.Buffer
	if err := json.Compact(&compacted, []byte(text)); err != nil {
		t.Fatalf("text is not JSON: %v\n%s", err, text)
	}
	if compacted.String() != text {
		t.Errorf("text is not minified:\n%s", text)
	}
}

// requireFailure asserts an isError result carrying the Webtile failure envelope with wantCode and wantMessage.
func requireFailure(t *testing.T, result *mcp.CallToolResult, wantCode, wantMessage string) {
	t.Helper()
	if !result.IsError {
		t.Fatalf("IsError = false, want true; content=%+v", result.Content)
	}
	text := textOf(t, result)
	requireMinified(t, text)
	var body map[string]any
	if err := json.Unmarshal([]byte(text), &body); err != nil {
		t.Fatalf("failure text is not JSON: %v\n%s", err, text)
	}
	want := map[string]any{"success": false, "code": wantCode, "error": wantMessage}
	if !reflect.DeepEqual(body, want) {
		t.Errorf("failure body = %v, want %v", body, want)
	}
}
