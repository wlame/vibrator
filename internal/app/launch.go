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
	"github.com/wlame/vibrator/internal/containeruser"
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

// runContainer composes a workspace + pin into a single `docker run`
// invocation: resolve user mounts → assemble env vars (internal/containerenv)
// → assemble labels → assemble volumes (internal/volumeset) → resolve the
// launch command (internal/containerctl) → dc.Run. `docker run` is
// INTERACTIVE here (-it) because the user is dropping into a shell session;
// when they exit, docker returns and we return normally.
//
// enabledExts is the list of resolved Extension entries (in the same order
// as pin.Extensions) — forwarded into containerenv.Build so extension-
// declared `auth.env` host values (e.g. `codex-plugin-cc`'s OPENAI_API_KEY)
// actually reach the container.
func runContainer(ctx context.Context, dc docker.Client,
	imageTag, containerName, wsDir string,
	wsSpec workspace.Spec, pin config.Pin,
	enabledExts []*extensions.Entry, opts Options,
) error {
	wsHash := workspace.Fingerprint(wsSpec)

	// User-requested extra mounts (--mount / .vb `mounts`), resolved
	// fail-fast so a bad path aborts before we create anything; also feeds
	// the mounts-fingerprint label below.
	userMounts, err := mount.ResolveAll(pin.Mounts, wsDir)
	if err != nil {
		return err
	}

	// Full container environment, YOLO override last — see
	// internal/containerenv for the exact order and why it matters.
	envVars, err := containerenv.Build(pin, enabledExts, wsDir, opts.NoYolo)
	if err != nil {
		return err
	}

	// dindLabelKey/identityLabelKey/mountsLabelKey are documented at their
	// declaration (app.go) — resolveAndLaunch reads them back on the next
	// launch to decide whether the container must be recreated.
	labels := map[string]string{
		"vibrator.managed":   "true",
		"vibrator.harness":   pin.Harness,
		"vibrator.workspace": wsHash,
		"vibrator.path":      wsDir,
		dindLabelKey:         strconv.FormatBool(opts.DinD),
		identityLabelKey:     identityFingerprint(pin),
		mountsLabelKey:       mount.Fingerprint(userMounts),
	}

	// Full bind-mount set — see internal/volumeset for the assembly order
	// and probing; the harness lookup stays here so volumeset only ever
	// sees a resolved harness.Harness (or nil), never a bare ID string.
	h, _ := harness.ByID(pin.Harness)
	vs := volumeset.Build(volumeset.Request{
		Harness:       h,
		ContainerUser: containeruser.Resolve(opts.Username),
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

	// LoginMode: start detached (sleep infinity) so the entrypoint finishes
	// its full setup before the login step is injected; execIntoContainer
	// launches the harness itself afterward.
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

	// What to exec: harness CLI (default) or shell (vibrate shell), as an
	// explicit Cmd override — the Dockerfile still bakes shell as CMD for a
	// manual `docker run <image>` outside vibrate.
	launchCmd, err := containerctl.ResolveLaunchCmd(pin, opts.LaunchTarget, opts.NoYolo, extraDirs)
	if err != nil {
		return err
	}

	// Release the setup-phase lock right before this blocking interactive
	// run — NOT "creation is done" (dc.Run below creates the container). A
	// second `vibrate` racing this one can only reach `docker run --name`
	// after us, and docker's own name-uniqueness check makes that race
	// benign rather than blocking a legitimate join (see internal/lockfile).
	opts.releaseLock()

	return dc.Run(ctx, docker.RunSpec{
		Image:         imageTag,
		ContainerName: containerName,
		Hostname:      workspace.Hostname(wsDir),
		GroupAdd:      dockerGroupAdd,
		Interactive:   true,
		Cmd:           launchCmd,
		Init:          true, // tini as PID 1: reaps zombies, forwards signals
		ShmSize:       "2g", // docker's 64MB default crashes Playwright/Chromium
		Volumes:       volumes,
		Env:           envVars,
		Labels:        labels,
		AddHosts:      []string{"host.docker.internal:host-gateway"},
		WorkingDir:    wsDir, // workspace is mounted at the same absolute path host-side
		Stdin:         opts.Stdin,
		Stdout:        opts.Stdout,
		Stderr:        opts.Stderr,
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
