package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/webtile-oss/track/internal/brand"
	"github.com/webtile-oss/track/internal/config"
	"github.com/webtile-oss/track/internal/model"
	"github.com/webtile-oss/track/internal/terr"
)

const (
	healthzPath   = "/healthz"
	lookupPath    = "/v1/lookup"
	recordPath    = "/v1/record"
	feedbackPath  = "/v1/feedback"
	inspectPath   = "/v1/inspect"
	precheckPath  = "/v1/precheck"
	hookEventPath = "/v1/hook/event"
	minePath      = "/v1/mine"
	exportPath    = "/v1/export"
	importPath    = "/v1/import"
	statusPath    = "/v1/status"
	shutdownPath  = "/v1/shutdown"
	mcpPath       = "/mcp"

	forbiddenHostCode = "FORBIDDEN_HOST"
	bodyTooLargeCode  = "BODY_TOO_LARGE"
	internalErrMsg    = "internal error"

	// requestTimeout bounds one ordinary backend call served over /v1/*.
	requestTimeout = config.DefaultRequestTimeout
	// longRequestTimeout bounds mining, export, and import, which scan git history or whole stores.
	longRequestTimeout   = 5 * time.Minute
	responseWriteTimeout = 30 * time.Second
	bodyReadTimeout      = 30 * time.Second
	maxFieldNameBytes    = 64
	// maxBodyBytes caps every JSON and MCP POST body at 8 MiB so legitimate large build/test logs are accepted.
	maxBodyBytes int64 = 8 << 20
)

// fieldNamePattern matches safe JSON field names that may be echoed in INVALID_REQUEST errors.
var fieldNamePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// loopbackHosts are always permitted by Host header validation on TCP listeners.
var loopbackHosts = []string{"127.0.0.1", "::1", "localhost"}

// HealthResponse is the JSON body returned by GET /healthz.
type HealthResponse struct {
	OK        bool   `json:"ok"`
	Service   string `json:"service"`
	Version   string `json:"version"`
	PID       int    `json:"pid"`
	UptimeMs  int64  `json:"uptime_ms"`
	AuthProof string `json:"auth_proof,omitempty"`
}

// ShutdownResponse is the JSON body returned by POST /v1/shutdown.
type ShutdownResponse struct {
	OK           bool `json:"ok"`
	ShuttingDown bool `json:"shutting_down"`
}

// ErrorResponse is the JSON body returned for every failed daemon HTTP request. It uses the same failure
// envelope as the MCP tools.
type ErrorResponse struct {
	Success bool   `json:"success"`
	Code    string `json:"code"`
	Error   string `json:"error"`
}

// StatusForCode maps a typed terr.Code to its HTTP status code.
func StatusForCode(code terr.Code) int {
	switch code {
	case terr.CodeInvalidRequest:
		return http.StatusBadRequest
	case terr.CodeUnauthorized:
		return http.StatusUnauthorized
	case terr.CodeNotFound:
		return http.StatusNotFound
	case terr.CodeConflict:
		return http.StatusConflict
	case terr.CodeQuarantined:
		return http.StatusUnprocessableEntity
	case terr.CodeStoreUnavailable, terr.CodeDaemonUnavailable:
		return http.StatusServiceUnavailable
	case terr.CodeTimeout:
		return http.StatusGatewayTimeout
	default:
		return http.StatusInternalServerError
	}
}

type handlerConfig struct {
	backend      model.Backend
	version      string
	startedAt    time.Time
	mcp          http.Handler
	logger       *slog.Logger
	authToken    string
	requireAuth  bool
	checkHost    bool
	allowedHosts []string
	onShutdown   func()
}

type apiHandler struct {
	backend    model.Backend
	version    string
	startedAt  time.Time
	mcp        http.Handler
	logger     *slog.Logger
	authToken  string
	onShutdown func()
	routes     map[string]route
}

type route struct {
	methods []string
	serve   http.HandlerFunc
}

