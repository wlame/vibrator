// Command pinned-check reports when a dependency in internal/pinned has a
// newer release available upstream. It is READ-ONLY: it never edits
// deps.go. Bumping a version is a deliberate follow-up commit that must
// also re-derive the checksum from upstream in the same commit — see the
// "BUMPING A VERSION" comment at the top of internal/pinned/deps.go.
//
// Run via `just pinned-check`.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/wlame/vibrator/internal/pinned"
)

// sourceKind selects which upstream API tells us a dependency's latest
// version. Kept as data (one row per dependency in the sources table
// below) rather than a switch keyed on the dependency name, so adding a
// newly pinned dependency means adding a row here, not new fetch logic.
type sourceKind string

const (
	kindGitHub  sourceKind = "github"  // GitHub Releases API
	kindNPM     sourceKind = "npm"     // npm registry
	kindPyPI    sourceKind = "pypi"    // PyPI JSON API
	kindClaude  sourceKind = "claude"  // downloads.claude.ai "stable" pointer
	kindGoProxy sourceKind = "goproxy" // proxy.golang.org module @latest
	kindK8s     sourceKind = "k8s"     // dl.k8s.io/release/stable.txt
)

// source describes how to look up one dependency's latest upstream
// version. repo holds a "owner/repo" GitHub path, an npm package name, or
// a PyPI project name, depending on kind; unused for kindClaude.
type source struct {
	kind sourceKind
	repo string

	// tagPrefix is stripped from an upstream tag before comparison. Needed
	// for repos that host several products and therefore prefix their tags
	// — kustomize releases as "kustomize/v5.8.1". Empty for everything else.
	tagPrefix string
}

// sources maps every pinned.Dep.Name to its upstream lookup. Kept in sync
// with internal/pinned/deps.go by TestSourcesCoverAllPinnedDeps, which
// fails if a pinned dependency has no row here.
var sources = map[string]source{
	"ripgrep":                         {kind: kindGitHub, repo: "BurntSushi/ripgrep"},
	"just":                            {kind: kindGitHub, repo: "casey/just"},
	"uv":                              {kind: kindGitHub, repo: "astral-sh/uv"},
	"claude-code":                     {kind: kindClaude},
	"@openai/codex":                   {kind: kindNPM, repo: "@openai/codex"},
	"@moonshot-ai/kimi-code":          {kind: kindNPM, repo: "@moonshot-ai/kimi-code"},
	"@earendil-works/pi-coding-agent": {kind: kindNPM, repo: "@earendil-works/pi-coding-agent"},
	"@playwright/mcp":                 {kind: kindNPM, repo: "@playwright/mcp"},
	"typescript-language-server":      {kind: kindNPM, repo: "typescript-language-server"},
	// Pinned to the 5.x line on purpose — see the comment on this entry in
	// deps.go. Expect a permanent "-> 7.x available" line here.
	"typescript":               {kind: kindNPM, repo: "typescript"},
	"semgrep":                  {kind: kindPyPI, repo: "semgrep"},
	"bandit":                   {kind: kindPyPI, repo: "bandit"},
	"pip-audit":                {kind: kindPyPI, repo: "pip-audit"},
	"detect-secrets":           {kind: kindPyPI, repo: "detect-secrets"},
	"checkov":                  {kind: kindPyPI, repo: "checkov"},
	"aider-chat":               {kind: kindPyPI, repo: "aider-chat"},
	"basedpyright":             {kind: kindPyPI, repo: "basedpyright"},
	"golang.org/x/tools/gopls": {kind: kindGoProxy, repo: "golang.org/x/tools/gopls"},
	"syft":                     {kind: kindGitHub, repo: "anchore/syft"},
	"grype":                    {kind: kindGitHub, repo: "anchore/grype"},
	"gitleaks":                 {kind: kindGitHub, repo: "gitleaks/gitleaks"},
	"osv-scanner":              {kind: kindGitHub, repo: "google/osv-scanner"},
	"trufflehog":               {kind: kindGitHub, repo: "trufflesecurity/trufflehog"},
	"trivy":                    {kind: kindGitHub, repo: "aquasecurity/trivy"},
	"ralphex":                  {kind: kindGitHub, repo: "umputun/ralphex"},
	"opencode":                 {kind: kindGitHub, repo: "anomalyco/opencode"},
	"yq":                       {kind: kindGitHub, repo: "mikefarah/yq"},
	"lazygit":                  {kind: kindGitHub, repo: "jesseduffield/lazygit"},
	"watchexec":                {kind: kindGitHub, repo: "watchexec/watchexec"},
	"kubectl":                  {kind: kindK8s},
	"helm":                     {kind: kindGitHub, repo: "helm/helm"},
	"k9s":                      {kind: kindGitHub, repo: "derailed/k9s"},
	"stern":                    {kind: kindGitHub, repo: "stern/stern"},
	// The kustomize repo also releases kyaml/cmd-config, so releases/latest
	// can point at a sibling product. tagPrefix keeps the comparison honest
	// when it does land on a kustomize tag.
	"kustomize": {kind: kindGitHub, repo: "kubernetes-sigs/kustomize", tagPrefix: "kustomize/"},
}

