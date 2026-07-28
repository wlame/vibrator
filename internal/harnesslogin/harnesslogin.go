// Package harnesslogin implements the mechanics of a harness's --login
// flow: running the harness's declared login command inside the container,
// scraping an OAuth URL out of its output to open the host browser, and
// writing the resulting auth state back to the host so future launches are
// pre-authenticated. internal/app decides WHEN this runs (loginFlowFor,
// loginLaunch, validateLoginTarget stay there — they gate and sequence
// login against container startup); this package is WHAT the login step
// does.
package harnesslogin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	gort "runtime"
	"sort"
	"strings"

	"github.com/wlame/vibrator/internal/docker"
	"github.com/wlame/vibrator/internal/harness"
)

// authURLWriter wraps an io.Writer and scans for a harness-declared auth URL
// marker (harness.LoginFlow.URLMarker). When found, it opens the URL in the
// host browser (best-effort, non-blocking). All bytes pass through unchanged
// so the user still sees the full output.
type authURLWriter struct {
	w      io.Writer
	marker string
	buf    []byte
	done   bool
}

// newAuthURLWriter constructs an authURLWriter that scrapes for marker
// (e.g. "If the browser didn't open, visit: ") in whatever passes through w.
func newAuthURLWriter(w io.Writer, marker string) *authURLWriter {
	return &authURLWriter{w: w, marker: marker}
}

func (a *authURLWriter) Write(p []byte) (int, error) {
	n, err := a.w.Write(p)
	if a.done {
		return n, err
	}
	a.buf = append(a.buf, p...)
	if idx := bytes.Index(a.buf, []byte(a.marker)); idx >= 0 {
		rest := a.buf[idx+len(a.marker):]
		if end := bytes.IndexAny(rest, " \r\n\t"); end >= 0 {
			url := strings.TrimSpace(string(rest[:end]))
			if strings.HasPrefix(url, "https://") {
				a.done = true
				go openBrowser(url)
				a.buf = nil
			}
		}
	}
	// Prevent unbounded buffer growth while scanning.
	if len(a.buf) > 8192 {
		a.buf = a.buf[len(a.buf)-4096:]
	}
	return n, err
}

// openBrowser opens url in the host's default browser. Non-blocking and
// best-effort — a failure (no browser, wrong platform) is silently ignored
// because the URL is already visible in the terminal.
func openBrowser(url string) {
	var cmd string
	var args []string
	switch gort.GOOS {
	case "darwin":
		cmd, args = "open", []string{url}
	case "linux":
		cmd, args = "xdg-open", []string{url}
	case "windows":
		cmd, args = "cmd", []string{"/c", "start", url}
	default:
		return
	}
	_ = exec.Command(cmd, args...).Start()
}

// RunStep runs a harness's declared login flow (harness.LoginFlow)
// interactively (stdin connected, no TTY so stdout stays a pipe Go can scan).
// When the flow declares a URLMarker, it intercepts the OAuth URL and opens
// the host browser; when it declares a Writeback, it copies the resulting
// auth state back to the host so future launches are pre-authenticated
// without --login.
//
// flow == nil means the harness has no login flow wired — a defensive
// no-op, since validateLoginTarget's gate is expected to keep --login from
// reaching a harness without one.
//
// --login always runs the auth flow. We deliberately do NOT short-circuit when
// the host is already authenticated: passing --login is an explicit request to
// (re)authenticate — e.g. to switch accounts — so we honour it every time.
// Subsequent launches without --login still pick up the saved auth via the
// entrypoint's host→container config merge.
func RunStep(ctx context.Context, dc docker.Client, containerName, containerUser string,
	flow *harness.LoginFlow, stdin io.Reader, stdout, stderr io.Writer,
) error {
	if flow == nil {
		return nil // gate guarantees non-nil before login; defensive no-op
	}

	fmt.Fprintf(stderr, "→ Running %s (browser will open automatically)…\n", strings.Join(flow.Command, " "))

	loginStdout := stdout
	if flow.URLMarker != "" {
		loginStdout = newAuthURLWriter(stdout, flow.URLMarker)
	}
	if err := dc.Exec(ctx, docker.ExecSpec{
		Container:   containerName,
		Interactive: true,
		NoTTY:       true, // -i only; stdout is a pipe we can scan for the URL
		Cmd:         flow.Command,
		Stdin:       stdin,
		Stdout:      loginStdout,
		Stderr:      stderr,
	}); err != nil {
		return fmt.Errorf("%s: %w", strings.Join(flow.Command, " "), err)
	}

	if flow.Writeback != nil {
		fmt.Fprintln(stderr, "→ Login complete — saving auth state to host…")
		if wbErr := writebackAuthToHost(ctx, dc, containerName, containerUser, flow.Writeback); wbErr != nil {
			// Non-fatal: auth still works for this session; it just won't persist.
			fmt.Fprintf(stderr, "⚠  auth writeback failed (auth works this session only): %v\n", wbErr)
		}
	}
	return nil
}

// writebackAuthToHost reads the container's auth file (wb.ContainerRel, under
// /home/<containerUser>) and merges the fields it declares back into the
// host's copy (wb.HostRel, under the host's home dir). This makes the login
// state persist across container recreations: on the next launch the
// entrypoint merges the host config into the container config (D1 mount), so
// no re-authentication is needed.
func writebackAuthToHost(ctx context.Context, dc docker.Client, containerName, containerUser string,
	wb *harness.AuthWriteback,
) error {
	hostHome, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolve home: %w", err)
	}
	hostConfigPath := filepath.Join(hostHome, wb.HostRel)

	// Read the container's auth file.
	var containerBuf bytes.Buffer
	if err := dc.Exec(ctx, docker.ExecSpec{
		Container: containerName,
		Cmd:       []string{"cat", "/home/" + containerUser + "/" + wb.ContainerRel},
		Stdout:    &containerBuf,
		Stderr:    io.Discard,
	}); err != nil {
		return fmt.Errorf("read container %s: %w", wb.ContainerRel, err)
	}

	var cConfig map[string]json.RawMessage
	if err := json.Unmarshal(containerBuf.Bytes(), &cConfig); err != nil {
		return fmt.Errorf("parse container %s: %w", wb.ContainerRel, err)
	}

	// Read (or initialise) the host config. A host file that exists but
	// fails to parse ABORTS the writeback: silently continuing would
	// rewrite the host file with only the auth fields, erasing every
	// other setting the user has (theme, keybindings, MCP servers, ...).
	var hConfig map[string]json.RawMessage
	if data, err := os.ReadFile(hostConfigPath); err == nil {
		if uerr := json.Unmarshal(data, &hConfig); uerr != nil {
			return fmt.Errorf("host %s is not valid JSON — refusing writeback so it isn't overwritten: %w",
				hostConfigPath, uerr)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read host %s: %w", hostConfigPath, err)
	}
	if hConfig == nil {
		hConfig = make(map[string]json.RawMessage)
	}

	// Merge only the declared fields — empty Fields means "merge every
	// top-level key" (sorted for a stable merge order).
	fields := wb.Fields
	if len(fields) == 0 {
		for k := range cConfig {
			fields = append(fields, k)
		}
		sort.Strings(fields)
	}
	changed := false
	for _, key := range fields {
		if v, ok := cConfig[key]; ok && string(v) != "null" {
			hConfig[key] = v
			changed = true
		}
	}
	if !changed {
		return nil // nothing to write back
	}

	updated, err := json.MarshalIndent(hConfig, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal host config: %w", err)
	}
	return os.WriteFile(hostConfigPath, updated, 0o600)
}
