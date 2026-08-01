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

// Mutating the Checksums map obtained from All() must not corrupt the
// package-level table for the rest of the process. Dep is returned by value,
// but Checksums is a map — a shallow copy shares the same underlying map
// with the entry stored in deps unless the accessor deep-copies it.
func TestAllReturnsIndependentChecksumMaps(t *testing.T) {
	const (
		name = "ripgrep"
		arch = "amd64"
	)
	// Same reasoning as TestByNameReturnsIndependentChecksumMap: capture the
	// current value instead of hardcoding one, so a version bump doesn't fail
	// a test that isn't about the version.
	d0, ok0 := pinned.ByName(name)
	if !ok0 {
		t.Fatalf("%s not in the table", name)
	}
	want := d0.Checksums[arch]

	all := pinned.All()
	mutated := false
	for i := range all {
		if all[i].Name == name {
			all[i].Checksums[arch] = "corrupted-by-test"
			mutated = true
			break
		}
	}
	if !mutated {
		t.Fatalf("%s not in the table returned by All()", name)
	}
	t.Cleanup(func() {
		// Best-effort repair in case the map turns out to be shared
		// (pre-fix behavior), so a failure here doesn't poison later tests.
		for _, d := range pinned.All() {
			if d.Name == name {
				d.Checksums[arch] = want
			}
		}
	})

	after, ok := pinned.ByName(name)
	if !ok {
		t.Fatalf("%s not in the table", name)
	}
	if got := after.Checksums[arch]; got != want {
		t.Errorf("mutating a Checksums map obtained from All() corrupted the package table: ByName(%q).Checksums[%q] = %q, want %q", name, arch, got, want)
	}
}

// Same regression as above, for ByName(): mutating the Checksums map on a
// Dep obtained from ByName() must not corrupt the package-level table.
func TestByNameReturnsIndependentChecksumMap(t *testing.T) {
	const (
		name = "just"
		arch = "amd64"
	)
	// Captured from the table rather than hardcoded: the property under test
	// is "mutating a returned map doesn't corrupt the table", which is
	// independent of what the checksum currently is. A literal here would
	// make every version bump fail this test for no reason.
	d0, ok := pinned.ByName(name)
	if !ok {
		t.Fatalf("%s not in the table", name)
	}
	want := d0.Checksums[arch]

	d, ok := pinned.ByName(name)
	if !ok {
		t.Fatalf("%s not in the table", name)
	}
	d.Checksums[arch] = "corrupted-by-test"
	t.Cleanup(func() {
		if d2, ok := pinned.ByName(name); ok {
			d2.Checksums[arch] = want
		}
	})

	after, ok := pinned.ByName(name)
	if !ok {
		t.Fatalf("%s not in the table", name)
	}
	if got := after.Checksums[arch]; got != want {
		t.Errorf("mutating a Checksums map obtained from ByName() corrupted the package table: ByName(%q).Checksums[%q] = %q, want %q", name, arch, got, want)
	}
}
