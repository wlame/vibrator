package app

// Behaviour lock for the internal/app decomposition.
//
// runContainer assembles a docker.RunSpec from six mount sources, the
// container environment, labels, and the launch command. That RunSpec IS the
// observable output of everything launch.go does. This test snapshots it
// across a matrix of pins and options; any decomposition step that changes a
// byte here changed behaviour.
//
// Regenerate deliberately with `-update-characterize` ONLY when a behaviour
// change is intended. During the decomposition, a diff means a mistake.

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	vibrator "github.com/wlame/vibrator"
	"github.com/wlame/vibrator/internal/config"
	"github.com/wlame/vibrator/internal/docker"
	"github.com/wlame/vibrator/internal/extensions"
	"github.com/wlame/vibrator/internal/mount"
	"github.com/wlame/vibrator/internal/workspace"
)

var updateCharacterize = flag.Bool("update-characterize", false,
	"rewrite the characterization goldens instead of comparing")

// mountsFingerprintPlaceholder replaces the literal value of the
// "vibrator.mounts" label (see normalize's mountsFP parameter).
const mountsFingerprintPlaceholder = "$MOUNTS_FP"

// normalize replaces host-specific and run-specific values with stable
// placeholders so the goldens reproduce on any machine AND across repeated
// runs on the same machine. Keep this list MINIMAL — over-normalizing hides
// the very changes this test exists to catch.
//
// wsDir must be normalized (not just $HOME) because it comes from
// t.TempDir(), which embeds a fresh random directory name on every process
// run. Without this, the workspace volume, WORKSPACE_PATH, WorkingDir, and
// the vibrator.path label would never byte-match a previously recorded
// golden even when nothing behaviourally changed — silently defeating the
// entire point of this test. Replaced before $HOME since on some systems
// TMPDIR lives under the home directory, and wsDir is the more specific
// (longer) path of the two.
//
// This function deliberately does NOT normalize os.Getuid()/os.Getgid():
// runContainer never threads either value into docker.RunSpec (HostUID/
// HostGID only reach dockerfile.BuildSpec, a build-time concern this test
// doesn't exercise), so a $UID/$GID substitution here would never match
// anything and was dead weight — worse, on a host where the decimal UID or
// GID happened to collide with an unrelated number elsewhere in the spec
// (a port, a mount mode, part of a hash), it would silently mangle that
// unrelated value instead of a real host identifier. Confirmed dead by
// checking the DinD case specifically: buildDockerSocketMount's GroupAdd is
// the docker socket's OWNING gid (991 on the machine these goldens were
// generated on), not the test process's os.Getgid() (20) — the two are
// unrelated, so even the one case that emits a raw gid into the spec
// doesn't make use of this substitution.
func normalize(s, wsDir, mountsFP string) string {
	s = strings.ReplaceAll(s, wsDir, "$WSDIR")
	// claude-code's HostMounts (claudecode.encodedProjectDir) derives a
	// projects/<encoded> mount name from the workspace path by replacing
	// "/" with "-". That transformed string no longer contains the literal
	// wsDir substring replaced just above (slashes became dashes), so
	// without this second substitution the mount path would embed
	// t.TempDir()'s fresh random suffix straight into the golden and the
	// test would never byte-match across repeated runs — the same failure
	// mode the wsDir replacement above exists to prevent.
	s = strings.ReplaceAll(s, strings.ReplaceAll(wsDir, "/", "-"), "$WSDIR_ENCODED")
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		s = strings.ReplaceAll(s, home, "$HOME")
	}
	// mount.Fingerprint (labels.go's mountsLabelKey) SHA-256-hashes each
	// resolved mount's absolute Path — which, for the user-mounts case,
	// lives under wsDir (see userMountRO/userMountRW below). Hashing
	// destroys the wsDir substring the replacement above relies on, so a
	// fresh t.TempDir() suffix on every process run would otherwise leak
	// straight into the "vibrator.mounts" label and break byte-matching
	// across runs — mirroring exactly the failure mode wsDir's own
	// normalization exists to prevent, just one hash function removed from
	// being fixable by simple substring replacement. The caller
	// (renderRunSpec) computes the SAME fingerprint independently (calling
	// the exported mount.Fingerprint on the same resolved set), so this
	// substitution always finds and neutralizes it, on any case, any
	// machine, any run.
	if mountsFP != "" {
		s = strings.ReplaceAll(s, mountsFP, mountsFingerprintPlaceholder)
	}
	return s
}

