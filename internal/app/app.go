// Package app is the orchestrator that powers the top-level `vibrate`
// command. It glues all the pieces together — flag resolution, .vb
// loading, the wizard, prereq probes, local LLM provider startup,
// build, run, and exec.
//
// # Decision tree
//
//	.vb exists? → resolve spec → image exists? → container exists?
//	                                               ├─ running → docker exec
//	                                               ├─ stopped → docker start + exec
//	                                               ├─ image only → docker run
//	                                               └─ none → build → run
//	.vb missing → wizard → save .vb → build → run
//
// Each step is a small function in this package; Run wires them in
// order. The cobra subcommand layer (internal/cli) imports app and
// calls Run with parsed flags.
//
// # Layering
//
// app is the topmost internal package. It imports everything below (config,
// containerctl, containerenv, containeruser, docker, dockerfile, extensions,
// feature, harness, harnesslogin, hooktools, hostprobe, integration,
// launchtarget, localprovider, lockfile, mount, profile, volumeset, wizard,
// workspace). Nothing internal imports app.
package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/wlame/vibrator/internal/config"
	"github.com/wlame/vibrator/internal/containerctl"
	"github.com/wlame/vibrator/internal/containeruser"
	"github.com/wlame/vibrator/internal/docker"
	"github.com/wlame/vibrator/internal/dockerfile"
	"github.com/wlame/vibrator/internal/launchtarget"
	"github.com/wlame/vibrator/internal/lockfile"
	"github.com/wlame/vibrator/internal/mount"
	"github.com/wlame/vibrator/internal/wizard"
	"github.com/wlame/vibrator/internal/workspace"
)

// LaunchTarget selects which command the orchestrator exec's inside the
// container. See internal/launchtarget for the type itself; aliased here
// so internal/cli (which references app.LaunchTarget / app.LaunchHarness /
// app.LaunchShell) keeps working unchanged.
type LaunchTarget = launchtarget.Target

const (
	// LaunchHarness exec's the harness's own CLI (claude / codex /
	// opencode / pi). The default for `vibrate` and `vibrate run`.
	LaunchHarness = launchtarget.Harness

	// LaunchShell exec's the user's shell instead. Triggered by
	// `vibrate shell`; preserves the legacy "drop me in a shell"
	// behaviour for debugging, installing extras, one-off commands.
	LaunchShell = launchtarget.Shell
)

// dindLabelKey is the container label that records whether a container
// was created with the host docker socket mounted (--dind). It lives in
// app (set in launch.go, read in resolveAndLaunch) because it's an
// orchestration concern, not a docker-client detail.
const dindLabelKey = "vibrator.dind"

// identityLabelKey records the [identity] override a container was created
// with — stored as a fingerprint (not the alias itself) so resolveAndLaunch
// can detect a change and recreate the container. Like dindLabelKey, it's a
// runtime concern: identity flows in via env vars + the entrypoint, neither
// of which can be retrofitted onto a live container.
const identityLabelKey = "vibrator.identity"

// mountsLabelKey records a fingerprint of the extra --mount set a container
// was created with, so resolveAndLaunch can recreate it when the set
// changes (bind mounts can't be added to a live container).
const mountsLabelKey = "vibrator.mounts"

// GeneratorLabelKey re-exports containerctl.GeneratorLabelKey — the label key
// that carries dockerfile.GeneratorHash on built images — so this stays the
// single source of truth for both the write side (containerctl.BuildImage)
// and the read side (resolveAndLaunch's staleness check below). Exported
// (unlike its dind/identity/mounts siblings above) because internal/cli's
// `vibrate build` command — which already imports this package for
// HostUsername — must stamp the exact same label key on images it builds
// directly, without going through resolveAndLaunch.
const GeneratorLabelKey = containerctl.GeneratorLabelKey

// identityFingerprint returns a short, stable hash of the pin's identity
// override (name + email), or "" when no override is set. Hashing keeps the
// alias out of docker labels while still letting us detect a change.
func identityFingerprint(pin config.Pin) string {
	if pin.Identity == nil || (pin.Identity.Name == "" && pin.Identity.Email == "") {
		return ""
	}
	sum := sha256.Sum256([]byte(pin.Identity.Name + "\x00" + pin.Identity.Email))
	return hex.EncodeToString(sum[:8])
}

