// Package wizard runs the interactive setup flow that fills in
// the pieces of a workspace pin (.vb) the user hasn't supplied via CLI
// flags.
//
// # Adaptive gating
//
// The wizard never asks for a value the caller already provided. Each
// step is shown only when its corresponding Pin field is unset. Users
// who pass `--harness=claude-code --profile=full --shell=zsh` see only
// the extensions selection step; users who pass nothing see the full
// flow.
//
// # Form library
//
// We use charmbracelet/huh (v1.0.0). huh forms are composed of Groups;
// each Group is one screen, conditionally hidden via WithHideFunc.
// Within a Group, multiple inputs share a screen.
//
// # Testing strategy
//
// huh forms are interactive TUI surfaces; programmatic interaction
// requires a PTY emulator we don't want to depend on. We split the
// wizard into:
//
//   - Pure helpers (summary.go, this file's gating logic) — unit-tested
//     against fixtures.
//   - Form composition (llm.go, extensions.go) — smoke-tested via the binary.
package wizard

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/charmbracelet/huh"

	"github.com/wlame/vibrator/internal/config"
	"github.com/wlame/vibrator/internal/extensions"
	"github.com/wlame/vibrator/internal/harness"
	"github.com/wlame/vibrator/internal/hostprobe"
)

// Input bundles everything the wizard needs to run. All fields are
// optional except Initial; Run handles nil gracefully.
type Input struct {
	// Initial is the partially-populated pin (typically: CLI flags
	// folded with any existing .vb). The wizard fills only the gaps.
	Initial config.Pin

	// WorkspaceDir is the absolute path to the project root, used for
	// the "Workspace:" line in the summary. May be empty.
	WorkspaceDir string

	// HostDetected is the result of hostprobe.ProbeAll, used to pre-check
	// extension entries that the user already has on the host.
	HostDetected map[string]hostprobe.Detected

	// Extensions is the loaded extensions (typically from
	// extensions.LoadAll). The wizard uses it for the selection step.
	Extensions map[string]*extensions.Entry
}

// Result is what Run returns when the wizard completes successfully.
type Result struct {
	// Pin is the fully-populated pin, ready to save to .vb.
	Pin config.Pin

	// Cancelled is true when the user hit Esc / Ctrl-C during the
	// wizard. Callers should treat this as "user backed out" and
	// neither save .vb nor proceed with build.
	Cancelled bool
}

// Steps tracks which wizard steps need to be shown for a given input.
// Exposed for unit-testing the gating decisions independently from the
// huh form layer.
type Steps struct {
	Harness    bool
	Profile    bool
	LLM        bool
	Extensions bool

	// ToolPacks asks which optional tool packs to bake in. Skipped when
	// the workspace already pins packs (via `with`/`no`), so re-running
	// the wizard on a configured workspace doesn't re-ask.
	ToolPacks bool
}

// PlanSteps computes which steps the wizard would show given an input.
// Pure function; no huh, no I/O. The wizard layer consumes this to
// decide which Groups to include.
//
// The LLM step depends on the chosen harness — it's planned only when
// (a) harness is known and (b) the harness supports LLM provider
// selection. If harness is itself a wizard step, LLM planning is
// deferred until after harness selection (handled at runtime).
func PlanSteps(in Input) Steps {
	var s Steps

	s.Harness = in.Initial.Harness == ""
	s.Profile = in.Initial.Profile == ""
	// No Shell step: it is cosmetic, reversible by editing `.vb`, and
	// persistPin already defaults it to zsh. Asking every user about it
	// spent a full wizard page on the least consequential field in the pin.
	// `--shell=bash|fish` still works, as does editing `.vb`.
	s.Extensions = true // always show extensions step — empty selection is valid
	s.ToolPacks = !pinsAnyToolPack(in.Initial)

	if !s.Harness {
		// Harness is known; we can decide LLM planning now.
		if h, ok := harness.ByID(in.Initial.Harness); ok && h.SupportsLLMProvider() && in.Initial.LLM == nil {
			s.LLM = true
		}
	} else {
		// Harness not yet chosen — LLM step will be decided after
		// harness selection. We mark s.LLM = true here; the runtime
		// form-builder re-checks SupportsLLMProvider once the user
		// picks a harness, hiding the LLM Group if necessary.
		s.LLM = in.Initial.LLM == nil
	}
	return s
}