// renderRunSpec serializes a RunSpec deterministically. Stdin/Stdout/Stderr
// are io interfaces and are deliberately excluded — they carry no behaviour
// this refactor can change, and they are not serializable.
//
// mountsFP is this run's expected "vibrator.mounts" label value — the
// caller computes it independently via mount.Fingerprint on the same
// resolved mount set runContainer used — or "" for cases with no
// pin.Mounts. See normalize's mountsFP doc for why this can't be derived
// from wsDir alone.
func renderRunSpec(spec docker.RunSpec, wsDir, mountsFP string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Image:         %s\n", spec.Image)
	fmt.Fprintf(&b, "ContainerName: %s\n", spec.ContainerName)
	fmt.Fprintf(&b, "Hostname:      %s\n", spec.Hostname)
	fmt.Fprintf(&b, "WorkingDir:    %s\n", spec.WorkingDir)
	fmt.Fprintf(&b, "Interactive:   %v\n", spec.Interactive)
	fmt.Fprintf(&b, "Detach:        %v\n", spec.Detach)
	fmt.Fprintf(&b, "Remove:        %v\n", spec.Remove)
	fmt.Fprintf(&b, "Privileged:    %v\n", spec.Privileged)
	fmt.Fprintf(&b, "Init:          %v\n", spec.Init)
	fmt.Fprintf(&b, "Network:       %s\n", spec.Network)
	fmt.Fprintf(&b, "ShmSize:       %s\n", spec.ShmSize)

	writeSorted := func(label string, vals []string) {
		out := append([]string(nil), vals...)
		sort.Strings(out)
		fmt.Fprintf(&b, "%s:\n", label)
		for _, v := range out {
			fmt.Fprintf(&b, "  %s\n", v)
		}
	}
	writeSorted("SecurityOpts", spec.SecurityOpts)
	writeSorted("CapAdd", spec.CapAdd)
	writeSorted("GroupAdd", spec.GroupAdd)
	writeSorted("AddHosts", spec.AddHosts)

	vols := make([]string, 0, len(spec.Volumes))
	for _, v := range spec.Volumes {
		vols = append(vols, v.String())
	}
	writeSorted("Volumes", vols)

	envs := make([]string, 0, len(spec.Env))
	for _, e := range spec.Env {
		envs = append(envs, e.Name+"="+e.Value)
	}
	writeSorted("Env", envs)

	labels := make([]string, 0, len(spec.Labels))
	for k, v := range spec.Labels {
		labels = append(labels, k+"="+v)
	}
	writeSorted("Labels", labels)

	fmt.Fprintf(&b, "Cmd:\n")
	for _, c := range spec.Cmd {
		fmt.Fprintf(&b, "  %s\n", c)
	}
	return normalize(b.String(), wsDir, mountsFP)
}

