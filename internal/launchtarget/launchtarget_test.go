package launchtarget

import "testing"

func TestTarget_EffectiveNormalization(t *testing.T) {
	cases := []struct {
		in   Target
		want Target
	}{
		{"", Harness}, // zero value → harness
		{Harness, Harness},
		{Shell, Shell},
		// Unknown values pass through; internal/containerctl's
		// ResolveLaunchCmd errors on them downstream rather than silently
		// picking a default.
		{"weird", "weird"},
	}
	for _, tc := range cases {
		t.Run(string(tc.in), func(t *testing.T) {
			if got := tc.in.Effective(); got != tc.want {
				t.Errorf("Effective(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
