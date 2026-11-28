//go:build windows

package main

import "testing"

func TestTrimExtendedPrefix(t *testing.T) {
	for in, want := range map[string]string{
		`\\?\C:\Users\a`:      `C:\Users\a`,
		`\\?\UNC\srv\share\x`: `\\srv\share\x`,
		`C:\plain`:            `C:\plain`,
	} {
		if got := trimExtendedPrefix(in); got != want {
			t.Errorf("trimExtendedPrefix(%q) = %q, want %q", in, got, want)
		}
	}
}
