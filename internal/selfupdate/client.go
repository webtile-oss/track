package selfupdate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/webtile-oss/track/internal/brand"
)

const (
	// DefaultAPIBaseURL is the default GitHub Releases API root.
	DefaultAPIBaseURL = "https://api.github.com"
	// DefaultRepo is the default GitHub repository publishing webtile-track releases.
	DefaultRepo = brand.Repo
	// UserAgent is sent on every release API and asset download request.
	UserAgent = brand.BinaryName + "-update"

	// defaultAPITimeout bounds each release API call made by Latest and ByTag.
	defaultAPITimeout = 30 * time.Second
	// defaultDownloadTimeout bounds the checksums and archive downloads made by Apply.
	defaultDownloadTimeout = 10 * time.Minute
	// maxRedirects bounds how many redirects one request may follow.
	maxRedirects = 5
	// maxReleaseBytes caps the release JSON document that the API returns.
	maxReleaseBytes = 4 << 20
)

// Client talks to the GitHub Releases API and replaces the running executable.
//
// The zero value uses api.github.com, webtile-oss/track, the running platform, and the running
// executable as os.Executable reports it.
type Client struct {
	// APIBaseURL is the GitHub API root. Empty means https://api.github.com.
	APIBaseURL string
	// DownloadBaseURL optionally overrides the base URL used to download release assets (archive and
	// checksums.txt). Empty uses the browser_download_url returned by the API.
	DownloadBaseURL string
	// HTTP performs every request. Nil creates a client that follows at most five redirects to allowed
	// hosts. Deadlines come from call contexts, not from the client.
	HTTP *http.Client
	// Repo is the owner/name of the release repository. Empty means webtile-oss/track.
	Repo string
	// GOOS selects the archive format and binary name. Empty means runtime.GOOS.
	GOOS string
	// GOARCH selects the archive. Empty means runtime.GOARCH.
	GOARCH string
	// ExePath is the executable to replace. Empty means os.Executable.
	ExePath string
	// Force allows Apply to replace an executable owned by a package manager.
	Force bool
	// AllowInsecureHTTP permits plain HTTP requests to loopback hosts, which tests use with httptest.
	AllowInsecureHTTP bool
}

// allowedReleaseHosts lists the official GitHub API and release asset download hosts permitted for HTTPS
// requests.
var allowedReleaseHosts = map[string]struct{}{
	"api.github.com":                        {},
	"github.com":                            {},
	"objects.githubusercontent.com":         {},
	"release-assets.githubusercontent.com":  {},
	"github-releases.githubusercontent.com": {},
}

// Release is a published release with the download URLs for the client's platform.
type Release struct {
	// Tag is the git tag of the release, for example v1.2.3.
	Tag string
	// PageURL is the release page on GitHub, which holds the release notes.
	PageURL string
	// ArchiveURL downloads the platform archive.
	ArchiveURL string
	// ChecksumsURL downloads checksums.txt.
	ChecksumsURL string
}

// apiRelease is the subset of a GitHub release object that the client reads.
type apiRelease struct {
	TagName    string     `json:"tag_name"`
	Draft      bool       `json:"draft"`
	Prerelease bool       `json:"prerelease"`
	Assets     []apiAsset `json:"assets"`
}

// apiAsset is one downloadable file attached to a GitHub release.
type apiAsset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
}

// Latest returns the latest published release for the client's platform. It fails when that release is
// a draft or a prerelease, because only stable releases are installed by default.
func (c *Client) Latest(ctx context.Context) (*Release, error) {
	ctx, cancel := context.WithTimeout(ctx, defaultAPITimeout)
	defer cancel()
	hc := c.httpClient()
	defer hc.CloseIdleConnections()

	raw, err := c.fetchRelease(ctx, hc, "/repos/"+c.repo()+"/releases/latest")
	if err != nil {
		return nil, err
	}
	if raw.Draft || raw.Prerelease {
		return nil, fmt.Errorf("latest release %s is a draft or prerelease", raw.TagName)
	}
	return c.release(raw)
}

