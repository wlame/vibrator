// Package opencode implements the OpenCode harness (formerly SST, now anomalyco/opencode).
package opencode

import (
	"fmt"

	"github.com/wlame/vibrator/internal/harness"
	"github.com/wlame/vibrator/internal/pinned"
)

const ID = "opencode"

type opencode struct{}

func New() harness.Harness { return opencode{} }

func (opencode) ID() string   { return ID }
func (opencode) Name() string { return "OpenCode" }

func (opencode) Dockerfile() string {
	d, ok := pinned.ByName("opencode")
	if !ok {
		panic("pinned: opencode missing from the dependency table")
	}
	amd, _ := d.Checksum("amd64")
	arm, _ := d.Checksum("arm64")

	// OpenCode publishes a prebuilt binary per-arch on GitHub Releases.
	// Pin to a recent stable version to avoid surprise breakage; bump in
	// the same PR as an extensions refresh. The project moved from
	// sst/opencode to anomalyco/opencode in 2026 and renamed its release
	// assets (x86_64/aarch64 → x64/arm64); pin the canonical repo — the
	// old sst URLs only resolve through a repo redirect that breaks if
	// that name is ever re-registered.
	//
	// Download is verified against a hardcoded checksum (see
	// internal/pinned) before extraction — previously a plain
	// curl-to-tarball with no integrity check. internal/harness packages
	// can't import internal/dockerfile (dockerfile already imports
	// internal/harness transitively via internal/harness/all in tests,
	// so the reverse import would cycle) or internal/feature's
	// unexported mustFetchVerifyBlock, so this mirrors claudecode.go's
	// pattern instead: look the dependency up directly and inline the
	// same download-verify shell fragment.
	//
	// Unlike every other pinned entry, upstream publishes no checksum
	// file for these release tarballs — see the provenance comment on
	// the "opencode" entry in internal/pinned/deps.go.
	//
	// This RUN executes in Stage 3 (harness install), which runs as the
	// unprivileged user — the USER switch already happened at the end
	// of Stage 2 (see claudecode.go's Dockerfile comment). The curl/tar
	// steps write into $HOME (the WORKDIR), which the user owns, but
	// landing the binary in /usr/local/bin needs root: NOPASSWD sudo is
	// granted to the user in the user-creation block, same as
	// claudecode.go's sudo'd symlink.
	return fmt.Sprintf(`RUN ARCH=$(dpkg --print-architecture) && \
    OPENCODE_VERSION=%[1]q && \
    if [ "$ARCH" = "amd64" ]; then OC_ARCH="x64"; SUM=%[2]q; else OC_ARCH="arm64"; SUM=%[3]q; fi && \
    curl -fsSL --retry 3 --retry-delay 5 \
      "https://github.com/anomalyco/opencode/releases/download/v${OPENCODE_VERSION}/opencode-linux-${OC_ARCH}.tar.gz" \
      -o opencode.tar.gz && \
    echo "${SUM}  opencode.tar.gz" | sha256sum -c - && \
    tar -xzf opencode.tar.gz opencode && \
    sudo mv opencode /usr/local/bin/ && sudo chmod +x /usr/local/bin/opencode && \
    rm opencode.tar.gz && \
    opencode --version`, d.Version, amd, arm)
}

func (opencode) AuthEnvVars() []string {
	// OpenCode is BYO-provider. The provider key the user has set on the
	// host determines which model gets used. Forward all common ones; the
	// in-container /connect flow handles OAuth-based providers (GitHub
	// Copilot, ChatGPT Plus, etc.) via ~/.local/share/opencode/auth.json
	// which is mounted RW from the host.
	return []string{
		"ANTHROPIC_API_KEY",
		"OPENAI_API_KEY",
		"GEMINI_API_KEY",
		"GROQ_API_KEY",
		"OPENROUTER_API_KEY",
		"DEEPSEEK_API_KEY",
	}
}

func (opencode) RequiredFeatures() []string {
	// Self-contained binary — no host runtime needed.
	return nil
}

// HostMounts wires the host's OpenCode state into the container. OpenCode
// splits its state across two XDG locations; these descriptors name the
// exact paths:
//
//   - ~/.local/share/opencode/auth.json (the OAuth/credential store the
//     hostprobe uses as the primary "is it installed?" signal) is mounted
//     READ-WRITE so a `/connect` login inside the container persists back.
//   - ~/.config/opencode (user config: config.json, agents, themes, …) is
//     mounted READ-ONLY to the ~/.config/opencode.host SIDECAR, not over
//     the real config dir — mounting it there would shadow the artifacts
//     vibrator's extensions baked at build time (MCPs in config.json,
//     agent/*.md, themes/*.json, tui.json). At container startup,
//     opencode-materialize.sh (entrypoint-gated) seeds the real config
//     dir from the baked snapshot, copies the sidecar's files over it
//     (host wins per-file), and jq-deep-merges config.json/tui.json
//     (host wins per-key) so host settings and baked extensions coexist.
//     The container's ~/.config/opencode is a plain writable copy — in-
//     container writes never reach the host, preserving the invariant the
//     old read-only direct mount protected.
func (opencode) HostMounts(_ harness.HostMountContext) []harness.HostMount {
	return []harness.HostMount{
		{HostRel: ".local/share/opencode/auth.json", ContainerRel: ".local/share/opencode/auth.json", ReadOnly: false, Kind: harness.MountFileIfExists},
		// config dir → .host sidecar (see the doc comment above).
		{HostRel: ".config/opencode", ContainerRel: ".config/opencode.host", ReadOnly: true, Kind: harness.MountDirIfExists},
		// Message/session storage — MountDirEnsure for cross-recreation
		// history persistence (parity with claude-code). Confirmed via
		// documented OpenCode storage layout (message/, part/, session/,
		// session_diff/ subdirs under this path): see
		// https://deepwiki.com/sst/opencode/2.9-storage-and-database.
		{HostRel: ".local/share/opencode/storage", ContainerRel: ".local/share/opencode/storage", Kind: harness.MountDirEnsure},
	}
}