// buildFixtureHome creates a temp directory seeded with exactly the
// on-disk shape that the five harnesses' HostMounts (claudecode.go,
// codex.go, opencode.go, pi.go, kimicode.go) and internal/volumeset's
// buildOptionalMounts probe for under $HOME. TestCharacterizeRunSpec
// points $HOME at this directory (see t.Setenv below) instead of the
// developer's real home.
//
// Without this seeding, internal/volumeset's hostMountsToVolumes would
// find almost none of the MountFileIfExists / MountDirIfExists sources on
// a fresh $HOME, the
// RunSpec.Volumes list would collapse to nearly the bare workspace bind,
// and this test would stop covering the mount-assembly logic that
// internal/volumeset (Task 2) is about to refactor — precisely the
// coverage this characterization test exists to protect.
//
// MountDirEnsure sources (session-persist dirs: .claude/{file-history,
// sessions,tasks,paste-cache,projects/<encoded>}, .codex/sessions,
// .local/share/opencode/storage, .pi/agent/sessions, .kimi-code/sessions)
// are deliberately NOT pre-created here — the production code creates
// them on demand, and doing so now lands inside this disposable temp
// directory instead of the developer's real home.
//
// Maintenance note: a harness that gains a new HostMount (or
// internal/volumeset gains a new optional mount) needs a matching fixture
// entry here, or the new mount will silently never fire in this test.
func buildFixtureHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()

	mustDir := func(rel string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(home, rel), 0o755); err != nil {
			t.Fatalf("fixture home: mkdir %s: %v", rel, err)
		}
	}
	mustFile := func(rel string) {
		t.Helper()
		full := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("fixture home: mkdir for %s: %v", rel, err)
		}
		if err := os.WriteFile(full, []byte("{}"), 0o644); err != nil {
			t.Fatalf("fixture home: write %s: %v", rel, err)
		}
	}

	// claude-code (claudecode.go HostMounts D1-D4): MountFileIfExists /
	// MountDirIfExists sources only.
	mustFile(".claude.json")
	mustFile(".claude/settings.json")
	mustDir(".claude/rules")
	mustDir(".claude/hooks")

	// codex (codex.go HostMounts): auth.json + config.toml are
	// MountFileIfExists; agents/ is MountDirIfExists.
	mustFile(".codex/auth.json")
	mustFile(".codex/config.toml")
	mustDir(".codex/agents")

	// opencode (opencode.go HostMounts): auth.json is MountFileIfExists;
	// the config dir is MountDirIfExists.
	mustFile(".local/share/opencode/auth.json")
	mustDir(".config/opencode")

	// pi (pi.go HostMounts): the whole ~/.pi tree mounts as a read-only
	// sidecar whenever the directory exists (MountDirIfExists); agent/
	// auth.json is a separate MountFileIfExists probe. Creating the file
	// also brings .pi and .pi/agent into existence as directories.
	mustFile(".pi/agent/auth.json")

	// kimi-code (kimicode.go HostMounts): same whole-tree sidecar shape
	// as pi (MountDirIfExists), no separate file probe.
	mustDir(".kimi-code")

	// internal/volumeset's buildOptionalMounts: D6 AWS credentials
	// passthrough (directory) and D6b global gitconfig passthrough (regular
	// file; suppressed only by the with-identity case's [identity] block).
	mustDir(".aws")
	mustFile(".gitconfig")

	return home
}

// scrubbedCredentialEnvVars is every env var name any registered harness's
// AuthEnvVars() reads via os.Getenv (see internal/containerenv's
// buildContainerEnv), unioned across internal/harness/{claudecode,codex,
// opencode,pi,kimicode}. buildContainerEnv forwards whichever of these
// happen to be set on the machine running the
// test VERBATIM into the captured RunSpec — so without scrubbing them, a
// developer machine (or CI runner) with e.g. ANTHROPIC_API_KEY exported gets
// a golden comparison that embeds a real credential, and running
// -update-characterize on such a machine would commit that credential into
// internal/app/testdata/characterize/*.golden. t.Setenv-ing every one of
// these to "" per subtest closes that hole and makes the goldens reproduce
// identically regardless of the host's ambient environment.
//
// MAINTENANCE: a harness that adds a new entry to its AuthEnvVars() needs a
// matching entry in this list, or that var's ambient host value leaks into
// the golden the same way ANTHROPIC_API_KEY used to. kimicode.AuthEnvVars()
// returns nil (see kimicode.go) and is not a source of any entry here.
var scrubbedCredentialEnvVars = []string{
	"ANTHROPIC_API_KEY",       // claudecode, opencode, pi
	"CLAUDE_CODE_OAUTH_TOKEN", // claudecode
	"OPENAI_API_KEY",          // opencode, pi, codex
	"GEMINI_API_KEY",          // opencode, pi
	"GROQ_API_KEY",            // opencode, pi
	"OPENROUTER_API_KEY",      // opencode, pi
	"DEEPSEEK_API_KEY",        // opencode, pi
	"XAI_API_KEY",             // pi
	"HF_TOKEN",                // pi
}

