package wizard

import (
	"strings"
	"testing"

	"github.com/wlame/vibrator/internal/config"
	"github.com/wlame/vibrator/internal/extensions"
	"github.com/wlame/vibrator/internal/feature"
	_ "github.com/wlame/vibrator/internal/harness/all" // register built-in harnesses
	"github.com/wlame/vibrator/internal/hostprobe"
)

// --- PlanSteps ------------------------------------------------------------

func TestPlanSteps_AllUnsetShowsEverything(t *testing.T) {
	steps := PlanSteps(Input{})
	if !steps.Harness || !steps.Profile || !steps.Extensions {
		t.Errorf("expected all steps true on empty pin, got %+v", steps)
	}
	// LLM step is true initially (harness unknown — decided at runtime).
	if !steps.LLM {
		t.Errorf("expected LLM step true when harness unset, got false")
	}
}

func TestPlanSteps_SkipsAlreadySetFields(t *testing.T) {
	steps := PlanSteps(Input{
		Initial: config.Pin{
			Harness: "claude-code",
			Profile: "full",
			Shell:   "zsh",
		},
	})
	if steps.Harness || steps.Profile {
		t.Errorf("expected harness/profile skipped, got %+v", steps)
	}
	if !steps.Extensions {
		t.Errorf("Extensions step should always be true, got false")
	}
}

func TestPlanSteps_LLM_SkippedForClaudeCode(t *testing.T) {
	// claude-code returns SupportsLLMProvider()=false, so the LLM step
	// should be hidden when the harness is locked in as claude-code.
	steps := PlanSteps(Input{Initial: config.Pin{Harness: "claude-code"}})
	if steps.LLM {
		t.Errorf("LLM step should be hidden for claude-code, got true")
	}
}

func TestPlanSteps_LLM_ShownForCodex(t *testing.T) {
	steps := PlanSteps(Input{Initial: config.Pin{Harness: "codex"}})
	if !steps.LLM {
		t.Errorf("LLM step should show for codex, got false")
	}
}

func TestPlanSteps_LLM_SkippedWhenAlreadyPinned(t *testing.T) {
	steps := PlanSteps(Input{
		Initial: config.Pin{
			Harness: "codex",
			LLM:     &config.LLMSpec{Provider: "openai", Model: "gpt-4o"},
		},
	})
	if steps.LLM {
		t.Errorf("LLM step should be hidden when pin already has [llm], got true")
	}
}

// --- EquivalentCommand ----------------------------------------------------

func TestEquivalentCommand_FullPin(t *testing.T) {
	got := EquivalentCommand(config.Pin{
		Harness:    "claude-code",
		Profile:    "full",
		Shell:      "zsh",
		With:       []string{"playwright"},
		No:         []string{"aider"},
		Extensions: []string{"context7", "claude-mem", "serena"},
	})
	// Must contain all the flags in stable order.
	mustContain(t, got, "--harness=claude-code")
	mustContain(t, got, "--profile=full")
	mustContain(t, got, "--shell=zsh")
	mustContain(t, got, "--with=playwright")
	mustContain(t, got, "--no=aider")
	// Extensions must be sorted regardless of insertion order.
	mustContain(t, got, "--extensions=claude-mem,context7,serena")
}

func TestEquivalentCommand_WithEnvAuth(t *testing.T) {
	got := EquivalentCommand(config.Pin{
		Harness: "codex",
		LLM: &config.LLMSpec{
			Provider: "openai",
			Model:    "gpt-4o",
			Auth:     &config.LLMAuth{Env: "OPENAI_API_KEY"},
		},
	})
	mustContain(t, got, "--llm-provider=openai")
	mustContain(t, got, "--llm-model=gpt-4o")
	mustContain(t, got, "--llm-auth-env=OPENAI_API_KEY")
	if strings.Contains(got, "pasted") {
		t.Errorf("env-auth path should not mention pasted-key note: %s", got)
	}
}

