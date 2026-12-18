package daemon

import (
	"bufio"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// startRefusingServer serves the daemon's HTTP stack with a handler that refuses every request before reading its body,
// as the Content-Type and Host checks do, and returns the listener address.
func startRefusingServer(t *testing.T) string {
	t.Helper()

	refuse := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"success":false,"code":"UNSUPPORTED_MEDIA_TYPE"}`, http.StatusUnsupportedMediaType)
	})
	srv := newHTTPServer(refuse, discardLogger(), newActivity())
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return ln.Addr().String()
}

// refusedRequestResult sends a POST with Connection: close and a 4 KiB body that the handler never reads. When
// bodyDelay is positive, the body is sent that long after the headers. It asserts that the status line arrives in full
// and that the connection then ends with io.EOF, not with a reset that would discard the response.
func refusedRequestResult(t *testing.T, addr string, bodyDelay time.Duration) {
	t.Helper()

	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatalf("set deadline: %v", err)
	}

	body := strings.Repeat("x", 4096)
	headers := "POST /v1/lookup HTTP/1.1\r\nHost: 127.0.0.1\r\nContent-Type: text/plain\r\n" +
		"Content-Length: 4096\r\nConnection: close\r\n\r\n"
	if _, err := conn.Write([]byte(headers)); err != nil {
		t.Fatalf("write headers: %v", err)
	}
	if bodyDelay > 0 {
		time.Sleep(bodyDelay)
	}
	if _, err := conn.Write([]byte(body)); err != nil {
		t.Fatalf("write body: %v", err)
	}

	reader := bufio.NewReader(conn)
	status, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read status line: %v", err)
	}
	if !strings.HasPrefix(status, "HTTP/1.1 415") {
		t.Fatalf("status line = %q, want 415", status)
	}
	buf := make([]byte, 4096)
	var readErr error
	for readErr == nil {
		_, readErr = reader.Read(buf)
	}
	if !errors.Is(readErr, io.EOF) {
		t.Fatalf("connection ended with %v, want io.EOF after the response", readErr)
	}
}

func TestRefusedRequestGetsItsErrorBeforeTheConnectionCloses(t *testing.T) {
	t.Parallel()

	addr := startRefusingServer(t)
	t.Run("body sent with the headers", func(t *testing.T) {
		t.Parallel()
		refusedRequestResult(t, addr, 0)
	})
	t.Run("body sent 100 ms after the headers", func(t *testing.T) {
		t.Parallel()
		refusedRequestResult(t, addr, 100*time.Millisecond)
	})
}

// TestUnsentExpectContinueBodyIsNotDrained sends only the headers of a request with "Expect: 100-continue", as a client
// does that waits for "100 Continue" before it uploads. The handler returns without reading the body or writing a
// status. The drain must not read the body, because a read makes net/http send "100 Continue" and invites the upload,
// so the first status line must be the final 200. (A handler that writes a status first already stops net/http from
// sending "100 Continue".)
func TestUnsentExpectContinueBodyIsNotDrained(t *testing.T) {
	t.Parallel()

	ignore := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	srv := newHTTPServer(ignore, discardLogger(), newActivity())
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatalf("set deadline: %v", err)
	}
	headers := "POST /v1/lookup HTTP/1.1\r\nHost: 127.0.0.1\r\nContent-Type: application/json\r\n" +
		"Content-Length: 4096\r\nExpect: 100-continue\r\n\r\n"
	if _, err := conn.Write([]byte(headers)); err != nil {
		t.Fatalf("write headers: %v", err)
	}
	status, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		t.Fatalf("read status line: %v", err)
	}
	if !strings.HasPrefix(status, "HTTP/1.1 200") {
		t.Fatalf("first status line = %q, want the final 200 and no 100 Continue", status)
	}
}
