// Package launchtarget defines the user's choice of what command the
// orchestrator exec's inside the container: the harness's own CLI, or a
// plain shell.
package launchtarget

// Target selects which command the orchestrator exec's inside
// the container. The default (Harness, also represented by the
// zero value "") preserves the new "bare vibrate launches the agent"
// UX; Shell keeps the escape-hatch behaviour previously offered
// by bare vibrate.
type Target string

const (
	// Harness exec's the harness's own CLI (claude / codex /
	// opencode / pi). The default for `vibrate` and `vibrate run`.
	Harness Target = "harness"

	// Shell exec's the user's shell instead. Triggered by
	// `vibrate shell`; preserves the legacy "drop me in a shell"
	// behaviour for debugging, installing extras, one-off commands.
	Shell Target = "shell"
)

// Effective normalizes the zero-value to Harness so
// downstream consumers can branch on a known value without a special
// case for the empty string.
func (lt Target) Effective() Target {
	if lt == "" {
		return Harness
	}
	return lt
}
