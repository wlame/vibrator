package app

// Behaviour lock for the internal/app decomposition.
//
// runContainer assembles a docker.RunSpec from six mount sources, the
// container environment, labels, and the launch command. That RunSpec IS the
// observable output of everything launch.go does. This test snapshots it
// across a matrix of pins and options; any decomposition step that changes a
// byte here changed behaviour.
//
// Regenerate deliberately with `-update` ONLY when a behaviour change is
// intended. During the decomposition, a diff means a mistake.

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/wlame/vibrator/internal/config"
	"github.com/wlame/vibrator/internal/docker"
	"github.com/wlame/vibrator/internal/workspace"
)

var updateCharacterize = flag.Bool("update-characterize", false,
	"rewrite the characterization goldens instead of comparing")

// normalize replaces host-specific and run-specific values with stable
// placeholders so the goldens reproduce on any machine AND across repeated
// runs on the same machine. Keep this list MINIMAL — over-normalizing hides
// the very changes this test exists to catch.
//
// wsDir must be normalized (not just $HOME/$UID/$GID) because it comes from
// t.TempDir(), which embeds a fresh random directory name on every process
// run. Without this, the workspace volume, WORKSPACE_PATH, WorkingDir, and
// the vibrator.path label would never byte-match a previously recorded
// golden even when nothing behaviourally changed — silently defeating the
// entire point of this test. Replaced before $HOME since on some systems
// TMPDIR lives under the home directory, and wsDir is the more specific
// (longer) path of the two.
func normalize(s, wsDir string) string {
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
	s = strings.ReplaceAll(s, fmt.Sprintf("%d", os.Getuid()), "$UID")
	s = strings.ReplaceAll(s, fmt.Sprintf("%d", os.Getgid()), "$GID")
	return s
}

// renderRunSpec serializes a RunSpec deterministically. Stdin/Stdout/Stderr
// are io interfaces and are deliberately excluded — they carry no behaviour
// this refactor can change, and they are not serializable.
func renderRunSpec(spec docker.RunSpec, wsDir string) string {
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
	return normalize(b.String(), wsDir)
}

// buildFixtureHome creates a temp directory seeded with exactly the
// on-disk shape that the five harnesses' HostMounts (claudecode.go,
// codex.go, opencode.go, pi.go, kimicode.go) and launch.go's
// buildOptionalMounts probe for under $HOME. TestCharacterizeRunSpec
// points $HOME at this directory (see t.Setenv below) instead of the
// developer's real home.
//
// Without this seeding, hostMountsToVolumes would find almost none of
// the MountFileIfExists / MountDirIfExists sources on a fresh $HOME, the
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
// Maintenance note: a harness that gains a new HostMount (or launch.go a
// new optional mount) needs a matching fixture entry here, or the new
// mount will silently never fire in this test.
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

	// launch.go buildOptionalMounts: D6 AWS credentials passthrough
	// (directory) and D6b global gitconfig passthrough (regular file;
	// suppressed only by the with-identity case's [identity] block).
	mustDir(".aws")
	mustFile(".gitconfig")

	return home
}

// scrubbedCredentialEnvVars is every env var name any registered harness's
// AuthEnvVars() reads via os.Getenv (see buildContainerEnv), unioned across
// internal/harness/{claudecode,codex,opencode,pi,kimicode}. buildContainerEnv
// forwards whichever of these happen to be set on the machine running the
// test VERBATIM into the captured RunSpec — so without scrubbing them, a
// developer machine (or CI runner) with e.g. ANTHROPIC_API_KEY exported gets
// a golden comparison that embeds a real credential, and running
// -update-characterize on such a machine would commit that credential into
// internal/app/testdata/characterize/*.golden.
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

	cases := []struct {
		name string
		pin  config.Pin
		opts Options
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
			name: "claude-code-with-env-and-extensions",
			pin: config.Pin{
				Harness:    "claude-code",
				Profile:    "full",
				Shell:      "zsh",
				Extensions: []string{"serena", "context7"},
				Env:        map[string]string{"FOO": "bar"},
			},
			opts: Options{},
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
			// read (see scrubbedCredentialEnvVars) to empty — CRITICAL:
			// without this, buildContainerEnv forwards whatever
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
			// $DOCKER_HOST is read directly by buildDockerSocketMount
			// (launch.go) on the DinD case, so a developer with it set to a
			// custom socket path gets a different codex-backend-dind golden.
			// Fixed to empty alongside the credential scrub above so that
			// case's Volumes/GroupAdd only ever reflect this test's own
			// probing of the (also-redirected) $HOME, not an arbitrary host
			// override.
			t.Setenv("DOCKER_HOST", "")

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
			// Fix the container username instead of letting defaultUsername
			// fall through to HostUsername() (the real OS user running the
			// test). hostMountsToVolumes/buildOptionalMounts build the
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
				"img:tag", "ctr", wsDir, ws, tc.pin, nil, opts); err != nil {
				t.Fatalf("runContainer: %v", err)
			}
			if !seen {
				t.Fatal("RunHandler never fired — no RunSpec was assembled")
			}

			got := renderRunSpec(captured, wsDir)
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
