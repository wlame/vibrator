// Package containerctl implements the container-lifecycle mechanics of a
// vibrate launch: building the image, exec'ing into an already-running (or
// just-started) container, waiting for the entrypoint's readiness signal,
// verifying a container is actually running before an exec, and resolving
// the argv a launch target execs inside the container. internal/app decides
// WHEN each of these runs; this package is WHAT each step does.
package containerctl

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/wlame/vibrator/internal/config"
	"github.com/wlame/vibrator/internal/containerenv"
	"github.com/wlame/vibrator/internal/docker"
	"github.com/wlame/vibrator/internal/dockerfile"
	"github.com/wlame/vibrator/internal/harness"
	"github.com/wlame/vibrator/internal/launchtarget"
	"github.com/wlame/vibrator/internal/mount"
	"github.com/wlame/vibrator/internal/volumeset"
)

// GeneratorLabelKey carries dockerfile.GeneratorHash on built images so a
// later vibrate can detect that its generator has diverged from what the
// image was built with. internal/app re-exports this as app.GeneratorLabelKey
// (single source of truth) since its resolveAndLaunch staleness check reads
// back the very label key BuildImage stamps here.
const GeneratorLabelKey = "vibrator.generator"

// BuildImage generates the Dockerfile fresh and shells out to
// `docker build`. The Dockerfile is piped via stdin (-f -); the build
// context is a per-build tempdir populated by PrepareBuildContext
// (NOT the user's workspace — that mount happens at `docker run`
// time, not `docker build` time).
func BuildImage(ctx context.Context, dc docker.Client, dfSpec dockerfile.Spec,
	imageTag string, rebuild bool, stdout, stderr io.Writer,
) error {
	out, err := dockerfile.Generate(dfSpec)
	if err != nil {
		return fmt.Errorf("generate dockerfile: %w", err)
	}

	// Stamped as a --label (not a Dockerfile LABEL) so the hash never
	// becomes self-referential: it fingerprints the generated Dockerfile
	// bytes, so baking it INTO those bytes would make every build
	// change its own target hash. See dockerfile.GeneratorHash.
	genHash, err := dockerfile.GeneratorHash(dfSpec)
	if err != nil {
		return fmt.Errorf("generator hash: %w", err)
	}

	ctxDir, cleanup, err := dockerfile.PrepareBuildContext()
	if err != nil {
		return fmt.Errorf("prepare build context: %w", err)
	}
	defer cleanup()

	// Materialize the per-harness integrations manifest into the build
	// context. The dockerfile generator emits an unconditional COPY
	// for this file, so it must exist before `docker build`. See
	// internal/integration/manifest.go for the schema + buildcontext.go
	// for the writer's overall contract.
	if err := dockerfile.WriteIntegrationsManifest(ctxDir, dfSpec.Harness.ID()); err != nil {
		return fmt.Errorf("write integrations manifest: %w", err)
	}

	fmt.Fprintf(stderr, "→ Building image %s (no-cache=%v) ...\n", imageTag, rebuild)

	return dc.Build(ctx, docker.BuildSpec{
		DockerfileBytes: out,
		ContextDir:      ctxDir,
		Tag:             imageTag,
		NoCache:         rebuild,
		BuildArgs: map[string]string{
			"USERNAME": dfSpec.Username,
			"HOST_UID": fmt.Sprintf("%d", dfSpec.HostUID),
			"HOST_GID": fmt.Sprintf("%d", dfSpec.HostGID),
		},
		Labels: map[string]string{GeneratorLabelKey: genHash},
		Stdout: stdout,
		Stderr: stderr,
	})
}

