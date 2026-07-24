package docker

import (
	"errors"
	"os/exec"
	"testing"
)

func TestExitErrorClassification(t *testing.T) {
	tests := []struct {
		name         string
		code         int
		wantToolFail bool
	}{
		{"daemon error", 125, true},
		{"not invokable", 126, true},
		{"not found", 127, true},
		{"child failed", 1, false},
		{"child test failure", 3, false},
		{"child signal", 130, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := &ExitError{Code: tt.code, Op: "exec"}
			if got := e.IsToolFailure(); got != tt.wantToolFail {
				t.Errorf("code %d: IsToolFailure() = %v, want %v", tt.code, got, tt.wantToolFail)
			}
		})
	}
}

func TestExitErrorUnwraps(t *testing.T) {
	base := errors.New("underlying")
	e := &ExitError{Code: 1, Op: "exec", Err: base}
	if !errors.Is(e, base) {
		t.Error("ExitError does not unwrap to its cause")
	}
	var target *ExitError
	if !errors.As(error(e), &target) {
		t.Error("errors.As failed to match *ExitError")
	}
}

// TestWrapExit_NilIsNil pins the pass-through base case: no error in, no
// error out.
func TestWrapExit_NilIsNil(t *testing.T) {
	if err := wrapExit("run", nil); err != nil {
		t.Fatalf("wrapExit(nil) = %v, want nil", err)
	}
}

// TestWrapExit_ExitErrorIsWrapped drives a REAL *exec.ExitError (no docker,
// no mocking) through wrapExit and checks the resulting *ExitError carries
// the right code and op, and still unwraps to the original error — this is
// the conversion the whole silent-vs-print decision in cmd/vibrate depends
// on, and it was entirely untested before this change.
func TestWrapExit_ExitErrorIsWrapped(t *testing.T) {
	runErr := exec.Command("sh", "-c", "exit 42").Run()
	if runErr == nil {
		t.Fatal("test setup: expected `sh -c \"exit 42\"` to fail")
	}
	var wantExitErr *exec.ExitError
	if !errors.As(runErr, &wantExitErr) {
		t.Fatalf("test setup: expected *exec.ExitError, got %T: %v", runErr, runErr)
	}

	err := wrapExit("exec", runErr)

	var xe *ExitError
	if !errors.As(err, &xe) {
		t.Fatalf("wrapExit did not produce an *ExitError: %v (%T)", err, err)
	}
	if xe.Code != 42 {
		t.Errorf("Code = %d, want 42", xe.Code)
	}
	if xe.Op != "exec" {
		t.Errorf("Op = %q, want %q", xe.Op, "exec")
	}
	if !errors.Is(err, runErr) {
		t.Error("wrapped error should unwrap to the original *exec.ExitError")
	}
}

// TestWrapExit_NonExitErrorPassesThrough pins the OTHER branch of wrapExit:
// an error that isn't an *exec.ExitError (e.g. the binary itself couldn't be
// started) must pass through completely unchanged, not get coerced into a
// misleading *ExitError with a fabricated code.
func TestWrapExit_NonExitErrorPassesThrough(t *testing.T) {
	runErr := exec.Command("/definitely/does/not/exist/vb-no-such-binary").Run()
	if runErr == nil {
		t.Fatal("test setup: expected a nonexistent binary to fail to start")
	}
	var ee *exec.ExitError
	if errors.As(runErr, &ee) {
		t.Fatalf("test setup: expected a non-ExitError failure, got *exec.ExitError")
	}

	err := wrapExit("run", runErr)
	if !errors.Is(err, runErr) {
		t.Errorf("wrapExit(%v) = %v, want the original error unchanged", runErr, err)
	}
	var xe *ExitError
	if errors.As(err, &xe) {
		t.Errorf("wrapExit should not produce an *ExitError for a non-ExitError failure, got %+v", xe)
	}
}
