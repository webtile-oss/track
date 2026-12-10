package selfupdate

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// testArchiveName is the linux/amd64 archive that fakeGitHub publishes for tag v1.2.3.
const testArchiveName = "webtile-track_1.2.3_linux_amd64.tar.gz"

// testPayload is the executable content that the fake release archive carries.
var testPayload = []byte("new-webtile-track-binary")

// fakeRelease describes the release served by fakeGitHub.
type fakeRelease struct {
	// tag is the release tag, for example v1.2.3.
	tag string
	// draft and prerelease set the matching GitHub release flags.
	draft      bool
	prerelease bool
	// archive holds the archive bytes served for the archive asset.
	archive []byte
	// checksums holds the checksums.txt content. Empty means it is computed from archive.
	checksums string
	// archiveURL overrides the archive asset URL, for tests of host allowlisting.
	archiveURL string
}

// fakeGitHub serves the release API and assets of one fakeRelease over loopback HTTP and counts requests,
// so tests can prove that refused operations never reach the network.
type fakeGitHub struct {
	srv      *httptest.Server
	requests atomic.Int64
}

// newFakeGitHub starts a loopback server for rel and closes it when the test ends.
func newFakeGitHub(t *testing.T, rel fakeRelease) *fakeGitHub {
	t.Helper()
	fg := &fakeGitHub{}
	if rel.checksums == "" {
		sum := sha256.Sum256(rel.archive)
		rel.checksums = hex.EncodeToString(sum[:]) + "  " + testArchiveName + "\n"
	}
	fg.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fg.requests.Add(1)
		switch {
		case r.URL.Path == "/repos/webtile-oss/track/releases/latest",
			strings.HasPrefix(r.URL.Path, "/repos/webtile-oss/track/releases/tags/"):
			writeReleaseJSON(t, w, fg.srv.URL, rel)
		case r.URL.Path == "/download/checksums.txt":
			_, _ = w.Write([]byte(rel.checksums))
		case r.URL.Path == "/download/"+testArchiveName:
			_, _ = w.Write(rel.archive)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(fg.srv.Close)
	return fg
}

// writeReleaseJSON encodes rel as a GitHub release object whose asset URLs point at base.
func writeReleaseJSON(t *testing.T, w http.ResponseWriter, base string, rel fakeRelease) {
	t.Helper()
	archiveURL := rel.archiveURL
	if archiveURL == "" {
		archiveURL = base + "/download/" + testArchiveName
	}
	doc := apiRelease{
		TagName:    rel.tag,
		Draft:      rel.draft,
		Prerelease: rel.prerelease,
		Assets: []apiAsset{
			{Name: testArchiveName, URL: archiveURL},
			{Name: checksumsName, URL: base + "/download/checksums.txt"},
		},
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(doc); err != nil {
		t.Errorf("encode release: %v", err)
	}
}

// Requests reports how many HTTP requests the fake server has received.
func (fg *fakeGitHub) Requests() int64 {
	return fg.requests.Load()
}

// newTestClient returns a Client that talks only to fg and treats the given executable as the binary.
func newTestClient(fg *fakeGitHub, exe string) *Client {
	return &Client{
		APIBaseURL:        fg.srv.URL,
		AllowInsecureHTTP: true,
		GOOS:              "linux",
		GOARCH:            "amd64",
		ExePath:           exe,
	}
}

// standardRelease returns a stable v1.2.3 release whose archive holds testPayload.
func standardRelease(t *testing.T) fakeRelease {
	t.Helper()
	return fakeRelease{tag: "v1.2.3", archive: tarGzArchive(t, tarFile{name: "webtile-track", body: testPayload, mode: 0o755})}
}

// tarFile is one entry of a test tar.gz archive.
type tarFile struct {
	name     string
	body     []byte
	mode     int64
	typeflag byte
	linkname string
}

// tarGzArchive builds a tar.gz archive from files.
func tarGzArchive(t *testing.T, files ...tarFile) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, f := range files {
		typeflag := f.typeflag
		if typeflag == 0 {
			typeflag = tar.TypeReg
		}
		hdr := &tar.Header{Name: f.name, Mode: f.mode, Size: int64(len(f.body)), Typeflag: typeflag, Linkname: f.linkname}
		if typeflag != tar.TypeReg {
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("write tar header %s: %v", f.name, err)
		}
		if typeflag == tar.TypeReg {
			if _, err := tw.Write(f.body); err != nil {
				t.Fatalf("write tar body %s: %v", f.name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	return buf.Bytes()
}

// zipArchive builds a zip archive holding one file per name in body.
func zipArchive(t *testing.T, name string, body []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create(name)
	if err != nil {
		t.Fatalf("create zip entry %s: %v", name, err)
	}
	if _, err := w.Write(body); err != nil {
		t.Fatalf("write zip entry %s: %v", name, err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

// writeExecutable writes content to a new file at path, creating parent folders, and returns path.
func writeExecutable(t *testing.T, path string, content []byte) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, content, 0o755); err != nil { //nolint:gosec // G306: test executables must be runnable like the real binary.
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

// tarArchiveFile writes data to a new file in the test directory and reopens it read-only, as extractBinary
// expects an *os.File.
func tarArchiveFile(t *testing.T, data []byte) *os.File {
	t.Helper()
	path := filepath.Join(t.TempDir(), "archive")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write archive: %v", err)
	}
	f, err := os.Open(path) //nolint:gosec // G304: path is a file this test just wrote under t.TempDir.
	if err != nil {
		t.Fatalf("open archive: %v", err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

// requireErrContains fails the test unless err is non-nil and its message contains want.
func requireErrContains(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error containing %q, got nil", want)
	}
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("error %q does not contain %q", err.Error(), want)
	}
}

// dirEntryCount returns how many entries dir holds, for checking that failed updates leave no temp files.
func dirEntryCount(t *testing.T, dir string) int {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir %s: %v", dir, err)
	}
	return len(entries)
}

// describeBytes formats a short human-readable preview of data for failure messages.
func describeBytes(data []byte) string {
	if len(data) > 40 {
		return fmt.Sprintf("%q...(%d bytes)", data[:40], len(data))
	}
	return fmt.Sprintf("%q", data)
}
