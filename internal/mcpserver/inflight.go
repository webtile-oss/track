package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"sync"
	"sync/atomic"
	"time"
)

// stdinDrainTimeout bounds how long ServeStdio waits after stdin EOF for in-flight requests to receive
// responses. It is a package variable so tests can shorten it.
var stdinDrainTimeout = 30 * time.Second

// methodCancelled is the MCP JSON-RPC notification method used by a peer to cancel a request.
const methodCancelled = "notifications/cancelled"

// wireMessage extracts the fields of a JSON-RPC message needed to track in-flight request IDs.
type wireMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

// pendingRequests tracks JSON-RPC request IDs read from stdin whose responses have not yet been written to stdout.
type pendingRequests struct {
	mu      sync.Mutex
	ids     map[string]bool
	settled chan struct{}
}

// newPendingRequests returns an empty request tracker.
func newPendingRequests() *pendingRequests {
	return &pendingRequests{ids: make(map[string]bool), settled: make(chan struct{}, 1)}
}

// observeRead records request IDs and cancellations found in one inbound line.
func (p *pendingRequests) observeRead(line []byte) {
	for _, msg := range messagesIn(line) {
		key, hasID := idKey(msg.ID)
		switch {
		case msg.Method == methodCancelled:
			var params struct {
				RequestID json.RawMessage `json:"requestId"`
			}
			if json.Unmarshal(msg.Params, &params) == nil {
				if canceled, ok := idKey(params.RequestID); ok {
					p.remove(canceled)
				}
			}
		case msg.Method != "" && hasID:
			p.mu.Lock()
			p.ids[key] = true
			p.mu.Unlock()
		}
	}
}

// observeWrite clears request IDs whose responses were written to stdout.
func (p *pendingRequests) observeWrite(frame []byte) {
	for _, msg := range messagesIn(frame) {
		if key, hasID := idKey(msg.ID); msg.Method == "" && hasID {
			p.remove(key)
		}
	}
}

// remove forgets key and wakes any waiter.
func (p *pendingRequests) remove(key string) {
	p.mu.Lock()
	delete(p.ids, key)
	p.mu.Unlock()
	select {
	case p.settled <- struct{}{}:
	default:
	}
}

// wait blocks until no requests are pending, limit elapses, or ctx is done.
func (p *pendingRequests) wait(ctx context.Context, limit time.Duration) {
	timer := time.NewTimer(limit)
	defer timer.Stop()
	for {
		p.mu.Lock()
		empty := len(p.ids) == 0
		p.mu.Unlock()
		if empty {
			return
		}
		select {
		case <-p.settled:
		case <-timer.C:
			return
		case <-ctx.Done():
			return
		}
	}
}

// messagesIn decodes one JSON-RPC message or a batch from line. It returns nil for non-JSON input.
func messagesIn(line []byte) []wireMessage {
	var single wireMessage
	if err := json.Unmarshal(line, &single); err == nil {
		return []wireMessage{single}
	}
	var batch []wireMessage
	if err := json.Unmarshal(line, &batch); err == nil {
		return batch
	}
	return nil
}

// Buffer sizes that bound how much partial stdin data is retained between reads.
const (
	partialMaxCap  = 64 << 10
	partialSmallSz = 4 << 10
)

// idKey returns a canonical string form of a JSON-RPC id, and false for absent or null ids.
func idKey(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", false
	}
	var v any
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil || v == nil {
		return "", false
	}
	canonical, err := json.Marshal(v)
	if err != nil {
		return "", false
	}
	return string(canonical), true
}

// drainLines feeds every complete newline-delimited line in buf to observe and compacts the remaining tail
// back to index 0, releasing oversized backing arrays once drained.
func drainLines(buf []byte, observe func([]byte)) []byte {
	start := 0
	for {
		rel := bytes.IndexByte(buf[start:], '\n')
		if rel < 0 {
			break
		}
		observe(buf[start : start+rel])
		start += rel + 1
	}
	return compactTail(buf, start)
}

// compactTail moves buf[start:] to the front of buf and returns it, releasing oversized backing arrays once drained.
func compactTail(buf []byte, start int) []byte {
	rem := buf[start:]
	if len(rem) == 0 {
		if cap(buf) > partialMaxCap {
			return nil
		}
		return buf[:0]
	}
	if start == 0 {
		return buf
	}
	if cap(buf) > partialMaxCap && len(rem) < partialSmallSz {
		fresh := make([]byte, len(rem))
		copy(fresh, rem)
		return fresh
	}
	n := copy(buf, rem)
	return buf[:n]
}

