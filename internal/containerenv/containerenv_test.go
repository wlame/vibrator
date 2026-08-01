package containerenv

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/wlame/vibrator/internal/config"
	"github.com/wlame/vibrator/internal/docker"
	"github.com/wlame/vibrator/internal/extensions"
	_ "github.com/wlame/vibrator/internal/harness/all" // register built-in harnesses
)

// --- resolveAPIKey --------------------------------------------------------

func TestResolveAPIKey_LocalProvidersReturnEmpty(t *testing.T) {
	for _, p := range []string{"ollama", "lmstudio"} {
		spec := &config.LLMSpec{Provider: p}
		got, err := resolveAPIKey(spec)
		if err != nil {
			t.Errorf("%s should not error: %v", p, err)
		}
		if got != "" {
			t.Errorf("%s should resolve to empty key, got %q", p, got)
		}
	}
}

func TestResolveAPIKey_PrefersAuthValueOverEnv(t *testing.T) {
	t.Setenv("TEST_LLM_KEY", "from-env")
	spec := &config.LLMSpec{
		Provider: "openai",
		Auth:     &config.LLMAuth{Value: "from-vb", Env: "TEST_LLM_KEY"},
	}
	got, err := resolveAPIKey(spec)
	if err != nil {
		t.Fatalf("resolveAPIKey: %v", err)
	}
	if got != "from-vb" {
		t.Errorf("expected literal value to win, got %q", got)
	}
}

func TestResolveAPIKey_FallsBackToHostEnv(t *testing.T) {
	t.Setenv("TEST_LLM_KEY_2", "from-env-fallback")
	spec := &config.LLMSpec{
		Provider: "openai",
		Auth:     &config.LLMAuth{Env: "TEST_LLM_KEY_2"},
	}
	got, err := resolveAPIKey(spec)
	if err != nil {
		t.Fatalf("resolveAPIKey: %v", err)
	}
	if got != "from-env-fallback" {
		t.Errorf("expected env value, got %q", got)
	}
}

func TestResolveAPIKey_ErrorsWhenEnvUnset(t *testing.T) {
	// Clear the var to ensure unset state.
	t.Setenv("DEFINITELY_UNSET_LLM_KEY_VIBRATE_TEST", "")
	// t.Setenv unsets at end of test; we also need it unset NOW, so
	// rely on os.Unsetenv via Setenv(""). The function reads via
	// os.Getenv which returns "" for empty AND unset values uniformly.
	spec := &config.LLMSpec{
		Provider: "openai",
		Auth:     &config.LLMAuth{Env: "DEFINITELY_UNSET_LLM_KEY_VIBRATE_TEST"},
	}
	_, err := resolveAPIKey(spec)
	if err == nil {
		t.Errorf("expected error for unset env var")
	}
}

func TestResolveAPIKey_ErrorsWhenNoAuthConfigured(t *testing.T) {
	spec := &config.LLMSpec{Provider: "openai", Auth: nil}
	_, err := resolveAPIKey(spec)
	if err == nil {
		t.Errorf("expected error when neither env nor value is set")
	}
}

// Auth is non-nil but neither Value nor Env is populated — the final
// fallthrough branch, distinct from the Auth==nil case above.
func TestResolveAPIKey_ErrorsWhenAuthEmpty(t *testing.T) {
	spec := &config.LLMSpec{Provider: "openai", Auth: &config.LLMAuth{}}
	_, err := resolveAPIKey(spec)
	if err == nil {
		t.Errorf("expected error when Auth has neither Value nor Env set")
	}
	if !strings.Contains(err.Error(), "no credential configured") {
		t.Errorf("error should mention missing credential, got: %v", err)
	}
}

// --- buildContainerEnv ----------------------------------------------------

func TestBuildContainerEnv_ClaudeCodeForwardsAuthVars(t *testing.T) {
	// Claude Code's AuthEnvVars: CLAUDE_CODE_OAUTH_TOKEN, ANTHROPIC_API_KEY.
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "tok-123")
	t.Setenv("ANTHROPIC_API_KEY", "ak-456")
	got, err := buildContainerEnv(config.Pin{Harness: "claude-code"}, nil)
	if err != nil {
		t.Fatalf("buildContainerEnv: %v", err)
	}
	envMap := envToMap(got)
	if envMap["CLAUDE_CODE_OAUTH_TOKEN"] != "tok-123" {
		t.Errorf("expected OAuth token forwarded, got %v", envMap)
	}
	if envMap["ANTHROPIC_API_KEY"] != "ak-456" {
		t.Errorf("expected ANTHROPIC_API_KEY forwarded, got %v", envMap)
	}
}

