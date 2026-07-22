package pinned_test

import (
	"strings"
	"testing"

	"github.com/wlame/vibrator/internal/pinned"
)

// Every dependency that vibrator downloads as a raw file must carry a
// checksum for both architectures the image supports. A missing checksum is
// how SEC-01/SEC-02 happened; this test makes it impossible to reintroduce.
func TestAllFetchedDepsHaveBothArchChecksums(t *testing.T) {
	for _, d := range pinned.All() {
		if d.Kind != pinned.KindArchive && d.Kind != pinned.KindBinary {
			continue
		}
		for _, arch := range []string{"amd64", "arm64"} {
			sum, ok := d.Checksum(arch)
			if !ok {
				t.Errorf("%s: no checksum for %s", d.Name, arch)
				continue
			}
			if len(sum) != 64 {
				t.Errorf("%s/%s: checksum %q is not 64 hex chars", d.Name, arch, sum)
			}
			if strings.ToLower(sum) != sum {
				t.Errorf("%s/%s: checksum must be lowercase hex", d.Name, arch)
			}
		}
	}
}

func TestNamesAreUniqueAndVersionsNonEmpty(t *testing.T) {
	seen := map[string]bool{}
	for _, d := range pinned.All() {
		if d.Name == "" {
			t.Fatal("dependency with empty name")
		}
		if seen[d.Name] {
			t.Errorf("duplicate dependency name %q", d.Name)
		}
		seen[d.Name] = true
		if d.Version == "" {
			t.Errorf("%s: empty version — every dependency must be pinned", d.Name)
		}
	}
}

func TestByNameRoundTrips(t *testing.T) {
	d, ok := pinned.ByName("ripgrep")
	if !ok {
		t.Fatal("ripgrep not in the table")
	}
	if d.Version != "15.1.0" {
		t.Errorf("ripgrep version = %q, want 15.1.0", d.Version)
	}
	if _, ok := pinned.ByName("does-not-exist"); ok {
		t.Error("ByName returned ok for an unknown dependency")
	}
}

func TestPackageSpecs(t *testing.T) {
	codex, ok := pinned.ByName("@openai/codex")
	if !ok {
		t.Fatal("@openai/codex not in the table")
	}
	if got, want := codex.NPMSpec(), "@openai/codex@0.145.0"; got != want {
		t.Errorf("NPMSpec() = %q, want %q", got, want)
	}
	semgrep, ok := pinned.ByName("semgrep")
	if !ok {
		t.Fatal("semgrep not in the table")
	}
	if got, want := semgrep.PyPISpec(), "semgrep==1.171.0"; got != want {
		t.Errorf("PyPISpec() = %q, want %q", got, want)
	}
}