// ExecInto runs the chosen launch target inside an already-
// running (or just-started) container. wsDir is the workspace path on
// the host (also the path inside the container, since vibrator mounts
// at the same absolute path) — used to set --workdir so re-entries
// land in the project, not the user's $HOME.
//
// The launch target (harness CLI vs shell) comes from target.
// Both targets are wrapped with claude-exec so the session-start hooks
// (integration manifest probes, transport switching) fire on every
// re-entry, not just on first `docker run`.
func ExecInto(ctx context.Context, dc docker.Client, containerName, wsDir string,
	pin config.Pin, target launchtarget.Target, noYolo bool,
	releaseLock func(), stdin io.Reader, stdout, stderr io.Writer,
) error {
	userMounts, err := mount.ResolveAll(pin.Mounts, wsDir)
	if err != nil {
		return err
	}
	// Container-side paths for the harness's add-dir args. Uses
	// volumeset.MountDirs directly rather than volumeset.Build: unlike
	// runContainer, this re-entry path doesn't recreate the container's
	// volumes, so pulling in Build here would run its (side-effecting)
	// host/optional-mount probing for no reason. MountDirs is the pure
	// 4-line piece of Build that both paths need, so it's shared rather
	// than duplicated — keeps the create and re-entry paths producing
	// identical --add-dir arguments.
	extraDirs := volumeset.MountDirs(userMounts)
	cmd, err := ResolveLaunchCmd(pin, target, noYolo, extraDirs)
	if err != nil {
		return err
	}
	volumeset.Announce(stderr, userMounts, volumeset.HarnessAutoAddsDirs(pin, extraDirs))

	// Release the setup-phase workspace lock right before the blocking
	// interactive exec. Unlike runContainer's release (see its comment —
	// dc.Run there still has to CREATE the container), the container this
	// call execs into already exists by this point: either already running/
	// started above, or just created by runContainer's detached `docker run`
	// on the LoginMode handoff path — so there's no equivalent creation race
	// here. This is also the re-entry path for an already-running container
	// (resolveAndLaunch's "running"/"exited" branches), so a plain `docker
	// exec` re-attach never stays needlessly locked either.
	releaseLock()

	// Pre-flight immediately before the exec: `docker exec` reserves no
	// exit code of its own for "the exec instance couldn't reach the
	// container" the way `docker run` reserves 125/126/127 (see
	// docker.ExitError's doc comment). A missing container, a
	// created-but-not-started one, or an unreachable daemon all make
	// `docker exec` itself exit 1 — indistinguishable, by code alone, from
	// the CONTAINED command exiting 1 (the single most common exit code a
	// real command produces). Without this check that ambiguity would make
	// every exec failure either misattributed to vibrate (if we guessed
	// "tool failure") or silently swallowed (if we guessed "contained
	// command", the status quo this fix replaces). Checking status right
	// here turns it into an unambiguous, attributable error instead of an
	// ambiguous exit code.
	//
	// resolveAndLaunch already inspected the container's status once before
	// deciding to reach this function, but that check and this exec are
	// separated by mount resolution, launch-cmd resolution, and (on the
	// LoginMode path) an entire login flow — plenty of time for an external
	// `docker rm`, a second vibrate instance, or a daemon restart to change
	// the container's state. This re-check is what closes that window.
	//
	// A container that disappears in the (much smaller) gap between THIS
	// check and the dc.Exec call below remains theoretically ambiguous —
	// accepted as no worse than today rather than chased further.
	if err := VerifyRunning(ctx, dc, containerName); err != nil {
		return err
	}

	return dc.Exec(ctx, docker.ExecSpec{
		Container:   containerName,
		Interactive: true,
		WorkingDir:  wsDir,
		// WORKSPACE_PATH is set at original `docker run` time so it's
		// already in the container's env, but exec'd shells inherit
		// from the docker exec invocation, not from the run-time env.
		// Re-pass it here so the welcome banner shows the right path
		// on re-entry to an existing container.
		//
		// VIBRATOR_YOLO_ARGS is re-passed for the same reason: re-entering
		// an already-running container via `docker exec` gets a fresh
		// shell env from THIS invocation, not from whatever `docker run`
		// set originally — so a --no-yolo toggled on a later `vibrate`
		// call against the same live container still overrides the
		// image's baked-in default.
		Env: []docker.EnvVar{
			{Name: "WORKSPACE_PATH", Value: wsDir},
			containerenv.YoloEnvVar(pin, noYolo),
		},
		Cmd:    cmd,
		Stdin:  stdin,
		Stdout: stdout,
		Stderr: stderr,
	})
}

