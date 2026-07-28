package app

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/wlame/vibrator/internal/config"
	"github.com/wlame/vibrator/internal/docker"
	"github.com/wlame/vibrator/internal/harness"
	_ "github.com/wlame/vibrator/internal/harness/all" // register built-in harnesses
	"github.com/wlame/vibrator/internal/workspace"
)

// --- preflightDaemon ------------------------------------------------------

func TestPreflightDaemon(t *testing.T) {
	m := docker.NewMock()
	if err := preflightDaemon(context.Background(), m); err != nil {
		t.Fatalf("healthy daemon: %v", err)
	}
	m.InfoErr = errors.New("cannot connect to the Docker daemon")
	err := preflightDaemon(context.Background(), m)
	if err == nil || !strings.Contains(err.Error(), "docker daemon is not reachable") {
		t.Errorf("err = %v, want daemon-unreachable message", err)
	}
}

// --- needsWizard ----------------------------------------------------------

func TestNeedsWizard_TrueWhenHarnessEmpty(t *testing.T) {
	if !needsWizard(config.Pin{}) {
		t.Errorf("expected needsWizard=true on empty pin")
	}
}

func TestNeedsWizard_FalseWhenHarnessSet(t *testing.T) {
	if needsWizard(config.Pin{Harness: "claude-code"}) {
		t.Errorf("expected needsWizard=false when harness is set")
	}
}

// --- applyFlagOverrides ---------------------------------------------------

func TestApplyFlagOverrides_NonEmptyFlagsWin(t *testing.T) {
	pin := config.Pin{
		Harness: "claude-code",
		Profile: "minimal",
		Shell:   "bash",
		With:    []string{"old"},
	}
	opts := Options{
		Harness: "codex",
		Profile: "full",
		Shell:   "zsh",
		With:    []string{"playwright"},
	}
	applyFlagOverrides(&pin, opts)
	if pin.Harness != "codex" || pin.Profile != "full" || pin.Shell != "zsh" {
		t.Errorf("flags should override pin, got %+v", pin)
	}
	if !reflect.DeepEqual(pin.With, []string{"playwright"}) {
		t.Errorf("With should be replaced, got %v", pin.With)
	}
}

func TestApplyFlagOverrides_EmptyFlagsLeavePinIntact(t *testing.T) {
	pin := config.Pin{
		Harness: "claude-code",
		Profile: "full",
	}
	applyFlagOverrides(&pin, Options{})
	if pin.Harness != "claude-code" || pin.Profile != "full" {
		t.Errorf("empty flags should not clobber pin: %+v", pin)
	}
}

func TestApplyFlagOverridesMounts(t *testing.T) {
	pin := config.Pin{Mounts: []string{"/old"}}
	applyFlagOverrides(&pin, Options{Mounts: []string{"/data/refs", "/work/lib:rw"}})
	if len(pin.Mounts) != 2 || pin.Mounts[0] != "/data/refs" || pin.Mounts[1] != "/work/lib:rw" {
		t.Fatalf("Mounts override = %#v", pin.Mounts)
	}

	// Empty flag leaves the pin value intact.
	pin2 := config.Pin{Mounts: []string{"/keep"}}
	applyFlagOverrides(&pin2, Options{})
	if len(pin2.Mounts) != 1 || pin2.Mounts[0] != "/keep" {
		t.Fatalf("Mounts should be untouched: %#v", pin2.Mounts)
	}
}

// A pinned no_yolo=true survives a bare run (bool flag can't say "unset");
// only an explicit flag change overrides it.
func TestApplyFlagOverrides_NoYoloClobberSafe(t *testing.T) {
	pin := config.Pin{Harness: "claude-code", NoYolo: true}
	applyFlagOverrides(&pin, Options{NoYoloSet: false}) // bare run
	if !pin.NoYolo {
		t.Error("bare run cleared a pinned no_yolo")
	}
	applyFlagOverrides(&pin, Options{NoYoloSet: true, NoYolo: false}) // --no-yolo=false
	if pin.NoYolo {
		t.Error("explicit --no-yolo=false did not turn it off")
	}
}

