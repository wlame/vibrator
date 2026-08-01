package app

import (
	"context"
	"fmt"
	"strconv"

	"github.com/wlame/vibrator/internal/config"
	"github.com/wlame/vibrator/internal/containerctl"
	"github.com/wlame/vibrator/internal/containerenv"
	"github.com/wlame/vibrator/internal/containeruser"
	"github.com/wlame/vibrator/internal/docker"
	"github.com/wlame/vibrator/internal/dockerfile"
	"github.com/wlame/vibrator/internal/extensions"
	"github.com/wlame/vibrator/internal/harness"
	"github.com/wlame/vibrator/internal/harnesslogin"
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
		// host network keeps host.docker.internal cheap and lets
		// in-container tools reach host services without --add-host.
		// We use bridge instead of host to keep Linux/macOS behavior
		// uniform; --add-host below patches in host.docker.internal.
		AddHosts:   []string{"host.docker.internal:host-gateway"},
		WorkingDir: wsDir, // workspace is mounted at the same absolute path host-side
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
