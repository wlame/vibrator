package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wlame/vibrator/internal/pinned"
)

// Every dependency pinned.All() returns must have a row in sources, or
// pinned-check silently skips it — the exact "unpinned and unmonitored"
// failure mode this tool exists to prevent. Catches a table drift the
// moment a new dependency lands in internal/pinned without an upstream
// lookup wired here.
func TestSourcesCoverAllPinnedDeps(t *testing.T) {
	for _, d := range pinned.All() {
		if _, ok := sources[d.Name]; !ok {
			t.Errorf("pinned dependency %q has no entry in the pinned-check sources table", d.Name)
		}
	}
}

// run() must never be a no-op: if a version bump ever removes it, the
// dependency's Name would stop resolving in the sources map too, and
// TestSourcesCoverAllPinnedDeps above only checks pinned.All() knows
// about it — this test asserts the comparison and reporting logic
// itself behaves correctly given a canned fetch function, with no
// network access.
func TestRun_ReportsUpToDateAndStale(t *testing.T) {
	deps := []pinned.Dep{
		{Name: "ripgrep", Version: "15.1.0"},
		{Name: "just", Version: "1.56.0"},
	}
	fetch := func(s source) (string, error) {
		switch s.repo {
		case "BurntSushi/ripgrep":
			return "15.1.0", nil // matches pinned — up to date
		case "casey/just":
			return "1.57.0", nil // ahead of pinned — stale
		default:
			return "", fmt.Errorf("unexpected source %+v", s)
		}
	}
	// Temporarily narrow `sources` to just the two deps under test so this
	// test doesn't depend on the full production table.
	restore := swapSources(map[string]source{
		"ripgrep": {kind: kindGitHub, repo: "BurntSushi/ripgrep"},
		"just":    {kind: kindGitHub, repo: "casey/just"},
	})
	defer restore()

	var stdout, stderr bytes.Buffer
	code := run(&stdout, &stderr, deps, fetch)

	if code != 0 {
		t.Errorf("exit code = %d, want 0 (no fetch errors)", code)
	}
	if !strings.Contains(stdout.String(), "ripgrep") || !strings.Contains(stdout.String(), "up to date") {
		t.Errorf("stdout missing up-to-date report for ripgrep:\n%s", stdout.String())
	}
	if !strings.Contains(stdout.String(), "just") || !strings.Contains(stdout.String(), "1.57.0 available") {
		t.Errorf("stdout missing stale report for just:\n%s", stdout.String())
	}
	if !strings.Contains(stdout.String(), "1 dependencies have a newer upstream release: just") {
		t.Errorf("stdout missing stale summary line:\n%s", stdout.String())
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr should be empty on a clean run, got:\n%s", stderr.String())
	}
}

// A "v"-prefixed upstream tag (common for GitHub releases, e.g. "v1.57.0")
// must compare equal to an unprefixed pinned version — otherwise every
// GitHub-hosted dependency permanently misreports as stale.
func TestRun_NormalizesLeadingV(t *testing.T) {
	deps := []pinned.Dep{{Name: "just", Version: "1.56.0"}}
	fetch := func(source) (string, error) { return "v1.56.0", nil }
	restore := swapSources(map[string]source{"just": {kind: kindGitHub, repo: "casey/just"}})
	defer restore()

	var stdout, stderr bytes.Buffer
	run(&stdout, &stderr, deps, fetch)

	if !strings.Contains(stdout.String(), "up to date") {
		t.Errorf("v-prefixed tag matching the pinned version should report up to date, got:\n%s", stdout.String())
	}
}

// A fetch error must be surfaced on stderr per-dependency and flip the
// exit code, but must not abort the scan of remaining dependencies — a
// single flaky upstream API (e.g. PyPI rate-limiting) shouldn't hide
// drift on every other dependency.
func TestRun_FetchErrorSetsExitCodeButContinuesScanning(t *testing.T) {
	deps := []pinned.Dep{
		{Name: "ripgrep", Version: "15.1.0"},
		{Name: "just", Version: "1.56.0"},
	}
	fetch := func(s source) (string, error) {
		if s.repo == "BurntSushi/ripgrep" {
			return "", fmt.Errorf("network unreachable")
		}
		return "1.56.0", nil
	}
	restore := swapSources(map[string]source{
		"ripgrep": {kind: kindGitHub, repo: "BurntSushi/ripgrep"},
		"just":    {kind: kindGitHub, repo: "casey/just"},
	})
	defer restore()

	var stdout, stderr bytes.Buffer
	code := run(&stdout, &stderr, deps, fetch)

	if code != 1 {
		t.Errorf("exit code = %d, want 1 (a dependency failed to resolve)", code)
	}
	if !strings.Contains(stderr.String(), "ripgrep") || !strings.Contains(stderr.String(), "network unreachable") {
		t.Errorf("stderr missing the ripgrep fetch error:\n%s", stderr.String())
	}
	if !strings.Contains(stdout.String(), "just") || !strings.Contains(stdout.String(), "up to date") {
		t.Errorf("just should still be reported despite ripgrep's fetch error:\n%s", stdout.String())
	}
}

