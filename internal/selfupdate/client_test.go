package selfupdate

import (
	"strings"
	"testing"
)

func TestLatestReturnsStableRelease(t *testing.T) {
	t.Parallel()
	fg := newFakeGitHub(t, standardRelease(t))
	c := newTestClient(fg, "")

	rel, err := c.Latest(t.Context())
	if err != nil {
		t.Fatalf("Latest: %v", err)
	}
	if rel.Tag != "v1.2.3" {
		t.Fatalf("Tag = %q, want v1.2.3", rel.Tag)
	}
	if rel.PageURL != "https://github.com/webtile-oss/track/releases/tag/v1.2.3" {
		t.Fatalf("PageURL = %q", rel.PageURL)
	}
	if !strings.HasSuffix(rel.ArchiveURL, "/download/"+testArchiveName) {
		t.Fatalf("ArchiveURL = %q, want the linux/amd64 archive", rel.ArchiveURL)
	}
	if !strings.HasSuffix(rel.ChecksumsURL, "/download/checksums.txt") {
		t.Fatalf("ChecksumsURL = %q", rel.ChecksumsURL)
	}
}

func TestLatestRejectsDraftAndPrerelease(t *testing.T) {
	t.Parallel()
	cases := map[string]fakeRelease{
		"draft":      {tag: "v1.2.3", draft: true, archive: standardRelease(t).archive},
		"prerelease": {tag: "v1.2.3", prerelease: true, archive: standardRelease(t).archive},
	}
	for name, rel := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newTestClient(newFakeGitHub(t, rel), "")
			_, err := c.Latest(t.Context())
			requireErrContains(t, err, "draft or prerelease")
		})
	}
}

func TestByTagAllowsPrereleaseButRejectsDraft(t *testing.T) {
	t.Parallel()
	pre := newFakeGitHub(t, fakeRelease{tag: "v1.2.3", prerelease: true, archive: standardRelease(t).archive})
	if _, err := newTestClient(pre, "").ByTag(t.Context(), "v1.2.3"); err != nil {
		t.Fatalf("ByTag on prerelease: %v", err)
	}

	draft := newFakeGitHub(t, fakeRelease{tag: "v1.2.3", draft: true, archive: standardRelease(t).archive})
	_, err := newTestClient(draft, "").ByTag(t.Context(), "v1.2.3")
	requireErrContains(t, err, "is a draft")
}

func TestByTagRejectsTagMismatchAndEmptyTag(t *testing.T) {
	t.Parallel()
	fg := newFakeGitHub(t, standardRelease(t))
	c := newTestClient(fg, "")

	_, err := c.ByTag(t.Context(), "v9.9.9")
	requireErrContains(t, err, "release tag mismatch")

	_, err = c.ByTag(t.Context(), "  ")
	requireErrContains(t, err, "release tag is empty")
}

func TestReleaseRejectsAssetOnDisallowedHost(t *testing.T) {
	t.Parallel()
	rel := standardRelease(t)
	rel.archiveURL = "https://evil.example.com/webtile-track_1.2.3_linux_amd64.tar.gz"
	fg := newFakeGitHub(t, rel)
	c := newTestClient(fg, "")

	_, err := c.Latest(t.Context())
	requireErrContains(t, err, `host "evil.example.com" is not allowed`)
}

func TestReleaseRejectsInsecureNonLoopbackAsset(t *testing.T) {
	t.Parallel()
	rel := standardRelease(t)
	rel.archiveURL = "http://203.0.113.7/webtile-track_1.2.3_linux_amd64.tar.gz"
	fg := newFakeGitHub(t, rel)
	c := newTestClient(fg, "")

	_, err := c.Latest(t.Context())
	requireErrContains(t, err, "is not https")
}

func TestGetRefusesDisallowedHostWithoutDialing(t *testing.T) {
	t.Parallel()
	c := &Client{}
	resp, err := c.get(t.Context(), c.httpClient(), "https://example.com/repos/x")
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	requireErrContains(t, err, `refusing request to disallowed host "example.com"`)
}

func TestIsAllowedURLRules(t *testing.T) {
	t.Parallel()
	c := &Client{APIBaseURL: "https://mirror.example.net/api", AllowInsecureHTTP: true}
	cases := map[string]bool{
		"https://api.github.com/repos":          true,
		"https://objects.githubusercontent.com": true,
		"https://api.github.com:8443/repos":     false,
		"https://mirror.example.net/api/x":      true,
		"https://other.example.org/x":           false,
		"http://127.0.0.1:9/x":                  true,
		"http://localhost/x":                    true,
		"http://203.0.113.1/x":                  false,
		"ftp://api.github.com/x":                false,
		"https://user:pw@api.github.com/x":      false,
	}
	for raw, want := range cases {
		u := mustParseURL(t, raw)
		if got := c.isAllowedURL(u); got != want {
			t.Errorf("isAllowedURL(%q) = %v, want %v", raw, got, want)
		}
	}
}

func TestInsecureHTTPRequiresOptIn(t *testing.T) {
	t.Parallel()
	c := &Client{}
	if c.isAllowedURL(mustParseURL(t, "http://127.0.0.1:9/x")) {
		t.Fatal("plain HTTP must be refused unless AllowInsecureHTTP is set")
	}
}

func TestArchiveNameAndBinaryName(t *testing.T) {
	t.Parallel()
	cases := []struct {
		tag, goos, goarch, want string
	}{
		{"v1.2.3", "linux", "amd64", "webtile-track_1.2.3_linux_amd64.tar.gz"},
		{"1.2.3", "darwin", "arm64", "webtile-track_1.2.3_darwin_arm64.tar.gz"},
		{"v1.2.3", "windows", "amd64", "webtile-track_1.2.3_windows_amd64.zip"},
	}
	for _, tc := range cases {
		got, err := archiveName(tc.tag, tc.goos, tc.goarch)
		if err != nil {
			t.Fatalf("archiveName(%q): %v", tc.tag, err)
		}
		if got != tc.want {
			t.Errorf("archiveName(%q, %q, %q) = %q, want %q", tc.tag, tc.goos, tc.goarch, got, tc.want)
		}
	}
	if _, err := archiveName("v", "linux", "amd64"); err == nil {
		t.Fatal("archiveName must reject an empty version")
	}
	if binaryName("windows") != "webtile-track.exe" || binaryName("linux") != "webtile-track" {
		t.Fatal("binaryName returned unexpected names")
	}
}
