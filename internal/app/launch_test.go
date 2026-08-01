package app

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"github.com/wlame/vibrator/internal/config"
	"github.com/wlame/vibrator/internal/docker"
	"github.com/wlame/vibrator/internal/dockerfile"
	"github.com/wlame/vibrator/internal/harness"
	_ "github.com/wlame/vibrator/internal/harness/all" // register built-in harnesses
	"github.com/wlame/vibrator/internal/workspace"
)

func TestRunContainerIncludesExtraMounts(t *testing.T) {
	roDir := t.TempDir()
	rwDir := t.TempDir()
	ws := t.TempDir()

	dc := docker.NewMock()
	var captured docker.RunSpec
	dc.RunHandler = func(_ context.Context, spec docker.RunSpec) error {
		captured = spec
		return nil
	}

	pin := config.Pin{Harness: "claude-code", Shell: "zsh",
		Mounts: []string{roDir, rwDir + ":rw"}}
	opts := Options{LaunchTarget: LaunchHarness, Stdout: io.Discard, Stderr: io.Discard}

	err := runContainer(context.Background(), dc, "img:tag", "ctr", ws,
		workspace.Spec{Harness: "claude-code"}, pin, nil, opts)
	if err != nil {
		t.Fatalf("runContainer: %v", err)
	}

	var sawRO, sawRW bool
	for _, v := range captured.Volumes {
		if v.Host == roDir && v.Container == roDir && v.ReadOnly {
			sawRO = true
		}
		if v.Host == rwDir && v.Container == rwDir && !v.ReadOnly {
			sawRW = true
		}
	}
	if !sawRO {
		t.Errorf("read-only mount %s missing or not ro in RunSpec.Volumes: %+v", roDir, captured.Volumes)
	}
	if !sawRW {
		t.Errorf("read-write mount %s missing or not rw in RunSpec.Volumes: %+v", rwDir, captured.Volumes)
	}
}

func TestRunContainerMissingMountAborts(t *testing.T) {
	ws := t.TempDir()
	dc := docker.NewMock()

	pin := config.Pin{Harness: "claude-code", Shell: "zsh",
		Mounts: []string{"/definitely/does/not/exist/vb-missing"}}
	opts := Options{LaunchTarget: LaunchHarness, Stdout: io.Discard, Stderr: io.Discard}

	err := runContainer(context.Background(), dc, "img:tag", "ctr", ws,
		workspace.Spec{Harness: "claude-code"}, pin, nil, opts)
	if err == nil {
		t.Fatal("expected runContainer to abort on a missing --mount path, got nil")
	}
	if !strings.Contains(err.Error(), "no such directory") {
		t.Fatalf("error should mention the missing directory, got: %v", err)
	}
	// Fail-fast: no container was created.
	if runs := dc.CallsFor("run"); len(runs) != 0 {
		t.Errorf("expected NO docker run after a bad --mount, got %d run call(s)", len(runs))
	}
}

// TestRunContainerCarriesYoloEnvOverride pins that runContainer forwards
// the runtime VIBRATOR_YOLO_ARGS override in RunSpec.Env — the mechanism
// that lets --no-yolo blank the in-container alias without a rebuild. Uses
// RunHandler (not the recorded Calls argv) because the recorded argv only
// captures env NAMEs (see docker.envArgs) — the VALUE only appears on the
// full RunSpec the handler receives.
func TestRunContainerCarriesYoloEnvOverride(t *testing.T) {
	ws := t.TempDir()

	for _, tc := range []struct {
		name    string
		noYolo  bool
		wantVal string
	}{
		{"bypass on by default", false, "--dangerously-skip-permissions"},
		{"no-yolo blanks it", true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dc := docker.NewMock()
			var captured docker.RunSpec
			dc.RunHandler = func(_ context.Context, spec docker.RunSpec) error {
				captured = spec
				return nil
			}

			pin := config.Pin{Harness: "claude-code", Shell: "zsh"}
			opts := Options{LaunchTarget: LaunchHarness, NoYolo: tc.noYolo, Stdout: io.Discard, Stderr: io.Discard}

			err := runContainer(context.Background(), dc, "img:tag", "ctr", ws,
				workspace.Spec{Harness: "claude-code"}, pin, nil, opts)
			if err != nil {
				t.Fatalf("runContainer: %v", err)
			}

			if !envContains(captured.Env, "VIBRATOR_YOLO_ARGS", tc.wantVal) {
				t.Errorf("RunSpec.Env = %+v, want VIBRATOR_YOLO_ARGS=%q", captured.Env, tc.wantVal)
			}
		})
	}
}

// envContains reports whether env has an entry matching name/value exactly.
func envContains(env []docker.EnvVar, name, value string) bool {
	for _, e := range env {
		if e.Name == name && e.Value == value {
			return true
		}
	}
	return false
}

// ─── option adapters ─────────────────────────────────────────────────────
//
// buildImage, execIntoContainer, waitForEntrypoint, and runLoginStep are
// thin seams that unpack Options and forward its fields *positionally* into
// the corresponding internal/containerctl or internal/harnesslogin call —
// several of those calls take 2-3 consecutive io.Writer/io.Reader
// parameters in a row. A swapped pair compiles silently (the type system
// can't tell stdin from stdout from stderr), so these tests use
// distinguishable streams and assert each one lands where Options said it
// should, rather than trusting the adapter body by inspection alone.

