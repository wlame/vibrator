// Package pinned is the single source of truth for every external dependency
// vibrator's generated Dockerfile installs.
//
// It exists because pinning was previously scattered across the dockerfile
// generator, five harness files, and the feature table — with the result that
// two harnesses pinned exact versions and a third did not, and no fetched
// archive was integrity-checked at all.
//
// Two rules the rest of the codebase relies on:
//
//  1. Every entry carries an exact version. There is no "latest" here.
//  2. Every entry vibrator downloads as a raw file (KindArchive, KindBinary)
//     carries a SHA-256 per architecture, HARDCODED at pin time from
//     upstream's published checksum file. Fetching a checksum from the same
//     host that serves the artifact would defend only against transit
//     corruption, not against the artifact being replaced.
package pinned

import (
	"fmt"
	"maps"
)

// Kind selects how a dependency is installed, which determines whether a
// checksum is required.
type Kind string

const (
	// KindArchive is a tarball downloaded and extracted (ripgrep, just, uv).
	// Requires checksums.
	KindArchive Kind = "archive"

	// KindBinary is a bare executable downloaded directly (Claude Code).
	// Requires checksums.
	KindBinary Kind = "binary"

	// KindNPM is installed via `npm install -g name@version`. No checksum:
	// npm verifies package integrity against the registry itself, and an
	// exact version spec is already reproducible.
	KindNPM Kind = "npm"

	// KindPyPI is installed via `uv tool install name==version`. Same
	// reasoning as KindNPM.
	KindPyPI Kind = "pypi"

	// KindGo is installed via `go install module@version`. No checksum in
	// this table: the Go toolchain verifies every module download against
	// the public checksum database (sum.golang.org) before building it, so
	// a hardcoded hash here would duplicate a stronger guarantee.
	KindGo Kind = "go"
)

// Dep is one pinned external dependency.
type Dep struct {
	// Name is the canonical upstream name: "ripgrep", "@openai/codex".
	// Unique across the table; used as the lookup key.
	Name string

	// Version is exact — never a range, never "latest".
	Version string

	Kind Kind

	// Checksums maps GOARCH-style arch ("amd64", "arm64") to a lowercase
	// 64-char SHA-256. Empty for KindNPM and KindPyPI.
	Checksums map[string]string

	// URLTemplate is the download URL with %s placeholders documented per
	// entry in deps.go. Empty for KindNPM and KindPyPI.
	URLTemplate string
}

// Checksum returns the SHA-256 for an architecture. The bool is false when
// the dependency has no checksum for that arch — callers must treat that as
// an error, never as "skip verification".
func (d Dep) Checksum(arch string) (string, bool) {
	sum, ok := d.Checksums[arch]
	return sum, ok && sum != ""
}

// NPMSpec renders the `name@version` argument for `npm install -g`.
// Panics for a non-npm dependency: that is a programming error at a call
// site, caught at test time rather than producing a malformed build.
func (d Dep) NPMSpec() string {
	if d.Kind != KindNPM {
		panic(fmt.Sprintf("pinned: NPMSpec called on %s (kind %s)", d.Name, d.Kind))
	}
	return d.Name + "@" + d.Version
}

// PyPISpec renders the `name==version` argument for `uv tool install`.
func (d Dep) PyPISpec() string {
	if d.Kind != KindPyPI {
		panic(fmt.Sprintf("pinned: PyPISpec called on %s (kind %s)", d.Name, d.Kind))
	}
	return d.Name + "==" + d.Version
}

// GoSpec renders the `module@version` argument for `go install`. Name is
// already the full module path (e.g. "golang.org/x/tools/gopls") and
// Version carries its "v" prefix, so this is a plain join.
func (d Dep) GoSpec() string {
	if d.Kind != KindGo {
		panic(fmt.Sprintf("pinned: GoSpec called on %s (kind %s)", d.Name, d.Kind))
	}
	return d.Name + "@" + d.Version
}

// All returns every pinned dependency. The returned slice is a copy, and
// each Dep's Checksums map is deep-copied: the table is package state and
// must not be mutable by consumers.
func All() []Dep {
	out := make([]Dep, len(deps))
	copy(out, deps)
	for i := range out {
		out[i].Checksums = maps.Clone(out[i].Checksums)
	}
	return out
}

// ByName looks up one dependency. The bool is false when unknown. The
// returned Dep's Checksums map is deep-copied so consumers cannot mutate
// the package-level table through it.
func ByName(name string) (Dep, bool) {
	for _, d := range deps {
		if d.Name == name {
			d.Checksums = maps.Clone(d.Checksums)
			return d, true
		}
	}
	return Dep{}, false
}
