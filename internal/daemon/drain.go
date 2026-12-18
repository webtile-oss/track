package daemon

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

// drainDeadline bounds how long a finished request waits for its unread body. drainLimit bounds how many bytes are read
// and discarded. Both bounds are deliberate: a body larger than drainLimit, or one still arriving after drainDeadline,
// can still end the connection with a reset.
const (
	drainDeadline = 250 * time.Millisecond
	drainLimit    = 1 << 20
)

// drainUnreadBody wraps h so that a request whose body the handler did not read to EOF has that body drained after h
// returns. The server then closes the connection after the response instead of with unread bytes, which makes the
// kernel send a reset that can discard the response the client has not read yet. Windows discards such a response, so
// refused requests (for example 415 or 403) appeared as connection resets there. A body the handler consumed skips the
// drain.
//
// A request with "Expect: 100-continue" whose body the handler never read is not drained either: its client has not
// sent the body, and a read would make net/http send "100 Continue" and invite the upload that the handler did not
// want. Such a request is answered at once.
func drainUnreadBody(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := &bodyEOFTracker{ReadCloser: r.Body}
		r.Body = body
		h.ServeHTTP(w, r)
		if body.eof || (!body.read && expectsContinue(r)) {
			return
		}
		// The response is intentionally not flushed first: it must be written after the drain, on the same connection.
		rc := http.NewResponseController(w)
		_ = rc.SetReadDeadline(time.Now().Add(drainDeadline))
		_, _ = io.CopyN(io.Discard, body, drainLimit)
		_ = rc.SetReadDeadline(time.Time{})
	})
}

// expectsContinue reports whether r carries "Expect: 100-continue", matched as net/http matches it.
func expectsContinue(r *http.Request) bool {
	for _, value := range r.Header.Values("Expect") {
		for token := range strings.SplitSeq(value, ",") {
			if strings.EqualFold(strings.TrimSpace(token), "100-continue") {
				return true
			}
		}
	}
	return false
}

// bodyEOFTracker records whether the request body has been read at all, and whether a read reached io.EOF.
type bodyEOFTracker struct {
	io.ReadCloser
	read bool
	eof  bool
}

// Read implements io.Reader and remembers the read and io.EOF.
func (b *bodyEOFTracker) Read(p []byte) (int, error) {
	b.read = true
	n, err := b.ReadCloser.Read(p)
	if errors.Is(err, io.EOF) {
		b.eof = true
	}
	return n, err
}
