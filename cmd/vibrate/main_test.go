package main

import (
	"errors"
	"testing"

	"github.com/wlame/vibrator/internal/docker"
)

// TestClassify pins main's silent-vs-print dispatch decision — the crux
// behaviour of the exit-code-propagation feature. It exercises classify()
// directly (rather than main(), which calls os.Exit) across every input
// class main() can actually see from cli.Execute().
func TestClassify(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		wantMsg    string
		wantCode   int
		wantSilent bool
	}{
		{
			name:       "nil error is a silent clean exit",
			err:        nil,
			wantCode:   0,
			wantSilent: true,
		},
		{
			name:       "reserved exit code prints the vibrate-prefixed error and propagates the code",
			err:        &docker.ExitError{Code: 125, Op: "run", Err: errors.New("underlying")},
			wantMsg:    "vibrate: docker run: exit status 125",
			wantCode:   125,
			wantSilent: false,
		},
		{
			name:       "non-reserved exit code propagates silently with no vibrate: prefix",
			err:        &docker.ExitError{Code: 42, Op: "exec", Err: errors.New("underlying")},
			wantCode:   42,
			wantSilent: true,
		},
		{
			name:       "plain non-ExitError error prints vibrate-prefixed and exits 1",
			err:        errors.New("boom"),
			wantMsg:    "vibrate: boom",
			wantCode:   1,
			wantSilent: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msg, code, silent := classify(tt.err)
			if code != tt.wantCode {
				t.Errorf("code = %d, want %d", code, tt.wantCode)
			}
			if silent != tt.wantSilent {
				t.Errorf("silent = %v, want %v", silent, tt.wantSilent)
			}
			// The message is only ever printed when !silent — pin its exact
			// content there; a silent branch's msg is never observed by a
			// caller so we don't constrain it beyond "silent == true".
			if !tt.wantSilent && msg != tt.wantMsg {
				t.Errorf("msg = %q, want %q", msg, tt.wantMsg)
			}
		})
	}
}
