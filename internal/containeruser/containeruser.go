// Package containeruser resolves the identity baked into a container at
// creation time: the Linux username, and the host UID/GID the entrypoint
// uses to create that user. All three follow the same "explicit override
// wins, otherwise derive from the host" shape.
package containeruser

import (
	"os"
	"os/user"
	"strings"

	"github.com/wlame/vibrator/internal/dockerfile"
)

// fallbackUsername is the username used when the host user can't be
// detected or isn't safe for Linux useradd (e.g., running as root).
const fallbackUsername = "vibrate"

// HostUsername returns the host user's name, sanitized for use as a
// Linux container username. Sanitization rules:
//
//   - Lowercase (Linux is case-sensitive, but lowercase is convention
//     and avoids surprising file-ownership-by-name mismatches).
//   - Anything outside [a-z0-9_-] is replaced with `_`.
//   - If the first char isn't a letter or `_`, prepend `_`.
//   - Truncated to 32 chars (Linux useradd's NAME_REGEX default).
//   - Falls back to "vibrate" if detection fails OR the sanitized
//     result is empty OR the host user is root (UID 0 — useradd at 0
//     would clash with the container's existing root).
//
// Exported so the CLI layer can compute the same default value at
// flag-parse time (for `--help` output) that the orchestrator uses at
// runtime — single source of truth, no drift.
func HostUsername() string {
	u, err := user.Current()
	if err != nil || u == nil {
		return fallbackUsername
	}
	if u.Uid == "0" {
		return fallbackUsername
	}
	cleaned := Sanitize(u.Username)
	if cleaned == "" {
		return fallbackUsername
	}
	return cleaned
}

// Sanitize applies the rules documented on HostUsername. Exposed as a
// separate function so it can be unit-tested without touching the real OS
// user database.
func Sanitize(raw string) string {
	if raw == "" {
		return ""
	}
	// Lowercase + replace invalid chars with `_`.
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range strings.ToLower(raw) {
		switch {
		case r >= 'a' && r <= 'z',
			r >= '0' && r <= '9',
			r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	out := b.String()
	// Must start with a letter or `_` — if it doesn't, prepend `_`.
	if out != "" {
		first := out[0]
		if !((first >= 'a' && first <= 'z') || first == '_') {
			out = "_" + out
		}
	}
	// Truncate to 32 chars (useradd NAME_REGEX default).
	if len(out) > 32 {
		out = out[:32]
	}
	// Final validation — if we somehow still don't match, give up.
	if dockerfile.ValidateUsername(out) != nil {
		return ""
	}
	return out
}

// Resolve resolves the username baked into the container. Honors an
// explicit override (--username) when non-empty, otherwise derives from
// the host user via HostUsername. Falls back to "vibrate" only when
// HostUsername can't derive a safe value.
func Resolve(explicit string) string {
	if explicit != "" {
		return explicit
	}
	return HostUsername()
}

// ResolveUID resolves the host UID to bake in. Honors an explicit
// override (--host-uid) when non-zero, otherwise uses the running
// process's UID.
func ResolveUID(explicit int) int {
	if explicit != 0 {
		return explicit
	}
	return os.Getuid()
}

// ResolveGID resolves the host GID to bake in. Honors an explicit
// override (--host-gid) when non-zero, otherwise uses the running
// process's GID.
func ResolveGID(explicit int) int {
	if explicit != 0 {
		return explicit
	}
	return os.Getgid()
}
