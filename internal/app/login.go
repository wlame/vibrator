package app

// Package app: --login machinery — resolving a harness's login flow,
// finishing a detached login-mode container start, and rejecting --login
// for harnesses that don't support it.

import (
	"context"
	"fmt"

	"github.com/wlame/vibrator/internal/config"
	"github.com/wlame/vibrator/internal/containeruser"
	"github.com/wlame/vibrator/internal/docker"
	"github.com/wlame/vibrator/internal/harness"
)

// loginFlowFor resolves the pin harness's LoginFlow, or nil if the harness
// isn't registered or declares no login. runLoginStep treats a nil flow as
// a defensive no-op.
func loginFlowFor(pin config.Pin) *harness.LoginFlow {
	h, ok := harness.ByID(pin.Harness)
	if !ok {
		return nil
	}
	return h.LoginFlow()
}

// loginLaunch finishes a LoginMode start: waits for the entrypoint, runs
// the auth login step (warn-only — a failed login still gets a shell so
// the user can retry inside), and execs in. The detached sleep-infinity
// container was created solely for this handoff; if the exec never
// succeeds the user is left with an invisible background container, so
// the error path removes it.
func loginLaunch(ctx context.Context, dc docker.Client, containerName, wsDir string, pin config.Pin, opts Options) error {
	if err := waitForEntrypointFn(ctx, dc, containerName); err != nil {
		fmt.Fprintf(opts.Stderr, "⚠  entrypoint readiness check timed out: %v\n", err)
	}
	if err := runLoginStepFn(ctx, dc, containerName, containeruser.Resolve(opts.Username), loginFlowFor(pin), opts); err != nil {
		fmt.Fprintf(opts.Stderr, "⚠  login step failed: %v\n", err)
	}
	if err := execIntoContainerFn(ctx, dc, containerName, wsDir, pin, opts); err != nil {
		fmt.Fprintf(opts.Stderr, "→ Removing login container %s after failed attach\n", containerName)
		if rerr := dc.Remove(ctx, docker.RemoveContainer, containerName, true); rerr != nil {
			fmt.Fprintf(opts.Stderr, "⚠  could not remove %s: %v\n", containerName, rerr)
		}
		return err
	}
	return nil
}

// validateLoginTarget rejects --login for harnesses that declare no
// LoginFlow (login is unsupported for them). Data-driven: the harness's
// LoginFlow() is the single source, so a newly login-capable harness needs
// no change here.
func validateLoginTarget(harnessID string, loginMode bool) error {
	if !loginMode {
		return nil
	}
	h, ok := harness.ByID(harnessID)
	if !ok || h.LoginFlow() == nil {
		return fmt.Errorf("--login is not supported for the %s harness", harnessID)
	}
	return nil
}