// Run launches the wizard for the supplied input. Returns Result.Pin
// containing all fields populated (Initial + wizard answers).
//
// Returns Result{Cancelled: true} when the user aborts via Esc/Ctrl-C;
// any other error is a genuine failure (TTY missing, form configuration
// bug, etc.).
//
// The signature is built around huh.NewForm, which requires us to
// pre-allocate the value bindings; values flow back into Pin only after
// the form runs to completion.
func Run(ctx context.Context, in Input) (Result, error) {
	steps := PlanSteps(in)

	// Working copies of the pin's fields, used as huh value bindings.
	// Pre-populate from Initial so the form opens on the right default
	// (e.g., a step the user already partly filled).
	pin := in.Initial

	// Build the form groups based on which steps are needed. Each
	// builder may return scratch bindings that we commit into `pin`
	// after the form completes.
	var groups []*huh.Group
	groups = append(groups, buildCoreGroups(&pin, steps)...)

	var llmBinds *llmBindings
	if steps.LLM {
		llmGroups, b := buildLLMGroups(&pin)
		groups = append(groups, llmGroups...)
		llmBinds = b
	}

	var packSel *[]string
	if steps.ToolPacks {
		var g *huh.Group
		g, packSel = buildToolPacksGroup()
		groups = append(groups, g)
	}

	var extPreset *string
	if steps.Extensions {
		var g *huh.Group
		g, extPreset = buildExtensionPresetGroup()
		groups = append(groups, g)
	}

	// Run the huh form for the core steps (harness / profile / shell
	// / LLM). The extensions step is handled SEPARATELY below by a
	// custom Bubble Tea picker that supports tab navigation — huh
	// v1.0.0's MultiSelect renders one group per kind, which forces
	// the user through 5 sequential pages and makes most entries
	// invisible behind the "Plugins" first step.
	if len(groups) > 0 {
		form := huh.NewForm(groups...).WithTheme(huh.ThemeCharm())
		if err := form.RunWithContext(ctx); err != nil {
			if errors.Is(err, huh.ErrUserAborted) {
				return Result{Pin: pin, Cancelled: true}, nil
			}
			return Result{}, fmt.Errorf("wizard form: %w", err)
		}
	}

	// Post-form commit: fold scratch bindings into `pin`. Done outside
	// huh because huh.Group has no validate hook in v1.0.0.
	if llmBinds != nil {
		commitLLM(&pin, llmBinds)
		// If the wizard ran the LLM step but the chosen harness ended up
		// being one that doesn't actually support an LLM provider step
		// (e.g., user switched to claude-code mid-flow), drop the LLM
		// section so .vb stays clean.
		if !harnessSupportsLLM(pin.Harness) {
			pin.LLM = nil
		}
	}

	if packSel != nil {
		commitToolPacks(&pin, *packSel)
	}

	// Resolve the extensions preset. Only "Choose individually" opens the
	// tabbed picker; the other three resolve to an ID list directly, which
	// is what turns the heaviest wizard step into a single keystroke.
	if steps.Extensions && len(in.Extensions) > 0 && pin.Harness != "" {
		choice := presetRecommended
		if extPreset != nil {
			choice = *extPreset
		}
		switch choice {
		case presetNone:
			pin.Extensions = nil
		case presetAll:
			pin.Extensions = allExtensionIDs(pin.Harness, in.Extensions)
		case presetCustom:
			res, err := RunPicker(ctx, pickerInput{
				HarnessID:        pin.Harness,
				Entries:          in.Extensions,
				HostDetected:     in.HostDetected,
				InitialSelection: pin.Extensions,
			})
			if err != nil {
				return Result{}, fmt.Errorf("extension picker: %w", err)
			}
			if res.Cancelled {
				return Result{Pin: pin, Cancelled: true}, nil
			}
			pin.Extensions = res.SelectedIDs
		default: // presetRecommended
			pin.Extensions = recommendedExtensionIDs(pin.Harness, in.Extensions, in.HostDetected)
		}

		// Model-pinned subagents: if any selected entry declares pinned
		// models, ask ONCE whether to keep them or strip them at build.
		// Keep (false) is the default — vendored content ships as
		// curated unless the user explicitly opts out.
		var harnessEntries []*extensions.Entry
		for _, e := range in.Extensions {
			if e.Harness == pin.Harness {
				harnessEntries = append(harnessEntries, e)
			}
		}
		if pinned := pinnedModelsIn(harnessEntries, pin.Extensions); len(pinned) > 0 {
			form := huh.NewForm(huh.NewGroup(
				huh.NewSelect[bool]().
					Title("Pinned subagent models").
					Description(fmt.Sprintf(
						"Selected subagents pin specific models (%s). Keep the pins, or strip them so the agents inherit your session model?",
						strings.Join(pinned, ", "))).
					Options(
						huh.NewOption("Keep pinned models (as curated)", false),
						huh.NewOption("Strip pins — inherit the session model", true),
					).
					Value(&pin.StripPinnedModels),
			)).WithTheme(huh.ThemeCharm())
			if err := form.RunWithContext(ctx); err != nil {
				if errors.Is(err, huh.ErrUserAborted) {
					return Result{Pin: pin, Cancelled: true}, nil
				}
				return Result{}, fmt.Errorf("pinned-models step: %w", err)
			}
		}
	}

	return Result{Pin: pin}, nil
}

