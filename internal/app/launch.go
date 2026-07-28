package app

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/wlame/vibrator/internal/config"
	"github.com/wlame/vibrator/internal/containerctl"
	"github.com/wlame/vibrator/internal/containerenv"
	"github.com/wlame/vibrator/internal/docker"
	"github.com/wlame/vibrator/internal/dockerfile"
	"github.com/wlame/vibrator/internal/extensions"
	"github.com/wlame/vibrator/internal/harness"
	"github.com/wlame/vibrator/internal/harnesslogin"
	"github.com/wlame/vibrator/internal/integration"
	"github.com/wlame/vibrator/internal/localprovider"
	"github.com/wlame/vibrator/internal/mount"
	"github.com/wlame/vibrator/internal/volumeset"
	"github.com/wlame/vibrator/internal/workspace"
)

// buildImage adapts Options to containerctl.BuildImage — a thin seam so
// buildImageFn (internal/app/app.go) and resolve_launch_test.go's stubbing
// of it keep working unchanged. See internal/containerctl for the actual
// dockerfile-generation + `docker build` mechanics.
func buildImage(ctx context.Context, dc docker.Client,
	dfSpec dockerfile.Spec, imageTag string, opts Options,
) error {
	return containerctl.BuildImage(ctx, dc, dfSpec, imageTag,
		opts.Rebuild, opts.Stdout, opts.Stderr)
}

