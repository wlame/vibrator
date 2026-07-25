package docker

import (
	"errors"
	"fmt"
	"os/exec"
)

// Docker's reserved exit codes. Anything else a `docker run`/`docker exec`
// returns is the CONTAINED command's own status, not docker's — and
// therefore not vibrator's failure to report.
//
// https://docs.docker.com/engine/reference/run/#exit-status
const (
	exitDaemonError  = 125 // docker itself failed
	exitNotInvokable = 126 // command found but could not be invoked
	exitNotFound     = 127 // command not found in the container
)

// ExitError carries a non-zero exit status out of a docker invocation so the
// top level can reproduce it faithfully instead of collapsing everything to 1.
type ExitError struct {
	// Code is the process exit status.
	Code int

	// Op is the docker operation ("run", "exec") for the message.
	Op string

	// Err is the underlying *exec.ExitError, kept for errors.Is/As.
	Err error
}

func (e *ExitError) Error() string {
	return fmt.Sprintf("docker %s: exit status %d", e.Op, e.Code)
}

func (e *ExitError) Unwrap() error { return e.Err }

// IsToolFailure reports whether the code is one docker reserves for its own
// failures. When false, the code belongs to the user's command and the caller
// must propagate it WITHOUT printing an error of its own — the harness has
// already reported whatever went wrong, and a "vibrate:" prefix would
// misattribute it.
//
// Known ambiguity this does NOT resolve: 126/127 are docker's reserved
// codes for "container's command couldn't be invoked" / "not found", but a
// shell running INSIDE the container that itself hits a "command not
// found" (e.g. a harness's entrypoint script typoing a binary name) also
// exits 126/127 — indistinguishable from docker's own reserved meaning by
// exit code alone. Such a case is misclassified as a tool failure and gets
// the "vibrate:" prefix even though the failure is really the contained
// command's. The exit code itself is still correct either way; only the
// prefix — and therefore who looks responsible — can be wrong.
func (e *ExitError) IsToolFailure() bool {
	switch e.Code {
	case exitDaemonError, exitNotInvokable, exitNotFound:
		return true
	default:
		return false
	}
}

// wrapExit converts an *exec.ExitError into an *ExitError. Any other error
// (docker binary missing, context cancelled) passes through unchanged.
func wrapExit(op string, err error) error {
	if err == nil {
		return nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return &ExitError{Code: ee.ExitCode(), Op: op, Err: err}
	}
	return err
}
