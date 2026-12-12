package daemon

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/webtile-oss/track/internal/model"
)

// fakeBackend implements model.Backend for daemon tests. Each method records its last request and runs an
// optional override, so tests can assert request forwarding and inject failures.
type fakeBackend struct {
	mu           sync.Mutex
	lastLookup   model.LookupRequest
	lastRecord   model.RecordRequest
	lastFeedback model.FeedbackRequest
	lastInspect  model.InspectRequest
	lastPrecheck model.PrecheckRequest
	lastHook     model.HookEventRequest
	lastMine     model.MineRequest
	lastExport   model.ExportRequest
	lastImport   model.ImportRequest
	lastStatus   model.StatusRequest

	lookupFn   func(context.Context, model.LookupRequest) (*model.LookupResponse, error)
	recordFn   func(context.Context, model.RecordRequest) (*model.RecordResponse, error)
	precheckFn func(context.Context, model.PrecheckRequest) (*model.PrecheckResponse, error)
}

// newFakeBackend returns a fakeBackend whose default responses are successful.
func newFakeBackend() *fakeBackend {
	return &fakeBackend{}
}

// Lookup records req and returns one advisory card.
func (f *fakeBackend) Lookup(ctx context.Context, req model.LookupRequest) (*model.LookupResponse, error) {
	f.mu.Lock()
	f.lastLookup = req
	fn := f.lookupFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	return &model.LookupResponse{
		Status:   model.StatusFound,
		RepoID:   "repo-test",
		Cards:    []model.RetrievedCard{{Card: model.Card{ID: "pat_1", Title: "Nil map write"}, Advisory: true}},
		Advisory: true,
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
	return &model.RecordResponse{ID: "pat_1", Tier: model.TierVerified}, nil
}

// Feedback records req and returns updated trust counts.
func (f *fakeBackend) Feedback(_ context.Context, req model.FeedbackRequest) (*model.FeedbackResponse, error) {
	f.mu.Lock()
	f.lastFeedback = req
	f.mu.Unlock()
	return &model.FeedbackResponse{CardID: req.CardID, WorkedCount: 1, Freshness: model.FreshnessFresh, Tier: model.TierVerified}, nil
}

// Inspect records req and returns store statistics.
func (f *fakeBackend) Inspect(_ context.Context, req model.InspectRequest) (*model.InspectResponse, error) {
	f.mu.Lock()
	f.lastInspect = req
	f.mu.Unlock()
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
		Status:   model.StatusFound,
		Warnings: []model.PrecheckWarning{{File: "a.go", CardID: "pat_1", Title: "Nil map write"}},
		Advisory: true,
	}, nil
}

// HandleHookEvent records req and stays silent.
func (f *fakeBackend) HandleHookEvent(_ context.Context, req model.HookEventRequest) (*model.HookEventResponse, error) {
	f.mu.Lock()
	f.lastHook = req
	f.mu.Unlock()
	return &model.HookEventResponse{Action: "silent"}, nil
}

// Mine records req and reports one created card.
func (f *fakeBackend) Mine(_ context.Context, req model.MineRequest) (*model.MineResponse, error) {
	f.mu.Lock()
	f.lastMine = req
	f.mu.Unlock()
	return &model.MineResponse{RepoID: "repo-test", CommitsScanned: 4, CardsCreated: 1}, nil
}

// Export records req and reports two exported cards.
func (f *fakeBackend) Export(_ context.Context, req model.ExportRequest) (*model.ExportResponse, error) {
	f.mu.Lock()
	f.lastExport = req
	f.mu.Unlock()
	return &model.ExportResponse{RepoID: "repo-test", Count: 2, Path: req.Path}, nil
}

// Import records req and reports two imported cards.
func (f *fakeBackend) Import(_ context.Context, req model.ImportRequest) (*model.ImportResponse, error) {
	f.mu.Lock()
	f.lastImport = req
	f.mu.Unlock()
	return &model.ImportResponse{RepoID: "repo-test", Stats: model.ImportStats{Imported: 2}}, nil
}

// Status records req and reports the store version.
func (f *fakeBackend) Status(_ context.Context, req model.StatusRequest) (*model.StatusResponse, error) {
	f.mu.Lock()
	f.lastStatus = req
	f.mu.Unlock()
	return &model.StatusResponse{Version: "test", RepoID: "repo-test", ActiveEpisodes: 1}, nil
}

// Close is a no-op.
func (f *fakeBackend) Close() error {
	return nil
}

var _ model.Backend = (*fakeBackend)(nil)

// shutdownWait bounds how long a test waits for Serve to return after a shutdown request. It exceeds the default
// 15 s drain timeout, because a loaded CI runner under -race -count=5 can take longer than a few seconds to drain.
const shutdownWait = defaultDrainTimeout + 5*time.Second

// discardLogger returns a logger that drops every record.
func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}