// requestReader wraps stdin to track incoming requests, answer malformed lines with JSON-RPC errors, and drain
// in-flight calls on EOF. Only well-formed lines reach the SDK, so one bad line cannot end the session.
type requestReader struct {
	ctx     context.Context //nolint:containedctx // io.Reader.Read has no context parameter; ctx bounds the EOF drain wait.
	in      io.Reader
	pending *pendingRequests
	replies *responseWriter // stdout; error frames are written through it so they serialize with the SDK's frames.
	partial []byte          // input after the last newline, not yet a complete line
	ready   []byte          // accepted lines, each followed by a newline, not yet returned to the SDK
	readErr error           // error that ends the input, returned once ready is empty
}

// Read implements io.Reader. On EOF it waits for pending responses before reporting the end of input.
func (r *requestReader) Read(p []byte) (int, error) {
	for len(r.ready) == 0 {
		if r.readErr != nil {
			r.pending.wait(r.ctx, stdinDrainTimeout)
			return 0, r.readErr
		}
		n, err := r.in.Read(p)
		if n == 0 && err == nil {
			return 0, nil
		}
		if n > 0 {
			r.partial = r.acceptLines(append(r.partial, p[:n]...))
		}
		if err != nil {
			r.acceptLine(r.partial)
			r.partial = nil
			if r.readErr == nil {
				r.readErr = err
			}
		}
	}
	n := copy(p, r.ready)
	r.ready = r.ready[n:]
	return n, nil
}

// acceptLines handles every complete line in buf and returns the bytes after the last newline.
func (r *requestReader) acceptLines(buf []byte) []byte {
	start := 0
	for {
		rel := bytes.IndexByte(buf[start:], '\n')
		if rel < 0 {
			break
		}
		r.acceptLine(buf[start : start+rel])
		start += rel + 1
	}
	return compactTail(buf, start)
}

// acceptLine queues one complete input line for the SDK. Blank lines are skipped. A malformed line is answered with a
// JSON-RPC error instead; if that reply cannot be written, the input ends with the write error.
func (r *requestReader) acceptLine(raw []byte) {
	if r.readErr != nil {
		return
	}
	line := bytes.TrimSpace(raw)
	if len(line) == 0 {
		return
	}
	if frame := rejectionFrame(line, r.replies.protocolVersion()); frame != nil {
		if _, err := r.replies.Write(frame); err != nil {
			r.readErr = err
		}
		return
	}
	r.pending.observeRead(line)
	r.ready = append(r.ready, line...)
	r.ready = append(r.ready, '\n')
}

// responseWriter wraps stdout and marks request IDs settled only after their response is written. Each Write holds
// mu for the whole frame, so frames from the SDK and from requestReader never interleave. It also records the protocol
// version of the initialize result that the server writes, which decides whether requestReader passes batches on.
type responseWriter struct {
	out     io.Writer
	pending *pendingRequests
	mu      sync.Mutex
	partial []byte
	// negotiated holds the protocolVersion of the last initialize result written, and is empty before the first one.
	negotiated atomic.Value
}

// protocolVersion returns the protocol version of the initialize result that the server has written, or "" when it
// has written none.
func (w *responseWriter) protocolVersion() string {
	v, _ := w.negotiated.Load().(string)
	return v
}

// Write implements io.Writer and forwards every write to the underlying stream. The protocol version of an
// initialize result in p is recorded before the write, so that a client that has read the result and then sends a
// batch finds the version known.
func (w *responseWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.recordVersion(p)
	n, err := w.out.Write(p)
	if n > 0 {
		w.partial = append(w.partial, p[:n]...)
		w.partial = drainLines(w.partial, w.pending.observeWrite)
	}
	return n, err
}

// recordVersion stores the protocol version of every initialize result among the complete frames that p ends, using
// the unfinished frame of an earlier write as their start.
func (w *responseWriter) recordVersion(p []byte) {
	if !bytes.Contains(p, []byte(`"protocolVersion"`)) && !bytes.Contains(w.partial, []byte(`"protocolVersion"`)) {
		return
	}
	data := append(append([]byte(nil), w.partial...), p...)
	frames := bytes.Split(data, []byte{'\n'})
	for _, frame := range frames[:len(frames)-1] {
		if v := initializeResultVersion(frame); v != "" {
			w.negotiated.Store(v)
		}
	}
}

// initializeResultVersion returns result.protocolVersion of frame when frame is a response that carries one, as the
// result of initialize does, and "" otherwise.
func initializeResultVersion(frame []byte) string {
	if !bytes.Contains(frame, []byte(`"protocolVersion"`)) {
		return ""
	}
	var resp struct {
		Method *string `json:"method"`
		Result *struct {
			ProtocolVersion string `json:"protocolVersion"`
		} `json:"result"`
	}
	if err := json.Unmarshal(frame, &resp); err != nil || resp.Method != nil || resp.Result == nil {
		return ""
	}
	return resp.Result.ProtocolVersion
}