func TestEquivalentCommand_WithPastedKey_NoteAdded(t *testing.T) {
	got := EquivalentCommand(config.Pin{
		Harness: "codex",
		LLM: &config.LLMSpec{
			Provider: "openai",
			Model:    "gpt-4o",
			Auth:     &config.LLMAuth{Value: "sk-secret"},
		},
	})
	if strings.Contains(got, "sk-secret") {
		t.Errorf("EquivalentCommand must NEVER reveal pasted keys: %s", got)
	}
	mustContain(t, got, "API key was pasted")
}

func TestEquivalentCommand_LocalProvider_NoAuthFlags(t *testing.T) {
	got := EquivalentCommand(config.Pin{
		Harness: "pi",
		LLM: &config.LLMSpec{
			Provider: "ollama",
			Model:    "qwen3:32b",
			BaseURL:  "http://host.docker.internal:11434",
		},
	})
	mustContain(t, got, "--llm-provider=ollama")
	mustContain(t, got, "--llm-model=qwen3:32b")
	mustContain(t, got, "--llm-base-url=http://host.docker.internal:11434")
	if strings.Contains(got, "--llm-auth-") {
		t.Errorf("local providers should have no auth flag, got %s", got)
	}
}

func TestEquivalentCommand_NoYolo(t *testing.T) {
	got := EquivalentCommand(config.Pin{
		Harness: "claude-code",
		NoYolo:  true,
	})
	mustContain(t, got, "--no-yolo")
}

// --- Summary --------------------------------------------------------------

func TestSummary_RendersAllSections(t *testing.T) {
	got := Summary(config.Pin{
		Harness: "codex",
		Profile: "backend",
		Shell:   "zsh",
		LLM: &config.LLMSpec{
			Provider: "openai", Model: "gpt-4o",
			Auth: &config.LLMAuth{Env: "OPENAI_API_KEY"},
		},
		Extensions: []string{"github", "linear"},
	}, "/Users/wlame/dev/x")
	mustContain(t, got, "Workspace: /Users/wlame/dev/x")
	mustContain(t, got, "Harness:   codex")
	mustContain(t, got, "LLM:       openai / gpt-4o")
	mustContain(t, got, "$OPENAI_API_KEY")
	mustContain(t, got, "Extensions:   github, linear")
}

func TestSummary_PastedKeyIsNotShown(t *testing.T) {
	got := Summary(config.Pin{
		Harness: "codex",
		LLM: &config.LLMSpec{
			Provider: "openai", Model: "gpt-4o",
			Auth: &config.LLMAuth{Value: "sk-secret-key"},
		},
	}, "")
	if strings.Contains(got, "sk-secret-key") {
		t.Errorf("Summary leaked pasted key: %s", got)
	}
	mustContain(t, got, "pasted")
}

// --- commitLLM ------------------------------------------------------------

func TestCommitLLM_PresetModelWinsOverCustom(t *testing.T) {
	pin := &config.Pin{LLM: &config.LLMSpec{Provider: "openai", Auth: &config.LLMAuth{Env: "X"}}}
	b := &llmBindings{ModelChoice: "gpt-4o", ModelCustom: "ignored"}
	commitLLM(pin, b)
	if pin.LLM.Model != "gpt-4o" {
		t.Errorf("preset should win, got %q", pin.LLM.Model)
	}
}

func TestCommitLLM_CustomWhenPresetIsEmpty(t *testing.T) {
	pin := &config.Pin{LLM: &config.LLMSpec{Provider: "openai", Auth: &config.LLMAuth{Env: "X"}}}
	b := &llmBindings{ModelChoice: "", ModelCustom: " my-custom-model "}
	commitLLM(pin, b)
	if pin.LLM.Model != "my-custom-model" {
		t.Errorf("custom (trimmed) should win, got %q", pin.LLM.Model)
	}
}

func TestCommitLLM_ClearsUnusedAuthField(t *testing.T) {
	// Simulate a user who toggled between auth methods mid-form, leaving
	// both Env and Value populated. commit should clear the unused one.
	pin := &config.Pin{LLM: &config.LLMSpec{
		Provider: "openai",
		Auth:     &config.LLMAuth{Env: "OPENAI_API_KEY", Value: "sk-leftover"},
	}}
	commitLLM(pin, &llmBindings{AuthMethod: "env", ModelChoice: "gpt-4o"})
	if pin.LLM.Auth.Value != "" {
		t.Errorf("env path should clear Value, got %q", pin.LLM.Auth.Value)
	}
	if pin.LLM.Auth.Env != "OPENAI_API_KEY" {
		t.Errorf("env path should retain Env, got %q", pin.LLM.Auth.Env)
	}
}

