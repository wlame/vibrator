package app

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/wlame/vibrator/internal/config"
	"github.com/wlame/vibrator/internal/docker"
)

// --- preflightDaemon ------------------------------------------------------

func TestPreflightDaemon(t *testing.T) {
	m := docker.NewMock()
	if err := preflightDaemon(context.Background(), m); err != nil {
		t.Fatalf("healthy daemon: %v", err)
	}
	m.InfoErr = errors.New("cannot connect to the Docker daemon")
	err := preflightDaemon(context.Background(), m)
	if err == nil || !strings.Contains(err.Error(), "docker daemon is not reachable") {
		t.Errorf("err = %v, want daemon-unreachable message", err)
	}
}

// TestResolveNoYolo covers the 4-way matrix for the flag/pin resolution that
// Run() applies after applyFlagOverrides: the flag wins when explicitly set,
// otherwise the pinned value carries through so a bare `vibrate` honors a
// pinned no_yolo=true.
func TestResolveNoYolo(t *testing.T) {
	tests := []struct {
		name    string
		pin     bool
		flag    bool
		flagSet bool
		want    bool
	}{
		{
			name:    "bare run honors pinned true",
			pin:     true,
			flag:    false,
			flagSet: false,
			want:    true,
		},
		{
			name:    "bare run honors pinned false",
			pin:     false,
			flag:    false,
			flagSet: false,
			want:    false,
		},
		{
			name:    "explicit --no-yolo=false flips off a pinned true",
			pin:     true,
			flag:    false,
			flagSet: true,
			want:    false,
		},
		{
			name:    "explicit --no-yolo=true wins over a pinned false",
			pin:     false,
			flag:    true,
			flagSet: true,
			want:    true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := resolveNoYolo(tt.pin, tt.flag, tt.flagSet)
			if got != tt.want {
				t.Errorf("resolveNoYolo(pin=%v, flag=%v, flagSet=%v) = %v, want %v",
					tt.pin, tt.flag, tt.flagSet, got, tt.want)
			}
		})
	}
}

func TestIdentityFingerprint(t *testing.T) {
	if fp := identityFingerprint(config.Pin{}); fp != "" {
		t.Errorf("no identity → empty fingerprint, got %q", fp)
	}
	if fp := identityFingerprint(config.Pin{Identity: &config.Identity{}}); fp != "" {
		t.Errorf("empty identity → empty fingerprint, got %q", fp)
	}
	a := identityFingerprint(config.Pin{Identity: &config.Identity{Email: "a@x.io"}})
	b := identityFingerprint(config.Pin{Identity: &config.Identity{Email: "b@x.io"}})
	if a == "" || a == b {
		t.Errorf("distinct emails must yield distinct non-empty fingerprints: a=%q b=%q", a, b)
	}
	// Stable across calls.
	if a != identityFingerprint(config.Pin{Identity: &config.Identity{Email: "a@x.io"}}) {
		t.Error("fingerprint must be deterministic")
	}
}
