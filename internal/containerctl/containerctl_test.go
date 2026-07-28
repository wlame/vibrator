package containerctl

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/wlame/vibrator/internal/config"
	"github.com/wlame/vibrator/internal/docker"
	"github.com/wlame/vibrator/internal/dockerfile"
	"github.com/wlame/vibrator/internal/harness"
	_ "github.com/wlame/vibrator/internal/harness/all" // register built-in harnesses
	"github.com/wlame/vibrator/internal/launchtarget"
)

// ─── BuildImage ────────────────────────────────────────────────────────────

// containsArg reports whether want appears verbatim somewhere in argv — the
// Mock records the docker CLI argv it would have shelled out to (see
// docker.Mock.Build), so this is how tests assert on BuildSpec fields
// (labels, --no-cache, tag) without the Mock needing a dedicated capture hook.
func containsArg(argv []string, want string) bool {
	for _, a := range argv {
		if a == want {
			return true
		}
	}
	return false
}

// TestBuildImage_StampsGeneratorLabelAndForwardsRebuild pins that BuildImage
// stamps the exact GeneratorLabelKey/GeneratorHash pair the launch-time
// staleness check (internal/app resolveAndLaunch) later reads back, and that
// rebuild=true reaches `docker build` as --no-cache.
func TestBuildImage_StampsGeneratorLabelAndForwardsRebuild(t *testing.T) {
	h, ok := harness.ByID("claude-code")
	if !ok {
		t.Fatal("harness \"claude-code\" not registered")
	}
	dfSpec := dockerfile.Spec{Harness: h, Shell: "zsh", Username: "vibrator-test", HostUID: 1000, HostGID: 1000}

	wantHash, err := dockerfile.GeneratorHash(dfSpec)
	if err != nil {
		t.Fatalf("GeneratorHash: %v", err)
	}

	dc := docker.NewMock()
	var stdout, stderr bytes.Buffer

	if err := BuildImage(context.Background(), dc, dfSpec, "img:tag", true, &stdout, &stderr); err != nil {
		t.Fatalf("BuildImage: %v", err)
	}

	builds := dc.CallsFor("build")
	if len(builds) != 1 {
		t.Fatalf("expected exactly one docker build call, got %d", len(builds))
	}
	argv := builds[0]
	wantLabel := GeneratorLabelKey + "=" + wantHash
	if !containsArg(argv, wantLabel) {
		t.Errorf("build argv = %v, want a --label %q entry", argv, wantLabel)
	}
	if !containsArg(argv, "--no-cache") {
		t.Errorf("build argv = %v, want --no-cache when rebuild=true", argv)
	}
	if !containsArg(argv, "img:tag") {
		t.Errorf("build argv = %v, want the image tag", argv)
	}
	if !strings.Contains(stderr.String(), "Building image img:tag") {
		t.Errorf("expected a build banner on stderr, got: %q", stderr.String())
	}
}

// TestBuildImage_NoRebuildOmitsNoCache covers the rebuild=false branch —
// the complement of the case above.
func TestBuildImage_NoRebuildOmitsNoCache(t *testing.T) {
	h, ok := harness.ByID("claude-code")
	if !ok {
		t.Fatal("harness \"claude-code\" not registered")
	}
	dfSpec := dockerfile.Spec{Harness: h, Shell: "zsh"}

	dc := docker.NewMock()
	if err := BuildImage(context.Background(), dc, dfSpec, "img:tag", false, io.Discard, io.Discard); err != nil {
		t.Fatalf("BuildImage: %v", err)
	}
	builds := dc.CallsFor("build")
	if len(builds) != 1 {
		t.Fatalf("expected exactly one docker build call, got %d", len(builds))
	}
	if containsArg(builds[0], "--no-cache") {
		t.Errorf("build argv = %v, should NOT contain --no-cache when rebuild=false", builds[0])
	}
}