// mountsFingerprint resolves the pin's extra mounts and returns their
// fingerprint, matching what runContainer stamps on the container. A bad
// --mount aborts here (fail-fast) before any reuse decision.
func mountsFingerprint(pin config.Pin, wsDir string) (string, error) {
	rs, err := mount.ResolveAll(pin.Mounts, wsDir)
	if err != nil {
		return "", err
	}
	return mount.Fingerprint(rs), nil
}

// Options bundles the flag state passed from the CLI layer. Mirrors
// `vibrate build`'s flags plus a few orchestrator-only knobs.
type Options struct {
	// CLI flag overrides — non-empty wins over .vb values.
	Harness      string
	Profile      string
	Shell        string
	With         []string
	No           []string
	ExtensionIDs []string
	// Mounts are extra host folders to bind into the container at the same
	// absolute path, as raw "PATH[:ro|:rw]" entries (read-only default).
	Mounts   []string
	Username string
	HostUID  int
	HostGID  int

	// NoWizard, when true, skips the interactive wizard entirely. Falls
	// back to flags/defaults — useful for scripted invocations and CI.
	NoWizard bool

	// NoSave, when true, doesn't write the wizard's result to .vb.
	// Useful for "try this combo once" invocations.
	NoSave bool

	// Rebuild forces a fresh `docker build` even when a matching image
	// exists. Same as `--no-cache` at the docker level.
	Rebuild bool

	// LaunchTarget selects what `vibrate` exec's inside the container.
	// The default ("" or LaunchHarness) runs the harness's own CLI
	// (claude / codex / kimi / opencode / pi) directly — that's the bare
	// `vibrate` UX. LaunchShell drops into the user's shell instead —
	// what `vibrate shell` does, useful for debugging, installing
	// extras, or running one-off commands.
	LaunchTarget LaunchTarget

	// LoginMode, when true, runs `claude auth login` inside the container
	// before launching the harness. The container is started detached
	// (sleep infinity) so the login exec can intercept the auth URL and
	// open the host browser automatically. Auth state is written back to
	// the host's ~/.claude.json so subsequent launches are pre-authenticated.
	// Skipped silently when the host config already has oauthAccount.
	LoginMode bool

	// DinD enables Docker-in-Docker: the host's docker socket is
	// bind-mounted into the container and the container user is added
	// to the docker group so they can `docker` against the host daemon
	// without sudo. Opt-in because mounting the socket grants the
	// container ~root-equivalent on the host (it can run any docker
	// command, including --privileged ones).
	DinD bool

	// NoYolo suppresses the harness permission-bypass ("YOLO") args on the
	// launch path and blanks the in-container alias. Bypass is on by default
	// (the container is the boundary). Persisted to .vb as no_yolo.
	NoYolo bool
	// NoYoloSet is true only when the CLI --no-yolo flag was explicitly
	// passed, so a bare run can't clobber a pinned no_yolo=true (a bool flag
	// can't tell "unset" from "false"). See applyFlagOverrides.
	NoYoloSet bool

	// VibratorVersion is the version string baked into the generated
	// Dockerfile header. Passed through from the CLI layer.
	VibratorVersion string

	// Output streams. nil = use OS defaults.
	Stdout io.Writer
	Stderr io.Writer
	Stdin  io.Reader

	// releaseWorkspaceLock releases the setup-phase workspace lock; set by
	// Run, called by the launch layer right before a blocking interactive
	// attach. Nil-safe via releaseLock().
	releaseWorkspaceLock func()
}

// releaseLock releases the setup-phase workspace lock if one was acquired.
// Nil-safe: callers unrelated to Run's lock lifecycle (existing tests,
// internal helpers invoked directly) can call it without checking whether
// releaseWorkspaceLock was ever populated.
func (o Options) releaseLock() {
	if o.releaseWorkspaceLock != nil {
		o.releaseWorkspaceLock()
	}
}

// preflightDaemon verifies the docker daemon answers before any pipeline
// work touches it. The explicit timeout matters as much as the call: the
// real-world failure mode is a HUNG daemon (suspended Colima/Docker
// Desktop VM), which without a deadline would hang vibrate indefinitely.
func preflightDaemon(ctx context.Context, dc docker.Client) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := dc.Info(ctx); err != nil {
		return fmt.Errorf("docker daemon is not reachable: %w — is it running? (`vibrate runtime detect` shows the resolved socket)", err)
	}
	return nil
}

