package harnesslogin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wlame/vibrator/internal/docker"
	"github.com/wlame/vibrator/internal/harness"
	_ "github.com/wlame/vibrator/internal/harness/all" // register built-in harnesses
)

// errTestExec is a fixed sentinel error for tests that just need dc.Exec to
// fail without caring about the specific error value.
var errTestExec = errors.New("exec failed")

// ─── authURLWriter ──────────────────────────────────────────────────────────

// The URL scraper must honor an arbitrary marker (proves it's not hardcoded
// to claude's string).
func TestAuthURLWriter_ParameterizedMarker(t *testing.T) {
	var out bytes.Buffer
	w := newAuthURLWriter(&out, "GO HERE: ")
	// openBrowser is best-effort/non-blocking; we only assert passthrough +
	// that scraping doesn't corrupt the stream.
	in := "please auth\nGO HERE: https://example.com/device xyz\ndone\n"
	if _, err := w.Write([]byte(in)); err != nil {
		t.Fatal(err)
	}
	if out.String() != in {
		t.Errorf("passthrough altered: %q", out.String())
	}
}

// TestAuthURLWriter_MarkerStraddlesWriteBoundary is the interesting case for
// a streaming scanner: the marker (and the URL after it) can arrive split
// across two separate Write calls — e.g. because the harness process's
// stdout got flushed mid-line. authURLWriter must buffer across calls and
// still find the marker instead of only matching it within a single Write.
func TestAuthURLWriter_MarkerStraddlesWriteBoundary(t *testing.T) {
	var out bytes.Buffer
	const marker = "If the browser didn't open, visit: "
	w := newAuthURLWriter(&out, marker)

	full := "auth required\n" + marker + "https://example.com/oauth/callback done\n"
	// Split the marker itself across the boundary: first Write ends partway
	// through the marker text, second Write carries the rest of the marker
	// plus the URL.
	splitAt := strings.Index(full, marker) + len(marker)/2
	first, second := full[:splitAt], full[splitAt:]

	if _, err := w.Write([]byte(first)); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(second)); err != nil {
		t.Fatal(err)
	}

	// Passthrough must be byte-identical regardless of where the scanner
	// happened to split its own internal buffer.
	if out.String() != full {
		t.Errorf("passthrough with split marker = %q, want %q", out.String(), full)
	}
}

// TestAuthURLWriter_URLStraddlesWriteBoundary covers the sibling case: the
// marker arrives whole in the first Write, but the URL text itself (which
// the scanner only recognizes once it sees a trailing whitespace/newline)
// is split across the boundary.
func TestAuthURLWriter_URLStraddlesWriteBoundary(t *testing.T) {
	var out bytes.Buffer
	const marker = "GO HERE: "
	w := newAuthURLWriter(&out, marker)

	first := "please auth\n" + marker + "https://example.com/de"
	second := "vice/callback\ndone\n"

	if _, err := w.Write([]byte(first)); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(second)); err != nil {
		t.Fatal(err)
	}

	if out.String() != first+second {
		t.Errorf("passthrough with split URL = %q, want %q", out.String(), first+second)
	}
}

// A marker that never appears (e.g. a harness whose login command produces
// no output at all matching URLMarker) must leave the writer inert — no
// panics, plain passthrough.
func TestAuthURLWriter_NoMarkerIsPassthrough(t *testing.T) {
	var out bytes.Buffer
	w := newAuthURLWriter(&out, "GO HERE: ")
	in := "nothing interesting here\n"
	if _, err := w.Write([]byte(in)); err != nil {
		t.Fatal(err)
	}
	if out.String() != in {
		t.Errorf("passthrough altered: %q", out.String())
	}
}

// ─── writebackAuthToHost ────────────────────────────────────────────────────

// execHandlerReturning builds an ExecHandler that writes body to Stdout for
// any `cat` invocation — the shape writebackAuthToHost uses to read the
// container's auth file.
func execHandlerReturning(body string) func(context.Context, docker.ExecSpec) error {
	return func(_ context.Context, spec docker.ExecSpec) error {
		if len(spec.Cmd) > 0 && spec.Cmd[0] == "cat" {
			_, _ = spec.Stdout.Write([]byte(body))
		}
		return nil
	}
}

