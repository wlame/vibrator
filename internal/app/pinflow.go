package app

// Package app: pin lifecycle — loading the workspace's pin, applying CLI
// flag overrides, running the setup wizard when required fields are still
// missing, validating the resolved pin, and persisting it back to .vb.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	vibrator "github.com/wlame/vibrator"
	"github.com/wlame/vibrator/internal/config"
	"github.com/wlame/vibrator/internal/dockerfile"
	"github.com/wlame/vibrator/internal/extensions"
	"github.com/wlame/vibrator/internal/harness"
	"github.com/wlame/vibrator/internal/hostprobe"
	"github.com/wlame/vibrator/internal/profile"
	"github.com/wlame/vibrator/internal/wizard"
)

// loadWorkspaceAndPin resolves the workspace root and reads any
// existing .vb. Returns (workspaceDir, pin, pinPath, error). When no
// .vb exists, pin is the zero value and pinPath is $PWD/.vb.
func loadWorkspaceAndPin(opts Options) (string, config.Pin, string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", config.Pin{}, "", err
	}

	var pin config.Pin
	var pinPath string

	existing, err := config.FindPin(cwd)
	switch {
	case err == nil:
		loaded, err := config.Load(existing)
		if err != nil {
			return "", config.Pin{}, "", fmt.Errorf("load %s: %w", existing, err)
		}
		pin = *loaded
		pinPath = existing
		// Workspace root is the directory the pin lives in.
		fmt.Fprintf(opts.Stderr, "→ Loaded pin: %s\n", existing)
		return filepath.Dir(existing), pin, pinPath, nil
	case errors.Is(err, os.ErrNotExist):
		// No pin — workspace is $PWD; pin will be written at $PWD/.vb if saved.
		return cwd, pin, filepath.Join(cwd, config.PinFileName), nil
	default:
		return "", config.Pin{}, "", err
	}
}

// applyFlagOverrides folds non-empty CLI flag values onto the pin.
// Flags always win — the pin is the saved baseline, flags are the
// per-invocation overlay.
func applyFlagOverrides(pin *config.Pin, opts Options) {
	if opts.Harness != "" {
		pin.Harness = opts.Harness
	}
	if opts.Profile != "" {
		pin.Profile = opts.Profile
	}
	if opts.Shell != "" {
		pin.Shell = opts.Shell
	}
	if len(opts.With) > 0 {
		pin.With = append([]string{}, opts.With...)
	}
	if len(opts.No) > 0 {
		pin.No = append([]string{}, opts.No...)
	}
	if len(opts.ExtensionIDs) > 0 {
		pin.Extensions = append([]string{}, opts.ExtensionIDs...)
	}
	if len(opts.Mounts) > 0 {
		pin.Mounts = append([]string{}, opts.Mounts...)
	}
	// Bool flags can't distinguish "unset" from "false", so NoYolo is only
	// applied when the CLI flag was explicitly passed (NoYoloSet) — a bare
	// `vibrate` in a workspace pinned no_yolo=true must not clobber it.
	if opts.NoYoloSet {
		pin.NoYolo = opts.NoYolo
	}
}

// needsWizard reports whether any required field is missing after
// merging flags + pin. If harness is set we consider the pin
// "sufficient" — profile/shell have defaults the resolver can fill in.
func needsWizard(pin config.Pin) bool {
	return pin.Harness == ""
}

// runWizard probes the host, loads the extensions, and runs the wizard.
// Returns the wizard.Result so the caller can check Cancelled.
func runWizard(ctx context.Context, initial config.Pin, wsDir string) (wizard.Result, error) {
	home, _ := os.UserHomeDir()
	detected, _ := hostprobe.ProbeAll(home)

	entries, err := extensions.LoadAll(vibrator.ExtensionsFS)
	if err != nil {
		return wizard.Result{}, fmt.Errorf("load extensions: %w", err)
	}

	return wizard.Run(ctx, wizard.Input{
		Initial:      initial,
		WorkspaceDir: wsDir,
		HostDetected: detected,
		Extensions:   entries,
	})
}

// validatePin checks the pin has the minimum data needed to proceed.
// Defaults are applied here so downstream code can assume non-empty
// values.
func validatePin(pin config.Pin) error {
	if pin.Harness == "" {
		return fmt.Errorf("no harness set (pass --harness=... or run without --no-wizard)")
	}
	if _, ok := harness.ByID(pin.Harness); !ok {
		return fmt.Errorf("unknown harness %q (valid: %s)",
			pin.Harness, strings.Join(harness.IDs(), ", "))
	}
	// The shell value from .vb reaches `docker exec` argv ("/bin/"+shell)
	// even on container-reuse paths that never run the Dockerfile
	// generator's own validation — so reject bad values here, up front.
	if pin.Shell != "" && !dockerfile.SupportedShell(pin.Shell) {
		return fmt.Errorf("unsupported shell %q in .vb (valid: bash, zsh, fish)", pin.Shell)
	}
	return nil
}

// persistPin saves the pin and (idempotently) ensures `.vb` is
// gitignored. Prints a confirmation line to stderr.
func persistPin(pinPath string, pin *config.Pin, stderr io.Writer) error {
	if pin.Profile == "" {
		pin.Profile = profile.IDFull
	}
	if pin.Shell == "" {
		pin.Shell = "zsh"
	}
	if err := config.Save(pinPath, pin); err != nil {
		return err
	}
	wsDir := filepath.Dir(pinPath)
	added, err := config.AppendToGitignore(wsDir, pin.HasSecrets())
	if err != nil {
		fmt.Fprintf(stderr, "  warning: could not update .gitignore: %v\n", err)
	} else if added {
		fmt.Fprintf(stderr, "→ Added .vb to %s/.gitignore\n", wsDir)
	}
	fmt.Fprintf(stderr, "→ Saved pin: %s\n", pinPath)
	return nil
}
