package cli

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/webtile-oss/track/internal/daemon"
	"github.com/webtile-oss/track/internal/model"
)

// maxKeepAliveInterval caps the health probe period of an MCP session. Otherwise the period is a third of the daemon's
// idle timeout.
const maxKeepAliveInterval = 5 * time.Minute

// reconnectingBackend serves an MCP session over the shared daemon. A call that finds the daemon unreachable before it
// sent any request bytes (the daemon idled out, exited, or crashed) starts or joins the daemon once and runs that call
// again on the new client. A request that failed after it was sent is never repeated.
type reconnectingBackend struct {
	connect func(ctx context.Context) (*daemon.Client, error)
	logger  *slog.Logger

	mu     sync.Mutex
	client *daemon.Client
}

var _ model.Backend = (*reconnectingBackend)(nil)

// newReconnectingBackend returns a backend that connects through connect, which starts or joins the daemon.
func newReconnectingBackend(connect func(ctx context.Context) (*daemon.Client, error), logger *slog.Logger) *reconnectingBackend {
	return &reconnectingBackend{connect: connect, logger: logger}
}

// current returns the connected client, connecting first when none exists.
func (r *reconnectingBackend) current(ctx context.Context) (*daemon.Client, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.client == nil {
		client, err := r.connect(ctx)
		if err != nil {
			return nil, err
		}
		r.client = client
	}
	return r.client, nil
}

// reconnect replaces failed, the client whose call found the daemon unreachable. When another call already replaced
// it, that replacement is returned instead of connecting again.
func (r *reconnectingBackend) reconnect(ctx context.Context, failed *daemon.Client) (*daemon.Client, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.client != nil && r.client != failed {
		return r.client, nil
	}
	client, err := r.connect(ctx)
	if err != nil {
		return nil, err
	}
	_ = failed.Close()
	r.client = client
	return client, nil
}

// hasClient reports whether a daemon client has already been established for this session.
func (r *reconnectingBackend) hasClient() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.client != nil
}

// ping probes the connected daemon's health without starting one. A failed probe changes nothing: the next request
// reconnects.
func (r *reconnectingBackend) ping(ctx context.Context) error {
	r.mu.Lock()
	client := r.client
	r.mu.Unlock()
	if client == nil {
		return daemon.ErrDaemonUnreachable
	}
	_, err := client.Health(ctx)
	return err
}

// callDaemon runs call on the connected client. A call that finds the daemon unreachable reconnects once and runs
// again on the new client.
func callDaemon[T any](ctx context.Context, r *reconnectingBackend, call func(context.Context, *daemon.Client) (*T, error)) (*T, error) {
	client, err := r.current(ctx)
	if err != nil {
		return nil, err
	}
	res, err := call(ctx, client)
	if !errors.Is(err, daemon.ErrDaemonUnreachable) {
		return res, err
	}
	r.logger.InfoContext(ctx, "shared daemon is unreachable; starting it again for this request")
	client, err = r.reconnect(ctx, client)
	if err != nil {
		return nil, err
	}
	return call(ctx, client)
}

// Lookup forwards the request through the connected daemon, reconnecting once when it is unreachable.
func (r *reconnectingBackend) Lookup(ctx context.Context, req model.LookupRequest) (*model.LookupResponse, error) {
	return callDaemon(ctx, r, func(ctx context.Context, c *daemon.Client) (*model.LookupResponse, error) {
		return c.Lookup(ctx, req)
	})
}

// Record forwards the request through the connected daemon, reconnecting once when it is unreachable.
func (r *reconnectingBackend) Record(ctx context.Context, req model.RecordRequest) (*model.RecordResponse, error) {
	return callDaemon(ctx, r, func(ctx context.Context, c *daemon.Client) (*model.RecordResponse, error) {
		return c.Record(ctx, req)
	})
}

// Feedback forwards the request through the connected daemon, reconnecting once when it is unreachable.
func (r *reconnectingBackend) Feedback(ctx context.Context, req model.FeedbackRequest) (*model.FeedbackResponse, error) {
	return callDaemon(ctx, r, func(ctx context.Context, c *daemon.Client) (*model.FeedbackResponse, error) {
		return c.Feedback(ctx, req)
	})
}

