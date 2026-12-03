package cmd

import "testing"

func TestVersionAtLeast(t *testing.T) {
	cases := []struct {
		reported, target string
		want             bool
	}{
		{"1.0.5", "1.0.5", true},   // exact match
		{"1.0.6", "1.0.5", true},   // already past target (Vasyl, 2026-12-03)
		{"1.0.2", "1.0.5", false},  // not there yet
		{"1.0.10", "1.0.9", true},  // numeric, not lexical, compare
		{"1.0.9", "1.0.10", false}, // same trap, other direction
		{"1.1", "1.0.9", true},     // shorter but higher at an earlier segment
		{"1.0", "1.0.0", true},     // missing trailing segments treated as 0
		{"1.0", "1.0.1", false},
		{"v1.0.5", "1.0.5", false}, // non-numeric segment: fall back to exact match, and it isn't one
		{"1.0.5", "1.0.5", true},
	}
	for _, tc := range cases {
		if got := versionAtLeast(tc.reported, tc.target); got != tc.want {
			t.Errorf("versionAtLeast(%q, %q) = %v, want %v", tc.reported, tc.target, got, tc.want)
		}
	}
}