// TestBuildImage_PropagatesBuildError confirms a `docker build` failure
// surfaces to the caller rather than being swallowed.
func TestBuildImage_PropagatesBuildError(t *testing.T) {
	h, ok := harness.ByID("claude-code")
	if !ok {
		t.Fatal("harness \"claude-code\" not registered")
	}
	dfSpec := dockerfile.Spec{Harness: h, Shell: "zsh"}

	dc := docker.NewMock()
	wantErr := errors.New("boom")
	dc.BuildErr = wantErr

	err := BuildImage(context.Background(), dc, dfSpec, "img:tag", false, io.Discard, io.Discard)
	if !errors.Is(err, wantErr) {
		t.Fatalf("expected BuildImage to propagate dc.Build's error, got %v", err)
	}
}

// TestBuildImage_PropagatesDockerfileGenerateError covers the earliest error
// exit: an invalid Spec (here, an unsupported shell) makes
// dockerfile.Generate's own validation fail before any docker.Client call —
// BuildImage must wrap and return that error rather than proceeding to
// `docker build`.
func TestBuildImage_PropagatesDockerfileGenerateError(t *testing.T) {
	h, ok := harness.ByID("claude-code")
	if !ok {
		t.Fatal("harness \"claude-code\" not registered")
	}
	dfSpec := dockerfile.Spec{Harness: h, Shell: "not-a-real-shell"}

	dc := docker.NewMock()
	err := BuildImage(context.Background(), dc, dfSpec, "img:tag", false, io.Discard, io.Discard)
	if err == nil {
		t.Fatal("expected BuildImage to propagate a dockerfile.Generate error, got nil")
	}
	if !strings.Contains(err.Error(), "generate dockerfile") {
		t.Errorf("error = %q, want it to mention dockerfile generation", err.Error())
	}
	if builds := dc.CallsFor("build"); len(builds) != 0 {
		t.Errorf("expected NO docker build call when Generate fails, got %d", len(builds))
	}
}

// ─── ExecInto ────────────────────────────────────────────────────────────

func TestExecIntoAnnouncesMounts(t *testing.T) {
	roDir := t.TempDir()
	ws := t.TempDir()
	dc := docker.NewMock()
	dc.Containers["ctr"] = "running"
	var stderr bytes.Buffer

	pin := config.Pin{Harness: "claude-code", Shell: "zsh", Mounts: []string{roDir}}

	if err := ExecInto(context.Background(), dc, "ctr", ws, pin,
		launchtarget.Harness, false, func() {}, strings.NewReader(""), io.Discard, &stderr); err != nil {
		t.Fatalf("ExecInto: %v", err)
	}
	if !strings.Contains(stderr.String(), "Mounted 1 extra folder") {
		t.Fatalf("expected a mount notice on the reuse path, got: %q", stderr.String())
	}
}

// TestExecIntoRejectsUnreachableContainer pins the pre-flight fix: ExecInto
// must refuse to call `docker exec` against a container that doesn't exist
// or isn't running, instead of handing off to an exec whose own exit 1 can't
// be told apart from the CONTAINED command exiting 1 (see docker.ExitError's
// doc comment on IsToolFailure). Before this pre-flight existed,
// execIntoContainer would call dc.Exec unconditionally; against the Mock's
// zero-value ExecErr that call "succeeds" silently, which is exactly the
// masking behaviour this test guards against.
func TestExecIntoRejectsUnreachableContainer(t *testing.T) {
	ws := t.TempDir()
	pin := config.Pin{Harness: "claude-code", Shell: "zsh"}

	tests := []struct {
		name   string
		status string // "" = container does not exist (Mock default)
	}{
		{"container does not exist", ""},
		{"container created but not started", "created"},
		{"container exited", "exited"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dc := docker.NewMock()
			if tt.status != "" {
				dc.Containers["ctr"] = tt.status
			}

			err := ExecInto(context.Background(), dc, "ctr", ws, pin,
				launchtarget.Harness, false, func() {}, strings.NewReader(""), io.Discard, io.Discard)
			if err == nil {
				t.Fatal("expected ExecInto to fail against an unreachable container, got nil")
			}
			if !strings.Contains(err.Error(), "ctr") {
				t.Errorf("error should name the container %q, got: %v", "ctr", err)
			}
			if execs := dc.CallsFor("exec"); len(execs) != 0 {
				t.Errorf("expected NO docker exec against an unreachable container, got %d call(s): %v",
					len(execs), execs)
			}
		})
	}
}

