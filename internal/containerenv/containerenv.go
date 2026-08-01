// Package containerenv assembles the complete set of environment variables
// forwarded into a container at `docker run` / `docker exec` time: harness
// auth vars, LLM-derived vars, extension auth.env forwarding, the
// [identity] override, pin.Env overrides, per-integration hosting-mode
// vars, the claude-mem bootstrap block, and the runtime VIBRATOR_YOLO_ARGS
// override.
package containerenv

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/wlame/vibrator/internal/config"
	"github.com/wlame/vibrator/internal/docker"
	"github.com/wlame/vibrator/internal/extensions"
	"github.com/wlame/vibrator/internal/harness"
	"github.com/wlame/vibrator/internal/prereq"
)

// Build returns the container environment in the exact order runContainer
// built it: WORKSPACE_PATH first, then harness/auth/LLM/identity vars, then
// the claude-mem block, then the YOLO override last so it always wins.
func Build(pin config.Pin, exts []*extensions.Entry, wsDir string, noYolo bool) ([]docker.EnvVar, error) {
	envVars, err := buildContainerEnv(pin, exts)
	if err != nil {
		return nil, err
	}
	// Surface the workspace path to in-container scripts (welcome
	// banner, future entrypoint). Prepend so an explicit pin.Env or
	// auth-derived value can override.
	envVars = append([]docker.EnvVar{
		{Name: "WORKSPACE_PATH", Value: wsDir},
	}, envVars...)
	// claude-mem prereq → CLAUDE_MEM_* envs. Forwarded only when the
	// prereq has actually been bootstrapped for this workspace (the pin
	// carries the minted key + ids) AND the host has an admin config
	// (which carries the server URL + runtime mode). Without both, the
	// entrypoint's claude-mem block stays dormant.
	envVars = append(envVars, buildClaudeMemEnv(pin)...)
	// Runtime override of the build-baked VIBRATOR_YOLO_ARGS default (see
	// dockerfile.writeRuntimeStage). Appended LAST so it always wins,
	// making --no-yolo take effect on every launch without a rebuild — the
	// in-container alias reads this var, not the image's baked-in default.
	envVars = append(envVars, YoloEnvVar(pin, noYolo))
	return envVars, nil
}

// YoloEnvVar computes the runtime VIBRATOR_YOLO_ARGS override that
// runContainer/execIntoContainer pass via `docker run -e`/`docker exec -e`.
//
// The Dockerfile bakes VIBRATOR_YOLO_ARGS as an ENV default equal to the
// harness's PermissionBypassArgs (see dockerfile.writeRuntimeStage) so the
// in-container shell alias works out of the box. This function supplies
// the LAUNCH-TIME value that overrides that default on every run/exec:
// empty under --no-yolo (blanks the alias, matching internal/containerctl's
// ResolveLaunchCmd argv omission on the same flag), otherwise the same
// joined bypass args the Dockerfile already baked in. Overriding at launch
// time — rather than only at build time — means toggling --no-yolo takes
// effect immediately, with no image rebuild required.
//
// An unregistered pin.Harness (should never happen post-validation)
// degrades to an empty value rather than panicking or erroring — the
// alias is cosmetic; a bad harness ID is caught elsewhere
// (internal/containerctl's ResolveLaunchCmd on the LaunchHarness path
// returns a proper error for the actual launch).
//
// YoloEnvVar is exported separately because execIntoContainer re-passes it
// when attaching to an already-running container.
func YoloEnvVar(pin config.Pin, noYolo bool) docker.EnvVar {
	val := ""
	if !noYolo {
		if h, ok := harness.ByID(pin.Harness); ok {
			val = strings.Join(h.PermissionBypassArgs(), " ")
		}
	}
	return docker.EnvVar{Name: "VIBRATOR_YOLO_ARGS", Value: val}
}