// TestBuildImage_WiresDistinctStreams pins that buildImage forwards
// Options.Stdout/Stderr to containerctl.BuildImage in the right order.
// BuildImage writes its build banner directly to stderr before shelling out
// to `docker build`, so a swapped pair would misdirect that banner to
// stdout instead — this test would catch that.
func TestBuildImage_WiresDistinctStreams(t *testing.T) {
	h, ok := harness.ByID("claude-code")
	if !ok {
		t.Fatal(`harness "claude-code" not registered`)
	}
	dfSpec := dockerfile.Spec{Harness: h, Shell: "zsh", Username: "vibrator-test", HostUID: 1000, HostGID: 1000}

	dc := docker.NewMock()
	var stdout, stderr bytes.Buffer
	opts := Options{Stdout: &stdout, Stderr: &stderr}

	if err := buildImage(context.Background(), dc, dfSpec, "img:tag", opts); err != nil {
		t.Fatalf("buildImage: %v", err)
	}

	if !strings.Contains(stderr.String(), "Building image img:tag") {
		t.Errorf("stderr = %q, want the build banner", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty — the build banner must land on stderr only", stdout.String())
	}
}

// TestExecIntoContainer_WiresDistinctStreams pins that execIntoContainer
// forwards Options.Stdin/Stdout/Stderr to containerctl.ExecInto — and from
// there into the docker.ExecSpec — in the right order. Compares by identity
// (not content) via docker.Mock's ExecHandler, which receives the full
// ExecSpec.
func TestExecIntoContainer_WiresDistinctStreams(t *testing.T) {
	ws := t.TempDir()
	dc := docker.NewMock()
	dc.Containers["ctr"] = "running"

	stdin := strings.NewReader("stdin-marker")
	var stdout, stderr bytes.Buffer

	var captured docker.ExecSpec
	dc.ExecHandler = func(_ context.Context, spec docker.ExecSpec) error {
		captured = spec
		return nil
	}

	pin := config.Pin{Harness: "claude-code", Shell: "zsh"}
	opts := Options{Stdin: stdin, Stdout: &stdout, Stderr: &stderr}

	if err := execIntoContainer(context.Background(), dc, "ctr", ws, pin, opts); err != nil {
		t.Fatalf("execIntoContainer: %v", err)
	}

	if captured.Stdin != io.Reader(stdin) {
		t.Errorf("ExecSpec.Stdin did not land on the exact reader passed via Options.Stdin")
	}
	if captured.Stdout != io.Writer(&stdout) {
		t.Errorf("ExecSpec.Stdout did not land on the exact writer passed via Options.Stdout")
	}
	if captured.Stderr != io.Writer(&stderr) {
		t.Errorf("ExecSpec.Stderr did not land on the exact writer passed via Options.Stderr")
	}
}

// TestWaitForEntrypoint_Succeeds exercises the waitForEntrypoint adapter
// (no stream args to mis-wire, but previously 0% covered) against a Mock
// whose ExecHandler reports the readiness sentinel as present immediately.
func TestWaitForEntrypoint_Succeeds(t *testing.T) {
	dc := docker.NewMock()
	dc.ExecHandler = func(_ context.Context, _ docker.ExecSpec) error {
		return nil // sentinel file "found" on the first poll
	}
	if err := waitForEntrypoint(context.Background(), dc, "ctr"); err != nil {
		t.Fatalf("waitForEntrypoint: %v", err)
	}
}

// TestRunLoginStep_WiresDistinctStreams pins that runLoginStep forwards
// Options.Stdin/Stdout/Stderr to harnesslogin.RunStep — and from there into
// the login docker.ExecSpec — in the right order. The flow declares no
// URLMarker so RunStep passes Options.Stdout straight through unwrapped,
// keeping the identity comparison valid; no Writeback, so no follow-up
// dc.Exec call complicates the single captured ExecSpec.
func TestRunLoginStep_WiresDistinctStreams(t *testing.T) {
	dc := docker.NewMock()

	var captured docker.ExecSpec
	dc.ExecHandler = func(_ context.Context, spec docker.ExecSpec) error {
		captured = spec
		return nil
	}

	stdin := strings.NewReader("stdin-marker")
	var stdout, stderr bytes.Buffer
	opts := Options{Stdin: stdin, Stdout: &stdout, Stderr: &stderr}

	flow := &harness.LoginFlow{Command: []string{"claude", "auth", "login"}}

	if err := runLoginStep(context.Background(), dc, "ctr", "vibrator", flow, opts); err != nil {
		t.Fatalf("runLoginStep: %v", err)
	}

	if captured.Stdin != io.Reader(stdin) {
		t.Errorf("ExecSpec.Stdin did not land on the exact reader passed via Options.Stdin")
	}
	if captured.Stdout != io.Writer(&stdout) {
		t.Errorf("ExecSpec.Stdout did not land on the exact writer passed via Options.Stdout")
	}
	if captured.Stderr != io.Writer(&stderr) {
		t.Errorf("ExecSpec.Stderr did not land on the exact writer passed via Options.Stderr")
	}
}