// Base URLs as package vars (not consts) so tests can redirect them at an
// httptest.Server instead of the real network — see main_test.go.
var (
	githubAPIBase   = "https://api.github.com"
	npmRegistryBase = "https://registry.npmjs.org"
	pypiBase        = "https://pypi.org/pypi"
	claudeStableURL = "https://downloads.claude.ai/claude-code-releases/stable"
	k8sStableURL    = "https://dl.k8s.io/release/stable.txt"
	goProxyBase     = "https://proxy.golang.org"
)

var httpClient = &http.Client{Timeout: 10 * time.Second}

func main() {
	os.Exit(run(os.Stdout, os.Stderr, pinned.All(), source.latest))
}

// run does the actual work and returns a process exit code, so main stays
// a one-line os.Exit wrapper. deps and fetch are parameters (rather than
// reading pinned.All() and calling source.latest directly) so tests can
// substitute a canned dependency list and a stub fetch function — no
// network access needed to exercise the reporting/comparison logic.
func run(stdout, stderr io.Writer, deps []pinned.Dep, fetch func(source) (string, error)) int {
	exitCode := 0
	var stale, unknown []string

	for _, d := range deps {
		src, ok := sources[d.Name]
		if !ok {
			unknown = append(unknown, d.Name)
			continue
		}

		latest, err := fetch(src)
		if err != nil {
			fmt.Fprintf(stderr, "%-20s error: %v\n", d.Name, err)
			exitCode = 1
			continue
		}

		pinnedVersion := strings.TrimPrefix(d.Version, "v")
		latestVersion := strings.TrimPrefix(latest, "v")
		if pinnedVersion == latestVersion {
			fmt.Fprintf(stdout, "%-20s %-12s up to date\n", d.Name, d.Version)
			continue
		}
		fmt.Fprintf(stdout, "%-20s %-12s -> %s available\n", d.Name, d.Version, latest)
		stale = append(stale, d.Name)
	}

	if len(unknown) > 0 {
		fmt.Fprintf(stderr, "no upstream source configured for: %s\n", strings.Join(unknown, ", "))
	}
	if len(stale) > 0 {
		fmt.Fprintf(stdout, "\n%d dependencies have a newer upstream release: %s\n", len(stale), strings.Join(stale, ", "))
		fmt.Fprintf(stdout, "Bump deliberately in internal/pinned/deps.go — re-derive the checksum from upstream in the same commit.\n")
	}
	return exitCode
}

// latest resolves s's upstream latest-version string (may carry a leading
// "v"; run() normalizes before comparing against pinned.Dep.Version). A
// method expression (source.latest) is passed to run() as the fetch
// callback, so production code and tests share this exact dispatch.
func (s source) latest() (string, error) {
	switch s.kind {
	case kindGitHub:
		v, err := latestGitHub(s.repo)
		return strings.TrimPrefix(v, s.tagPrefix), err
	case kindNPM:
		return latestNPM(s.repo)
	case kindPyPI:
		return latestPyPI(s.repo)
	case kindClaude:
		return latestClaudeCode()
	case kindGoProxy:
		return latestGoProxy(s.repo)
	case kindK8s:
		return latestK8s()
	default:
		return "", fmt.Errorf("unknown source kind %q", s.kind)
	}
}

// latestK8s reads the plain-text pointer kubernetes publishes for the
// current stable release (e.g. "v1.36.3"), the same file kubectl's own
// install instructions curl.
func latestK8s() (string, error) {
	body, err := getText(k8sStableURL)
	if err != nil {
		return "", err
	}
	v := strings.TrimSpace(body)
	if v == "" {
		return "", fmt.Errorf("kubectl: empty stable pointer")
	}
	return v, nil
}