// VerifyRunning confirms containerName currently resolves to a
// running container before the caller hands off to `docker exec`. Returns a
// specific, actionable error naming the container and its actual state
// (missing vs. present-but-stopped) when it doesn't — see the pre-flight
// comment in ExecInto for why this check exists.
func VerifyRunning(ctx context.Context, dc docker.Client, containerName string) error {
	status, err := dc.ContainerStatus(ctx, containerName)
	if err != nil {
		return fmt.Errorf("check container %s before exec: %w", containerName, err)
	}
	if status == "" {
		return fmt.Errorf(
			"container %s no longer exists (removed externally?) — run vibrate again to recreate it",
			containerName)
	}
	if status != "running" {
		return fmt.Errorf(
			"container %s is not running (status: %s) — run vibrate again to start it",
			containerName, status)
	}
	return nil
}

// ResolveLaunchCmd builds the argv that runs inside the container,
// based on the requested target:
//
//   - launchtarget.Harness (default): the harness's own CLI — claude, codex,
//     opencode, or pi — wrapped with claude-exec.
//   - launchtarget.Shell:             the user's shell (pin.Shell), wrapped
//     with claude-exec.
//
// Both wrap with claude-exec so the integrations manifest is reprocessed
// on every session start — without it, host-side service changes (e.g.,
// starting the Serena host server between sessions) wouldn't get picked
// up by an exec'd harness.
//
// extraDirs are appended as harness add-dir args on the Harness path (ignored for the shell).
//
// Unless noYolo is set, the harness's PermissionBypassArgs are appended
// on the Harness path, after the harness binary and before the
// add-dir args, so the container (not a per-prompt approval) is the trust
// boundary by default.
//
// Returns an error only for the harness path, and only when the
// registered harness has no LaunchCommand (a programming bug — every
// harness must declare one).
func ResolveLaunchCmd(pin config.Pin, target launchtarget.Target, noYolo bool, extraDirs []string) ([]string, error) {
	switch target.Effective() {
	case launchtarget.Shell:
		shell := pin.Shell
		if shell == "" {
			shell = "zsh"
		}
		return []string{"/usr/local/bin/claude-exec", "/bin/" + shell}, nil

	case launchtarget.Harness:
		h, ok := harness.ByID(pin.Harness)
		if !ok {
			return nil, fmt.Errorf("harness %q not registered (build error?)", pin.Harness)
		}
		argv := h.LaunchCommand()
		if len(argv) == 0 {
			return nil, fmt.Errorf("harness %q declares no LaunchCommand", pin.Harness)
		}
		if !noYolo {
			argv = append(argv, h.PermissionBypassArgs()...)
		}
		argv = append(argv, h.ExtraDirArgs(extraDirs)...)
		return append([]string{"/usr/local/bin/claude-exec"}, argv...), nil
	}

	// Unreachable — Effective() normalizes "" to Harness.
	return nil, fmt.Errorf("unknown launch target %q", target)
}

// ─── --login machinery ───────────────────────────────────────────────────────

// entrypointReadyPath is the sentinel file the entrypoint touches just before
// exec'ing the user's command. WaitForEntrypoint polls for it to avoid racing
// claude auth login against the config-merge steps (section 2 of entrypoint.sh).
const entrypointReadyPath = "/tmp/.vibrator-entrypoint-done"

// WaitForEntrypoint polls the container until entrypoint.sh drops its
// readiness sentinel (or times out after ~5 s). Non-fatal on timeout —
// the login exec simply races the tail of the entrypoint, which is
// an unlikely and low-risk scenario in practice.
func WaitForEntrypoint(ctx context.Context, dc docker.Client, containerName string) error {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		err := dc.Exec(ctx, docker.ExecSpec{
			Container: containerName,
			Cmd:       []string{"test", "-f", entrypointReadyPath},
			Stdout:    io.Discard,
			Stderr:    io.Discard,
		})
		if err == nil {
			return nil
		}
		// Sleep, but bail immediately if the caller cancels (Ctrl-C).
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return fmt.Errorf("timed out waiting for entrypoint ready signal in %s", containerName)
}