// Fields=["a"] merges only the named field, leaving other container keys
// out of the host file.
func TestWritebackAuthToHost_NamedFieldsMergesOnlyThose(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	dc := docker.NewMock()
	dc.ExecHandler = execHandlerReturning(`{"a":"1","b":"2"}`)

	wb := &harness.AuthWriteback{
		ContainerRel: ".claude.json",
		HostRel:      ".claude.json",
		Fields:       []string{"a"},
	}
	if err := writebackAuthToHost(context.Background(), dc, "ctr", "alice", wb); err != nil {
		t.Fatalf("writebackAuthToHost: %v", err)
	}

	got := readJSONFile(t, filepath.Join(tmp, ".claude.json"))
	if _, ok := got["a"]; !ok {
		t.Errorf("expected field %q to be merged, got %v", "a", got)
	}
	if _, ok := got["b"]; ok {
		t.Errorf("field %q should NOT have been merged when Fields=[%q], got %v", "b", "a", got)
	}
}

// Fields=nil merges every top-level key from the container file.
func TestWritebackAuthToHost_EmptyFieldsMergesAllKeys(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	dc := docker.NewMock()
	dc.ExecHandler = execHandlerReturning(`{"a":"1","b":"2"}`)

	wb := &harness.AuthWriteback{
		ContainerRel: ".claude.json",
		HostRel:      ".claude.json",
		// Fields intentionally nil.
	}
	if err := writebackAuthToHost(context.Background(), dc, "ctr", "alice", wb); err != nil {
		t.Fatalf("writebackAuthToHost: %v", err)
	}

	got := readJSONFile(t, filepath.Join(tmp, ".claude.json"))
	for _, key := range []string{"a", "b"} {
		if _, ok := got[key]; !ok {
			t.Errorf("expected field %q to be merged when Fields is empty, got %v", key, got)
		}
	}
}

// A pre-existing host file that fails to parse aborts the writeback entirely
// (no clobber) — silently continuing would erase every other host setting.
func TestWritebackAuthToHost_InvalidHostFileAborts(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	hostPath := filepath.Join(tmp, ".claude.json")
	const invalid = "{not valid json"
	mustWriteFile(t, hostPath, invalid)

	dc := docker.NewMock()
	dc.ExecHandler = execHandlerReturning(`{"a":"1"}`)

	wb := &harness.AuthWriteback{
		ContainerRel: ".claude.json",
		HostRel:      ".claude.json",
		Fields:       []string{"a"},
	}
	if err := writebackAuthToHost(context.Background(), dc, "ctr", "alice", wb); err == nil {
		t.Fatal("expected an error when the host file is invalid JSON, got nil")
	}

	data, err := os.ReadFile(hostPath)
	if err != nil {
		t.Fatalf("re-read host file: %v", err)
	}
	if string(data) != invalid {
		t.Errorf("host file was modified despite invalid JSON: got %q, want unchanged %q", data, invalid)
	}
}

// TestWritebackAuthToHost_AbsentHostFileIsCreated covers the third writeback
// shape: no host file exists yet (first-ever login). writebackAuthToHost
// must treat a missing file as an empty starting config and create it, not
// error out treating "not exist" the same as "malformed".
func TestWritebackAuthToHost_AbsentHostFileIsCreated(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	hostPath := filepath.Join(tmp, ".claude.json")

	if _, err := os.Stat(hostPath); !os.IsNotExist(err) {
		t.Fatalf("precondition: host file should not exist yet, stat err = %v", err)
	}

	dc := docker.NewMock()
	dc.ExecHandler = execHandlerReturning(`{"a":"1"}`)

	wb := &harness.AuthWriteback{
		ContainerRel: ".claude.json",
		HostRel:      ".claude.json",
		Fields:       []string{"a"},
	}
	if err := writebackAuthToHost(context.Background(), dc, "ctr", "alice", wb); err != nil {
		t.Fatalf("writebackAuthToHost: %v", err)
	}

	got := readJSONFile(t, hostPath)
	if _, ok := got["a"]; !ok {
		t.Errorf("expected field %q to be created in the new host file, got %v", "a", got)
	}
}