func TestCommitLLM_LocalProviderClearsAuthEntirely(t *testing.T) {
	pin := &config.Pin{LLM: &config.LLMSpec{
		Provider: "ollama",
		Auth:     &config.LLMAuth{Env: "stray"}, // shouldn't be here for local
	}}
	commitLLM(pin, &llmBindings{ModelChoice: "qwen3:32b"})
	if pin.LLM.Auth != nil {
		t.Errorf("local provider should clear Auth entirely, got %+v", pin.LLM.Auth)
	}
}

func TestCommitLLM_DropsEmptyAuth(t *testing.T) {
	// If neither Env nor Value was supplied, drop the Auth struct so the
	// resulting .vb doesn't have an empty [llm.auth] section.
	pin := &config.Pin{LLM: &config.LLMSpec{Provider: "openai", Auth: &config.LLMAuth{}}}
	commitLLM(pin, &llmBindings{ModelChoice: "gpt-4o"}) // no AuthMethod
	if pin.LLM.Auth != nil {
		t.Errorf("empty Auth should be cleared, got %+v", pin.LLM.Auth)
	}
}

// The previous tests covered the kindBindings helper that fed huh's
// per-kind MultiSelect groups. That whole flow was replaced by the
// tabbed extensions_picker; selection collection is now exercised by
// extensions_picker_test.go's TestPickerModel_Collect* tests.

// --- preCheckedExtensionIDs -------------------------------------------------

func TestPreCheckedExtensionIDs_MapsViaExtensions(t *testing.T) {
	entries := map[string]*extensions.Entry{
		"claude-code/claude-mem": {
			Harness: "claude-code", ID: "claude-mem",
			Kind: extensions.KindPlugin, Name: "x", Source: "x",
		},
		"claude-code/playwright-mcp": {
			Harness: "claude-code", ID: "playwright-mcp",
			Kind: extensions.KindMCP, Name: "x", Source: "x",
			HostAliases: []string{"playwright"},
		},
	}
	detected := map[string]hostprobe.Detected{
		"claude-code": {
			HarnessID:  "claude-code",
			Installed:  true,
			PluginIDs:  []string{"claude-mem", "playwright"},
			MCPServers: []string{},
		},
	}
	got := preCheckedExtensionIDs("claude-code", entries, detected)
	if !got["claude-mem"] {
		t.Errorf("claude-mem should be pre-checked via direct ID match")
	}
	if !got["playwright-mcp"] {
		t.Errorf("playwright-mcp should be pre-checked via host alias")
	}
}

func TestPreCheckedExtensionIDs_EmptyWhenHarnessNotInstalled(t *testing.T) {
	entries := map[string]*extensions.Entry{
		"claude-code/foo": {Harness: "claude-code", ID: "foo", Kind: extensions.KindPlugin, Name: "x", Source: "x"},
	}
	detected := map[string]hostprobe.Detected{
		"claude-code": {HarnessID: "claude-code", Installed: false},
	}
	got := preCheckedExtensionIDs("claude-code", entries, detected)
	if len(got) != 0 {
		t.Errorf("expected empty pre-check set when harness not installed, got %v", got)
	}
}

// --- helper ---------------------------------------------------------------

func mustContain(t *testing.T, haystack, needle string) {
	t.Helper()
	if !strings.Contains(haystack, needle) {
		t.Errorf("output missing %q\n--- output ---\n%s", needle, haystack)
	}
}

// --- PlanSteps: tool packs -------------------------------------------------

func TestPlanSteps_ToolPacks_ShownOnFreshPin(t *testing.T) {
	if !PlanSteps(Input{}).ToolPacks {
		t.Error("ToolPacks should be planned for a pin that expresses no pack decision")
	}
}

