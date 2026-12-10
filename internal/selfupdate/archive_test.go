package selfupdate

import (
	"archive/tar"
	"bytes"
	"net/url"
	"testing"
)

func TestExtractBinaryFromTarGzAtArchiveRoot(t *testing.T) {
	t.Parallel()
	archive := tarArchiveFile(t, tarGzArchive(t,
		tarFile{name: "README.md", body: []byte("docs")},
		tarFile{name: "./webtile-track", body: testPayload, mode: 0o755},
	))
	var out bytes.Buffer
	if err := extractBinary(archive, "linux", 1<<20, &out); err != nil {
		t.Fatalf("extractBinary: %v", err)
	}
	if !bytes.Equal(out.Bytes(), testPayload) {
		t.Fatalf("extracted %s, want %s", describeBytes(out.Bytes()), describeBytes(testPayload))
	}
}

func TestExtractBinaryRejectsUnsafeArchives(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		data    []byte
		maxSize int64
		want    string
	}{
		"nested binary": {
			data:    tarGzArchive(t, tarFile{name: "bin/webtile-track", body: testPayload}),
			maxSize: 1 << 20,
			want:    "no webtile-track entry at the archive root",
		},
		"path traversal": {
			data:    tarGzArchive(t, tarFile{name: "../webtile-track", body: testPayload}),
			maxSize: 1 << 20,
			want:    "escapes the archive root",
		},
		"absolute path": {
			data:    tarGzArchive(t, tarFile{name: "/webtile-track", body: testPayload}),
			maxSize: 1 << 20,
			want:    "is an absolute path",
		},
		"symlink entry": {
			data:    tarGzArchive(t, tarFile{name: "webtile-track", typeflag: tar.TypeSymlink, linkname: "/bin/sh"}),
			maxSize: 1 << 20,
			want:    "is a link",
		},
		"oversized binary": {
			data:    tarGzArchive(t, tarFile{name: "webtile-track", body: testPayload}),
			maxSize: 4,
			want:    "limit is 4",
		},
		"duplicate binary": {
			data: tarGzArchive(t,
				tarFile{name: "webtile-track", body: testPayload},
				tarFile{name: "webtile-track", body: testPayload},
			),
			maxSize: 1 << 20,
			want:    "more than once",
		},
		"missing binary": {
			data:    tarGzArchive(t, tarFile{name: "LICENSE", body: []byte("MIT")}),
			maxSize: 1 << 20,
			want:    "no webtile-track entry at the archive root",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			archive := tarArchiveFile(t, tc.data)
			var out bytes.Buffer
			requireErrContains(t, extractBinary(archive, "linux", tc.maxSize, &out), tc.want)
		})
	}
}

func TestExtractBinaryFromZipForWindows(t *testing.T) {
	t.Parallel()
	archive := tarArchiveFile(t, zipArchive(t, "webtile-track.exe", testPayload))
	var out bytes.Buffer
	if err := extractBinary(archive, "windows", 1<<20, &out); err != nil {
		t.Fatalf("extractBinary zip: %v", err)
	}
	if !bytes.Equal(out.Bytes(), testPayload) {
		t.Fatalf("zip extracted %s, want %s", describeBytes(out.Bytes()), describeBytes(testPayload))
	}
}

func TestExtractBinaryRejectsZipWithoutWindowsBinary(t *testing.T) {
	t.Parallel()
	archive := tarArchiveFile(t, zipArchive(t, "webtile-track", testPayload))
	var out bytes.Buffer
	requireErrContains(t, extractBinary(archive, "windows", 1<<20, &out), "no webtile-track.exe entry")
}

func TestCheckEntryNameAcceptsRelativeNames(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"webtile-track", "./webtile-track", "docs/a.md"} {
		if err := checkEntryName(name); err != nil {
			t.Errorf("checkEntryName(%q): %v", name, err)
		}
	}
	for _, name := range []string{`..\x`, `C:\x`, `\x`} {
		if err := checkEntryName(name); err == nil {
			t.Errorf("checkEntryName(%q) = nil, want error", name)
		}
	}
}

// mustParseURL parses raw and fails the test when raw is not a valid URL.
func mustParseURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse %q: %v", raw, err)
	}
	return u
}
