package app

// Package app: dockerfile + workspace spec resolution — turning a pin
// plus CLI flags into the concrete dockerfile.Spec and workspace.Spec the
// rest of the orchestrator builds and runs.

import (
	"fmt"

	vibrator "github.com/wlame/vibrator"
	"github.com/wlame/vibrator/internal/config"
	"github.com/wlame/vibrator/internal/containeruser"
	"github.com/wlame/vibrator/internal/dockerfile"
	"github.com/wlame/vibrator/internal/extensions"
	"github.com/wlame/vibrator/internal/feature"
	"github.com/wlame/vibrator/internal/harness"
	"github.com/wlame/vibrator/internal/profile"
	"github.com/wlame/vibrator/internal/workspace"
)

// resolveExtensionsAndFeatures loads+validates the pin's extension entries and
// computes the final enabled feature list (profile + harness-required +
// extension deps + optional docker-cli, with `with`/`no` deltas applied).
//
// Shared by buildSpecs and runHookReadiness so both see an identical feature
// set — the hook check must reason about exactly the features the build will
// bake, or it would prompt about a tool that's actually present (or miss one).
func resolveExtensionsAndFeatures(pin config.Pin, opts Options) ([]*extensions.Entry, []string, error) {
	h, ok := harness.ByID(pin.Harness)
	if !ok {
		return nil, nil, fmt.Errorf("unknown harness %q", pin.Harness)
	}

	profileID := pin.Profile
	if profileID == "" {
		profileID = profile.IDFull
	}
	p, ok := profile.ByID(profileID)
	if !ok {
		return nil, nil, fmt.Errorf("unknown profile %q", profileID)
	}

	// Extensions entries: validate that every requested ID exists. Loaded
	// before feature resolution so each entry's `deps.features` can be
	// folded into the feature `initial` set — without this step the
	// `deps:` declarations in extensions files are documentation-only and
	// the install snippets blow up at build time (e.g., `npm: not found`
	// when a node-dependent MCP is selected under a non-node profile).
	var catEntries []*extensions.Entry
	if len(pin.Extensions) > 0 {
		all, err := extensions.LoadAll(vibrator.ExtensionsFS)
		if err != nil {
			return nil, nil, fmt.Errorf("load extensions: %w", err)
		}
		for _, id := range pin.Extensions {
			key := h.ID() + "/" + id
			entry, ok := all[key]
			if !ok {
				return nil, nil, fmt.Errorf(
					"extensions entry %q not found for harness %q", id, h.ID())
			}
			catEntries = append(catEntries, entry)
		}
	}

	// Resolve features: profile + harness-required + extensions deps, then
	// with/no deltas. Extensions deps land in `initial` (same tier as
	// harness requirements) so `--no` can still strip them if the user
	// really insists — matching the existing precedence pattern.
	initial := append([]string{}, p.Features...)
	initial = append(initial, h.RequiredFeatures()...)
	for _, e := range catEntries {
		initial = append(initial, e.Deps.Features...)
	}
	// NB: --dind deliberately does NOT add any feature here. The docker CLI
	// is baked into the base image for every variant, so the image content
	// is identical with or without --dind. That keeps toggling --dind a
	// run-time-only decision (socket mount + container recreate), never an
	// image rebuild. See resolveAndLaunch for the container-side handling.
	resolved, err := feature.Resolve(initial, pin.With, pin.No)
	if err != nil {
		return nil, nil, fmt.Errorf("resolve features: %w", err)
	}
	return catEntries, resolved.Enabled, nil
}

// buildSpecs materializes the dockerfile + workspace specs the rest of
// the orchestrator works with. Most of the logic mirrors what
// internal/cli/build.go's resolveSpec does — same precedence rules
// (flags > pin > defaults).
func buildSpecs(pin config.Pin, opts Options) (dockerfile.Spec, workspace.Spec, error) {
	h, ok := harness.ByID(pin.Harness)
	if !ok {
		return dockerfile.Spec{}, workspace.Spec{}, fmt.Errorf("unknown harness %q", pin.Harness)
	}

	profileID := pin.Profile
	if profileID == "" {
		profileID = profile.IDFull
	}
	shell := pin.Shell
	if shell == "" {
		shell = "zsh"
	}

	catEntries, enabled, err := resolveExtensionsAndFeatures(pin, opts)
	if err != nil {
		return dockerfile.Spec{}, workspace.Spec{}, err
	}

	feats := make([]feature.Feature, 0, len(enabled))
	for _, id := range enabled {
		fe, _ := feature.ByID(id)
		feats = append(feats, fe)
	}

	dfSpec := dockerfile.Spec{
		Harness:           h,
		Profile:           profileID,
		Shell:             shell,
		Features:          feats,
		Extensions:        catEntries,
		StripPinnedModels: pin.StripPinnedModels,
		Username:          containeruser.Resolve(opts.Username),
		HostUID:           containeruser.ResolveUID(opts.HostUID),
		HostGID:           containeruser.ResolveGID(opts.HostGID),
		VibratorVersion:   opts.VibratorVersion,
	}

	wsSpec := workspace.Spec{
		Harness:    h.ID(),
		Profile:    profileID,
		Shell:      shell,
		Features:   enabled,
		Extensions: pin.Extensions,
		Username:   containeruser.Resolve(opts.Username),
	}
	return dfSpec, wsSpec, nil
}