func TestCharacterizeRunSpec(t *testing.T) {
	wsDir := t.TempDir()
	fixtureHome := buildFixtureHome(t)

	// Fixture directories for the user-mounts case (b): internal/volumeset's
	// mountVolumes, MountDirs, and Announce are otherwise never exercised
	// (see case "claude-code-with-user-mounts" below) because no case sets
	// pin.Mounts. mount.ResolveAll requires each entry to already exist as
	// a directory, so these must be created before the case referencing
	// them runs. Nested under wsDir (not a separate t.TempDir()) so the
	// existing wsDir normalization in normalize() covers them too — a
	// second independent t.TempDir() would embed its own fresh random
	// suffix that nothing here strips out, breaking cross-run reproducibility.
	userMountRO := filepath.Join(wsDir, "extra-mount-ro")
	userMountRW := filepath.Join(wsDir, "extra-mount-rw")
	for _, d := range []string{userMountRO, userMountRW} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("user-mount fixture: mkdir %s: %v", d, err)
		}
	}

	// Loaded once (not per-case) so filtering pin.Extensions into
	// []*extensions.Entry for runContainer's enabledExts parameter is cheap
	// for every case, not just the one that sets pin.Extensions.
	allExts, err := extensions.LoadAll(vibrator.ExtensionsFS)
	if err != nil {
		t.Fatalf("load embedded extensions: %v", err)
	}

	cases := []struct {
		name string
		pin  config.Pin
		opts Options
		// extraEnv sets additional host env vars (via t.Setenv) this case's
		// coverage depends on — e.g. an extension's declared auth.env, or
		// the host var a pin.Env "$NAME" indirection resolves against.
		// Applied after the credential scrub, so a name here always wins.
		extraEnv map[string]string
	}{
		{
			name: "claude-code-minimal",
			pin:  config.Pin{Harness: "claude-code", Profile: "minimal", Shell: "zsh"},
			opts: Options{},
		},
		{
			name: "claude-code-full-noyolo",
			pin:  config.Pin{Harness: "claude-code", Profile: "full", Shell: "zsh"},
			opts: Options{NoYolo: true},
		},
		{
			name: "codex-backend-dind",
			pin:  config.Pin{Harness: "codex", Profile: "backend", Shell: "bash"},
			opts: Options{DinD: true},
		},
		{
			name: "claude-code-with-identity",
			pin: config.Pin{
				Harness:  "claude-code",
				Profile:  "full",
				Shell:    "zsh",
				Identity: &config.Identity{Name: "Alias", Email: "alias@example.com"},
			},
			opts: Options{},
		},
		{
			// brave-search is included specifically because it declares
			// `auth.env: BRAVE_API_KEY` in extensions/claude-code/brave-search.md
			// — serena and context7 alone left buildContainerEnv's
			// extension-auth-env forwarding loop dead code, since enabledExts
			// was always passed as nil regardless of pin.Extensions (see the
			// runContainer call below, which now derives enabledExts from
			// allExts instead of hardcoding nil). BAZ's "$..." value exercises
			// the pin.Env host-indirection branch (FOO alone only covered the
			// literal-value branch).
			name: "claude-code-with-env-and-extensions",
			pin: config.Pin{
				Harness:    "claude-code",
				Profile:    "full",
				Shell:      "zsh",
				Extensions: []string{"serena", "context7", "brave-search"},
				Env: map[string]string{
					"FOO": "bar",
					"BAZ": "$VIBRATOR_TEST_HOST_INDIRECT",
				},
			},
			opts: Options{},
			extraEnv: map[string]string{
				"BRAVE_API_KEY":               "brave-test-fake-key",
				"VIBRATOR_TEST_HOST_INDIRECT": "host-indirect-value",
			},
		},
		{
			name: "opencode-frontend",
			pin:  config.Pin{Harness: "opencode", Profile: "frontend", Shell: "bash"},
			opts: Options{},
		},
		{
			name: "pi-full",
			pin:  config.Pin{Harness: "pi", Profile: "full", Shell: "zsh"},
			opts: Options{},
		},
		{
			name: "kimi-code-minimal",
			pin:  config.Pin{Harness: "kimi-code", Profile: "minimal", Shell: "zsh"},
			opts: Options{},
		},
		{
			// (a) LoginMode is structurally different from every other case:
			// Detach:true, Cmd:["sleep","infinity"], no Interactive — see the
			// `if opts.LoginMode` branch in runContainer (launch.go). Every
			// other case leaves LoginMode at its zero value (false), so
			// without this case that entire branch was exercised by nothing —
			// a planted change inside it would pass all 8 original subtests.
			// claude-code is used because it's the harness with a non-nil
			// LoginFlow, matching how --login is actually gated in practice.
			name: "claude-code-login-mode",
			pin:  config.Pin{Harness: "claude-code", Profile: "minimal", Shell: "zsh"},
			opts: Options{LoginMode: true},
		},
		{
			// (b) User mounts (pin.Mounts / --mount) had zero coverage: no
			// other case sets pin.Mounts, so internal/volumeset's mountVolumes,
			// MountDirs, Announce, and HarnessAutoAddsDirs only ever ran the
			// empty-slice path. claude-code is used (not codex/opencode/pi)
			// because it's the only harness whose ExtraDirArgs actually
			// returns `--add-dir <path>` args (see claudecode.go) —
			// HarnessAutoAddsDirs is true here, exercising the Cmd-argv side
			// of the mount plumbing too, not just the Volumes side. One :ro
			// and one :rw entry cover both ReadOnly branches of
			// mount.Resolved.
			name: "claude-code-with-user-mounts",
			pin: config.Pin{
				Harness: "claude-code",
				Profile: "full",
				Shell:   "zsh",
				Mounts:  []string{userMountRO + ":ro", userMountRW + ":rw"},
			},
			opts: Options{},
		},
		{
			// (c) pin.LLM had zero coverage: resolveAPIKey and every
			// harness's LLMEnvVars were never exercised. codex is a
			// provider-agnostic harness (SupportsLLMProvider() == true).
			// ollama needs no credential (resolveAPIKey short-circuits to
			// ("", nil) for local providers — see internal/containerenv's
			// resolveAPIKey), so this case
			// covers the LLM plumbing without involving any secret-shaped
			// value. BaseURL is set so codex.LLMEnvVars' baseURL-present
			// branch (OPENAI_BASE_URL = baseURL + "/v1") is covered too, not
			// just the local-provider api-key branch.
			name: "codex-with-llm-ollama",
			pin: config.Pin{
				Harness: "codex",
				Profile: "backend",
				Shell:   "bash",
				LLM: &config.LLMSpec{
					Provider: "ollama",
					Model:    "qwen2.5-coder:7b",
					BaseURL:  "http://host.docker.internal:11434",
				},
			},
			opts: Options{},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Point $HOME at the deterministic fixture built above instead
			// of the developer's real home — see buildFixtureHome. Set per
			// subtest (not once for the whole test) because t.Setenv scopes
			// to the T it's called on; this test never calls t.Parallel(),
			// so overriding here is safe and auto-restores when this
			// subtest returns.
			t.Setenv("HOME", fixtureHome)

			// Scrub every credential env var a harness's AuthEnvVars() might
			// read (see scrubbedCredentialEnvVars) to a fixed, empty value —
			// CRITICAL: without this, buildContainerEnv forwards whatever
			// ANTHROPIC_API_KEY/OPENAI_API_KEY/etc. happen to be exported on
			// the machine running this test VERBATIM into the captured
			// RunSpec (see AuthEnvVars' os.Getenv calls in
			// internal/harness/*/*.go), so a developer with a real key
			// exported gets a spurious failure at best and, if they then run
			// -update-characterize, a live credential committed into
			// internal/app/testdata/characterize/*.golden at worst.
			//
			// MAINTENANCE: a harness gaining a new auth env var needs a
			// matching entry in scrubbedCredentialEnvVars, or the same leak
			// reopens for that var.
			for _, name := range scrubbedCredentialEnvVars {
				t.Setenv(name, "")
			}
			// $DOCKER_HOST is read directly by internal/volumeset's
			// buildDockerSocketMount on the DinD case, so a developer with it
			// set to a custom socket path gets a different codex-backend-dind golden.
			// Fixed to empty alongside the credential scrub above so that
			// case's Volumes/GroupAdd only ever reflect this test's own
			// probing of the (also-redirected) $HOME, not an arbitrary host
			// override.
			t.Setenv("DOCKER_HOST", "")
			// Case-specific host env this case's coverage depends on (an
			// extension's auth.env, or a pin.Env "$NAME" indirection
			// target) — applied last so it always wins over the blanket
			// scrub above.
			for name, val := range tc.extraEnv {
				t.Setenv(name, val)
			}

			// Resolve pin.Extensions into the []*extensions.Entry shape
			// runContainer expects for enabledExts — mirrors how the real
			// CLI resolves enabled extensions before calling runContainer
			// (see app.go). Every case previously passed a hardcoded nil
			// here regardless of pin.Extensions, which left
			// internal/containerenv's buildContainerEnv extension-auth-env
			// forwarding loop dead code even in the one case that set
			// pin.Extensions.
			var enabledExts []*extensions.Entry
			for _, id := range tc.pin.Extensions {
				e, ok := allExts[tc.pin.Harness+"/"+id]
				if !ok {
					t.Fatalf("extensions fixture: %s/%s not found in embedded catalogue", tc.pin.Harness, id)
				}
				enabledExts = append(enabledExts, e)
			}

			// Independently compute the "vibrator.mounts" label value
			// runContainer will derive from tc.pin.Mounts — see
			// renderRunSpec's mountsFP doc and normalize's matching comment
			// for why this can't be recovered by string substitution alone.
			var mountsFP string
			if len(tc.pin.Mounts) > 0 {
				resolved, err := mount.ResolveAll(tc.pin.Mounts, wsDir)
				if err != nil {
					t.Fatalf("resolve mounts for fingerprint: %v", err)
				}
				mountsFP = mount.Fingerprint(resolved)
			}

			var captured docker.RunSpec
			seen := false
			dc := &docker.Mock{
				RunHandler: func(_ context.Context, spec docker.RunSpec) error {
					captured = spec
					seen = true
					return nil
				},
			}

			opts := tc.opts
			opts.Stdout = os.Stdout
			opts.Stderr = os.Stderr
			opts.Stdin = strings.NewReader("")
			// Fix the container username instead of letting
			// containeruser.Resolve fall through to HostUsername() (the real
			// OS user running the test). internal/volumeset's
			// hostMountsToVolumes/buildOptionalMounts build the
			// container-side mount path as "/home/" + that username, so
			// leaving it derived would embed the real machine's identity in
			// the golden — on the developer's own box it happens to read
			// back as $HOME (coincidentally matching os.UserHomeDir()'s
			// basename), but on any other box/CI user it wouldn't, breaking
			// exactly the cross-machine reproducibility this test needs.
			opts.Username = "vibrator-test"

			ws := workspace.Spec{
				Harness: tc.pin.Harness,
				Profile: tc.pin.Profile,
				Shell:   tc.pin.Shell,
			}

			if err := runContainer(context.Background(), dc,
				"img:tag", "ctr", wsDir, ws, tc.pin, enabledExts, opts); err != nil {
				t.Fatalf("runContainer: %v", err)
			}
			if !seen {
				t.Fatal("RunHandler never fired — no RunSpec was assembled")
			}

			got := renderRunSpec(captured, wsDir, mountsFP)
			goldPath := filepath.Join("testdata", "characterize", tc.name+".golden")

			if *updateCharacterize {
				if err := os.MkdirAll(filepath.Dir(goldPath), 0o755); err != nil {
					t.Fatalf("mkdir: %v", err)
				}
				if err := os.WriteFile(goldPath, []byte(got), 0o644); err != nil {
					t.Fatalf("write golden: %v", err)
				}
				return
			}

			want, err := os.ReadFile(goldPath)
			if err != nil {
				t.Fatalf("read golden %s: %v (run `go test ./internal/app/ -run TestCharacterizeRunSpec -update-characterize` to create)", goldPath, err)
			}
			if got != string(want) {
				t.Errorf("RunSpec changed.\n--- want ---\n%s\n--- got ---\n%s", want, got)
			}
		})
	}
}

