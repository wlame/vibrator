package containeruser

import (
	"os"
	"strings"
	"testing"
)

// --- Sanitize ---------------------------------------------------------

func TestSanitize(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		// Common host names — pass through unchanged once lowercased.
		{"wlame", "wlame"},
		{"alice", "alice"},
		{"john_doe", "john_doe"},
		{"user-1", "user-1"},

		// macOS-style mixed case → lowercased.
		{"Wlame", "wlame"},
		{"JohnDoe", "johndoe"},

		// Invalid chars replaced with `_`.
		{"john.doe", "john_doe"},
		{"jane doe", "jane_doe"},
		{"user@host", "user_host"},

		// Leading digit → prefixed with `_`.
		{"1user", "_1user"},

		// Leading dash: `-` is a valid follow-char but not a valid
		// starter, so the starter-fix pass prepends `_`. Result is
		// `_-leading`, which matches the useradd regex `[a-z_][a-z0-9_-]*`.
		// Ugly but legal — and a user with a leading `-` in their host
		// name is in pathological territory anyway.
		{"-leading", "_-leading"},

		// Long names — truncated to 32 chars.
		{strings.Repeat("a", 40), strings.Repeat("a", 32)},

		// Empty → empty (HostUsername then falls back).
		{"", ""},

		// All-invalid → underscores; if first char wasn't already a
		// letter/underscore, prepend `_`. "@@@" → "___" → starts with `_`,
		// which is valid, so result is "___".
		{"@@@", "___"},

		// Entirely invalid characters of a different flavor (punctuation
		// + whitespace + unicode) — every rune gets replaced with `_`.
		{"!!! ???", "_______"},
		{"日本語", "___"},

		// A name exceeding the 32-char limit after invalid chars are
		// replaced, to exercise truncation combined with substitution.
		{strings.Repeat("A.", 20), strings.Repeat("a_", 16)},
	}
	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			if got := Sanitize(tc.in); got != tc.want {
				t.Errorf("Sanitize(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// --- HostUsername -------------------------------------------------------

// TestHostUsername exercises the real OS user lookup. It can't control
// whether the test runs as root or what the host username looks like, so
// it only asserts the documented invariants: the result is never empty,
// and it's always a valid Linux username per the same rules Sanitize
// enforces (lowercase, [a-z0-9_-], starts with a letter or `_`, <=32
// chars) — falling back to "vibrate" is itself a valid instance of that.
func TestHostUsername(t *testing.T) {
	got := HostUsername()
	if got == "" {
		t.Fatal("HostUsername() returned empty string")
	}
	if got != Sanitize(got) {
		t.Errorf("HostUsername() = %q is not stable under Sanitize (got %q)", got, Sanitize(got))
	}
	if len(got) > 32 {
		t.Errorf("HostUsername() = %q exceeds 32 chars", got)
	}
}

// --- Resolve --------------------------------------------------------------

func TestResolve_ExplicitOverrideWins(t *testing.T) {
	if got := Resolve("custom-name"); got != "custom-name" {
		t.Errorf("Resolve(%q) = %q, want %q", "custom-name", got, "custom-name")
	}
}

func TestResolve_EmptyFallsBackToHostUsername(t *testing.T) {
	if got := Resolve(""); got != HostUsername() {
		t.Errorf("Resolve(\"\") = %q, want HostUsername() = %q", got, HostUsername())
	}
}

// --- ResolveUID -------------------------------------------------------------

func TestResolveUID_ExplicitOverrideWins(t *testing.T) {
	if got := ResolveUID(4242); got != 4242 {
		t.Errorf("ResolveUID(4242) = %d, want 4242", got)
	}
}

func TestResolveUID_ZeroFallsBackToProcessUID(t *testing.T) {
	if got := ResolveUID(0); got != os.Getuid() {
		t.Errorf("ResolveUID(0) = %d, want os.Getuid() = %d", got, os.Getuid())
	}
}

// --- ResolveGID -------------------------------------------------------------

func TestResolveGID_ExplicitOverrideWins(t *testing.T) {
	if got := ResolveGID(4242); got != 4242 {
		t.Errorf("ResolveGID(4242) = %d, want 4242", got)
	}
}

func TestResolveGID_ZeroFallsBackToProcessGID(t *testing.T) {
	if got := ResolveGID(0); got != os.Getgid() {
		t.Errorf("ResolveGID(0) = %d, want os.Getgid() = %d", got, os.Getgid())
	}
}
