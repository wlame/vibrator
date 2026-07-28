package app

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/wlame/vibrator/internal/config"
	"github.com/wlame/vibrator/internal/docker"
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