// Inspect forwards the request through the connected daemon, reconnecting once when it is unreachable.
func (r *reconnectingBackend) Inspect(ctx context.Context, req model.InspectRequest) (*model.InspectResponse, error) {
	return callDaemon(ctx, r, func(ctx context.Context, c *daemon.Client) (*model.InspectResponse, error) {
		return c.Inspect(ctx, req)
	})
}

// Precheck forwards the request through the connected daemon, reconnecting once when it is unreachable.
func (r *reconnectingBackend) Precheck(ctx context.Context, req model.PrecheckRequest) (*model.PrecheckResponse, error) {
	return callDaemon(ctx, r, func(ctx context.Context, c *daemon.Client) (*model.PrecheckResponse, error) {
		return c.Precheck(ctx, req)
	})
}

// HandleHookEvent forwards the event through the connected daemon, reconnecting once when it is unreachable.
func (r *reconnectingBackend) HandleHookEvent(ctx context.Context, req model.HookEventRequest) (*model.HookEventResponse, error) {
	return callDaemon(ctx, r, func(ctx context.Context, c *daemon.Client) (*model.HookEventResponse, error) {
		return c.HandleHookEvent(ctx, req)
	})
}

// Mine forwards the request through the connected daemon, reconnecting once when it is unreachable.
func (r *reconnectingBackend) Mine(ctx context.Context, req model.MineRequest) (*model.MineResponse, error) {
	return callDaemon(ctx, r, func(ctx context.Context, c *daemon.Client) (*model.MineResponse, error) {
		return c.Mine(ctx, req)
	})
}

// Export forwards the request through the connected daemon, reconnecting once when it is unreachable.
func (r *reconnectingBackend) Export(ctx context.Context, req model.ExportRequest) (*model.ExportResponse, error) {
	return callDaemon(ctx, r, func(ctx context.Context, c *daemon.Client) (*model.ExportResponse, error) {
		return c.Export(ctx, req)
	})
}

// Import forwards the request through the connected daemon, reconnecting once when it is unreachable.
func (r *reconnectingBackend) Import(ctx context.Context, req model.ImportRequest) (*model.ImportResponse, error) {
	return callDaemon(ctx, r, func(ctx context.Context, c *daemon.Client) (*model.ImportResponse, error) {
		return c.Import(ctx, req)
	})
}

// Status forwards the request through the connected daemon, reconnecting once when it is unreachable.
func (r *reconnectingBackend) Status(ctx context.Context, req model.StatusRequest) (*model.StatusResponse, error) {
	return callDaemon(ctx, r, func(ctx context.Context, c *daemon.Client) (*model.StatusResponse, error) {
		return c.Status(ctx, req)
	})
}

// Close closes the connected client. Calling it again is safe.
func (r *reconnectingBackend) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.client == nil {
		return nil
	}
	err := r.client.Close()
	r.client = nil
	return err
}

// keepAliveInterval is the health probe period that keeps an idle MCP session's daemon from idling out. It is a third of
// the daemon's idle timeout, so several probes land inside one idle window, and it is capped at maxKeepAliveInterval.
func keepAliveInterval(idle time.Duration) time.Duration {
	if idle <= 0 {
		return maxKeepAliveInterval
	}
	return max(min(idle/3, maxKeepAliveInterval), time.Millisecond)
}

// keepDaemonAlive probes the connected daemon every interval until ctx ends. A failed probe is only logged: the daemon may
// have exited, and the next request reconnects.
func keepDaemonAlive(ctx context.Context, r *reconnectingBackend, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !r.hasClient() {
				continue
			}
			probeCtx, cancel := context.WithTimeout(ctx, daemonProbeTimeout)
			err := r.ping(probeCtx)
			cancel()
			if err != nil && ctx.Err() == nil {
				r.logger.DebugContext(ctx, "shared daemon health probe failed; the next request reconnects", "error", err)
			}
		}
	}
}