// TestResolveNoYolo covers the 4-way matrix for the flag/pin resolution that
// Run() applies after applyFlagOverrides: the flag wins when explicitly set,
// otherwise the pinned value carries through so a bare `vibrate` honors a
// pinned no_yolo=true.
func TestResolveNoYolo(t *testing.T) {
	tests := []struct {
		name    string
		pin     bool
		flag    bool
		flagSet bool
		want    bool
	}{
		{
			name:    "bare run honors pinned true",
			pin:     true,
			flag:    false,
			flagSet: false,
			want:    true,
		},
		{
			name:    "bare run honors pinned false",
			pin:     false,
			flag:    false,
			flagSet: false,
			want:    false,
		},
		{
			name:    "explicit --no-yolo=false flips off a pinned true",
			pin:     true,
			flag:    false,
			flagSet: true,
			want:    false,
		},
		{
			name:    "explicit --no-yolo=true wins over a pinned false",
			pin:     false,
			flag:    true,
			flagSet: true,
			want:    true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := resolveNoYolo(tt.pin, tt.flag, tt.flagSet)
			if got != tt.want {
				t.Errorf("resolveNoYolo(pin=%v, flag=%v, flagSet=%v) = %v, want %v",
					tt.pin, tt.flag, tt.flagSet, got, tt.want)
			}
		})
	}
}

// --- validatePin ----------------------------------------------------------

func TestValidatePin_FailsWithoutHarness(t *testing.T) {
	if err := validatePin(config.Pin{}); err == nil {
		t.Errorf("expected error for empty harness")
	}
}

func TestValidatePin_FailsOnUnknownHarness(t *testing.T) {
	if err := validatePin(config.Pin{Harness: "not-a-real-harness"}); err == nil {
		t.Errorf("expected error for unknown harness")
	}
}

func TestValidatePin_AcceptsKnownHarness(t *testing.T) {
	if err := validatePin(config.Pin{Harness: "claude-code"}); err != nil {
		t.Errorf("claude-code should validate: %v", err)
	}
}

func TestIdentityFingerprint(t *testing.T) {
	if fp := identityFingerprint(config.Pin{}); fp != "" {
		t.Errorf("no identity → empty fingerprint, got %q", fp)
	}
	if fp := identityFingerprint(config.Pin{Identity: &config.Identity{}}); fp != "" {
		t.Errorf("empty identity → empty fingerprint, got %q", fp)
	}
	a := identityFingerprint(config.Pin{Identity: &config.Identity{Email: "a@x.io"}})
	b := identityFingerprint(config.Pin{Identity: &config.Identity{Email: "b@x.io"}})
	if a == "" || a == b {
		t.Errorf("distinct emails must yield distinct non-empty fingerprints: a=%q b=%q", a, b)
	}
	// Stable across calls.
	if a != identityFingerprint(config.Pin{Identity: &config.Identity{Email: "a@x.io"}}) {
		t.Error("fingerprint must be deterministic")
	}
}

// --- sanitizeUsername ------------------------------------------------------

