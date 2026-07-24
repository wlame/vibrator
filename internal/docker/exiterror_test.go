package docker

import (
	"errors"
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