func newAPIHandler(cfg handlerConfig) http.Handler {
	h := &apiHandler{
		backend:    cfg.backend,
		version:    cfg.version,
		startedAt:  cfg.startedAt,
		mcp:        cfg.mcp,
		logger:     cfg.logger,
		authToken:  cfg.authToken,
		onShutdown: cfg.onShutdown,
	}
	if h.logger == nil {
		h.logger = slog.Default()
	}
	post := []string{http.MethodPost}
	h.routes = map[string]route{
		healthzPath:   {methods: []string{http.MethodGet}, serve: h.healthz},
		lookupPath:    {methods: post, serve: jsonRoute(h, requestTimeout, h.backend.Lookup)},
		recordPath:    {methods: post, serve: jsonRoute(h, requestTimeout, h.backend.Record)},
		feedbackPath:  {methods: post, serve: jsonRoute(h, requestTimeout, h.backend.Feedback)},
		inspectPath:   {methods: post, serve: jsonRoute(h, requestTimeout, h.backend.Inspect)},
		precheckPath:  {methods: post, serve: jsonRoute(h, requestTimeout, h.backend.Precheck)},
		hookEventPath: {methods: post, serve: jsonRoute(h, requestTimeout, h.backend.HandleHookEvent)},
		minePath:      {methods: post, serve: jsonRoute(h, longRequestTimeout, h.backend.Mine)},
		exportPath:    {methods: post, serve: jsonRoute(h, longRequestTimeout, h.backend.Export)},
		importPath:    {methods: post, serve: jsonRoute(h, longRequestTimeout, h.backend.Import)},
		// GET reads the workspace from the query and POST from a JSON body, as SPEC §5.1 and daemon.Client define.
		statusPath:   {methods: []string{http.MethodGet, http.MethodPost}, serve: h.status},
		shutdownPath: {methods: post, serve: h.shutdown},
	}

	var next http.Handler = h
	if cfg.requireAuth {
		next = h.requireBearer(cfg.authToken, next)
	}
	if cfg.checkHost {
		next = h.checkHost(allowedHostSet(cfg.allowedHosts), next)
	}
	return h.recoverPanics(next)
}

// jsonRoute decodes a strict JSON request body, runs call under timeout, and writes the response as JSON.
func jsonRoute[Req, Resp any](h *apiHandler, timeout time.Duration, call func(context.Context, Req) (*Resp, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req Req
		if !h.readJSON(w, r, &req) {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		res, err := call(ctx, req)
		if err != nil {
			h.fail(w, r, err)
			return
		}
		if res == nil {
			h.fail(w, r, errors.New("daemon: backend returned nil result"))
			return
		}
		h.writeJSON(w, r, http.StatusOK, res)
	}
}

func (h *apiHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == mcpPath {
		h.serveMCP(w, r)
		return
	}
	rt, ok := h.routes[r.URL.Path]
	switch {
	case !ok:
		h.refuseUnread(w, r, http.StatusNotFound, string(terr.CodeInvalidRequest), "no such route")
	case !slices.Contains(rt.methods, r.Method):
		w.Header().Set("Allow", strings.Join(rt.methods, ", "))
		h.refuseUnread(w, r, http.StatusMethodNotAllowed, string(terr.CodeInvalidRequest), "method not allowed")
	case r.Method == http.MethodGet:
		closeUnreadBody(w, r)
		rt.serve(w, r)
	default:
		rt.serve(w, r)
	}
}

func (h *apiHandler) healthz(w http.ResponseWriter, r *http.Request) {
	resp := HealthResponse{
		OK:       true,
		Service:  brand.BinaryName,
		Version:  h.version,
		PID:      os.Getpid(),
		UptimeMs: max(time.Since(h.startedAt).Milliseconds(), 0),
	}
	if h.authToken != "" {
		if nonce := r.URL.Query().Get("nonce"); healthzNoncePattern.MatchString(nonce) {
			resp.AuthProof = healthzProof(h.authToken, nonce)
		}
	}
	h.writeJSON(w, r, http.StatusOK, resp)
}

// status answers GET /v1/status?workspace=... and POST /v1/status with an optional JSON body. The response always
// names the daemon process.
func (h *apiHandler) status(w http.ResponseWriter, r *http.Request) {
	var req model.StatusRequest
	if r.Method == http.MethodGet {
		req.Workspace = r.URL.Query().Get("workspace")
	} else if r.ContentLength != 0 && !h.readJSON(w, r, &req) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), requestTimeout)
	defer cancel()
	res, err := h.backend.Status(ctx, req)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if res == nil {
		h.fail(w, r, errors.New("daemon: backend returned nil status result"))
		return
	}
	out := *res
	out.DaemonPID = os.Getpid()
	h.writeJSON(w, r, http.StatusOK, out)
}

func (h *apiHandler) shutdown(w http.ResponseWriter, r *http.Request) {
	if !isJSONMediaType(r.Header.Get("Content-Type")) {
		h.refuseUnread(w, r, http.StatusUnsupportedMediaType, string(terr.CodeInvalidRequest),
			"Content-Type must be application/json")
		return
	}
	closeUnreadBody(w, r)
	h.writeJSON(w, r, http.StatusOK, ShutdownResponse{OK: true, ShuttingDown: true})
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
	if h.onShutdown != nil {
		h.onShutdown()
	}
}