// When CLAUDE_CODE_OAUTH_TOKEN isn't in the host env, buildContainerEnv
// falls back to reading $HOME/.claude-docker-token (readOAuthTokenFile).
func TestBuildContainerEnv_ClaudeCodeFallsBackToOAuthTokenFile(t *testing.T) {
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	if err := os.WriteFile(filepath.Join(tmp, claudeOAuthTokenFile), []byte("tok-from-file\n"), 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}

	got, err := buildContainerEnv(config.Pin{Harness: "claude-code"}, nil)
	if err != nil {
		t.Fatalf("buildContainerEnv: %v", err)
	}
	envMap := envToMap(got)
	if envMap["CLAUDE_CODE_OAUTH_TOKEN"] != "tok-from-file" {
		t.Errorf("expected token forwarded from token file (trimmed), got %q", envMap["CLAUDE_CODE_OAUTH_TOKEN"])
	}
}

func TestBuildContainerEnv_CodexWithCloudLLM(t *testing.T) {
	got, err := buildContainerEnv(config.Pin{
		Harness: "codex",
		LLM: &config.LLMSpec{
			Provider: "openai", Model: "gpt-4o",
			Auth: &config.LLMAuth{Value: "sk-test"},
		},
	}, nil)
	if err != nil {
		t.Fatalf("buildContainerEnv: %v", err)
	}
	envMap := envToMap(got)
	if envMap["OPENAI_API_KEY"] != "sk-test" {
		t.Errorf("expected OPENAI_API_KEY=sk-test, got %q", envMap["OPENAI_API_KEY"])
	}
}

func TestBuildContainerEnv_CodexWithOllama(t *testing.T) {
	got, err := buildContainerEnv(config.Pin{
		Harness: "codex",
		LLM: &config.LLMSpec{
			Provider: "ollama", Model: "qwen3:32b",
			BaseURL: "http://host.docker.internal:11434",
		},
	}, nil)
	if err != nil {
		t.Fatalf("buildContainerEnv: %v", err)
	}
	envMap := envToMap(got)
	if envMap["OPENAI_API_KEY"] != "ollama" {
		t.Errorf("expected literal 'ollama' key, got %q", envMap["OPENAI_API_KEY"])
	}
	if envMap["OPENAI_BASE_URL"] != "http://host.docker.internal:11434/v1" {
		t.Errorf("expected /v1 suffix appended, got %q", envMap["OPENAI_BASE_URL"])
	}
}

// pin.LLM set with a provider the harness rejects a bad api key resolution
// for (Auth nil, non-local provider) must surface the wrapped error.
func TestBuildContainerEnv_LLMKeyResolutionErrorPropagates(t *testing.T) {
	_, err := buildContainerEnv(config.Pin{
		Harness: "codex",
		LLM:     &config.LLMSpec{Provider: "openai", Model: "gpt-4o"},
	}, nil)
	if err == nil {
		t.Fatal("expected an error when pin.LLM has no credential configured")
	}
	if !strings.Contains(err.Error(), "resolve LLM api key") {
		t.Errorf("error should wrap the api-key resolution failure, got: %v", err)
	}
}

func TestBuildContainerEnv_PinEnvOverridesWithDollarIndirection(t *testing.T) {
	t.Setenv("MY_HOST_TOKEN", "host-val")
	got, err := buildContainerEnv(config.Pin{
		Harness: "claude-code",
		Env: map[string]string{
			"LITERAL":  "literal-val",
			"INDIRECT": "$MY_HOST_TOKEN",
		},
	}, nil)
	if err != nil {
		t.Fatalf("buildContainerEnv: %v", err)
	}
	envMap := envToMap(got)
	if envMap["LITERAL"] != "literal-val" {
		t.Errorf("literal env var lost: %v", envMap)
	}
	if envMap["INDIRECT"] != "host-val" {
		t.Errorf("$NAME indirection failed: %v", envMap)
	}
}