// A dependency with no row in `sources` is reported on stderr by name
// rather than silently skipped — the exact drift TestSourcesCoverAllPinnedDeps
// guards against in the real table, exercised here against a stub table.
func TestRun_UnknownSourceIsReported(t *testing.T) {
	deps := []pinned.Dep{{Name: "mystery-tool", Version: "1.0.0"}}
	restore := swapSources(map[string]source{})
	defer restore()

	var stdout, stderr bytes.Buffer
	run(&stdout, &stderr, deps, func(source) (string, error) { return "", nil })

	if !strings.Contains(stderr.String(), "mystery-tool") {
		t.Errorf("stderr should name the dependency with no configured source:\n%s", stderr.String())
	}
}

// latestNPM must percent-escape the "/" in a scoped package name
// (@openai/codex) as %2f — an unescaped slash would 404 against the
// registry, which addresses scoped packages as a single path segment.
func TestLatestNPM_EscapesScopedPackageName(t *testing.T) {
	var gotRawPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// r.URL.Path is always the DECODED path on the server side (Go's
		// http server unescapes it for handler convenience) — it would
		// show "/@openai/codex/latest" regardless of whether the client
		// escaped the slash. EscapedPath() reports what was actually on
		// the wire, which is what this test needs to verify.
		gotRawPath = r.URL.EscapedPath()
		_ = json.NewEncoder(w).Encode(map[string]string{"version": "0.145.0"})
	}))
	defer srv.Close()
	restoreBase := swapNPMBase(srv.URL)
	defer restoreBase()

	got, err := latestNPM("@openai/codex")
	if err != nil {
		t.Fatalf("latestNPM: %v", err)
	}
	if got != "0.145.0" {
		t.Errorf("latestNPM() = %q, want %q", got, "0.145.0")
	}
	if want := "/@openai%2fcodex/latest"; gotRawPath != want {
		t.Errorf("raw request path = %q, want %q (scoped package slash must stay escaped)", gotRawPath, want)
	}
}

// A missing/empty "version" field (a malformed or unexpected registry
// response) must be a reported error, never a silent "" that would
// compare unequal to every pinned version and misreport as stale.
func TestLatestNPM_EmptyVersionIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{})
	}))
	defer srv.Close()
	restoreBase := swapNPMBase(srv.URL)
	defer restoreBase()

	if _, err := latestNPM("@openai/codex"); err == nil {
		t.Error("latestNPM should error on an empty version field, got nil")
	}
}

// latestGitHub reads tag_name from the GitHub Releases "latest" endpoint
// and requests the exact "owner/repo" path GitHub's API expects.
func TestLatestGitHub_ParsesTagName(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_ = json.NewEncoder(w).Encode(map[string]string{"tag_name": "15.2.0"})
	}))
	defer srv.Close()
	restore := swapGitHubBase(srv.URL)
	defer restore()

	got, err := latestGitHub("BurntSushi/ripgrep")
	if err != nil {
		t.Fatalf("latestGitHub: %v", err)
	}
	if got != "15.2.0" {
		t.Errorf("latestGitHub() = %q, want %q", got, "15.2.0")
	}
	if want := "/repos/BurntSushi/ripgrep/releases/latest"; gotPath != want {
		t.Errorf("request path = %q, want %q", gotPath, want)
	}
}

// An empty tag_name (e.g. a repo with releases disabled, or an API shape
// change) must be a reported error, not a silently-empty "latest version".
func TestLatestGitHub_EmptyTagNameIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{})
	}))
	defer srv.Close()
	restore := swapGitHubBase(srv.URL)
	defer restore()

	if _, err := latestGitHub("BurntSushi/ripgrep"); err == nil {
		t.Error("latestGitHub should error on an empty tag_name field, got nil")
	}
}

// latestPyPI reads info.version — a nested field, unlike npm/GitHub's
// top-level "version"/"tag_name" — from PyPI's JSON API.
func TestLatestPyPI_ParsesNestedVersion(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_ = json.NewEncoder(w).Encode(map[string]any{
			"info": map[string]string{"version": "1.171.0"},
		})
	}))
	defer srv.Close()
	restore := swapPyPIBase(srv.URL)
	defer restore()

	got, err := latestPyPI("semgrep")
	if err != nil {
		t.Fatalf("latestPyPI: %v", err)
	}
	if got != "1.171.0" {
		t.Errorf("latestPyPI() = %q, want %q", got, "1.171.0")
	}
	if want := "/semgrep/json"; gotPath != want {
		t.Errorf("request path = %q, want %q", gotPath, want)
	}
}

