package cli

// Small presentation helpers shared by the subcommands that print status
// tables (hostprobe, variants, ...). They previously lived alongside the
// `vibrate prereqs` command; when that command was removed they moved here
// so the remaining callers keep a single, obvious home for them.

import (
	"io"
	"os"
)

// or returns s if non-empty, else fallback. Pure helper for status output.
func or(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

// --- terminal color helpers ----------------------------------------------

// colors is a tiny ANSI helper. Construct via newColors(disable bool); when
// disabled, every field is "" so the same format strings produce plain text.
type colors struct {
	bold, dim, green, yellow, red, reset string
}

func newColors(disable bool) colors {
	if disable {
		return colors{}
	}
	return colors{
		bold:   "\033[1m",
		dim:    "\033[2m",
		green:  "\033[32m",
		yellow: "\033[33m",
		red:    "\033[31m",
		reset:  "\033[0m",
	}
}

// isTerminal returns true if w is a *os.File pointing at a TTY. The check
// is best-effort: when w isn't an *os.File (e.g., bytes.Buffer in tests),
// we return false so tests see plain output.
func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}