// An [identity] alias must forward the GIT_*/EMAIL identity env vars (so
// git commits use the alias regardless of any gitconfig) plus the
// VIBRATOR_IDENTITY_* pair the entrypoint consumes to rewrite oauthAccount.
func TestBuildContainerEnv_IdentityForwardsGitAndContactVars(t *testing.T) {
	got, err := buildContainerEnv(config.Pin{
		Harness:  "claude-code",
		Identity: &config.Identity{Name: "Ada Alias", Email: "alias@example.com"},
	}, nil)
	if err != nil {
		t.Fatalf("buildContainerEnv: %v", err)
	}
	envMap := envToMap(got)
	wants := map[string]string{
		"GIT_AUTHOR_NAME":         "Ada Alias",
		"GIT_COMMITTER_NAME":      "Ada Alias",
		"GIT_AUTHOR_EMAIL":        "alias@example.com",
		"GIT_COMMITTER_EMAIL":     "alias@example.com",
		"EMAIL":                   "alias@example.com",
		"VIBRATOR_IDENTITY_EMAIL": "alias@example.com",
		"VIBRATOR_IDENTITY_NAME":  "Ada Alias",
	}
	for k, want := range wants {
		if envMap[k] != want {
			t.Errorf("identity env %s = %q, want %q", k, envMap[k], want)
		}
	}
}

// A power user's explicit [env] entry still wins over the identity default.
func TestBuildContainerEnv_PinEnvOverridesIdentity(t *testing.T) {
	got, err := buildContainerEnv(config.Pin{
		Harness:  "claude-code",
		Identity: &config.Identity{Email: "alias@example.com"},
		Env:      map[string]string{"GIT_AUTHOR_EMAIL": "explicit@example.com"},
	}, nil)
	if err != nil {
		t.Fatalf("buildContainerEnv: %v", err)
	}
	if got := envToMap(got)["GIT_AUTHOR_EMAIL"]; got != "explicit@example.com" {
		t.Errorf("explicit [env] should override identity, got %q", got)
	}
}

func TestBuildContainerEnv_ExtensionAuthForwarded(t *testing.T) {
	// Regression: previously, declaring `auth.env: OPENAI_API_KEY` on
	// an extension entry rendered a badge in the wizard but NEVER
	// forwarded the host's value at `docker run -e` time. The plugin
	// then failed inside the container with "no API key" — silently
	// for users who hadn't read the runtime-needs notes.
	t.Setenv("OPENAI_API_KEY", "sk-ext-host")
	ext := &extensions.Entry{
		ID:      "codex-plugin-cc",
		Harness: "claude-code",
		Kind:    extensions.KindPlugin,
		Auth:    &extensions.AuthSpec{Env: "OPENAI_API_KEY"},
	}
	got, err := buildContainerEnv(config.Pin{Harness: "claude-code"}, []*extensions.Entry{ext})
	if err != nil {
		t.Fatalf("buildContainerEnv: %v", err)
	}
	envMap := envToMap(got)
	if envMap["OPENAI_API_KEY"] != "sk-ext-host" {
		t.Errorf("OPENAI_API_KEY not forwarded from extension auth.env: %v", envMap)
	}
}

func TestBuildContainerEnv_ExtensionAuth_SilentWhenUnset(t *testing.T) {
	// If the user hasn't set the host env var, we silently skip the
	// extension's auth.env rather than erroring out — they may be
	// using an alternative auth path (OAuth, ambient identity, etc.).
	t.Setenv("DEFINITELY_UNSET_VIBRATE_TEST_AUTH", "")
	ext := &extensions.Entry{
		ID:      "x",
		Harness: "claude-code",
		Kind:    extensions.KindPlugin,
		Auth:    &extensions.AuthSpec{Env: "DEFINITELY_UNSET_VIBRATE_TEST_AUTH"},
	}
	got, err := buildContainerEnv(config.Pin{Harness: "claude-code"}, []*extensions.Entry{ext})
	if err != nil {
		t.Fatalf("buildContainerEnv: %v", err)
	}
	envMap := envToMap(got)
	if _, present := envMap["DEFINITELY_UNSET_VIBRATE_TEST_AUTH"]; present {
		t.Errorf("unset env var should not appear in output: %v", envMap)
	}
}

func TestBuildContainerEnv_HarnessAuthBeatsExtensionAuth(t *testing.T) {
	// Same env name declared by both the harness (AuthEnvVars) and an
	// extension (auth.env) — the harness value wins because it's a
	// more fundamental declaration. Pin this so a future refactor
	// doesn't silently invert the precedence.
	t.Setenv("ANTHROPIC_API_KEY", "from-harness")
	ext := &extensions.Entry{
		ID:      "ext-wants-anthropic",
		Harness: "claude-code",
		Kind:    extensions.KindPlugin,
		// Pathological case — extension declares the same env name
		// the harness already forwards.
		Auth: &extensions.AuthSpec{Env: "ANTHROPIC_API_KEY"},
	}
	got, _ := buildContainerEnv(config.Pin{Harness: "claude-code"}, []*extensions.Entry{ext})
	envMap := envToMap(got)
	if envMap["ANTHROPIC_API_KEY"] != "from-harness" {
		t.Errorf("harness auth should win over extension auth, got %v", envMap)
	}
}