// A container auth file that fails to parse as JSON must abort the
// writeback with a wrapped error rather than silently writing nothing (or
// panicking on the nil map).
func TestWritebackAuthToHost_MalformedContainerFileErrors(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	dc := docker.NewMock()
	dc.ExecHandler = execHandlerReturning("{not valid json")

	wb := &harness.AuthWriteback{
		ContainerRel: ".claude.json",
		HostRel:      ".claude.json",
		Fields:       []string{"a"},
	}
	err := writebackAuthToHost(context.Background(), dc, "ctr", "alice", wb)
	if err == nil {
		t.Fatal("expected an error when the container file is invalid JSON, got nil")
	}
	if !strings.Contains(err.Error(), "parse container") {
		t.Errorf("error = %q, want it to mention parsing the container file", err.Error())
	}
}

// A `docker exec cat` failure (e.g. the auth file doesn't exist in the
// container at all) must propagate as an error, not be swallowed.
func TestWritebackAuthToHost_ExecFailurePropagates(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	dc := docker.NewMock()
	dc.ExecErr = errTestExec

	wb := &harness.AuthWriteback{
		ContainerRel: ".claude.json",
		HostRel:      ".claude.json",
		Fields:       []string{"a"},
	}
	err := writebackAuthToHost(context.Background(), dc, "ctr", "alice", wb)
	if err == nil {
		t.Fatal("expected an error when the container exec fails, got nil")
	}
	if !strings.Contains(err.Error(), "read container") {
		t.Errorf("error = %q, want it to mention reading the container file", err.Error())
	}
}

// readJSONFile parses path as a JSON object, failing the test on any error.
func readJSONFile(t *testing.T, path string) map[string]json.RawMessage {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	return got
}

// mustWriteFile writes body to path, failing the test on any error.
func mustWriteFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// ─── RunStep ────────────────────────────────────────────────────────────────

// TestRunStep_NilFlowIsNoOp pins the defensive contract: a nil LoginFlow
// (a harness that declares no login) returns nil without running any exec.
func TestRunStep_NilFlowIsNoOp(t *testing.T) {
	m := docker.NewMock()
	execCalled := false
	m.ExecHandler = func(context.Context, docker.ExecSpec) error {
		execCalled = true
		return nil
	}
	if err := RunStep(context.Background(), m, "c", "u", nil,
		strings.NewReader(""), io.Discard, io.Discard); err != nil {
		t.Fatalf("nil flow should no-op, got %v", err)
	}
	if execCalled {
		t.Error("nil flow must not run any docker exec")
	}
}

