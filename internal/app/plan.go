package app

// Package app: launch-plan display — the pre-flight banner shown before
// any docker work happens, plus the small formatting, TTY-detection, and
// stale-image rebuild-prompt helpers it depends on.

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/wlame/vibrator/internal/config"
)

// printLaunchPlan emits a short stderr banner showing the workspace,
// image tag, container name, and LLM choice so the user sees the
// resolved state before any work happens.
func printLaunchPlan(stderr io.Writer, wsDir, imageTag, containerName string, pin *config.Pin) {
	fmt.Fprintf(stderr, "→ Workspace:  %s\n", wsDir)
	fmt.Fprintf(stderr, "  Image:      %s\n", imageTag)
	fmt.Fprintf(stderr, "  Container:  %s\n", containerName)
	if pin.LLM != nil {
		fmt.Fprintf(stderr, "  LLM:        %s / %s\n", pin.LLM.Provider, pin.LLM.Model)
	}
}

// orUnknown renders an empty "have" hash (a container built before the
// generator label existed) as a human-readable placeholder rather than an
// empty string in the staleness warning.
func orUnknown(s string) string {
	if s == "" {
		return "unknown/pre-label"
	}
	return s
}

// joinForDisplay renders a command argv as a single shell-ish string
// for user-facing messages. Doesn't try to be a full quoter — purely
// cosmetic.
func joinForDisplay(argv []string) string {
	if len(argv) == 0 {
		return ""
	}
	out := argv[0]
	for _, a := range argv[1:] {
		out += " " + a
	}
	return out
}

// promptStaleRebuild asks the user whether to rebuild a stale image.
// Non-TTY (CI, pipes) never prompts and never rebuilds — the warning
// above is the only signal, so scripts keep working unchanged.
func promptStaleRebuild(opts Options, imageTag, have, want string) bool {
	if !isStdinTTY(opts.Stdin) {
		return false
	}
	fmt.Fprint(opts.Stderr, "   Rebuild now? [y/N] ")
	r := bufio.NewReader(opts.Stdin)
	line, err := r.ReadString('\n')
	if err != nil {
		return false
	}
	switch strings.TrimSpace(strings.ToLower(line)) {
	case "y", "yes":
		return true
	}
	return false
}

// isStdinTTY reports whether in is an *os.File pointing at a character
// device (a real terminal). Returns false for pipes, buffers, and nil.
func isStdinTTY(in io.Reader) bool {
	f, ok := in.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}