// ByTag returns the release with the given tag for the client's platform. Prereleases are allowed
// because the caller named the tag explicitly; drafts and mismatched tags are rejected.
func (c *Client) ByTag(ctx context.Context, tag string) (*Release, error) {
	if strings.TrimSpace(tag) == "" {
		return nil, errors.New("release tag is empty")
	}
	ctx, cancel := context.WithTimeout(ctx, defaultAPITimeout)
	defer cancel()
	hc := c.httpClient()
	defer hc.CloseIdleConnections()

	raw, err := c.fetchRelease(ctx, hc, "/repos/"+c.repo()+"/releases/tags/"+url.PathEscape(tag))
	if err != nil {
		return nil, err
	}
	if raw.Draft {
		return nil, fmt.Errorf("release %s is a draft", tag)
	}
	if raw.TagName != tag {
		return nil, fmt.Errorf("release tag mismatch: requested %q, server returned %q", tag, raw.TagName)
	}
	return c.release(raw)
}

// InstallOwner reports the package manager that owns the executable, as Managed does, for the client's
// executable path and platform. Both strings are empty for a standalone install.
func (c *Client) InstallOwner() (manager, hint string, err error) {
	exe, err := c.exePath()
	if err != nil {
		return "", "", err
	}
	manager, hint = Managed(exe, c.goos())
	return manager, hint, nil
}

// fetchRelease decodes the release JSON served at path under the API root.
func (c *Client) fetchRelease(ctx context.Context, hc *http.Client, path string) (apiRelease, error) {
	resp, err := c.get(ctx, hc, c.apiBaseURL()+path)
	if err != nil {
		return apiRelease{}, err
	}
	defer func() { _ = resp.Body.Close() }()

	var raw apiRelease
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxReleaseBytes)).Decode(&raw); err != nil {
		return apiRelease{}, fmt.Errorf("decode release from %s (limit %d bytes): %w", path, maxReleaseBytes, err)
	}
	return raw, nil
}

// release picks the archive and checksum asset of raw for the client's platform.
func (c *Client) release(raw apiRelease) (*Release, error) {
	if raw.TagName == "" {
		return nil, errors.New("release has no tag_name")
	}
	archive, err := archiveName(raw.TagName, c.goos(), c.goarch())
	if err != nil {
		return nil, err
	}
	archiveURL, err := c.assetURL(raw, archive)
	if err != nil {
		return nil, err
	}
	checksumsURL, err := c.assetURL(raw, checksumsName)
	if err != nil {
		return nil, err
	}
	return &Release{
		Tag:          raw.TagName,
		PageURL:      c.releasePageURL(raw.TagName),
		ArchiveURL:   archiveURL,
		ChecksumsURL: checksumsURL,
	}, nil
}

// releasePageURL returns the GitHub page of the release tagged tag. It is built from the release
// repository, not from the API response.
func (c *Client) releasePageURL(tag string) string {
	return "https://github.com/" + c.repo() + "/releases/tag/" + url.PathEscape(tag)
}

// assetURL returns the download URL of the asset called name. It fails when the asset is absent or when
// its URL is not allowed.
func (c *Client) assetURL(raw apiRelease, name string) (string, error) {
	for _, a := range raw.Assets {
		if a.Name != name {
			continue
		}
		target := a.URL
		if dlBase := strings.TrimRight(c.DownloadBaseURL, "/"); dlBase != "" {
			if !strings.HasPrefix(target, dlBase+"/") {
				target = dlBase + "/" + url.PathEscape(name)
			}
		}
		u, err := url.Parse(target)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return "", fmt.Errorf("release %s asset %s has an invalid URL", raw.TagName, name)
		}
		if !c.isAllowedURL(u) {
			if u.Scheme != "https" {
				return "", fmt.Errorf("release %s asset %s URL is not https", raw.TagName, name)
			}
			return "", fmt.Errorf("release %s asset %s host %q is not allowed", raw.TagName, name, u.Hostname())
		}
		return target, nil
	}
	return "", fmt.Errorf("release %s has no asset %s", raw.TagName, name)
}

// isAllowedURL enforces the scheme and host rules for every request:
//   - https URLs must match the GitHub release host allowlist or the host of a configured APIBaseURL or
//     DownloadBaseURL.
//   - http URLs are permitted only for loopback hosts when AllowInsecureHTTP is set.
func (c *Client) isAllowedURL(u *url.URL) bool {
	if u == nil || u.Host == "" || u.Opaque != "" || u.User != nil {
		return false
	}
	switch u.Scheme {
	case "https":
		return isAllowedReleaseHost(u) || c.matchesConfiguredBase(u)
	case "http":
		return c.AllowInsecureHTTP && isLoopbackHost(u.Hostname())
	default:
		return false
	}
}