// Run executes the full vibrate decision tree. Returns nil on
// successful container entry (the exec/run call inherits stdio so the
// user "lands" inside the container; when they exit, control returns
// here with whatever exit code they produced).
//
// Most errors are wrapped with `fmt.Errorf(... "%w", err)` so the CLI
// layer's error printer surfaces useful diagnostics.
func Run(ctx context.Context, opts Options) error {
	// Default streams.
	if opts.Stdout == nil {
		opts.Stdout = os.Stdout
	}
	if opts.Stderr == nil {
		opts.Stderr = os.Stderr
	}
	if opts.Stdin == nil {
		opts.Stdin = os.Stdin
	}

	// 1. Resolve workspace + existing pin (if any).
	wsDir, pin, pinPath, err := loadWorkspaceAndPin(opts)
	if err != nil {
		return err
	}

	// Serialize the mutating setup phase (wizard, pin writes, build,
	// container create) per workspace. Fail fast on contention — see
	// internal/lockfile. Released before the interactive attach so a
	// second vibrate can still join a running session. The lock does NOT
	// arbitrate --rebuild or other mutating flags against an already-running
	// session — that race is out of scope.
	wsLock, err := lockfile.Acquire(filepath.Join(wsDir, ".vb.lock"))
	if err != nil {
		var held *lockfile.HeldError
		if errors.As(err, &held) {
			return fmt.Errorf("another vibrate is running for this workspace (pid %d) — retry when it finishes", held.PID)
		}
		return err
	}
	defer wsLock.Release()
	opts.releaseWorkspaceLock = wsLock.Release

	// 2. Apply CLI flag overrides on top of pin values.
	applyFlagOverrides(&pin, opts)

	// The launch/runtime path (internal/containerctl's ResolveLaunchCmd,
	// internal/containerenv's YoloEnvVar) reads opts.NoYolo directly, not
	// pin.NoYolo. Resolve it here so a pinned no_yolo=true takes effect on
	// a bare `vibrate` too, not just when --no-yolo is passed on that
	// particular invocation. See resolveNoYolo.
	opts.NoYolo = resolveNoYolo(pin.NoYolo, opts.NoYolo, opts.NoYoloSet)

	// 3. Run the wizard for anything still unset.
	saveAfterWizard := false
	if needsWizard(pin) && !opts.NoWizard {
		fmt.Fprintf(opts.Stderr, "→ Setup wizard\n")
		result, err := runWizard(ctx, pin, wsDir)
		if err != nil {
			return err
		}
		if result.Cancelled {
			fmt.Fprintln(opts.Stderr, "Wizard cancelled — aborting.")
			return nil
		}
		pin = result.Pin
		saveAfterWizard = !opts.NoSave

		// Show the user what they picked + the equivalent CLI command,
		// so they can copy it into a script next time. We print to
		// stderr (not stdout) so this doesn't pollute scripted callers
		// piping vibrate's stdout somewhere.
		fmt.Fprintln(opts.Stderr)
		fmt.Fprintln(opts.Stderr, wizard.Summary(pin, wsDir))
		fmt.Fprintln(opts.Stderr, "Equivalent command (skip the wizard next time):")
		fmt.Fprintln(opts.Stderr, wizard.EquivalentCommand(pin))
		fmt.Fprintln(opts.Stderr)
	}

	// 4. Validate the resolved pin before committing.
	if err := validatePin(pin); err != nil {
		return err
	}

	// Explicit --username reaches the Dockerfile generator; reject bad
	// values here for a clean CLI error before any docker work. (The
	// generator re-checks as defense in depth.)
	if err := dockerfile.ValidateUsername(opts.Username); err != nil {
		return err
	}

	// Reject --login for harnesses that declare no LoginFlow. Data-driven:
	// the harness's own LoginFlow() is the gate, so adding login support to
	// a harness needs no change here.
	if err := validateLoginTarget(pin.Harness, opts.LoginMode); err != nil {
		return err
	}

	// 5. Persist the pin (after wizard, with consent baked in by Options.NoSave).
	if saveAfterWizard {
		if err := persistPin(pinPath, &pin, opts.Stderr); err != nil {
			return fmt.Errorf("save .vb: %w", err)
		}
	}

	// 5b. Hook-tool readiness: warn when host Claude hooks need a tool this
	//     image won't bake (e.g. node hooks under the minimal profile), and
	//     optionally install the feature or remember the user's choice. Runs
	//     before buildSpecs so an accepted "install" feeds feature resolution.
	if updated, dirty := runHookReadiness(pin, opts); dirty {
		pin = updated
		if !opts.NoSave {
			if err := persistPin(pinPath, &pin, opts.Stderr); err != nil {
				return fmt.Errorf("save .vb after hook check: %w", err)
			}
		}
	}

	// 6. Resolve dockerfile + workspace specs.
	dfSpec, wsSpec, err := buildSpecs(pin, opts)
	if err != nil {
		return err
	}

	// 7. Compute image tag + container name.
	fp := workspace.Fingerprint(wsSpec)
	imageTag := workspace.ImageName(wsSpec, fp)
	containerName := workspace.ContainerName(wsDir, fp)

	// 8. Print the launch plan so the user sees what's about to happen.
	printLaunchPlan(opts.Stderr, wsDir, imageTag, containerName, &pin)

	// 8b. Construct the docker client and confirm the daemon actually answers
	//     BEFORE any step that can touch docker — including step 9 below.
	//     runIntegrationReadiness's FixNow path (the claude-mem bootstrap)
	//     runs its own untimed `docker run` psql calls
	//     (internal/prereq/claudemem.go), so if the preflight ran after step
	//     9 (as it used to, alongside the old step-11 client construction), a
	//     hung daemon (suspended Colima/Docker Desktop VM) would hang inside
	//     that bootstrap instead of failing here with a clean error. The
	//     client is reused by resolveAndLaunch at step 11 — no second
	//     construction.
	dockerCli, err := docker.NewCLIClient()
	if err != nil {
		return err
	}
	if err := preflightDaemon(ctx, dockerCli); err != nil {
		return err
	}

	// 9. Run integration readiness checks. Warns when an integration the
	//    workspace uses is not fully configured; offers inline bootstrap for
	//    fixable gaps. Never aborts the launch — a dormant integration is
	//    better than blocking the user from reaching their container.
	var pinDirty bool
	pin, pinDirty, err = runIntegrationReadiness(ctx, pin, wsDir, opts)
	if err != nil {
		return err
	}
	if pinDirty {
		if err := persistPin(pinPath, &pin, opts.Stderr); err != nil {
			return fmt.Errorf("save .vb after inline bootstrap: %w", err)
		}
	}

	// 10. Ensure local LLM provider is reachable, starting it if needed.
	if err := ensureLLMProviderRunning(ctx, pin, opts.Stderr); err != nil {
		return err
	}

	// 11. Decision: container exists → reuse / image exists → run /
	//     neither → build then run.
	return resolveAndLaunch(ctx, dockerCli, dfSpec, wsSpec, pin, wsDir, imageTag, containerName, opts)
}