func TestBuildContainerEnv_PinEnvWinsOverExtensionAuth(t *testing.T) {
	// pin.Env is the user's explicit per-workspace override; it must
	// win over an extension's auth.env hint.
	t.Setenv("OPENAI_API_KEY", "from-host-env")
	ext := &extensions.Entry{
		ID:      "x",
		Harness: "claude-code",
		Kind:    extensions.KindPlugin,
		Auth:    &extensions.AuthSpec{Env: "OPENAI_API_KEY"},
	}
	got, _ := buildContainerEnv(
		config.Pin{
			Harness: "claude-code",
			Env:     map[string]string{"OPENAI_API_KEY": "from-pin"},
		},
		[]*extensions.Entry{ext},
	)
	envMap := envToMap(got)
	if envMap["OPENAI_API_KEY"] != "from-pin" {
		t.Errorf("pin.Env should beat extension auth, got %v", envMap)
	}
}

func TestBuildContainerEnv_PinEnvWinsOverHarnessAuth(t *testing.T) {
	// pin.Env precedence: a user override should win even over a
	// harness-declared auth env var.
	t.Setenv("ANTHROPIC_API_KEY", "from-host")
	got, _ := buildContainerEnv(config.Pin{
		Harness: "claude-code",
		Env:     map[string]string{"ANTHROPIC_API_KEY": "from-pin"},
	}, nil)
	envMap := envToMap(got)
	if envMap["ANTHROPIC_API_KEY"] != "from-pin" {
		t.Errorf("pin.Env should win over harness auth, got %v", envMap)
	}
}

func TestBuildContainerEnv_StableOrder(t *testing.T) {
	// Two calls with the same pin should produce identical (sorted) output.
	pin := config.Pin{
		Harness: "claude-code",
		Env:     map[string]string{"A": "1", "B": "2", "C": "3"},
	}
	a, _ := buildContainerEnv(pin, nil)
	b, _ := buildContainerEnv(pin, nil)
	if !reflect.DeepEqual(a, b) {
		t.Errorf("buildContainerEnv not deterministic: %v vs %v", a, b)
	}
	// And the names should be sorted.
	names := make([]string, len(a))
	for i, ev := range a {
		names[i] = ev.Name
	}
	sorted := append([]string(nil), names...)
	sort.Strings(sorted)
	if !reflect.DeepEqual(names, sorted) {
		t.Errorf("env vars not sorted by name: %v", names)
	}
}

func TestBuildContainerEnv_UnknownHarnessErrors(t *testing.T) {
	_, err := buildContainerEnv(config.Pin{Harness: "not-a-real-harness"}, nil)
	if err == nil {
		t.Fatal("expected an error for an unregistered harness")
	}
	if !strings.Contains(err.Error(), "not-a-real-harness") {
		t.Errorf("error should name the harness, got: %v", err)
	}
}

// --- readOAuthTokenFile -----------------------------------------------------

func TestReadOAuthTokenFile_MissingHomeReturnsEmpty(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp) // no token file created
	if got := readOAuthTokenFile(); got != "" {
		t.Errorf("expected empty string when no token file exists, got %q", got)
	}
}

func TestReadOAuthTokenFile_TrimsWhitespace(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	if err := os.WriteFile(filepath.Join(tmp, claudeOAuthTokenFile), []byte("  tok-xyz\n\n"), 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}
	if got := readOAuthTokenFile(); got != "tok-xyz" {
		t.Errorf("readOAuthTokenFile() = %q, want trimmed \"tok-xyz\"", got)
	}
}

// --- YoloEnvVar -------------------------------------------------------------