// matchesConfiguredBase reports whether u has the host of a configured base URL.
func (c *Client) matchesConfiguredBase(u *url.URL) bool {
	for _, configured := range []string{c.APIBaseURL, c.DownloadBaseURL} {
		if configured == "" {
			continue
		}
		base, err := url.Parse(configured)
		if err == nil && base.Scheme == "https" && strings.EqualFold(base.Host, u.Host) {
			return true
		}
	}
	return false
}

// isAllowedReleaseHost reports whether an https URL targets an official GitHub host on the default port.
func isAllowedReleaseHost(u *url.URL) bool {
	if port := u.Port(); port != "" && port != "443" {
		return false
	}
	_, ok := allowedReleaseHosts[strings.ToLower(u.Hostname())]
	return ok
}

// isLoopbackHost reports whether host is localhost or a loopback IP address.
func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	return addr.Unmap().WithZone("").IsLoopback()
}

// get sends a GET with the webtile-track User-Agent and returns the response when it is 200 OK. The
// caller closes the body.
func (c *Client) get(ctx context.Context, hc *http.Client, rawURL string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build request for %s: %w", rawURL, err)
	}
	if !c.isAllowedURL(req.URL) {
		if req.URL.Scheme != "https" && req.URL.Scheme != "http" {
			return nil, fmt.Errorf("refusing request to URL with scheme %q", req.URL.Scheme)
		}
		return nil, fmt.Errorf("refusing request to disallowed host %q (%s)", req.URL.Hostname(), req.URL.Redacted())
	}
	req.Header.Set("User-Agent", UserAgent)
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", req.URL.Redacted(), err)
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("GET %s: %s", req.URL.Redacted(), resp.Status)
	}
	return resp, nil
}

// httpClient returns c.HTTP, or a default client that re-checks every redirect target against the
// allowlist. The caller closes idle connections when done.
func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	var transport http.RoundTripper
	if dt, ok := http.DefaultTransport.(*http.Transport); ok {
		transport = dt.Clone()
	}
	return &http.Client{
		CheckRedirect: c.checkRedirect,
		Transport:     transport,
	}
}

// checkRedirect allows at most maxRedirects redirects and refuses redirects to disallowed schemes or
// hosts.
func (c *Client) checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return fmt.Errorf("stopped after %d redirects", maxRedirects)
	}
	if !c.isAllowedURL(req.URL) {
		return fmt.Errorf("refusing redirect to disallowed URL %s", req.URL.Redacted())
	}
	return nil
}

// apiBaseURL returns the API root, defaulting to the public GitHub API.
func (c *Client) apiBaseURL() string {
	if c.APIBaseURL == "" {
		return DefaultAPIBaseURL
	}
	return strings.TrimSuffix(c.APIBaseURL, "/")
}

// repo returns the release repository, defaulting to webtile-oss/track.
func (c *Client) repo() string {
	if c.Repo == "" {
		return DefaultRepo
	}
	return c.Repo
}

// goos returns the target operating system, defaulting to the running one.
func (c *Client) goos() string {
	if c.GOOS == "" {
		return runtime.GOOS
	}
	return c.GOOS
}

// goarch returns the target architecture, defaulting to the running one.
func (c *Client) goarch() string {
	if c.GOARCH == "" {
		return runtime.GOARCH
	}
	return c.GOARCH
}

// exePath returns the executable to replace, defaulting to the running one as os.Executable reports it.
func (c *Client) exePath() (string, error) {
	if c.ExePath != "" {
		return c.ExePath, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locate running executable: %w", err)
	}
	return exe, nil
}

// archiveName returns the release archive for tag on goos and goarch, for example
// webtile-track_1.2.3_linux_amd64.tar.gz. Windows archives are zip files.
func archiveName(tag, goos, goarch string) (string, error) {
	version := strings.TrimPrefix(tag, "v")
	if version == "" {
		return "", fmt.Errorf("release tag %q has no version", tag)
	}
	ext := ".tar.gz"
	if goos == "windows" {
		ext = ".zip"
	}
	return fmt.Sprintf("%s_%s_%s_%s%s", brand.BinaryName, version, goos, goarch, ext), nil
}

// binaryName returns the executable file name inside a release archive for goos.
func binaryName(goos string) string {
	if goos == "windows" {
		return brand.BinaryName + ".exe"
	}
	return brand.BinaryName
}