// Indirection seams for resolveAndLaunch. They default to the real
// implementations in launch.go but can be swapped in tests so the decision
// logic (which branch runs, whether --rebuild tears the container down)
// can be exercised without performing a real docker build, run, or exec.
var (
	buildImageFn        = buildImage
	runContainerFn      = runContainer
	execIntoContainerFn = execIntoContainer
	waitForEntrypointFn = waitForEntrypoint
	runLoginStepFn      = runLoginStep

	// promptStaleRebuildFn asks the user whether to rebuild a stale image.
	// A seam (like the others above) so tests can pin the decision without
	// depending on a real terminal.
	promptStaleRebuildFn = promptStaleRebuild
)

// resolveAndLaunch decides how to bring the workspace up given the current
// state of its container and image, then launches it. The four outcomes:
//
//   - --rebuild set: tear down any existing container, rebuild the image
//     from scratch (--no-cache), run fresh. Checked first so a running or
//     stopped container can't short-circuit the rebuild.
//   - container running: exec into it.
//   - container stopped (exited/created/dead): start it, then exec.
//   - no container: build the image if missing, then run.
//
// It takes the docker.Client as a parameter (rather than constructing one)
// so the decision logic can be unit-tested with a mock client.
func resolveAndLaunch(ctx context.Context, dc docker.Client,
	dfSpec dockerfile.Spec, wsSpec workspace.Spec, pin config.Pin,
	wsDir, imageTag, containerName string, opts Options,
) error {
	status, err := dc.ContainerStatus(ctx, containerName)
	if err != nil {
		return fmt.Errorf("inspect container: %w", err)
	}

	// Generator-staleness check: an image built by an older vibrate (or a
	// changed dev build) carries a different generator hash. Warn and offer
	// a rebuild; never rebuild silently. Skipped when --rebuild is already
	// forcing a fresh build.
	if !opts.Rebuild {
		exists, err := dc.ImageExists(ctx, imageTag)
		if err != nil {
			return fmt.Errorf("check image for staleness: %w", err)
		}
		if exists {
			want, err := dockerfile.GeneratorHash(dfSpec)
			if err != nil {
				return fmt.Errorf("generator hash: %w", err)
			}
			have, err := dc.ImageLabel(ctx, imageTag, GeneratorLabelKey)
			if err != nil {
				return fmt.Errorf("inspect image generator label: %w", err)
			}
			if have != want {
				fmt.Fprintf(opts.Stderr,
					"⚠  Image %s was built by a different vibrate (generator %s, current %s).\n"+
						"   Rebuild recommended: extensions, templates, or the generator have changed.\n",
					imageTag, orUnknown(have), want)
				if promptStaleRebuildFn(opts, imageTag, have, want) {
					opts.Rebuild = true
				}
			}
		}
	}

	// --rebuild forces a from-scratch image build and a fresh container.
	// This must be handled before the reuse switch below: otherwise an
	// already running/stopped container short-circuits to exec/start and
	// the flag is silently ignored. Tear down the existing container (if
	// any), rebuild the image with --no-cache, then run fresh.
	if opts.Rebuild {
		if status != "" {
			fmt.Fprintf(opts.Stderr, "→ --rebuild: removing existing container %s (%s)\n", containerName, status)
			if err := dc.Remove(ctx, docker.RemoveContainer, containerName, true); err != nil {
				return fmt.Errorf("remove container for rebuild: %w", err)
			}
		}
		if err := buildImageFn(ctx, dc, dfSpec, imageTag, opts); err != nil {
			return err
		}
		if !opts.LoginMode {
			return runContainerFn(ctx, dc, imageTag, containerName, wsDir, wsSpec, pin, dfSpec.Extensions, opts)
		}
		if err := runContainerFn(ctx, dc, imageTag, containerName, wsDir, wsSpec, pin, dfSpec.Extensions, opts); err != nil {
			return err
		}
		return loginLaunch(ctx, dc, containerName, wsDir, pin, opts)
	}

	// Runtime-state recreate: some settings are baked into a container at
	// creation time and CANNOT be changed on a live container — the --dind
	// socket mount and the [identity] override (env vars + entrypoint
	// rewrite). When the request differs from how the existing container was
	// created, recreate it from the EXISTING image (no rebuild; image content
	// is identical). This is what makes `vibrate --dind` (or a freshly-set
	// alias) take effect on a prior container without a from-scratch build —
	// and, for identity, ensures a privacy alias can't silently fail to apply
	// because an old container leaking the real email got reused.
	if status != "" {
		var reason string

		if haveDinD, err := containerHasDinD(ctx, dc, containerName); err != nil {
			return fmt.Errorf("inspect container dind state: %w", err)
		} else if haveDinD != opts.DinD {
			reason = fmt.Sprintf("--dind state changed (was %v, now %v)", haveDinD, opts.DinD)
		}

		if reason == "" {
			if haveID, err := dc.ContainerLabel(ctx, containerName, identityLabelKey); err != nil {
				return fmt.Errorf("inspect container identity state: %w", err)
			} else if haveID != identityFingerprint(pin) {
				reason = "identity ([identity] in .vb) changed"
			}
		}

		if reason == "" {
			wantFP, err := mountsFingerprint(pin, wsDir)
			if err != nil {
				return err // bad --mount: fail before touching the container
			}
			if haveFP, err := dc.ContainerLabel(ctx, containerName, mountsLabelKey); err != nil {
				return fmt.Errorf("inspect container mounts state: %w", err)
			} else if haveFP != wantFP {
				reason = "--mount set changed"
			}
		}

		if reason != "" {
			fmt.Fprintf(opts.Stderr,
				"→ %s — recreating container %s from the existing image (no rebuild)\n",
				reason, containerName)
			if err := dc.Remove(ctx, docker.RemoveContainer, containerName, true); err != nil {
				return fmt.Errorf("remove container for runtime-state change: %w", err)
			}
			status = "" // fall through to the build-if-missing + run path
		}
	}

	switch status {
	case "running":
		fmt.Fprintln(opts.Stderr, "→ Container already running — exec'ing in")
		if opts.LoginMode {
			if err := runLoginStepFn(ctx, dc, containerName, containeruser.Resolve(opts.Username), loginFlowFor(pin), opts); err != nil {
				fmt.Fprintf(opts.Stderr, "⚠  login step failed: %v\n", err)
			}
		}
		return execIntoContainerFn(ctx, dc, containerName, wsDir, pin, opts)

	case "exited", "created", "dead":
		fmt.Fprintf(opts.Stderr, "→ Container %s (%s) — starting + exec\n", containerName, status)
		if err := dc.Start(ctx, containerName); err != nil {
			return fmt.Errorf("docker start: %w", err)
		}
		if opts.LoginMode {
			if err := runLoginStepFn(ctx, dc, containerName, containeruser.Resolve(opts.Username), loginFlowFor(pin), opts); err != nil {
				fmt.Fprintf(opts.Stderr, "⚠  login step failed: %v\n", err)
			}
		}
		return execIntoContainerFn(ctx, dc, containerName, wsDir, pin, opts)

	case "":
		// Container doesn't exist. Build image if needed, then run.
		exists, err := dc.ImageExists(ctx, imageTag)
		if err != nil {
			return err
		}
		if !exists {
			if err := buildImageFn(ctx, dc, dfSpec, imageTag, opts); err != nil {
				return err
			}
		} else {
			fmt.Fprintf(opts.Stderr, "→ Image %s present — skipping build\n", imageTag)
		}
		// LoginMode: start detached, do login, then exec into the harness.
		// Normal mode: docker run -it blocks for the entire session.
		if !opts.LoginMode {
			return runContainerFn(ctx, dc, imageTag, containerName, wsDir, wsSpec, pin, dfSpec.Extensions, opts)
		}
		if err := runContainerFn(ctx, dc, imageTag, containerName, wsDir, wsSpec, pin, dfSpec.Extensions, opts); err != nil {
			return err
		}
		return loginLaunch(ctx, dc, containerName, wsDir, pin, opts)

	default:
		return fmt.Errorf("unexpected container status %q for %s", status, containerName)
	}
}