// TestYoloEnvVar pins the runtime override YoloEnvVar computes for
// VIBRATOR_YOLO_ARGS — the env var the in-container shell alias (see
// templates/shells/{zshrc,bashrc,config.fish}) keys off of. This is a
// SEPARATE decision from internal/containerctl's ResolveLaunchCmd argv append: the
// argv append affects the direct-launch `vibrate` invocation, while this env
// var overrides the build-baked ENV default so an already-built image's
// alias reflects --no-yolo without a rebuild.
func TestYoloEnvVar(t *testing.T) {
	cases := []struct {
		name    string
		harness string
		noYolo  bool
		want    string
	}{
		{"claude-code default is bypass args", "claude-code", false, "--dangerously-skip-permissions"},
		{"claude-code no-yolo blanks it", "claude-code", true, ""},
		{"codex default is its own bypass args", "codex", false, "--dangerously-bypass-approvals-and-sandbox"},
		{"codex no-yolo blanks it", "codex", true, ""},
		{"opencode has no bypass args regardless", "opencode", false, ""},
		{"unknown harness degrades to empty", "totally-not-a-harness", false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pin := config.Pin{Harness: tc.harness}
			got := YoloEnvVar(pin, tc.noYolo)
			if got.Name != "VIBRATOR_YOLO_ARGS" {
				t.Errorf("Name = %q, want VIBRATOR_YOLO_ARGS", got.Name)
			}
			if got.Value != tc.want {
				t.Errorf("Value = %q, want %q", got.Value, tc.want)
			}
		})
	}
}

// --- Build ------------------------------------------------------------------

// TestBuild_OrderMatchesRunContainer pins the append order Build's doc
// comment promises — WORKSPACE_PATH first, then the harness/auth/LLM/
// identity vars from buildContainerEnv, then the YOLO override LAST. This
// is the risk the internal/app characterization test's renderRunSpec
// canNOT catch: it sorts Env before comparing, so a reordering here would
// slip through byte-identical goldens while still changing real behaviour
// (the in-container shell alias reads VIBRATOR_YOLO_ARGS from the
// environment, and docker/exec pass env in argv order — see YoloEnvVar's
// doc comment for why it must win last).
func TestBuild_OrderMatchesRunContainer(t *testing.T) {
	pin := config.Pin{
		Harness: "claude-code",
		Env:     map[string]string{"A_CUSTOM_VAR": "v"},
	}

	got, err := Build(pin, nil, "/workspace/proj", false)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(got) == 0 {
		t.Fatal("expected a non-empty env")
	}

	if got[0].Name != "WORKSPACE_PATH" || got[0].Value != "/workspace/proj" {
		t.Errorf("first entry = %+v, want WORKSPACE_PATH=/workspace/proj first", got[0])
	}
	last := got[len(got)-1]
	if last.Name != "VIBRATOR_YOLO_ARGS" {
		t.Errorf("last entry = %+v, want VIBRATOR_YOLO_ARGS last", last)
	}
	if last.Value != "--dangerously-skip-permissions" {
		t.Errorf("VIBRATOR_YOLO_ARGS = %q, want the claude-code bypass args (noYolo=false)", last.Value)
	}

	// buildContainerEnv's output must land strictly BETWEEN the leading
	// WORKSPACE_PATH and the trailing YOLO override — not merely "present".
	// Without this the test would still pass if the middle block were
	// appended after the override.
	customIdx := -1
	for i, e := range got {
		if e.Name == "A_CUSTOM_VAR" {
			customIdx = i
		}
	}
	if customIdx == -1 {
		t.Fatal("expected A_CUSTOM_VAR in the assembled env")
	}
	if customIdx == 0 || customIdx >= len(got)-1 {
		t.Errorf("pin.Env entry at index %d must sit between WORKSPACE_PATH (0) and the trailing YOLO entry (index %d)",
			customIdx, len(got)-1)
	}
}

// noYolo=true must still land the (blank) override last.
func TestBuild_NoYoloStillLast(t *testing.T) {
	got, err := Build(config.Pin{Harness: "claude-code"}, nil, "/ws", true)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	last := got[len(got)-1]
	if last.Name != "VIBRATOR_YOLO_ARGS" || last.Value != "" {
		t.Errorf("last entry = %+v, want VIBRATOR_YOLO_ARGS=\"\" last under --no-yolo", last)
	}
}

// A propagated buildContainerEnv error (unknown harness) must short-circuit
// Build before WORKSPACE_PATH/YOLO are ever assembled.
func TestBuild_PropagatesContainerEnvError(t *testing.T) {
	_, err := Build(config.Pin{Harness: "not-a-real-harness"}, nil, "/ws", false)
	if err == nil {
		t.Fatal("expected Build to propagate the unknown-harness error")
	}
}

// --- helper ---------------------------------------------------------------

func envToMap(vars []docker.EnvVar) map[string]string {
	m := make(map[string]string, len(vars))
	for _, e := range vars {
		m[e.Name] = e.Value
	}
	return m
}