// runContainer translates a workspace + pin into a `docker run`
// invocation, mounts the workspace at the same absolute path, forwards
// auth + LLM env vars, and execs.
//
// `docker run` is INTERACTIVE here (-it) because the user is dropping
// into a shell session. When they exit, docker returns and we return
// normally.
//
// enabledExts is the list of resolved Extension entries (in the same
// order as pin.Extensions). Used to forward extension-declared
// `auth.env` host values into the container — without this plumbing,
// extensions like `codex-plugin-cc` that declare `auth.env:
// OPENAI_API_KEY` would silently fail at runtime because the host's
// env value never reaches the container.
func runContainer(ctx context.Context, dc docker.Client,
	imageTag, containerName, wsDir string,
	wsSpec workspace.Spec, pin config.Pin,
	enabledExts []*extensions.Entry, opts Options,
) error {
	wsHash := workspace.Fingerprint(wsSpec)

	// User-requested extra mounts (--mount / .vb `mounts`), resolved
	// fail-fast: a bad path aborts before we create anything. Resolved
	// here (not lower) so the fingerprint can go into the labels map.
	userMounts, err := mount.ResolveAll(pin.Mounts, wsDir)
	if err != nil {
		return err
	}

	// Assemble the complete container environment — harness auth/LLM/
	// extension vars, the [identity] override, pin.Env, WORKSPACE_PATH,
	// the claude-mem block, and the YOLO override, in that exact order.
	// See internal/containerenv for the assembly logic; Build's doc
	// comment repeats the order and why the YOLO override must stay last.
	envVars, err := containerenv.Build(pin, enabledExts, wsDir, opts.NoYolo)
	if err != nil {
		return err
	}

	labels := map[string]string{
		"vibrator.managed":   "true",
		"vibrator.harness":   pin.Harness,
		"vibrator.workspace": wsHash,
		"vibrator.path":      wsDir,
		// Records whether this container was created with the host docker
		// socket mounted (--dind). resolveAndLaunch reads it back to decide
		// whether a later invocation with a different --dind state must
		// recreate the container (the socket mount can't be added to a
		// live container).
		dindLabelKey: strconv.FormatBool(opts.DinD),
		// Fingerprint of the [identity] override this container was created
		// with (empty when none). Lets resolveAndLaunch recreate the
		// container when the alias changes — identity is injected at run
		// time, so a live container can't be retrofitted.
		identityLabelKey: identityFingerprint(pin),
		mountsLabelKey:   mount.Fingerprint(userMounts),
	}

	// Assemble the complete bind-mount set — workspace, harness host
	// mounts, optional auto-detected mounts, GPG agent socket, docker
	// socket (DinD), and the user's own --mount entries, in that order.
	// See internal/volumeset for the assembly logic and probing; the
	// harness lookup stays here so volumeset only ever sees a resolved
	// harness.Harness (or nil), never a bare ID string.
	h, _ := harness.ByID(pin.Harness)
	vs := volumeset.Build(volumeset.Request{
		Harness:       h,
		ContainerUser: defaultUsername(opts),
		WorkspaceDir:  wsDir,
		WorkspaceHash: wsHash,
		UserMounts:    userMounts,
		DinD:          opts.DinD,
		Extensions:    pin.Extensions,
		Identity:      pin.Identity,
	}, opts.Stderr)
	volumes := vs.Volumes
	dockerGroupAdd := vs.DockerGroupAdd
	extraDirs := vs.ExtraDirs
	volumeset.Announce(opts.Stderr, userMounts, volumeset.HarnessAutoAddsDirs(pin, extraDirs))

	fmt.Fprintf(opts.Stderr, "→ Creating container %s ...\n", containerName)

	// LoginMode: start detached with a long-running no-op CMD so the
	// entrypoint runs its full setup (config merge, rules, settings) before
	// we inject the auth login exec. The harness is launched separately via
	// execIntoContainer after the login step completes.
	if opts.LoginMode {
		return dc.Run(ctx, docker.RunSpec{
			Image:         imageTag,
			ContainerName: containerName,
			Hostname:      workspace.Hostname(wsDir),
			GroupAdd:      dockerGroupAdd,
			Detach:        true,
			Init:          true,
			ShmSize:       "2g",
			Volumes:       volumes,
			Env:           envVars,
			Labels:        labels,
			AddHosts:      []string{"host.docker.internal:host-gateway"},
			WorkingDir:    wsDir,
			Cmd:           []string{"sleep", "infinity"},
		})
	}

	// What to exec inside the new container: harness CLI (default) or
	// shell (vibrate shell). We pass an explicit Cmd to override the
	// image's CMD; the Dockerfile still bakes shell as CMD so a manual
	// `docker run <image>` from someone bypassing vibrate still gets a
	// sensible default.
	launchCmd, err := containerctl.ResolveLaunchCmd(pin, opts.LaunchTarget, opts.NoYolo, extraDirs)
	if err != nil {
		return err
	}

	// Release the setup-phase workspace lock right before this blocking
	// interactive `docker run`. This is NOT "container creation is done" —
	// dc.Run below is what actually creates the container, so releasing
	// here means container creation itself happens unlocked. That's a
	// deliberate, benign race: a second `vibrate` racing this one can only
	// reach `docker run --name <containerName>` after us, and docker itself
	// enforces name uniqueness (the second invocation fails with "name
	// already in use" rather than corrupting anything). The alternative —
	// holding the lock through the interactive attach — would block a
	// legitimate second `vibrate` joining this now-live session, which is a
	// supported workflow (see internal/lockfile).
	opts.releaseLock()

	return dc.Run(ctx, docker.RunSpec{
		Image:         imageTag,
		ContainerName: containerName,
		Hostname:      workspace.Hostname(wsDir),
		GroupAdd:      dockerGroupAdd,
		Interactive:   true,
		Cmd:           launchCmd,
		// F1: --init wires tini as PID 1 inside the container. Without
		// it, processes left behind by the user's shell (orphan node
		// servers, dead playwright children, MCP servers killed mid-
		// stream) accumulate as zombies — visible as <defunct> entries
		// in ps and a slow leak of process-table slots. tini reaps them
		// and forwards signals (Ctrl-C reaches the foreground shell
		// rather than being eaten by docker's default PID-1 shim).
		Init: true,
		// F2: docker's default /dev/shm is 64MB. Playwright / Chromium
		// crashes mid-run when shared memory fills up (the symptom is
		// a cryptic "Target.attachToBrowserTarget failed" on the first
		// page that allocates ~50MB of canvas). 2GB is comfortably
		// above any single-page workload.
		ShmSize: "2g",
		Volumes: volumes,
		Env:     envVars,
		Labels:  labels,
		// host network keeps host.docker.internal cheap and lets
		// in-container tools reach host services without --add-host.
		// We use bridge instead of host to keep Linux/macOS behavior
		// uniform; --add-host below patches in host.docker.internal.
		AddHosts: []string{"host.docker.internal:host-gateway"},
		// Land in the workspace, not the user's $HOME — the workspace
		// is mounted at the same absolute path on both sides, so this
		// mirrors what `cd <project>` on the host would put you in.
		WorkingDir: wsDir,
		Stdin:      opts.Stdin,
		Stdout:     opts.Stdout,
		Stderr:     opts.Stderr,
	})
}

// execIntoContainer adapts Options to containerctl.ExecInto — a thin seam so
// execIntoContainerFn (internal/app/app.go) and resolve_launch_test.go's
// stubbing of it keep working unchanged. See internal/containerctl for the
// mount/launch-cmd resolution, the pre-flight running check, and the actual
// `docker exec`.
func execIntoContainer(ctx context.Context, dc docker.Client,
	containerName, wsDir string, pin config.Pin, opts Options,
) error {
	return containerctl.ExecInto(ctx, dc, containerName, wsDir, pin,
		opts.LaunchTarget, opts.NoYolo, opts.releaseLock,
		opts.Stdin, opts.Stdout, opts.Stderr)
}

// ─── --login machinery ───────────────────────────────────────────────────────

// waitForEntrypoint adapts to containerctl.WaitForEntrypoint — a thin seam
// so waitForEntrypointFn (internal/app/app.go) and resolve_launch_test.go's
// stubbing of it keep working unchanged.
func waitForEntrypoint(ctx context.Context, dc docker.Client, containerName string) error {
	return containerctl.WaitForEntrypoint(ctx, dc, containerName)
}