// containerHasDinD reports whether an existing container was created with
// the host docker socket mounted, by reading the vibrator.dind label.
// A missing label (older container, or label absent) reads as false.
func containerHasDinD(ctx context.Context, dc docker.Client, containerName string) (bool, error) {
	v, err := dc.ContainerLabel(ctx, containerName, dindLabelKey)
	if err != nil {
		return false, err
	}
	return v == "true", nil
}

// resolveNoYolo returns the effective NoYolo for launch: the flag value when
// it was explicitly set, otherwise the pinned value. A bool flag can't tell
// "unset" from "false", so flagSet is the guard against a bare run
// clobbering a pinned no_yolo=true. Pure and unit-testable in isolation from
// Run's I/O; see TestResolveNoYolo for the 4-way matrix.
func resolveNoYolo(pinNoYolo, flagNoYolo, flagSet bool) bool {
	if flagSet {
		return flagNoYolo
	}
	return pinNoYolo
}

// HostUsername returns the host user's name, sanitized for use as a Linux
// container username. See internal/containeruser for the sanitization
// rules and fallback behaviour.
//
// Exported so the CLI layer can compute the same default value at
// flag-parse time (for `--help` output) that the orchestrator uses at
// runtime — single source of truth, no drift.
func HostUsername() string {
	return containeruser.HostUsername()
}
