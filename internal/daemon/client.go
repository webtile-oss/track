package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/terr"
)

// ErrDaemonUnreachable reports that the client failed to establish a connection to the daemon (for example a
// missing Unix socket or a refused TCP connection) before any request bytes were sent.
var ErrDaemonUnreachable = errors.New("daemon: unreachable")

const (
	dialTimeout     = 5 * time.Second
	maxIdleConns    = 16
	idleConnTimeout = 90 * time.Second
)

// maxResponseBytes bounds the HTTP response body accepted by Client. It is a variable so tests can shrink it.
var maxResponseBytes int64 = 64 << 20

// knownCodes lists every typed terr.Code preserved across the daemon HTTP boundary.
var knownCodes = map[terr.Code]bool{
	terr.CodeInvalidRequest:    true,
	terr.CodeNotFound:          true,
	terr.CodeQuarantined:       true,
	terr.CodeStoreUnavailable:  true,
	terr.CodeConflict:          true,
	terr.CodeTimeout:           true,
	terr.CodeDaemonUnavailable: true,
	terr.CodeUnauthorized:      true,
	terr.CodeInternal:          true,
}

// ClientOptions configures NewClient.
type ClientOptions struct {
	// SocketPath connects over a Unix domain socket. When set, BaseURL is ignored.
	SocketPath string
	// BaseURL connects over HTTP TCP (for example "http://127.0.0.1:4245") when SocketPath is empty.
	BaseURL string
	// AuthToken is sent as "Authorization: Bearer <token>" when non-empty.
	AuthToken string
}

// Client calls a running webtile-track daemon over a Unix socket or HTTP TCP. It implements model.Backend and
// is safe for concurrent use.
type Client struct {
	http           *http.Client
	transport      *http.Transport
	baseURL        string
	authToken      string
	isTCP          bool
	serverVerified atomic.Bool
}

var _ model.Backend = (*Client)(nil)

// NewClient constructs a Client from opts. Either SocketPath or an absolute BaseURL is required.
func NewClient(opts ClientOptions) (*Client, error) {
	c := &Client{authToken: opts.AuthToken}
	switch {
	case opts.SocketPath != "":
		c.baseURL = "http://" + unixHost
		c.transport = newClientTransport(unixDialer(opts.SocketPath))
	case opts.BaseURL != "":
		base, err := parseBaseURL(opts.BaseURL)
		if err != nil {
			return nil, err
		}
		c.baseURL = base
		c.isTCP = true
		c.transport = newClientTransport(tcpDialer)
	default:
		return nil, errors.New("daemon: client requires a socket path or base URL")
	}
	c.http = &http.Client{
		Transport:     c.transport,
		CheckRedirect: noRedirect,
	}
	return c, nil
}

// NewClientFromEndpoint constructs a Client targeting ep, sending authToken when it is non-empty.
func NewClientFromEndpoint(ep Endpoint, authToken string) (*Client, error) {
	return NewClient(ClientOptions{
		SocketPath: ep.SocketPath,
		BaseURL:    ep.BaseURL,
		AuthToken:  authToken,
	})
}

// Close releases idle connections held by the client transport. It always returns nil.
func (c *Client) Close() error {
	if c != nil && c.transport != nil {
		c.transport.CloseIdleConnections()
	}
	return nil
}

// Health calls GET /healthz and returns the daemon health document. Over TCP with an auth token, it sends a
// fresh challenge nonce without revealing the token and verifies the daemon's HMAC proof so a port squatter
// cannot steal credentials or spoof health.
func (c *Client) Health(ctx context.Context) (*HealthResponse, error) {
	path := healthzPath
	nonce := ""
	if c.isTCP && c.authToken != "" {
		var err error
		nonce, err = randomNonce()
		if err != nil {
			return nil, err
		}
		path = healthzPath + "?nonce=" + nonce
	}
	var out HealthResponse
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	if c.isTCP && c.authToken != "" {
		if !verifyHealthzProof(c.authToken, nonce, out.AuthProof) {
			return nil, terr.New(terr.CodeUnauthorized, "daemon at "+c.baseURL+" failed server authentication")
		}
		c.serverVerified.Store(true)
	}
	return &out, nil
}

// Shutdown calls POST /v1/shutdown to trigger graceful daemon shutdown.
func (c *Client) Shutdown(ctx context.Context) error {
	var out ShutdownResponse
	return c.do(ctx, http.MethodPost, shutdownPath, []byte("{}"), &out)
}

// Lookup queries Pattern Cards on the daemon.
func (c *Client) Lookup(ctx context.Context, req model.LookupRequest) (*model.LookupResponse, error) {
	return postJSON[model.LookupResponse](ctx, c, lookupPath, req)
}

// Record saves or supersedes a Pattern Card on the daemon.
func (c *Client) Record(ctx context.Context, req model.RecordRequest) (*model.RecordResponse, error) {
	return postJSON[model.RecordResponse](ctx, c, recordPath, req)
}

// Feedback records a verification outcome for a Pattern Card on the daemon.
func (c *Client) Feedback(ctx context.Context, req model.FeedbackRequest) (*model.FeedbackResponse, error) {
	return postJSON[model.FeedbackResponse](ctx, c, feedbackPath, req)
}

// Inspect reads one card, drafts, store statistics, or quarantine on the daemon.
func (c *Client) Inspect(ctx context.Context, req model.InspectRequest) (*model.InspectResponse, error) {
	return postJSON[model.InspectResponse](ctx, c, inspectPath, req)
}

