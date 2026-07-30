package app

import (
	"reflect"
	"testing"

	"github.com/wlame/vibrator/internal/config"
)

// --- needsWizard ----------------------------------------------------------

func TestNeedsWizard_TrueWhenHarnessEmpty(t *testing.T) {
	if !needsWizard(config.Pin{}) {
		t.Errorf("expected needsWizard=true on empty pin")
	}
}

func TestNeedsWizard_FalseWhenHarnessSet(t *testing.T) {
	if needsWizard(config.Pin{Harness: "claude-code"}) {
		t.Errorf("expected needsWizard=false when harness is set")
	}
}

// --- applyFlagOverrides ---------------------------------------------------

func TestApplyFlagOverrides_NonEmptyFlagsWin(t *testing.T) {
	pin := config.Pin{
		Harness: "claude-code",
		Profile: "minimal",
		Shell:   "bash",
		With:    []string{"old"},
	}
	opts := Options{
		Harness: "codex",
		Profile: "full",
		Shell:   "zsh",
		With:    []string{"playwright"},
	}
	applyFlagOverrides(&pin, opts)
	if pin.Harness != "codex" || pin.Profile != "full" || pin.Shell != "zsh" {
		t.Errorf("flags should override pin, got %+v", pin)
	}
	if !reflect.DeepEqual(pin.With, []string{"playwright"}) {
		t.Errorf("With should be replaced, got %v", pin.With)
	}
}

func TestApplyFlagOverrides_EmptyFlagsLeavePinIntact(t *testing.T) {
	pin := config.Pin{
		Harness: "claude-code",
		Profile: "full",
	}
	applyFlagOverrides(&pin, Options{})
	if pin.Harness != "claude-code" || pin.Profile != "full" {
		t.Errorf("empty flags should not clobber pin: %+v", pin)
	}
}

func TestApplyFlagOverridesMounts(t *testing.T) {
	pin := config.Pin{Mounts: []string{"/old"}}
	applyFlagOverrides(&pin, Options{Mounts: []string{"/data/refs", "/work/lib:rw"}})
	if len(pin.Mounts) != 2 || pin.Mounts[0] != "/data/refs" || pin.Mounts[1] != "/work/lib:rw" {
		t.Fatalf("Mounts override = %#v", pin.Mounts)
	}

	// Empty flag leaves the pin value intact.
	pin2 := config.Pin{Mounts: []string{"/keep"}}
	applyFlagOverrides(&pin2, Options{})
	if len(pin2.Mounts) != 1 || pin2.Mounts[0] != "/keep" {
		t.Fatalf("Mounts should be untouched: %#v", pin2.Mounts)
	}
}

// A pinned no_yolo=true survives a bare run (bool flag can't say "unset");
// only an explicit flag change overrides it.
func TestApplyFlagOverrides_NoYoloClobberSafe(t *testing.T) {
	pin := config.Pin{Harness: "claude-code", NoYolo: true}
	applyFlagOverrides(&pin, Options{NoYoloSet: false}) // bare run
	if !pin.NoYolo {
		t.Error("bare run cleared a pinned no_yolo")
	}
	applyFlagOverrides(&pin, Options{NoYoloSet: true, NoYolo: false}) // --no-yolo=false
	if pin.NoYolo {
		t.Error("explicit --no-yolo=false did not turn it off")
	}
}

// --- validatePin ----------------------------------------------------------

func TestValidatePin_FailsWithoutHarness(t *testing.T) {
	if err := validatePin(config.Pin{}); err == nil {
		t.Errorf("expected error for empty harness")
	}
}

func TestValidatePin_FailsOnUnknownHarness(t *testing.T) {
	if err := validatePin(config.Pin{Harness: "not-a-real-harness"}); err == nil {
		t.Errorf("expected error for unknown harness")
	}
}

func TestValidatePin_AcceptsKnownHarness(t *testing.T) {
	if err := validatePin(config.Pin{Harness: "claude-code"}); err != nil {
		t.Errorf("claude-code should validate: %v", err)
	}
}