// pinnedModelsIn returns the union of PinnedModels across the selected
// entry IDs, deduplicated, first-seen order. Drives the one-shot
// keep-or-strip wizard question: empty result = question never shown.
func pinnedModelsIn(entries []*extensions.Entry, selected []string) []string {
	sel := make(map[string]bool, len(selected))
	for _, id := range selected {
		sel[id] = true
	}
	var out []string
	seen := map[string]bool{}
	for _, e := range entries {
		if !sel[e.ID] {
			continue
		}
		for _, m := range e.PinnedModels {
			if !seen[m] {
				seen[m] = true
				out = append(out, m)
			}
		}
	}
	return out
}

// buildCoreGroups assembles the harness/profile/shell groups based on
// the Steps plan. Each Group is hidden when the corresponding field is
// already set in Initial.
//
// We could write these as one big function, but splitting out
// per-concern keeps each builder focused on one thing.
func buildCoreGroups(pin *config.Pin, steps Steps) []*huh.Group {
	var groups []*huh.Group

	if steps.Harness {
		// Build harness options from the registry so the wizard stays in
		// sync with whatever harnesses are linked into this build.
		harnesses := harness.All()
		opts := make([]huh.Option[string], 0, len(harnesses))
		for _, h := range harnesses {
			opts = append(opts, huh.NewOption(h.Name()+" ("+h.ID()+")", h.ID()))
		}
		groups = append(groups, huh.NewGroup(
			huh.NewSelect[string]().
				Title("Agent harness").
				Description("Which AI coding harness will run in the container?").
				Options(opts...).
				Value(&pin.Harness),
		))
	}

	if steps.Profile {
		groups = append(groups, huh.NewGroup(
			huh.NewSelect[string]().
				Title("Base profile").
				Description("Bundle of always-on features for the image.").
				Options(
					huh.NewOption("minimal — bare CLI, ~600 MB", "minimal"),
					huh.NewOption("backend — Python + Go + Postgres tools", "backend"),
					huh.NewOption("frontend — Node + Playwright + browser bins", "frontend"),
					huh.NewOption("full — everything (default)", "full"),
				).
				Value(&pin.Profile),
		))
	}

	return groups
}