// Precheck returns file-scoped advisory warnings from the daemon.
func (c *Client) Precheck(ctx context.Context, req model.PrecheckRequest) (*model.PrecheckResponse, error) {
	return postJSON[model.PrecheckResponse](ctx, c, precheckPath, req)
}

// HandleHookEvent forwards a normalized coding-agent hook event to the daemon.
func (c *Client) HandleHookEvent(ctx context.Context, req model.HookEventRequest) (*model.HookEventResponse, error) {
	return postJSON[model.HookEventResponse](ctx, c, hookEventPath, req)
}

// Mine runs deterministic cold-start mining on the daemon.
func (c *Client) Mine(ctx context.Context, req model.MineRequest) (*model.MineResponse, error) {
	return postJSON[model.MineResponse](ctx, c, minePath, req)
}

// Export writes the repository's cards as JSONL through the daemon.
func (c *Client) Export(ctx context.Context, req model.ExportRequest) (*model.ExportResponse, error) {
	return postJSON[model.ExportResponse](ctx, c, exportPath, req)
}

// Import reads JSONL, docs, or memory files through the daemon.
func (c *Client) Import(ctx context.Context, req model.ImportRequest) (*model.ImportResponse, error) {
	return postJSON[model.ImportResponse](ctx, c, importPath, req)
}

// Status reports daemon and store health on the daemon.
func (c *Client) Status(ctx context.Context, req model.StatusRequest) (*model.StatusResponse, error) {
	return postJSON[model.StatusResponse](ctx, c, statusPath, req)
}

// postJSON encodes in, posts it to path, and decodes the success body into a new Resp.
func postJSON[Resp any](ctx context.Context, c *Client, path string, in any) (*Resp, error) {
	var out Resp
	if err := c.post(ctx, path, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) post(ctx context.Context, path string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return fmt.Errorf("daemon client: encode request for %s: %w", path, err)
	}
	return c.do(ctx, http.MethodPost, path, body, out)
}

func (c *Client) do(ctx context.Context, method, path string, body []byte, out any) error {
	isHealth := path == healthzPath || strings.HasPrefix(path, healthzPath+"?")
	if !isHealth && c.isTCP && c.authToken != "" && !c.serverVerified.Load() {
		if _, err := c.Health(ctx); err != nil {
			return err
		}
	}
	var payload io.Reader
	if body != nil {
		payload = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, payload)
	if err != nil {
		return fmt.Errorf("daemon client: build request for %s: %w", path, err)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if !isHealth && c.authToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.authToken)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return c.transportFailure(ctx, path, err)
	}
	defer func() { _ = resp.Body.Close() }()

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return c.transportFailure(ctx, path, err)
	}
	if int64(len(data)) > maxResponseBytes {
		return terr.New(terr.CodeInternal, "daemon response exceeds client size limit")
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode > 299 {
		return statusError(resp.StatusCode, data)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return terr.Wrap(terr.CodeInternal, "daemon returned invalid JSON", err)
	}
	return nil
}

func (c *Client) transportFailure(ctx context.Context, path string, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("daemon client: %s: %w", path, ctxErr)
	}
	te := terr.Wrap(terr.CodeDaemonUnavailable, "daemon unreachable", err)
	if isDialFailure(err) {
		return &unreachableError{te: te}
	}
	return te
}

// statusError converts a non-2xx response into a typed error. Unknown or malformed envelopes become INTERNAL_ERROR.
func statusError(status int, body []byte) error {
	var answer ErrorResponse
	if err := json.Unmarshal(body, &answer); err != nil || !knownCodes[terr.Code(answer.Code)] {
		return terr.New(terr.CodeInternal, fmt.Sprintf("daemon answered HTTP %d", status))
	}
	return terr.New(terr.Code(answer.Code), answer.Error)
}

func isDialFailure(err error) bool {
	opErr, ok := errors.AsType[*net.OpError](err)
	return ok && opErr.Op == "dial"
}

// unreachableError wraps a DAEMON_UNAVAILABLE error so errors.Is(err, ErrDaemonUnreachable) also holds.
type unreachableError struct {
	te *terr.Error
}

// Error returns the wrapped typed error's text.
func (e *unreachableError) Error() string {
	return e.te.Error()
}

// Unwrap exposes both the typed error and ErrDaemonUnreachable.
func (e *unreachableError) Unwrap() []error {
	return []error{e.te, ErrDaemonUnreachable}
}

func noRedirect(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

func newClientTransport(dial func(ctx context.Context, network, address string) (net.Conn, error)) *http.Transport {
	var protocols http.Protocols
	protocols.SetHTTP1(true)
	return &http.Transport{
		DialContext:         dial,
		MaxIdleConns:        maxIdleConns,
		MaxIdleConnsPerHost: maxIdleConns,
		IdleConnTimeout:     idleConnTimeout,
		Protocols:           &protocols,
	}
}

func unixDialer(path string) func(ctx context.Context, network, address string) (net.Conn, error) {
	return func(ctx context.Context, _, _ string) (net.Conn, error) {
		d := net.Dialer{Timeout: dialTimeout}
		return d.DialContext(ctx, "unix", path)
	}
}

func tcpDialer(ctx context.Context, network, address string) (net.Conn, error) {
	d := net.Dialer{Timeout: dialTimeout}
	return d.DialContext(ctx, network, address)
}

func parseBaseURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("daemon: base URL %q must be an absolute URL such as http://127.0.0.1:4245", raw)
	}
	return strings.TrimSuffix(raw, "/"), nil
}