func (h *apiHandler) serveMCP(w http.ResponseWriter, r *http.Request) {
	if h.mcp == nil {
		h.refuseUnread(w, r, http.StatusNotFound, string(terr.CodeInvalidRequest), "no such route")
		return
	}
	if r.Method != http.MethodPost {
		closeUnreadBody(w, r)
		h.mcp.ServeHTTP(w, r)
		return
	}
	var data []byte
	if !h.readBody(w, r, func(body io.Reader) error {
		var err error
		if data, err = io.ReadAll(body); err != nil {
			return decodeError(err)
		}
		return nil
	}) {
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(data))
	r.ContentLength = int64(len(data))
	h.mcp.ServeHTTP(w, r)
}

func (h *apiHandler) recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer h.answerPanic(w, r)
		next.ServeHTTP(w, r)
	})
}

func (h *apiHandler) answerPanic(w http.ResponseWriter, r *http.Request) {
	v := recover()
	if v == nil {
		return
	}
	h.logger.ErrorContext(r.Context(), "panic serving daemon request",
		"path", r.URL.Path, "panic", v, "stack", string(debug.Stack()))
	h.writeError(w, r, http.StatusInternalServerError, string(terr.CodeInternal), internalErrMsg)
}

func (h *apiHandler) checkHost(allowed map[string]bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, ok := hostName(r.Host)
		if !ok || !allowed[name] {
			h.refuseUnread(w, r, http.StatusForbidden, forbiddenHostCode, "host is not allowed on this listener")
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" && !originAllowed(origin, allowed) {
			h.refuseUnread(w, r, http.StatusForbidden, forbiddenHostCode, "origin is not allowed on this listener")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func originAllowed(origin string, allowed map[string]bool) bool {
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	if u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	name, ok := hostName(u.Host)
	return ok && allowed[name]
}

func (h *apiHandler) requireBearer(token string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isHealthz(r) || bearerMatches(r.Header.Get("Authorization"), token) {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("WWW-Authenticate", "Bearer")
		h.refuseUnread(w, r, http.StatusUnauthorized, string(terr.CodeUnauthorized), "missing or invalid bearer token")
	})
}

func isHealthz(r *http.Request) bool {
	return r.Method == http.MethodGet && r.URL.Path == healthzPath
}

func allowedHostSet(extra []string) map[string]bool {
	allowed := make(map[string]bool, len(loopbackHosts)+len(extra))
	for _, host := range loopbackHosts {
		allowed[host] = true
	}
	for _, host := range extra {
		if name, ok := hostName(strings.TrimSpace(host)); ok {
			allowed[name] = true
		}
	}
	return allowed
}

func hostName(hostport string) (string, bool) {
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		if host == "" {
			return "", false
		}
		return strings.ToLower(host), true
	}
	if strings.HasPrefix(hostport, "[") && strings.HasSuffix(hostport, "]") {
		inner := hostport[1 : len(hostport)-1]
		if inner == "" {
			return "", false
		}
		return strings.ToLower(inner), true
	}
	if hostport == "" || strings.Contains(hostport, ":") {
		return "", false
	}
	return strings.ToLower(hostport), true
}

func bearerMatches(authorization, token string) bool {
	scheme, rest, ok := strings.Cut(strings.TrimSpace(authorization), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return false
	}
	return tokensEqual(strings.TrimLeft(rest, " "), token)
}

// tokensEqual compares the SHA-256 digests of presented and expected in constant time, so neither the token
// length nor its contents leak through timing.
func tokensEqual(presented, expected string) bool {
	if expected == "" {
		return false
	}
	presentedSum := sha256.Sum256([]byte(presented))
	expectedSum := sha256.Sum256([]byte(expected))
	return subtle.ConstantTimeCompare(presentedSum[:], expectedSum[:]) == 1
}

type bodyTooLargeError struct{}

func (bodyTooLargeError) Error() string { return "request body exceeds maximum size" }

func (h *apiHandler) readJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	if !isJSONMediaType(r.Header.Get("Content-Type")) {
		h.refuseUnread(w, r, http.StatusUnsupportedMediaType, string(terr.CodeInvalidRequest),
			"Content-Type must be application/json")
		return false
	}
	return h.readBody(w, r, func(body io.Reader) error { return decodeJSON(body, dst) })
}