// latestGitHub reads the tag_name of a repo's latest GitHub Release.
func latestGitHub(repo string) (string, error) {
	var body struct {
		TagName string `json:"tag_name"`
	}
	url := fmt.Sprintf("%s/repos/%s/releases/latest", githubAPIBase, repo)
	if err := getJSON(url, &body); err != nil {
		return "", err
	}
	if body.TagName == "" {
		return "", fmt.Errorf("github: %s: empty tag_name in response", repo)
	}
	return body.TagName, nil
}

// latestNPM reads the "version" field of the registry's dist-tag/latest
// document. Scoped package names (containing "/") are escaped as %2f per
// npm registry convention.
func latestNPM(pkg string) (string, error) {
	var body struct {
		Version string `json:"version"`
	}
	escaped := strings.ReplaceAll(pkg, "/", "%2f")
	url := fmt.Sprintf("%s/%s/latest", npmRegistryBase, escaped)
	if err := getJSON(url, &body); err != nil {
		return "", err
	}
	if body.Version == "" {
		return "", fmt.Errorf("npm: %s: empty version in response", pkg)
	}
	return body.Version, nil
}

// latestPyPI reads info.version from PyPI's JSON API.
func latestPyPI(pkg string) (string, error) {
	var body struct {
		Info struct {
			Version string `json:"version"`
		} `json:"info"`
	}
	url := fmt.Sprintf("%s/%s/json", pypiBase, pkg)
	if err := getJSON(url, &body); err != nil {
		return "", err
	}
	if body.Info.Version == "" {
		return "", fmt.Errorf("pypi: %s: empty version in response", pkg)
	}
	return body.Info.Version, nil
}

// latestGoProxy reads the Version field of the Go module proxy's @latest
// endpoint. The module path is lowercased-escaped per the proxy protocol:
// each uppercase letter becomes "!" + its lowercase form. gopls' path has
// no uppercase today, but honoring the encoding keeps the helper correct
// for any module added later.
func latestGoProxy(module string) (string, error) {
	var body struct {
		Version string `json:"Version"`
	}
	url := fmt.Sprintf("%s/%s/@latest", goProxyBase, goProxyEscape(module))
	if err := getJSON(url, &body); err != nil {
		return "", err
	}
	if body.Version == "" {
		return "", fmt.Errorf("goproxy: %s: empty Version in response", module)
	}
	return body.Version, nil
}

// goProxyEscape applies the module-proxy case encoding: an uppercase
// letter is replaced by "!" followed by its lowercase form, so that module
// paths differing only in case can't collide on case-insensitive
// filesystems.
func goProxyEscape(module string) string {
	var b strings.Builder
	for _, r := range module {
		if r >= 'A' && r <= 'Z' {
			b.WriteByte('!')
			b.WriteRune(r + ('a' - 'A'))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// latestClaudeCode reads the plain-text version pointer that
// claude.ai/install.sh itself consults to resolve "the current stable
// release" — a bare version string, not JSON.
func latestClaudeCode() (string, error) {
	body, err := getText(claudeStableURL)
	if err != nil {
		return "", err
	}
	version := strings.TrimSpace(body)
	if version == "" {
		return "", fmt.Errorf("claude-code: empty stable pointer")
	}
	return version, nil
}

// getJSON fetches url and decodes the JSON body into out.
func getJSON(url string, out any) error {
	body, err := doGet(url)
	if err != nil {
		return err
	}
	defer body.Close()
	if err := json.NewDecoder(body).Decode(out); err != nil {
		return fmt.Errorf("%s: decode response: %w", url, err)
	}
	return nil
}

// getText fetches url and returns the raw response body as a string.
func getText(url string) (string, error) {
	body, err := doGet(url)
	if err != nil {
		return "", err
	}
	defer body.Close()
	raw, err := io.ReadAll(body)
	if err != nil {
		return "", fmt.Errorf("%s: read response: %w", url, err)
	}
	return string(raw), nil
}

// doGet issues a GET with a descriptive User-Agent (GitHub's API 403s
// without one) and returns the response body on a 2xx status. Callers
// must close the returned ReadCloser.
func doGet(url string) (io.ReadCloser, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("%s: build request: %w", url, err)
	}
	req.Header.Set("User-Agent", "vibrator-pinned-check")

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", url, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		resp.Body.Close()
		return nil, fmt.Errorf("%s: unexpected status %s", url, resp.Status)
	}
	return resp.Body, nil
}