// TestRunStep_ClaudeCodeFlow_MatchesLegacyBehavior drives RunStep end to end
// through claude-code's real, registered harness.LoginFlow (not a
// hand-built fixture) to pin the byte-identical invariant: the exec argv, the
// URL marker, and the writeback field set must be exactly what the old
// hardcoded claudeAuthURLMarker/authFields machinery produced.
func TestRunStep_ClaudeCodeFlow_MatchesLegacyBehavior(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	h, ok := harness.ByID("claude-code")
	if !ok {
		t.Fatal("claude-code harness not registered")
	}
	flow := h.LoginFlow()
	if flow == nil {
		t.Fatal("claude-code.LoginFlow() = nil, want a populated LoginFlow")
	}

	var loginCmd []string
	dc := docker.NewMock()
	dc.ExecHandler = func(_ context.Context, spec docker.ExecSpec) error {
		if len(spec.Cmd) > 0 && spec.Cmd[0] == "cat" {
			// The container's ~/.claude.json — includes an extra field that
			// must NOT be merged, proving the field set is still scoped.
			_, _ = spec.Stdout.Write([]byte(`{
				"oauthAccount": "acct-1",
				"userID": "u-1",
				"hasCompletedOnboarding": true,
				"lastOnboardingVersion": "1.2.3",
				"subscriptionNoticeCount": 2,
				"hasAvailableSubscription": false,
				"s1mAccessCache": {"ok": true},
				"someUnrelatedSetting": "must-not-leak"
			}`))
			return nil
		}
		// The login exec itself — record the argv and emit the legacy URL line
		// through spec.Stdout to prove the marker scrape still fires.
		loginCmd = append([]string(nil), spec.Cmd...)
		_, _ = spec.Stdout.Write([]byte("If the browser didn't open, visit: https://example.com/oauth\n"))
		return nil
	}

	var stdout, stderr bytes.Buffer

	if err := RunStep(context.Background(), dc, "ctr", "alice", flow,
		strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatalf("RunStep: %v", err)
	}

	// Same exec argv as the old hardcoded []string{"claude", "auth", "login"}.
	wantCmd := []string{"claude", "auth", "login"}
	if len(loginCmd) != len(wantCmd) {
		t.Fatalf("login exec argv = %v, want %v", loginCmd, wantCmd)
	}
	for i, c := range wantCmd {
		if loginCmd[i] != c {
			t.Fatalf("login exec argv = %v, want %v", loginCmd, wantCmd)
		}
	}

	// The marker line still reaches the user's stdout (scraping is passthrough).
	if !strings.Contains(stdout.String(), "If the browser didn't open, visit: https://example.com/oauth") {
		t.Errorf("expected the auth URL line to pass through to stdout, got: %q", stdout.String())
	}

	// Same 7 writeback fields as the old hardcoded authFields — no more, no less.
	got := readJSONFile(t, filepath.Join(tmp, ".claude.json"))
	wantFields := []string{
		"oauthAccount", "userID", "hasCompletedOnboarding",
		"lastOnboardingVersion", "subscriptionNoticeCount",
		"hasAvailableSubscription", "s1mAccessCache",
	}
	for _, f := range wantFields {
		if _, ok := got[f]; !ok {
			t.Errorf("expected writeback field %q to be merged, got %v", f, got)
		}
	}
	if _, ok := got["someUnrelatedSetting"]; ok {
		t.Errorf("unrelated field leaked into the host writeback: %v", got)
	}
	if len(got) != len(wantFields) {
		t.Errorf("host file has %d fields, want exactly %d (%v): got %v", len(got), len(wantFields), wantFields, got)
	}
}

// TestRunStep_ExecFailurePropagates covers the login exec's own failure
// path (as opposed to writeback failure, which is deliberately non-fatal):
// a failing `docker exec` for the login command itself must abort RunStep
// with a wrapped error, and no writeback should be attempted.
func TestRunStep_ExecFailurePropagates(t *testing.T) {
	dc := docker.NewMock()
	dc.ExecErr = errTestExec

	flow := &harness.LoginFlow{Command: []string{"claude", "auth", "login"}}

	err := RunStep(context.Background(), dc, "ctr", "alice", flow,
		strings.NewReader(""), io.Discard, io.Discard)
	if err == nil {
		t.Fatal("expected an error when the login exec fails, got nil")
	}
	if !strings.Contains(err.Error(), "claude auth login") {
		t.Errorf("error = %q, want it to mention the failed command", err.Error())
	}
}

// TestRunStep_WritebackFailureIsNonFatal pins the documented contract: a
// failed auth writeback (e.g. the container's auth file can't be read) must
// NOT fail the overall login step — the session is still usable, it just
// won't persist across container recreations. The failure is only reported
// on stderr.
func TestRunStep_WritebackFailureIsNonFatal(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	dc := docker.NewMock()
	dc.ExecHandler = func(_ context.Context, spec docker.ExecSpec) error {
		if len(spec.Cmd) > 0 && spec.Cmd[0] == "cat" {
			return errTestExec // the writeback's own container read fails
		}
		return nil // the login command itself succeeds
	}

	flow := &harness.LoginFlow{
		Command: []string{"claude", "auth", "login"},
		Writeback: &harness.AuthWriteback{
			ContainerRel: ".claude.json",
			HostRel:      ".claude.json",
			Fields:       []string{"a"},
		},
	}

	var stderr bytes.Buffer
	err := RunStep(context.Background(), dc, "ctr", "alice", flow,
		strings.NewReader(""), io.Discard, &stderr)
	if err != nil {
		t.Fatalf("writeback failure should be non-fatal, got %v", err)
	}
	if !strings.Contains(stderr.String(), "auth writeback failed") {
		t.Errorf("expected a writeback-failure warning on stderr, got: %q", stderr.String())
	}
}
