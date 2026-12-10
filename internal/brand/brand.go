// Package brand defines the Webtile brand identity, standalone Webtile Track product metadata,
// and the unified 4-product Webtile catalog shared with installers and agent setup.
package brand

import (
	"path/filepath"
	"strings"
)

const (
	// BrandName is the human-readable brand display name shown in MCP metadata and CLI headers.
	BrandName = "Webtile"
	// BrandSlug is the canonical lowercase brand directory/namespace slug ("webtile").
	BrandSlug = "webtile"
	// BrandSiteURL is the canonical brand website URL.
	BrandSiteURL = "https://webtile.sh"
	// SiteURL is the canonical Webtile Track product URL advertised in MCP server metadata.
	SiteURL = "https://webtile.sh/track/"
	// Tagline is the short description advertised in MCP server metadata and CLI help.
	Tagline = "Single-binary codebase bug-pattern memory and native MCP server."
	// BinaryName is the standalone CLI executable name, used on PATH, in installers, and as the MCP server key.
	BinaryName = "webtile-track"
	// Repo is the GitHub owner/name repository that publishes releases of the binary.
	Repo = "webtile-oss/track"
	// DefaultPort is the default loopback TCP port for the shared local daemon.
	DefaultPort = 4245
	// HomebrewTap is the shared Homebrew tap repository under the Webtile organization.
	HomebrewTap = "webtile-oss/tap"
	// ScoopBucketName is the shared Windows Scoop bucket name.
	ScoopBucketName = "webtile-oss"
	// ScoopBucketURL is the shared Windows Scoop bucket repository URL.
	ScoopBucketURL = "https://github.com/webtile-oss/scoop-bucket"
	// UnifiedInstallShURL is the canonical single-command POSIX installer URL for Webtile products.
	UnifiedInstallShURL = "https://webtile.sh/install"
	// UnifiedInstallPs1URL is the canonical single-command PowerShell installer URL for Webtile products.
	UnifiedInstallPs1URL = "https://webtile.sh/install.ps1"
)

// Product describes one shipping or installable tool under the Webtile brand.
type Product struct {
	ID          string
	Name        string
	Title       string
	Binary      string
	Repo        string
	SiteURL     string
	DefaultPort int
	Summary     string
}

// ProductScrape describes Webtile Scrape in the unified Webtile catalog.
var ProductScrape = Product{
	ID:          "scrape",
	Name:        "Scrape",
	Title:       "Webtile Scrape",
	Binary:      "webtile-scrape",
	Repo:        "webtile-oss/scrape",
	SiteURL:     "https://webtile.sh/scrape/",
	DefaultPort: 4242,
	Summary:     "Single-binary web scraper and native MCP server.",
}

// ProductFocus describes Webtile Focus in the unified Webtile catalog.
var ProductFocus = Product{
	ID:          "focus",
	Name:        "Focus",
	Title:       "Webtile Focus",
	Binary:      "webtile-focus",
	Repo:        "webtile-oss/focus",
	SiteURL:     "https://webtile.sh/focus/",
	DefaultPort: 4243,
	Summary:     "Single-binary LSP code intelligence and native MCP server.",
}

// ProductSearch describes Webtile Search in the unified Webtile catalog.
var ProductSearch = Product{
	ID:          "search",
	Name:        "Search",
	Title:       "Webtile Search",
	Binary:      "webtile-search",
	Repo:        "webtile-oss/search",
	SiteURL:     "https://webtile.sh/search/",
	DefaultPort: 4244,
	Summary:     "Single-binary web and vertical search engine and native MCP server.",
}

// ProductTrack is the standalone product implemented by this repository.
var ProductTrack = Product{
	ID:          "track",
	Name:        "Track",
	Title:       "Webtile Track",
	Binary:      BinaryName,
	Repo:        Repo,
	SiteURL:     SiteURL,
	DefaultPort: DefaultPort,
	Summary:     Tagline,
}

// Products returns a fresh copy of the shipping product implemented in this binary.
func Products() []Product {
	return []Product{ProductTrack}
}

// Catalog returns a fresh copy of the full Webtile product catalog used by unified install guidance.
func Catalog() []Product {
	return []Product{ProductScrape, ProductFocus, ProductSearch, ProductTrack}
}

// MCPServerName returns the canonical MCP server implementation name and harness registration key ("webtile-track").
func MCPServerName() string {
	return BinaryName
}

// MCPServerTitle returns the human-readable MCP server title for harness UIs ("Webtile Track").
func MCPServerTitle() string {
	return ProductTrack.Title
}

// ToolTitle returns the branded human-readable display title for an MCP tool action.
func ToolTitle(action string) string {
	action = strings.TrimSpace(action)
	if action == "" {
		return ProductTrack.Title
	}
	return ProductTrack.Title + " " + action
}

// EnvPrefix returns the environment variable prefix derived from BinaryName ("WEBTILE_TRACK_").
func EnvPrefix() string {
	return strings.ReplaceAll(strings.ToUpper(BinaryName), "-", "_") + "_"
}

// ScrubEnvPrefix returns the brand-wide environment variable prefix ("WEBTILE_") scrubbed from child subprocesses.
func ScrubEnvPrefix() string {
	return strings.ToUpper(BrandSlug) + "_"
}

// EnvVar returns the full environment variable name for suffix under EnvPrefix.
func EnvVar(suffix string) string {
	return EnvPrefix() + suffix
}

// DirPath returns filepath.Join(base, "webtile", "track", elem...).
func DirPath(base string, elem ...string) string {
	parts := make([]string, 0, 3+len(elem))
	parts = append(parts, base, BrandSlug, ProductTrack.ID)
	parts = append(parts, elem...)
	return filepath.Join(parts...)
}

// ReleaseTagPathPrefix returns the GitHub path prefix of a release page for Repo.
func ReleaseTagPathPrefix() string {
	return "/" + Repo + "/releases/tag/"
}

// GoInstallTarget returns the canonical `go install` package target for BinaryName.
func GoInstallTarget() string {
	return "github.com/" + Repo + "/cmd/" + BinaryName + "@latest"
}