// runLoginStep adapts Options to harnesslogin.RunStep — a thin seam so
// runLoginStepFn (internal/app/app.go) and resolve_launch_test.go's stubbing
// of it keep working unchanged. See internal/harnesslogin for the actual
// login-exec, URL-scraping, and auth-writeback mechanics.
func runLoginStep(ctx context.Context, dc docker.Client, containerName, containerUser string,
	flow *harness.LoginFlow, opts Options,
) error {
	return harnesslogin.RunStep(ctx, dc, containerName, containerUser, flow,
		opts.Stdin, opts.Stdout, opts.Stderr)
}

// runIntegrationReadiness evaluates every LaunchCheck declared by registered
// integrations. It replaces the old hard-fail runLaunchPrereqs with a
// user-friendly model:
//
//   - Each failing check prints a warning with a fix hint and the exact
//     command to run.
//   - Checks with FixNow set offer an inline "[y/N] Bootstrap now?" prompt
//     when stdin is a terminal. On confirmation the fix runs, the result is
//     merged into the pin, and the updated pin (plus a dirty flag) are
//     returned so the caller can persist it before launching.
//   - A failing check NEVER aborts the launch — the integration is simply
//     dormant. The user always reaches their container.
//
// Returns (pin, dirty, err). dirty is true when a FixNow ran successfully
// and the pin was updated; the caller should re-persist to .vb.
func runIntegrationReadiness(
	ctx context.Context,
	pin config.Pin,
	wsDir string,
	opts Options,
) (config.Pin, bool, error) {
	all := integration.All()
	if len(all) == 0 {
		return pin, false, nil
	}

	hostname, _ := os.Hostname()
	lc := integration.LaunchCheckContext{
		WsDir:        wsDir,
		ProjectName:  filepath.Base(wsDir),
		Hostname:     hostname,
		Extensions:   pin.Extensions,
		Prereqs:      pin.Prereqs,
		Integrations: pin.Integrations,
	}

	pinDirty := false

	for _, integ := range all {
		if len(integ.LaunchChecks) == 0 {
			continue
		}
		for _, check := range integ.LaunchChecks {
			probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			result := check.Check(probeCtx, lc)
			cancel()

			if result.OK {
				continue
			}

			// Print the warning block.
			fmt.Fprintf(opts.Stderr, "\n  ⚠  [%s] %s\n", integ.ID, result.Message)
			if result.Hint != "" {
				fmt.Fprintf(opts.Stderr, "     hint: %s\n", result.Hint)
			}
			if result.FixCmd != "" {
				fmt.Fprintf(opts.Stderr, "     run:  %s\n", result.FixCmd)
			}

			// Offer inline fix when available and stdin is a terminal.
			if result.FixNow != nil && isStdinTTY(opts.Stdin) {
				fmt.Fprintf(opts.Stderr, "     Bootstrap now? [y/N] ")
				var answer string
				_, _ = fmt.Fscanln(opts.Stdin, &answer)
				if strings.ToLower(strings.TrimSpace(answer)) == "y" {
					prereqID, res, fixErr := result.FixNow(ctx, lc)
					if fixErr != nil {
						fmt.Fprintf(opts.Stderr, "     ✗ bootstrap failed: %v\n", fixErr)
					} else if prereqID != "" {
						if pin.Prereqs == nil {
							pin.Prereqs = make(map[string]map[string]string)
						}
						pin.Prereqs[prereqID] = res
						lc.Prereqs = pin.Prereqs // keep context fresh for subsequent checks
						pinDirty = true
						fmt.Fprintf(opts.Stderr, "     ✓ bootstrap complete — key saved to .vb\n")
					}
				}
			}
		}
	}

	fmt.Fprintln(opts.Stderr) // blank line after any warnings
	return pin, pinDirty, nil
}

// isStdinTTY reports whether in is an *os.File pointing at a character
// device (a real terminal). Returns false for pipes, buffers, and nil.
func isStdinTTY(in io.Reader) bool {
	f, ok := in.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// ensureLLMProviderRunning launches the host-side local provider if the
// pin specifies one (Ollama / LM Studio). For cloud providers this is
// a no-op.
//
// The function returns an error if the local provider can't be
// reached AND can't be auto-started — abort the launch rather than
// running a container that will immediately fail.
func ensureLLMProviderRunning(ctx context.Context, pin config.Pin, stderr io.Writer) error {
	if pin.LLM == nil {
		return nil
	}
	p, ok := localprovider.ByID(pin.LLM.Provider)
	if !ok {
		// Not a local provider — nothing to start.
		return nil
	}
	url := pin.LLM.BaseURL
	if url == "" {
		url = p.DefaultURL()
	}
	fmt.Fprintf(stderr, "→ Ensuring %s is running at %s ...\n", p.Name(), url)

	startCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := p.EnsureRunning(startCtx, url, pin.LLM.Model); err != nil {
		return fmt.Errorf("local provider %s not reachable: %w", p.Name(), err)
	}
	fmt.Fprintf(stderr, "  ✓ %s reachable\n", p.Name())
	return nil
}