func (h *apiHandler) readBody(w http.ResponseWriter, r *http.Request, read func(body io.Reader) error) bool {
	rc := http.NewResponseController(w)
	if err := rc.SetReadDeadline(time.Now().Add(bodyReadTimeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		h.fail(w, r, fmt.Errorf("set body read deadline: %w", err))
		return false
	}
	if err := read(http.MaxBytesReader(w, r.Body, maxBodyBytes)); err != nil {
		w.Header().Set("Connection", "close")
		if tooLarge, ok := errors.AsType[bodyTooLargeError](err); ok {
			h.writeError(w, r, http.StatusRequestEntityTooLarge, bodyTooLargeCode, tooLarge.Error())
			return false
		}
		if te, ok := errors.AsType[*terr.Error](err); ok && errors.Is(err, os.ErrDeadlineExceeded) {
			h.writeError(w, r, StatusForCode(te.Code), string(te.Code), te.Message)
			return false
		}
		h.fail(w, r, err)
		return false
	}
	if err := rc.SetReadDeadline(time.Time{}); err != nil && !errors.Is(err, http.ErrNotSupported) {
		h.fail(w, r, fmt.Errorf("clear body read deadline: %w", err))
		return false
	}
	return true
}

func isJSONMediaType(contentType string) bool {
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil || mediaType != "application/json" {
		return false
	}
	charset, hasCharset := params["charset"]
	return !hasCharset || strings.EqualFold(charset, "utf-8")
}

func decodeJSON(body io.Reader, dst any) error {
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return decodeError(err)
	}
	var extra json.RawMessage
	switch err := dec.Decode(&extra); {
	case errors.Is(err, io.EOF):
		return nil
	case err == nil:
		return terr.New(terr.CodeInvalidRequest, "request body must contain exactly one JSON value")
	default:
		return decodeError(err)
	}
}

func decodeError(err error) error {
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return bodyTooLargeError{}
	}
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return terr.Wrap(terr.CodeInvalidRequest, "request body timed out", err)
	}
	if errors.Is(err, io.EOF) {
		return terr.New(terr.CodeInvalidRequest, "request body must contain a JSON object")
	}
	if typeErr, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
		if typeErr.Field == "" {
			return terr.New(terr.CodeInvalidRequest, "request body has the wrong JSON type")
		}
		if !echoableFieldName(typeErr.Field) {
			return terr.New(terr.CodeInvalidRequest, "a field has the wrong JSON type")
		}
		return terr.New(terr.CodeInvalidRequest, "field "+typeErr.Field+" has the wrong JSON type")
	}
	if rest, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
		if name, unquoteErr := strconv.Unquote(rest); unquoteErr == nil && echoableFieldName(name) {
			return terr.New(terr.CodeInvalidRequest, "unknown field "+name)
		}
		return terr.New(terr.CodeInvalidRequest, "unknown field")
	}
	return terr.New(terr.CodeInvalidRequest, "request body is not valid JSON")
}

func echoableFieldName(name string) bool {
	return len(name) <= maxFieldNameBytes && fieldNamePattern.MatchString(name)
}

// fail writes err as the HTTP failure envelope. Typed errors keep their code and message, except INTERNAL_ERROR,
// which is sanitized. Deadlines map to TIMEOUT. Any other error is logged and answered with INTERNAL_ERROR.
func (h *apiHandler) fail(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() != nil {
		h.logger.DebugContext(r.Context(), "daemon request canceled by client", "path", r.URL.Path, "error", err)
		return
	}
	if errors.Is(err, context.DeadlineExceeded) {
		h.writeError(w, r, StatusForCode(terr.CodeTimeout), string(terr.CodeTimeout), "request timed out")
		return
	}
	te, ok := errors.AsType[*terr.Error](err)
	if !ok {
		h.logger.ErrorContext(r.Context(), "daemon request failed", "path", r.URL.Path, "error", err)
		h.writeError(w, r, http.StatusInternalServerError, string(terr.CodeInternal), internalErrMsg)
		return
	}
	if te.Code == terr.CodeInternal {
		h.logger.ErrorContext(r.Context(), "daemon request internal error", "path", r.URL.Path, "error", err)
		h.writeError(w, r, http.StatusInternalServerError, string(terr.CodeInternal), internalErrMsg)
		return
	}
	h.writeError(w, r, StatusForCode(te.Code), string(te.Code), te.Message)
}

func (h *apiHandler) refuseUnread(w http.ResponseWriter, r *http.Request, status int, code, msg string) {
	closeUnreadBody(w, r)
	h.writeError(w, r, status, code, msg)
}

func closeUnreadBody(w http.ResponseWriter, r *http.Request) {
	if r.ContentLength == 0 {
		return
	}
	w.Header().Set("Connection", "close")
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(bodyReadTimeout))
}

func (h *apiHandler) writeError(w http.ResponseWriter, r *http.Request, status int, code, msg string) {
	h.writeJSON(w, r, status, ErrorResponse{Success: false, Code: code, Error: msg})
}

func (h *apiHandler) writeJSON(w http.ResponseWriter, r *http.Request, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	if rc := http.NewResponseController(w); rc != nil {
		_ = rc.SetWriteDeadline(time.Now().Add(responseWriteTimeout))
	}
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		h.logger.DebugContext(r.Context(), "daemon response not written", "path", r.URL.Path, "error", err)
	}
}