// renderRunSpecFields lists every docker.RunSpec field renderRunSpec
// serializes today (mirrors the field list in renderRunSpec itself — keep
// the two in lockstep). TestRenderRunSpecCoversAllFields checks this list
// against the live struct via reflection so a new field can't silently slip
// past the characterization goldens uncovered.
var renderRunSpecFields = map[string]bool{
	"Image":         true,
	"ContainerName": true,
	"Interactive":   true,
	"Detach":        true,
	"Remove":        true,
	"Network":       true,
	"Privileged":    true,
	"Init":          true,
	"ShmSize":       true,
	"SecurityOpts":  true,
	"CapAdd":        true,
	"GroupAdd":      true,
	"AddHosts":      true,
	"Volumes":       true,
	"Env":           true,
	"Labels":        true,
	"WorkingDir":    true,
	"Hostname":      true,
	"Cmd":           true,
}

// renderRunSpecExemptFields are docker.RunSpec fields renderRunSpec
// deliberately does NOT serialize: Stdin/Stdout/Stderr are io interfaces,
// not comparable/serializable request data, and carry no behaviour a
// decomposition refactor could change (see renderRunSpec's doc comment).
var renderRunSpecExemptFields = map[string]bool{
	"Stdin":  true,
	"Stdout": true,
	"Stderr": true,
}

// TestRenderRunSpecCoversAllFields guards the characterization goldens
// against silent staleness. renderRunSpec hand-lists the docker.RunSpec
// fields it serializes; it's complete today, but nothing stops
// docker.RunSpec from growing a field renderRunSpec never learns to print —
// the goldens would then keep passing while quietly no longer covering that
// field. This test walks docker.RunSpec via reflection and fails, naming
// the field, whenever one is neither rendered nor explicitly exempted.
func TestRenderRunSpecCoversAllFields(t *testing.T) {
	typ := reflect.TypeOf(docker.RunSpec{})
	for i := 0; i < typ.NumField(); i++ {
		name := typ.Field(i).Name
		if renderRunSpecFields[name] || renderRunSpecExemptFields[name] {
			continue
		}
		t.Errorf("docker.RunSpec gained field %q, which renderRunSpec does not serialize and "+
			"this test does not exempt — add it to renderRunSpec (and renderRunSpecFields or "+
			"renderRunSpecExemptFields above) in internal/app/characterize_test.go so the "+
			"characterization goldens actually cover it", name)
	}
}