// SupportsLLMProvider returns true — OpenCode is BYO-provider across
// ~75+ providers (Anthropic, OpenAI, Gemini, Groq, OpenRouter,
// DeepSeek, and any OpenAI-compatible endpoint).
func (opencode) SupportsLLMProvider() bool { return true }

// LLMEnvVars maps the LLM choice into OpenCode's provider env vars.
// OpenCode looks at provider-specific env vars (ANTHROPIC_API_KEY,
// OPENAI_API_KEY, etc.); it doesn't have a single unified pair like
// Codex's OPENAI_API_KEY+OPENAI_BASE_URL. The mapping below mirrors
// OpenCode's documented conventions as of May 2026.
//
// LaunchCommand returns the argv for OpenCode's TUI. `opencode` (no
// args) opens the agent in the current workspace.
func (opencode) LaunchCommand() []string { return []string{"opencode"} }

// ExtraDirArgs returns nil: this harness has no flag to add extra roots,
// so vibrator just notifies the user of the mounted paths.
func (opencode) ExtraDirArgs([]string) []string { return nil }

// UpdateCommand returns the argv for upgrading OpenCode in place.
// OpenCode is installed from a GitHub Releases tarball (see
// Dockerfile), but the binary has a built-in `opencode upgrade`
// subcommand that re-downloads the newest tarball into
// /usr/local/bin/opencode.
func (opencode) UpdateCommand() []string { return []string{"opencode", "upgrade"} }

// LLMEnvVars maps the LLM choice into OpenCode's provider env vars.
// OpenCode looks at provider-specific env vars (ANTHROPIC_API_KEY,
// OPENAI_API_KEY, GEMINI_API_KEY, …); it doesn't have a single unified
// pair like Codex's OPENAI_API_KEY+OPENAI_BASE_URL. The mapping below
// mirrors OpenCode's documented conventions.
//
// For local providers, OpenCode uses its custom-provider config in
// ~/.config/opencode/opencode.json (NOT env vars). We set the
// OpenAI-compat pair as a hint — power users still need the matching
// opencode.json snippet for provider-specific behavior.
func (opencode) LLMEnvVars(provider, _, baseURL, apiKey string) map[string]string {
	env := map[string]string{}
	switch provider {
	case "":
		return env
	case "openai", "openai-compat":
		if apiKey != "" {
			env["OPENAI_API_KEY"] = apiKey
		}
		if baseURL != "" {
			env["OPENAI_BASE_URL"] = baseURL
		}
	case "anthropic":
		if apiKey != "" {
			env["ANTHROPIC_API_KEY"] = apiKey
		}
	case "gemini":
		// OpenCode reads these provider-specific keys natively (they're
		// declared in AuthEnvVars). Map the resolved key here too so a
		// .vb that pins one of these providers injects the credential —
		// without these cases the key would only reach the container
		// when the matching var happens to be exported on the host.
		if apiKey != "" {
			env["GEMINI_API_KEY"] = apiKey
		}
	case "groq":
		if apiKey != "" {
			env["GROQ_API_KEY"] = apiKey
		}
	case "openrouter":
		if apiKey != "" {
			env["OPENROUTER_API_KEY"] = apiKey
		}
	case "deepseek":
		if apiKey != "" {
			env["DEEPSEEK_API_KEY"] = apiKey
		}
	case "ollama":
		env["OPENAI_API_KEY"] = "ollama"
		if baseURL != "" {
			env["OPENAI_BASE_URL"] = baseURL + "/v1"
		}
	case "lmstudio":
		env["OPENAI_API_KEY"] = "lm-studio"
		if baseURL != "" {
			env["OPENAI_BASE_URL"] = baseURL + "/v1"
		}
	}
	return env
}

// PermissionBypassArgs returns nil — OpenCode has no single skip-approvals
// flag as of 2026-07 (checked https://opencode.ai/docs/permissions/). Its
// closest analogue, --auto, only auto-approves requests that aren't
// explicitly denied — it doesn't bypass the sandbox or override deny rules
// the way claude-code's/codex's flags do, so it's not a match for "YOLO
// mode". If upstream ships a true bypass flag, return it here and its
// image gets the YOLO alias for free.
func (opencode) PermissionBypassArgs() []string { return nil }

// LoginFlow returns nil: `vibrate --login` is not wired for OpenCode. Its
// auth is a native `/connect` TUI flow (provider picker + paste-token/OAuth),
// which doesn't match the "run a login command, scrape a printed URL" model.
// Workaround: authenticate on the host (`opencode auth login`) —
// ~/.local/share/opencode/auth.json is mounted read-write, so the container
// picks it up. To enable: verify the in-container flow's exact prompts and
// output against a real account, then return a populated LoginFlow with
// Writeback nil (the mount is rw).
func (opencode) LoginFlow() *harness.LoginFlow { return nil }

func init() {
	harness.Register(New())
}
