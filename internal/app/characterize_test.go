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

func TestCharacterizeRunSpec(t *testing.T) {
	wsDir := t.TempDir()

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