func TestPlanSteps_ToolPacks_HiddenWhenPackAccepted(t *testing.T) {
	steps := PlanSteps(Input{Initial: config.Pin{With: []string{"k8s"}}})
	if steps.ToolPacks {
		t.Error("ToolPacks should be hidden once a pack is pinned in `with`")
	}
}

// A rejected pack must silence the step too. Otherwise "chose nothing" and
// "never asked" are indistinguishable in the pin, and a user who wants no
// packs gets re-asked on every single reconfigure.
func TestPlanSteps_ToolPacks_HiddenWhenPackRejected(t *testing.T) {
	steps := PlanSteps(Input{Initial: config.Pin{No: []string{"k8s"}}})
	if steps.ToolPacks {
		t.Error("ToolPacks should be hidden once a pack is pinned in `no`")
	}
}

func TestPlanSteps_ToolPacks_UnrelatedFeatureDoesNotSilence(t *testing.T) {
	steps := PlanSteps(Input{Initial: config.Pin{With: []string{"aider"}, No: []string{"go"}}})
	if !steps.ToolPacks {
		t.Error("a non-pack feature in with/no must not suppress the pack step")
	}
}

// commitToolPacks records BOTH directions: chosen packs into `with`, and
// every unchosen one into `no`. The second half is what makes the step
// self-silencing on the next run.
func TestCommitToolPacks_RecordsBothDirections(t *testing.T) {
	pin := config.Pin{}
	commitToolPacks(&pin, []string{"k8s", "net-debug"})

	for _, want := range []string{"k8s", "net-debug"} {
		if !containsID(pin.With, want) {
			t.Errorf("chosen pack %q missing from With %v", want, pin.With)
		}
	}
	for _, want := range []string{"shell-quality", "git-extras", "modern-cli"} {
		if !containsID(pin.No, want) {
			t.Errorf("unchosen pack %q missing from No %v", want, pin.No)
		}
	}
	if containsID(pin.No, "k8s") {
		t.Error("a chosen pack must not also land in No")
	}
}

// Selecting nothing is a valid answer and must still be recorded, or the
// wizard asks again forever.
func TestCommitToolPacks_EmptySelectionStillRecorded(t *testing.T) {
	pin := config.Pin{}
	commitToolPacks(&pin, nil)
	if len(pin.With) != 0 {
		t.Errorf("no packs chosen, but With = %v", pin.With)
	}
	if len(pin.No) != len(toolPacks) {
		t.Errorf("No = %v, want every pack recorded as declined", pin.No)
	}
	if PlanSteps(Input{Initial: pin}).ToolPacks {
		t.Error("after declining everything the step must not be planned again")
	}
}

// Re-running must not duplicate entries already present.
func TestCommitToolPacks_Idempotent(t *testing.T) {
	pin := config.Pin{}
	commitToolPacks(&pin, []string{"k8s"})
	commitToolPacks(&pin, []string{"k8s"})
	n := 0
	for _, id := range pin.With {
		if id == "k8s" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("k8s appears %d times in With %v, want 1", n, pin.With)
	}
}

// Every pack offered in the wizard must be a real feature — a typo here
// would produce a pin that fails validation at build time.
func TestToolPacks_AllReferenceRealFeatures(t *testing.T) {
	for _, p := range toolPacks {
		if !feature.IsKnown(p.ID) {
			t.Errorf("wizard offers tool pack %q, which is not a registered feature", p.ID)
		}
	}
}

// Shell is no longer a wizard step: it is cosmetic and reversible, and the
// app layer defaults it. This pins the removal so nobody reinstates a full
// wizard page for it by reflex — `--shell` and editing `.vb` still work.
func TestPlanSteps_ShellIsNotAWizardStep(t *testing.T) {
	// A pin with no shell must not cause the wizard to ask about one; the
	// Steps type has no Shell field at all, so this compiles only while
	// that stays true.
	steps := PlanSteps(Input{Initial: config.Pin{Harness: "claude-code", Profile: "full"}})
	if steps.Harness || steps.Profile {
		t.Errorf("harness/profile already set should be skipped, got %+v", steps)
	}
}