// An empty info.version must be a reported error, same reasoning as the
// npm and GitHub empty-field cases above.
func TestLatestPyPI_EmptyVersionIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"info": map[string]string{}})
	}))
	defer srv.Close()
	restore := swapPyPIBase(srv.URL)
	defer restore()

	if _, err := latestPyPI("semgrep"); err == nil {
		t.Error("latestPyPI should error on an empty version field, got nil")
	}
}

// (source).latest dispatches on kind — this is the method expression
// passed to run() as its fetch callback in main(), so every kind must
// route to its matching fetch function (and an unrecognized kind must
// error rather than silently returning "").
func TestSourceLatest_DispatchesOnKind(t *testing.T) {
	npmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"version": "0.0.78"})
	}))
	defer npmSrv.Close()
	restore := swapNPMBase(npmSrv.URL)
	defer restore()

	got, err := source{kind: kindNPM, repo: "@playwright/mcp"}.latest()
	if err != nil {
		t.Fatalf("latest: %v", err)
	}
	if got != "0.0.78" {
		t.Errorf("latest() = %q, want %q", got, "0.0.78")
	}

	if _, err := (source{kind: "bogus"}).latest(); err == nil {
		t.Error("latest() should error on an unrecognized source kind, got nil")
	}
}

// getJSON must error on a non-JSON or truncated body rather than return
// a zero-value struct that looks like a legitimate (if empty) response.
func TestGetJSON_MalformedBodyIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "not json")
	}))
	defer srv.Close()

	var out struct {
		Version string `json:"version"`
	}
	if err := getJSON(srv.URL, &out); err == nil {
		t.Error("getJSON should error on a malformed body, got nil")
	}
}

// doGet must surface a transport-level failure (unreachable host) as an
// error rather than panic or return a nil body with a nil error.
func TestDoGet_UnreachableHostIsAnError(t *testing.T) {
	// Port 0 with no listener resolves but nothing accepts the connection.
	if _, err := doGet("http://127.0.0.1:0/unreachable"); err == nil {
		t.Error("doGet should error against an unreachable host, got nil")
	}
}

// doGet must fail on a non-2xx status (e.g. GitHub's 403 for requests
// without a User-Agent, or a 404 for a deleted release) rather than
// decode an error page as if it were the expected JSON body.
func TestDoGet_NonOKStatusIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()

	body, err := doGet(srv.URL)
	if err == nil {
		body.Close()
		t.Fatal("doGet should error on a 403 response, got nil")
	}
	if !strings.Contains(err.Error(), "403") {
		t.Errorf("error should mention the status code, got: %v", err)
	}
}

// doGet must set a User-Agent header — GitHub's API returns 403 for
// requests with none, which is exactly the failure this test would have
// caught if the header were dropped.
func TestDoGet_SetsUserAgent(t *testing.T) {
	var gotUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	body, err := doGet(srv.URL)
	if err != nil {
		t.Fatalf("doGet: %v", err)
	}
	body.Close()
	if gotUA == "" {
		t.Error("doGet sent no User-Agent header")
	}
}

// latestClaudeCode parses a plain-text response (not JSON) — the
// downloads.claude.ai "stable" pointer is a bare version string.
func TestLatestClaudeCode_ParsesPlainTextVersion(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "2.1.212\n")
	}))
	defer srv.Close()
	restore := swapClaudeStableURL(srv.URL)
	defer restore()

	got, err := latestClaudeCode()
	if err != nil {
		t.Fatalf("latestClaudeCode: %v", err)
	}
	if got != "2.1.212" {
		t.Errorf("latestClaudeCode() = %q, want %q (trailing newline must be trimmed)", got, "2.1.212")
	}
}

// swapSources temporarily replaces the package-level sources table and
// returns a func to restore it — tests must not leak state into each
// other via shared package vars.
func swapSources(stub map[string]source) (restore func()) {
	orig := sources
	sources = stub
	return func() { sources = orig }
}

func swapNPMBase(base string) (restore func()) {
	orig := npmRegistryBase
	npmRegistryBase = base
	return func() { npmRegistryBase = orig }
}

func swapGitHubBase(base string) (restore func()) {
	orig := githubAPIBase
	githubAPIBase = base
	return func() { githubAPIBase = orig }
}

func swapPyPIBase(base string) (restore func()) {
	orig := pypiBase
	pypiBase = base
	return func() { pypiBase = orig }
}

func swapClaudeStableURL(url string) (restore func()) {
	orig := claudeStableURL
	claudeStableURL = url
	return func() { claudeStableURL = orig }
}