// buildClaudeMemEnv produces the CLAUDE_MEM_* env vars that the
// container-side entrypoint (templates/scripts/entrypoint.sh step 8)
// uses to bootstrap claude-mem's runtime settings file and probe
// /healthz + /v1/events for auth status.
//
// Returns nil (no envs) when either the admin config is missing OR the
// pin has no cached bootstrap result — both are required because the
// admin config supplies the server URL while the bootstrap supplies the
// per-workspace API key. Without both we'd half-configure the plugin
// and confuse the user with cryptic 401s.
//
// The admin config's ServerURL is forwarded VERBATIM; it's already
// expected to be in container-shape (host.docker.internal:<port>) per
// the contract in prereq.ClaudeMemAdminConfig docs.
func buildClaudeMemEnv(pin config.Pin) []docker.EnvVar {
	cached, ok := pin.Prereqs[prereq.ClaudeMemPrereqID]
	if !ok || len(cached) == 0 {
		return nil
	}
	cfg, err := prereq.LoadClaudeMemAdminConfig()
	if err != nil || cfg == nil {
		return nil
	}
	if cfg.ServerURL == "" {
		return nil
	}

	envs := []docker.EnvVar{
		{Name: "CLAUDE_MEM_RUNTIME", Value: cfg.Runtime},
		{Name: "CLAUDE_MEM_SERVER_BETA_URL", Value: cfg.ServerURL},
	}
	// The bootstrap result keys match the field names the entrypoint
	// expects in env-var form (api_key → CLAUDE_MEM_SERVER_BETA_API_KEY,
	// etc.). We map them here rather than asking the entrypoint to do
	// case conversion in shell.
	if v := cached["api_key"]; v != "" {
		envs = append(envs, docker.EnvVar{Name: "CLAUDE_MEM_SERVER_BETA_API_KEY", Value: v})
	}
	if v := cached["team_id"]; v != "" {
		envs = append(envs, docker.EnvVar{Name: "CLAUDE_MEM_SERVER_BETA_TEAM_ID", Value: v})
	}
	if v := cached["project_id"]; v != "" {
		envs = append(envs, docker.EnvVar{Name: "CLAUDE_MEM_SERVER_BETA_PROJECT_ID", Value: v})
	}
	return envs
}

// claudeOAuthTokenFile is the conventional host path for storing a
// long-lived Claude OAuth token outside the shell
// environment. Vibrator reads it as a fallback when
// CLAUDE_CODE_OAUTH_TOKEN isn't already exported.
const claudeOAuthTokenFile = ".claude-docker-token"

