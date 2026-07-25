// Package kimicode implements the Kimi Code CLI harness (MoonshotAI/kimi-code).
package kimicode

import (
	"fmt"

	"github.com/wlame/vibrator/internal/harness"
	"github.com/wlame/vibrator/internal/pinned"
)

const ID = "kimi-code"

type kimicode struct{}

func New() harness.Harness { return kimicode{} }

func (kimicode) ID() string   { return ID }
func (kimicode) Name() string { return "Kimi Code CLI" }

func (kimicode) Dockerfile() string {
	// Kimi Code ships as the @moonshot-ai/kimi-code npm package with a `kimi`
	// binary. RequiredFeatures pulls in node. npm verifies package integrity
	// against the registry itself, so an exact version spec (from
	// internal/pinned) is sufficient — no separate checksum.
	//
	// Pinned to a verified release so image builds are reproducible;
	// UpdateCommand tracks @latest so `vibrate update` can advance past the
	// pin in place. `kimi --version` runs WITHOUT a `|| true` fallthrough on
	// purpose: if the install produces no working `kimi` binary the build
	// must fail here rather than bake a broken image that only errors when
	// the user launches — matching claude-code, codex, and pi.
	d, ok := pinned.ByName("@moonshot-ai/kimi-code")
	if !ok {
		panic("pinned: @moonshot-ai/kimi-code missing from the dependency table")
	}
	return fmt.Sprintf(`RUN npm install -g %s \
 && kimi --version`, d.NPMSpec())
}

// AuthEnvVars returns an empty list: Kimi Code does NOT read credentials from
// shell environment variables. Auth is either an OAuth device-code login
// (`/login` in the TUI) or a Moonshot Platform API key written into
// ~/.kimi-code/config.toml. Both persist through the host ~/.kimi-code tree
// (mounted as a sidecar, see HostMounts), so there is nothing to forward via
// `docker run -e`. The only shell-read channel Kimi documents is the
// KIMI_MODEL_* family, which is a model-override mechanism rather than auth
// and is out of scope here.
func (kimicode) AuthEnvVars() []string { return nil }

func (kimicode) RequiredFeatures() []string {
	// `npm install -g` is the install path, and the binary runs on node.
	return []string{"node"}
}

// HostMounts wires the host's ~/.kimi-code state into the container. Kimi Code
// keeps EVERYTHING under one tree (~/.kimi-code/: config.toml, mcp.json,
// sessions/, session_index.jsonl, OAuth credentials, logs, update cache),
// which vibrator's extensions also bake into at image build. A direct mount
// over ~/.kimi-code would therefore shadow every baked artifact (e.g. an
// extension's MCP server in mcp.json), so the host tree mounts as a READ-ONLY
// SIDECAR at ~/.kimi-code.host instead — the same shape as pi's ~/.pi.host.
//
// At container startup kimicode-materialize.sh (entrypoint-gated) copies the
// baked snapshot over ~/.kimi-code, copies the sidecar's files over that
// (host wins per-file), and replays vibrator's baked MCP servers on top via
// `kimi mcp add` (so an extension MCP survives a host mcp.json seed — the same
// trick codex uses with `codex mcp add`).
//
// sessions/ keeps read-write behavior via a granular MountDirEnsure mount so
// history survives container recreation (parity with codex/opencode/pi session
// mounts). The materializer never writes through it (the seed copies exclude
// it), so the host tree outside sessions is untouchable by the container.
//
// NOTE: in-container OAuth logins do NOT persist back to the host in this v1
// (the sidecar is read-only and the exact credential filename under
// ~/.kimi-code is unverified). Recommended flow: run `kimi` and `/login` on
// the HOST once; the resulting credentials seed into the container read-only.
// To enable write-back later, add a granular read-write MountFileIfExists for
// the verified credential path, mirroring codex's auth.json carve-out.
func (kimicode) HostMounts(_ harness.HostMountContext) []harness.HostMount {
	return []harness.HostMount{
		{HostRel: ".kimi-code", ContainerRel: ".kimi-code.host", ReadOnly: true, Kind: harness.MountDirIfExists},
		{HostRel: ".kimi-code/sessions", ContainerRel: ".kimi-code/sessions", Kind: harness.MountDirEnsure},
	}
}

// SupportsLLMProvider returns true — Kimi Code defaults to Moonshot AI's Kimi
// models but can be pointed at Anthropic, OpenAI, Google, or any
// OpenAI-compatible provider by configuring ~/.kimi-code/config.toml.
func (kimicode) SupportsLLMProvider() bool { return true }

// LaunchCommand returns the argv for the Kimi Code CLI. `kimi` (no args)
// opens the interactive agent in the current workspace.
func (kimicode) LaunchCommand() []string { return []string{"kimi"} }

// ExtraDirArgs returns nil: this harness has no flag to add extra roots,
// so vibrator just notifies the user of the mounted paths.
func (kimicode) ExtraDirArgs([]string) []string { return nil }

// UpdateCommand returns the argv for upgrading Kimi Code in place. It's an
// npm package (see Dockerfile); installs pin a verified release while update
// tracks @latest on the same package so the two call sites can never point at
// different packages.
func (kimicode) UpdateCommand() []string {
	return []string{"npm", "install", "-g", "@moonshot-ai/kimi-code@latest"}
}

// LLMEnvVars returns an empty map. Kimi Code is provider-configurable, but it
// does NOT read provider credentials or base URLs from shell environment
// variables (see AuthEnvVars) — providers are declared in
// ~/.kimi-code/config.toml, which reaches the container through the host
// sidecar mount. There is therefore no env-var shape to map an LLM choice
// into; the wizard's provider selection is surfaced through config, not env.
func (kimicode) LLMEnvVars(_, _, _, _ string) map[string]string {
	return map[string]string{}
}

// PermissionBypassArgs returns Kimi Code's auto-approve flag. `--yolo` (hidden
// aliases `--yes` / `--auto-approve`) skips human approval for tool calls
// including file writes and shell execution. The container is the blast-radius
// boundary, so vibrator runs with it by default.
func (kimicode) PermissionBypassArgs() []string {
	return []string{"--yolo"}
}

// LoginFlow returns nil: `vibrate --login` is not wired for Kimi Code. Its
// login is an interactive device-code flow entered via `/login` inside the
// TUI, not a non-interactive command with a scrapable URL marker. Workaround:
// authenticate on the host (`kimi`, then `/login`) — the host ~/.kimi-code
// tree seeds the container read-only. To enable: verify the in-container login
// command and its URL/output format against a real account, then return a
// populated LoginFlow (with a Writeback, since the host tree is read-only).
func (kimicode) LoginFlow() *harness.LoginFlow { return nil }

func init() {
	harness.Register(New())
}
