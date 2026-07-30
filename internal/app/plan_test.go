package app

import "testing"

func TestJoinForDisplay(t *testing.T) {
	cases := []struct {
		in   []string
		want string
	}{
		{[]string{"claude", "update"}, "claude update"},
		{[]string{"npm", "install", "-g", "x@latest"}, "npm install -g x@latest"},
		{[]string{"single"}, "single"},
		{nil, ""},
		{[]string{}, ""},
	}
	for _, tc := range cases {
		got := joinForDisplay(tc.in)
		if got != tc.want {
			t.Errorf("joinForDisplay(%v) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
