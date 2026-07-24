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

func main() {
	if err := cli.Execute(); err != nil {
		// A non-reserved exit code belongs to the command that ran INSIDE
		// the container, not to vibrate. Reproduce it silently: the harness
		// has already told the user what failed, and prefixing it with
		// "vibrate:" would blame the wrong program.
		var xe *docker.ExitError
		if errors.As(err, &xe) && !xe.IsToolFailure() {
			os.Exit(xe.Code)
		}
		fmt.Fprintln(os.Stderr, "vibrate:", err)
		if errors.As(err, &xe) {
			os.Exit(xe.Code)
		}
		os.Exit(1)
	}
}