func TestSanitizeUsername(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		// Common host names — pass through unchanged once lowercased.
		{"wlame", "wlame"},
		{"alice", "alice"},
		{"john_doe", "john_doe"},
		{"user-1", "user-1"},

		// macOS-style mixed case → lowercased.
		{"Wlame", "wlame"},
		{"JohnDoe", "johndoe"},

		// Invalid chars replaced with `_`.
		{"john.doe", "john_doe"},
		{"jane doe", "jane_doe"},
		{"user@host", "user_host"},

		// Leading digit → prefixed with `_`.
		{"1user", "_1user"},

		// Leading dash: `-` is a valid follow-char but not a valid
		// starter, so the starter-fix pass prepends `_`. Result is
		// `_-leading`, which matches the useradd regex `[a-z_][a-z0-9_-]*`.
		// Ugly but legal — and a user with a leading `-` in their host
		// name is in pathological territory anyway.
		{"-leading", "_-leading"},

		// Long names — truncated to 32 chars.
		{strings.Repeat("a", 40), strings.Repeat("a", 32)},

		// Empty → empty (HostUsername then falls back).
		{"", ""},

		// All-invalid → underscores; if first char wasn't already a
		// letter/underscore, prepend `_`. "@@@" → "___" → starts with `_`,
		// which is valid, so result is "___".
		{"@@@", "___"},
	}
	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			if got := sanitizeUsername(tc.in); got != tc.want {
				t.Errorf("sanitizeUsername(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func mustWriteFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// --- buildSpecs: extensions deps fold into feature set ----------------------

// Regression: extension entries declare `deps.features` in their frontmatter
// (e.g., filesystem-mcp needs `node` for `npm install -g …`). Before the
// fix in buildSpecs, those declarations were documentation-only and the
// resolved feature list contained only the profile baseline — so the
// install snippet hit "npm: not found" at docker build time.
func TestBuildSpecs_ExtensionDepsAreFoldedIntoFeatures(t *testing.T) {
	// `backend` profile has no node; filesystem-mcp's deps.features = [node]
	// — so a successful merge means the resolved feature list includes node.
	pin := config.Pin{
		Harness:    "claude-code",
		Profile:    "backend",
		Extensions: []string{"filesystem-mcp"},
	}
	_, ws, err := buildSpecs(pin, Options{})
	if err != nil {
		t.Fatalf("buildSpecs: %v", err)
	}
	if !containsString(ws.Features, "node") {
		t.Errorf("expected resolved Features to include \"node\" via extensions dep, got %v", ws.Features)
	}
}

// --dind must NOT change the resolved feature set. The docker client is
// baked into every base image, so an image built with --dind is
// byte-identical to one built without it — that's what lets toggling
// --dind reuse the existing image instead of rebuilding from scratch.
func TestBuildSpecs_DinDDoesNotChangeFeatures(t *testing.T) {
	pin := config.Pin{
		Harness: "claude-code",
		Profile: "minimal", // minimal has no features — clean baseline
	}
	_, wsOff, err := buildSpecs(pin, Options{DinD: false})
	if err != nil {
		t.Fatalf("buildSpecs without DinD: %v", err)
	}
	_, wsOn, err := buildSpecs(pin, Options{DinD: true})
	if err != nil {
		t.Fatalf("buildSpecs with DinD: %v", err)
	}
	if !reflect.DeepEqual(wsOff.Features, wsOn.Features) {
		t.Errorf("--dind changed the feature set (would force a rebuild): off=%v on=%v",
			wsOff.Features, wsOn.Features)
	}
	// And the fingerprint (image identity) must be identical too.
	if workspace.Fingerprint(wsOff) != workspace.Fingerprint(wsOn) {
		t.Errorf("--dind changed the workspace fingerprint — image would rebuild")
	}
}

func containsString(haystack []string, needle string) bool {
	for _, s := range haystack {
		if s == needle {
			return true
		}
	}
	return false
}

// --- validateLoginTarget --------------------------------------------------

func TestValidateLoginTarget(t *testing.T) {
	cases := []struct {
		harness   string
		loginMode bool
		wantErr   bool
	}{
		{"claude-code", true, false},
		{"claude-code", false, false},
		{"codex", true, true},
		{"opencode", true, true},
		{"pi", true, true},
		{"codex", false, false},
		{"bogus", true, true},
	}
	for _, tc := range cases {
		err := validateLoginTarget(tc.harness, tc.loginMode)
		if (err != nil) != tc.wantErr {
			t.Errorf("validateLoginTarget(%q, %v) err = %v, wantErr %v",
				tc.harness, tc.loginMode, err, tc.wantErr)
		}
		// Error message should name the harness and not contain old phrasing.
		if tc.wantErr && err != nil && !strings.Contains(err.Error(), tc.harness) {
			t.Errorf("error should name the harness %q: %v", tc.harness, err)
		}
	}
}

// loginFlowFor must resolve a registered harness's LoginFlow verbatim —
// runLoginStepFn's third argument at every call site depends on this.
func TestLoginFlowFor_ClaudeCodeReturnsHarnessFlow(t *testing.T) {
	h, ok := harness.ByID("claude-code")
	if !ok {
		t.Fatal("claude-code harness not registered")
	}
	want := h.LoginFlow()

	got := loginFlowFor(config.Pin{Harness: "claude-code"})
	if got == nil {
		t.Fatal("loginFlowFor(claude-code) = nil, want the harness's LoginFlow")
	}
	if len(got.Command) != len(want.Command) {
		t.Fatalf("loginFlowFor(claude-code).Command = %v, want %v", got.Command, want.Command)
	}
	for i := range want.Command {
		if got.Command[i] != want.Command[i] {
			t.Fatalf("loginFlowFor(claude-code).Command = %v, want %v", got.Command, want.Command)
		}
	}
	if got.URLMarker != want.URLMarker {
		t.Errorf("loginFlowFor(claude-code).URLMarker = %q, want %q", got.URLMarker, want.URLMarker)
	}
}

// An unregistered/unknown harness must degrade to nil (defensive — runLoginStep
// treats nil as a no-op) rather than panicking.
func TestLoginFlowFor_UnknownHarnessReturnsNil(t *testing.T) {
	if got := loginFlowFor(config.Pin{Harness: "not-a-real-harness"}); got != nil {
		t.Errorf("loginFlowFor(unknown) = %+v, want nil", got)
	}
}
