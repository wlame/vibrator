// Command vibrate runs AI coding agents in dockerized isolation per workspace.
//
// See the project README for setup and usage. cmd/vibrate is intentionally
// tiny — all logic lives in internal/ packages so it can be unit-tested
// without going through main().
package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/wlame/vibrator/internal/cli"
	"github.com/wlame/vibrator/internal/docker"

	// Side-effect import: registers every built-in harness with the global
	// harness registry. Without this, `vibrate extensions ...`,
	// `vibrate build-dockerfile`, etc. wouldn't know about claude-code,
	// codex, kimi-code, opencode, or pi. Keep this as the only consumer of harness/all
	// — internal packages should import only the specific harnesses they
	// need.
	_ "github.com/wlame/vibrator/internal/harness/all"
)

// classify decides how main should report err: the message to print
// (meaningful only when silent is false), the process exit code, and
// whether the whole thing should be silent — exit with that code and print
// nothing.
//
// A nil err classifies as a silent, clean exit (code 0) so main can apply
// the result uniformly instead of special-casing the success path.
//
// A *docker.ExitError with a non-reserved code belongs to the command that
// ran INSIDE the container, not to vibrate. Reproduce it silently: the
// harness has already told the user what failed, and prefixing it with
// "vibrate:" would blame the wrong program. A reserved code (docker's own
// 125/126/127) — or any other error — gets vibrate's own prefix and exits 1
// when it isn't a *docker.ExitError at all.
func classify(err error) (msg string, code int, silent bool) {
	if err == nil {
		return "", 0, true
	}
	var xe *docker.ExitError
	if errors.As(err, &xe) {
		if !xe.IsToolFailure() {
			return "", xe.Code, true
		}
		return fmt.Sprintf("vibrate: %v", err), xe.Code, false
	}
	return fmt.Sprintf("vibrate: %v", err), 1, false
}

func main() {
	msg, code, silent := classify(cli.Execute())
	if !silent {
		fmt.Fprintln(os.Stderr, msg)
	}
	os.Exit(code)
}