// toolPacks are the optional multi-tool features offered as a single
// wizard step. Kept as data so adding a pack is a Registry entry plus a
// row here — see internal/feature for what each installs.
//
// Deliberately NOT every feature: language toolchains are profile-shaped
// decisions and stay in the profile step. These are the bundles a user
// picks per-project regardless of language.
var toolPacks = []struct{ ID, Label string }{
	{"net-debug", "Network debugging — mtr, tcpdump, lsof, strace, iperf3, netcat (~30 MB)"},
	{"shell-quality", "Shell quality — shellcheck, shfmt, entr, direnv, hyperfine (~40 MB)"},
	{"git-extras", "Git ecosystem — git-lfs, pre-commit, git-filter-repo, lazygit (~60 MB)"},
	{"modern-cli", "Modern CLI — sd, httpie, watchexec (~40 MB)"},
	{"k8s", "Kubernetes — kubectl, helm, k9s, stern, kustomize (~200 MB)"},
}

// pinsAnyToolPack reports whether the pin already expresses a decision
// about any pack, in either direction. A pack in `no` counts: the user
// said no once and shouldn't be asked again.
func pinsAnyToolPack(pin config.Pin) bool {
	for _, p := range toolPacks {
		for _, id := range pin.With {
			if id == p.ID {
				return true
			}
		}
		for _, id := range pin.No {
			if id == p.ID {
				return true
			}
		}
	}
	return false
}

// buildToolPacksGroup builds the pack multi-select and returns the group
// plus a scratch binding the caller commits into pin.With after the form
// runs (huh has no per-group commit hook in v1.0.0).
func buildToolPacksGroup() (*huh.Group, *[]string) {
	var selected []string
	opts := make([]huh.Option[string], 0, len(toolPacks))
	for _, p := range toolPacks {
		opts = append(opts, huh.NewOption(p.Label, p.ID))
	}
	group := huh.NewGroup(
		huh.NewMultiSelect[string]().
			Title("Optional tool packs").
			Description("Extra CLI bundles baked into the image. None are required; skip with Enter.").
			Options(opts...).
			Value(&selected),
	)
	return group, &selected
}

// commitToolPacks folds the chosen packs into pin.With, and records the
// rejected ones in pin.No.
//
// Recording the rejections is what makes the step self-silencing: without
// it, a user who wants no packs is asked again on every reconfigure, since
// "chose nothing" and "never asked" would look identical in the pin.
func commitToolPacks(pin *config.Pin, selected []string) {
	chosen := make(map[string]bool, len(selected))
	for _, id := range selected {
		chosen[id] = true
	}
	for _, p := range toolPacks {
		if chosen[p.ID] {
			if !containsID(pin.With, p.ID) {
				pin.With = append(pin.With, p.ID)
			}
			continue
		}
		if !containsID(pin.No, p.ID) {
			pin.No = append(pin.No, p.ID)
		}
	}
}

func containsID(ids []string, want string) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}

// buildExtensionPresetGroup builds the extensions preset step and returns
// the group plus a scratch binding the caller reads after the form runs.
//
// Why a preset at all: the catalogue is ~40 entries for the main harnesses,
// and asking a first-time user to adjudicate all of them is the single
// heaviest moment in the wizard — for the LEAST consequential choice in it.
// Extensions are purely additive and changeable later with `vibrate
// reconfigure`, unlike profile, which decides a multi-GB image in one
// keystroke. So the common paths are one keystroke here too, and the full
// picker is still one keystroke away.
func buildExtensionPresetGroup() (*huh.Group, *string) {
	choice := presetRecommended
	group := huh.NewGroup(
		huh.NewSelect[string]().
			Title("Extensions").
			Description("Plugins, MCP servers, skills and agents baked into the image.").
			Options(
				huh.NewOption("Recommended — the catalogue defaults, plus anything already on your host", presetRecommended),
				huh.NewOption("None — add later with `vibrate reconfigure`", presetNone),
				huh.NewOption("Everything — the whole catalogue for this harness", presetAll),
				huh.NewOption("Choose individually… — open the full picker", presetCustom),
			).
			Value(&choice),
	)
	return group, &choice
}