// TestExecIntoCarriesYoloEnvOverride pins that ExecInto forwards the runtime
// VIBRATOR_YOLO_ARGS override into ExecSpec.Env — the mechanism that lets
// --no-yolo blank the in-container alias on re-entry to a live container
// (the alias lives in the shell process env, not baked into a long-lived
// container state).
func TestExecIntoCarriesYoloEnvOverride(t *testing.T) {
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
			dc.Containers["ctr"] = "running"
			var captured docker.ExecSpec
			dc.ExecHandler = func(_ context.Context, spec docker.ExecSpec) error {
				captured = spec
				return nil
			}

			pin := config.Pin{Harness: "claude-code", Shell: "zsh"}

			err := ExecInto(context.Background(), dc, "ctr", ws, pin,
				launchtarget.Harness, tc.noYolo, func() {}, strings.NewReader(""), io.Discard, io.Discard)
			if err != nil {
				t.Fatalf("ExecInto: %v", err)
			}

			if !envContains(captured.Env, "VIBRATOR_YOLO_ARGS", tc.wantVal) {
				t.Errorf("ExecSpec.Env = %+v, want VIBRATOR_YOLO_ARGS=%q", captured.Env, tc.wantVal)
			}
		})
	}
}

// TestExecIntoCallsReleaseLock pins that ExecInto invokes the caller's
// releaseLock closure — internal/app's launch layer relies on this firing
// before the blocking interactive exec (see ExecInto's doc comment on why).
func TestExecIntoCallsReleaseLock(t *testing.T) {
	ws := t.TempDir()
	dc := docker.NewMock()
	dc.Containers["ctr"] = "running"
	pin := config.Pin{Harness: "claude-code", Shell: "zsh"}

	called := false
	err := ExecInto(context.Background(), dc, "ctr", ws, pin,
		launchtarget.Harness, false, func() { called = true }, strings.NewReader(""), io.Discard, io.Discard)
	if err != nil {
		t.Fatalf("ExecInto: %v", err)
	}
	if !called {
		t.Error("expected releaseLock to be invoked")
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

// ─── VerifyRunning ─────────────────────────────────────────────────────────

func TestVerifyRunning(t *testing.T) {
	cases := []struct {
		name       string
		status     string // "" leaves the Containers map entry unset
		wantErrSub string
		wantOK     bool
	}{
		{"missing container", "", "no longer exists", false},
		{"stopped container", "exited", "is not running", false},
		{"running container", "running", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dc := docker.NewMock()
			if tc.status != "" {
				dc.Containers["ctr"] = tc.status
			}
			err := VerifyRunning(context.Background(), dc, "ctr")
			if tc.wantOK {
				if err != nil {
					t.Fatalf("VerifyRunning: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("expected an error, got nil")
			}
			if !strings.Contains(err.Error(), "ctr") {
				t.Errorf("error should name the container, got: %v", err)
			}
			if !strings.Contains(err.Error(), tc.wantErrSub) {
				t.Errorf("error = %q, want it to contain %q", err.Error(), tc.wantErrSub)
			}
		})
	}
}

// ─── WaitForEntrypoint ───────────────────────────────────────────────────

func TestWaitForEntrypoint_SucceedsWhenReadySentinelAppears(t *testing.T) {
	dc := docker.NewMock()
	dc.ExecHandler = func(_ context.Context, _ docker.ExecSpec) error {
		return nil // sentinel found on the first probe
	}
	if err := WaitForEntrypoint(context.Background(), dc, "ctr"); err != nil {
		t.Fatalf("WaitForEntrypoint: %v", err)
	}
}

// TestWaitForEntrypoint_TimesOutWhenSentinelNeverAppears drives the ~5s
// poll loop to its natural timeout — the sentinel never appears, so
// WaitForEntrypoint must give up with the documented error after roughly
// 5 seconds, not hang forever or return early.
func TestWaitForEntrypoint_TimesOutWhenSentinelNeverAppears(t *testing.T) {
	dc := docker.NewMock()
	dc.ExecErr = errors.New("sentinel missing")

	start := time.Now()
	err := WaitForEntrypoint(context.Background(), dc, "ctr")
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("expected a timeout error, got nil")
	}
	if !strings.Contains(err.Error(), "timed out waiting for entrypoint ready signal in ctr") {
		t.Errorf("error = %q, want it to mention the timeout and container name", err.Error())
	}
	if elapsed < 4*time.Second {
		t.Errorf("expected WaitForEntrypoint to poll for ~5s before giving up, returned after %v", elapsed)
	}
}

// TestWaitForEntrypoint_ReturnsContextErrorOnCancellation covers the other
// early-exit path: a caller cancellation (ctx.Done()) must short-circuit the
// poll loop immediately rather than waiting out the full ~5s deadline.
func TestWaitForEntrypoint_ReturnsContextErrorOnCancellation(t *testing.T) {
	dc := docker.NewMock()
	dc.ExecErr = errors.New("sentinel missing")

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	start := time.Now()
	err := WaitForEntrypoint(ctx, dc, "ctr")
	elapsed := time.Since(start)

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}
	if elapsed > 2*time.Second {
		t.Errorf("expected cancellation to short-circuit the 5s poll loop, took %v", elapsed)
	}
}

// ─── ResolveLaunchCmd ────────────────────────────────────────────────────
//
// We can't drive `docker run` from a unit test, but we CAN pin the argv
// decisions so a regression here (e.g., dropping the claude-exec wrapper,
// picking the wrong harness binary) surfaces in CI.

func TestResolveLaunchCmd_DefaultLaunchesHarness(t *testing.T) {
	pin := config.Pin{Harness: "claude-code", Shell: "zsh"}
	// noYolo isolates this test to the binary-selection concern; the
	// permission-bypass append is covered by its own tests below.
	got, err := ResolveLaunchCmd(pin, "", true, nil) // zero-value target
	if err != nil {
		t.Fatalf("ResolveLaunchCmd: %v", err)
	}
	// Expect [claude-exec, claude] — wrapper first, harness CLI next.
	if len(got) != 2 || got[0] != "/usr/local/bin/claude-exec" || got[1] != "claude" {
		t.Errorf("zero-value target argv = %v, want [/usr/local/bin/claude-exec claude]", got)
	}
}

func TestResolveLaunchCmd_ExplicitHarness(t *testing.T) {
	pin := config.Pin{Harness: "codex", Shell: "bash"}
	// noYolo isolates this test to the binary-selection concern; the
	// permission-bypass append is covered by its own tests below.
	got, err := ResolveLaunchCmd(pin, launchtarget.Harness, true, nil)
	if err != nil {
		t.Fatalf("ResolveLaunchCmd: %v", err)
	}
	if len(got) != 2 || got[1] != "codex" {
		t.Errorf("Harness argv = %v, want second element = codex", got)
	}
}

func TestResolveLaunchCmd_Shell(t *testing.T) {
	pin := config.Pin{Harness: "claude-code", Shell: "fish"}
	got, err := ResolveLaunchCmd(pin, launchtarget.Shell, false, nil)
	if err != nil {
		t.Fatalf("ResolveLaunchCmd: %v", err)
	}
	// Expect [claude-exec, /bin/fish].
	if len(got) != 2 || got[0] != "/usr/local/bin/claude-exec" || got[1] != "/bin/fish" {
		t.Errorf("Shell argv = %v, want [/usr/local/bin/claude-exec /bin/fish]", got)
	}
}

func TestResolveLaunchCmd_Shell_DefaultsToZsh(t *testing.T) {
	// pin.Shell unset should fall back to zsh — the documented default.
	pin := config.Pin{Harness: "claude-code"}
	got, err := ResolveLaunchCmd(pin, launchtarget.Shell, false, nil)
	if err != nil {
		t.Fatalf("ResolveLaunchCmd: %v", err)
	}
	if len(got) != 2 || got[1] != "/bin/zsh" {
		t.Errorf("shell with empty pin.Shell = %v, want second element /bin/zsh", got)
	}
}

func TestResolveLaunchCmd_EachHarness(t *testing.T) {
	cases := map[string]string{
		"claude-code": "claude",
		"codex":       "codex",
		"opencode":    "opencode",
		"pi":          "pi",
	}
	for id, wantBin := range cases {
		t.Run(id, func(t *testing.T) {
			got, err := ResolveLaunchCmd(config.Pin{Harness: id}, launchtarget.Harness, false, nil)
			if err != nil {
				t.Fatalf("ResolveLaunchCmd: %v", err)
			}
			if len(got) < 2 || got[1] != wantBin {
				t.Errorf("argv = %v, want second element %q", got, wantBin)
			}
			if got[0] != "/usr/local/bin/claude-exec" {
				t.Errorf("missing claude-exec wrapper: argv = %v", got)
			}
		})
	}
}

func TestResolveLaunchCmd_UnknownHarnessFails(t *testing.T) {
	pin := config.Pin{Harness: "totally-not-a-harness"}
	_, err := ResolveLaunchCmd(pin, launchtarget.Harness, false, nil)
	if err == nil {
		t.Fatal("expected error for unknown harness, got nil")
	}
	if !strings.Contains(err.Error(), "not registered") {
		t.Errorf("error %q should mention registration", err.Error())
	}
}

func TestResolveLaunchCmd_UnknownTargetErrors(t *testing.T) {
	pin := config.Pin{Harness: "claude-code"}
	_, err := ResolveLaunchCmd(pin, "weird", false, nil)
	if err == nil {
		t.Error("expected error for unknown launch target, got nil")
	}
}

func TestResolveLaunchCmdAppendsAddDir(t *testing.T) {
	pin := config.Pin{Harness: "claude-code"}
	got, err := ResolveLaunchCmd(pin, launchtarget.Harness, false,
		[]string{"/data/refs", "/work/lib"})
	if err != nil {
		t.Fatalf("ResolveLaunchCmd: %v", err)
	}
	// Bypass args land after the harness binary and before add-dir args.
	want := []string{"/usr/local/bin/claude-exec", "claude",
		"--dangerously-skip-permissions",
		"--add-dir", "/data/refs", "--add-dir", "/work/lib"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestResolveLaunchCmdShellIgnoresAddDir(t *testing.T) {
	pin := config.Pin{Harness: "claude-code", Shell: "zsh"}
	got, err := ResolveLaunchCmd(pin, launchtarget.Shell, false,
		[]string{"/data/refs"})
	if err != nil {
		t.Fatalf("ResolveLaunchCmd: %v", err)
	}
	want := []string{"/usr/local/bin/claude-exec", "/bin/zsh"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// containsSeq reports whether b appears immediately after a somewhere in s.
func containsSeq(s []string, a, b string) bool {
	for i := 0; i+1 < len(s); i++ {
		if s[i] == a && s[i+1] == b {
			return true
		}
	}
	return false
}

func TestResolveLaunchCmd_AppendsBypassByDefault(t *testing.T) {
	pin := config.Pin{Harness: "claude-code"}
	argv, err := ResolveLaunchCmd(pin, "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	// argv is ["/usr/local/bin/claude-exec", "claude", "--dangerously-skip-permissions"]
	if !containsSeq(argv, "claude", "--dangerously-skip-permissions") {
		t.Errorf("argv = %v, want claude followed by the bypass flag", argv)
	}
}

func TestResolveLaunchCmd_NoYoloOmitsBypass(t *testing.T) {
	pin := config.Pin{Harness: "claude-code"}
	argv, err := ResolveLaunchCmd(pin, "", true, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range argv {
		if a == "--dangerously-skip-permissions" {
			t.Errorf("--no-yolo should omit the bypass flag; argv = %v", argv)
		}
	}
}