// readOAuthTokenFile returns the trimmed contents of
// $HOME/.claude-docker-token, or "" on any error (missing file, perms,
// empty contents — all treated identically: "no token to forward").
//
// Whitespace is stripped because users often `echo "tok" > file`
// which adds a trailing newline that confuses Claude's auth.
func readOAuthTokenFile() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(home, claudeOAuthTokenFile))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// buildContainerEnv produces the full set of env vars forwarded into
// the container at `docker run` time. Order of precedence (later wins):
//
//  1. Harness AuthEnvVars (host env values passed through)
//  2. Harness LLMEnvVars (computed from pin.LLM)
//  3. Extension auth.env vars (host env values passed through)
//  4. pin.Env overrides (literal or $NAME indirection from host)
//
// Extensions sit between LLM and pin.Env because:
//   - The harness's own auth is more fundamental than an extension's,
//     so harness AuthEnvVars take precedence when names collide.
//   - pin.Env is the user's explicit per-workspace override and wins
//     over everything else by design.
//
// enabledExts is the resolved list of extensions the user enabled for
// this build. May be nil — in which case the function behaves exactly
// like the pre-extensions implementation. Tests that don't care
// about extension auth pass nil and continue working.
func buildContainerEnv(pin config.Pin, enabledExts []*extensions.Entry) ([]docker.EnvVar, error) {
	h, ok := harness.ByID(pin.Harness)
	if !ok {
		return nil, fmt.Errorf("unknown harness %q", pin.Harness)
	}

	// Materialize into an ordered map so we can deduplicate by name
	// while preserving the precedence rule (later wins).
	final := map[string]string{}

	// 1. Auth env vars — forward host values verbatim. For the
	//    claude-code OAuth token specifically, fall back to a token file
	//    on the host (~/.claude-docker-token) when the env var is unset.
	//    This convention lets users keep the OAuth token in a file
	//    rather than in their shell rc.
	for _, name := range h.AuthEnvVars() {
		if v := os.Getenv(name); v != "" {
			final[name] = v
			continue
		}
		if name == "CLAUDE_CODE_OAUTH_TOKEN" {
			if tok := readOAuthTokenFile(); tok != "" {
				final[name] = tok
			}
		}
	}

	// 2. LLM-derived env vars from pin.LLM.
	if pin.LLM != nil {
		apiKey, err := resolveAPIKey(pin.LLM)
		if err != nil {
			return nil, fmt.Errorf("resolve LLM api key: %w", err)
		}
		for k, v := range h.LLMEnvVars(pin.LLM.Provider, pin.LLM.Model, pin.LLM.BaseURL, apiKey) {
			final[k] = v
		}
	}

	// 3. Extension auth.env vars — forward host values verbatim.
	//    Silent when unset: the wizard's [token: $X] badge is the
	//    user-facing prompt; failing the launch here would block
	//    users who chose an alternative auth path (OAuth, ambient
	//    workload identity, etc.).
	//
	//    Skip names the harness AuthEnvVars or LLMEnvVars already
	//    populated — those are more fundamental and shouldn't be
	//    silently overwritten by an extension's hint.
	for _, e := range enabledExts {
		if e.Auth == nil || e.Auth.Env == "" {
			continue
		}
		name := e.Auth.Env
		if _, already := final[name]; already {
			continue
		}
		if v := os.Getenv(name); v != "" {
			final[name] = v
		}
	}

	// 4. Identity override. When [identity] is set, force git's authoring
	//    identity via the GIT_*/EMAIL env vars (git prefers these over any
	//    config, so commits use the alias regardless of the mounted or
	//    in-container gitconfig) and hand the alias to the entrypoint via
	//    VIBRATOR_IDENTITY_* so it can also rewrite oauthAccount in
	//    ~/.claude.json. Emitted before pin.Env so a power user can still
	//    override an individual var explicitly.
	if id := pin.Identity; id != nil {
		if id.Email != "" {
			final["GIT_AUTHOR_EMAIL"] = id.Email
			final["GIT_COMMITTER_EMAIL"] = id.Email
			final["EMAIL"] = id.Email
			final["VIBRATOR_IDENTITY_EMAIL"] = id.Email
		}
		if id.Name != "" {
			final["GIT_AUTHOR_NAME"] = id.Name
			final["GIT_COMMITTER_NAME"] = id.Name
			final["VIBRATOR_IDENTITY_NAME"] = id.Name
		}
	}

	// 5. pin.Env overrides. Values of the form "$NAME" are resolved
	//    against the host's environment; literal values pass through.
	for k, v := range pin.Env {
		if strings.HasPrefix(v, "$") {
			final[k] = os.Getenv(strings.TrimPrefix(v, "$"))
		} else {
			final[k] = v
		}
	}

	// 6. Per-integration hosting mode. The container's claude-exec wrapper
	//    reads VIBRATOR_INTEGRATION_MODE_<UPPERID> to decide between the
	//    host server (http) and a container-local fallback (stdio). Only
	//    explicit choices are forwarded; an absent var means "auto" in the
	//    wrapper, so we don't need to emit the default.
	for id, mode := range pin.Integrations {
		final[integrationModeEnvVar(id)] = mode
	}

	// Convert to sorted []docker.EnvVar for stable output (matters in
	// tests and when debugging exact `docker run` arg lines).
	names := make([]string, 0, len(final))
	for n := range final {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]docker.EnvVar, 0, len(final))
	for _, n := range names {
		out = append(out, docker.EnvVar{Name: n, Value: final[n]})
	}
	return out, nil
}

// integrationModeEnvVar maps an integration id to the env var name that
// carries its hosting mode into the container. The id is upper-cased and
// any character that isn't a letter or digit becomes '_' so the result is
// always a valid shell identifier (e.g. "claude-mem" → ...MODE_CLAUDE_MEM).
func integrationModeEnvVar(id string) string {
	var b strings.Builder
	b.WriteString("VIBRATOR_INTEGRATION_MODE_")
	for _, r := range strings.ToUpper(id) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

// resolveAPIKey extracts the credential the LLM provider expects.
// Precedence:
//
//  1. pin.LLM.Auth.Value — pasted-into-wizard literal.
//  2. $pin.LLM.Auth.Env — host environment variable name.
//  3. "" — only valid for local providers (ollama, lmstudio).
//
// Returns ("", nil) for local providers. Returns an error when a cloud
// provider has neither path populated.
func resolveAPIKey(spec *config.LLMSpec) (string, error) {
	switch spec.Provider {
	case "ollama", "lmstudio":
		return "", nil
	}
	if spec.Auth == nil {
		return "", fmt.Errorf("provider %q requires credentials but [llm.auth] is missing", spec.Provider)
	}
	if spec.Auth.Value != "" {
		return spec.Auth.Value, nil
	}
	if spec.Auth.Env != "" {
		v := os.Getenv(spec.Auth.Env)
		if v == "" {
			return "", fmt.Errorf("env var $%s is unset on the host", spec.Auth.Env)
		}
		return v, nil
	}
	return "", fmt.Errorf("provider %q has no credential configured", spec.Provider)
}
